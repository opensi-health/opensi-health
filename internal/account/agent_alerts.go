package account

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Alerts about the services we track, and the places they go to, for an app
// or an agent that acts for an account: the same jobs as the site's forms
// (alert_jobs.go), taking the names a person uses. Nothing here removes
// anything. What is paused stays, and the site shows it with a way to resume.

const (
	// alertNames is how many services one call may name.
	alertNames = 50
	// placesPerHour is how many new places one account may try in an hour.
	placesPerHour = 10
)

// placeCodes are the codes posted to webhooks that nobody has confirmed yet.
// Nothing is stored for an address until its code comes back.
type placeCodes struct {
	mu    sync.Mutex
	codes map[string]placeCode
	now   func() time.Time
}

type placeCode struct {
	code  string
	until time.Time
	tries int
}

func newPlaceCodes(now func() time.Time) *placeCodes {
	if now == nil {
		now = time.Now
	}

	return &placeCodes{codes: map[string]placeCode{}, now: now}
}

func (p *placeCodes) put(key, code string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()

	for k, c := range p.codes {
		if now.After(c.until) {
			delete(p.codes, k)
		}
	}

	p.codes[key] = placeCode{code: code, until: now.Add(codeTTL)}
}

// take reports whether a code is the one sent. It works once, and after
// codeTries wrong ones it is gone.
func (p *placeCodes) take(key, typed string) (ok, there bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	c, there := p.codes[key]
	if !there || p.now().After(c.until) {
		delete(p.codes, key)

		return false, false
	}

	if subtle.ConstantTimeCompare([]byte(typed), []byte(c.code)) == 1 {
		delete(p.codes, key)

		return true, true
	}

	if c.tries++; c.tries >= codeTries {
		delete(p.codes, key)
	} else {
		p.codes[key] = c
	}

	return false, true
}

// digits keeps what a code is made of.
func digits(raw string) string {
	return strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}

		return r
	}, raw)
}

// AlertsSet is what AlertMe did.
type AlertsSet struct {
	// Added have an alert now and had none, or had it paused. Changed had one
	// that is now about more or less, and Kept one that is as it was.
	Added, Changed, Kept []ServiceRef
	// Unknown are names we have no service for, or none we read a status of.
	Unknown []string
}

// AlertMe sets alerts about services by any name we know them by. serious nil
// is any problem for a new alert, and leaves an alert that is there as it is.
func (h *Handlers) AlertMe(ctx context.Context, s *Session, names []string, serious *bool) (AlertsSet, error) {
	var out AlertsSet

	if h.d.Alerts == nil || h.d.Services == nil {
		return out, errNoAlerts
	}

	if len(names) > alertNames {
		return out, httpx.BadRequest("Name up to " + strconv.Itoa(alertNames) + " services at a time.")
	}

	known, unknown := h.namedServices(names)
	out.Unknown = unknown

	if len(known) == 0 {
		return out, nil
	}

	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err != nil {
		return out, err
	}

	// The allowance is looked at before anything changes, so that a call is
	// taken whole or not at all.
	covered := map[uint32]bool{}

	for _, r := range rules {
		if r.Enabled {
			covered[r.ServiceID] = true
		}
	}

	adding := 0

	for _, ref := range known {
		if !covered[ref.ID] {
			adding++
		}
	}

	if adding > 0 {
		if err := CanAddAlerts(s.Plan, len(covered), adding); err != nil {
			return out, err
		}
	}

	sev := status.Degraded
	if serious != nil && *serious {
		sev = status.Partial
	}

	pick := AlertPick{MinSeverity: sev}

	var paused []uint64

	for _, ref := range known {
		i := slices.IndexFunc(rules, func(r store.AlertRule) bool { return r.ServiceID == ref.ID && r.Kind == store.RuleStatus })
		if i < 0 {
			pick.Services, out.Added = append(pick.Services, ref.Slug), append(out.Added, ref)

			continue
		}

		// One that was paused starts again as it was, with every alert about
		// the service that was paused along with it.
		change := serious != nil && rules[i].MinSeverity != uint8(sev)

		switch {
		case rules[i].Enabled && change:
			out.Changed = append(out.Changed, ref)
		case rules[i].Enabled:
			out.Kept = append(out.Kept, ref)
		default:
			out.Added = append(out.Added, ref)

			for _, r := range rules {
				if r.ServiceID == ref.ID && !r.Enabled {
					paused = append(paused, r.ID)
				}
			}
		}

		if change {
			if err := h.EditAlert(ctx, s, rules[i].ID, sev, rules[i].Channels); err != nil {
				return out, err
			}
		}
	}

	if len(paused) > 0 {
		if err := h.PauseAlerts(ctx, s, paused, false); err != nil {
			return out, err
		}
	}

	if len(pick.Services) == 0 {
		return out, nil
	}

	_, err = h.AddAlerts(ctx, s, pick)

	return out, err
}

// namedServices finds services by slug or by any name, each once. One that
// nothing gives a status is among the unknown: an alert about it would never
// be sent.
func (h *Handlers) namedServices(names []string) (known []ServiceRef, unknown []string) {
	_, refs := h.serviceNames()

	for _, n := range names {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}

		ref, ok := h.refNamed(refs, n)

		switch {
		case !ok:
			unknown = append(unknown, cut(n, 60))
		case !slices.ContainsFunc(known, func(r ServiceRef) bool { return r.ID == ref.ID }):
			known = append(known, ref)
		}
	}

	return known, unknown
}

// PauseAlerts stops the alerts about a service, or starts them again.
func (h *Handlers) PauseAlerts(ctx context.Context, s *Session, ids []uint64, paused bool) error {
	if h.d.Alerts == nil {
		return errNoAlerts
	}

	act := ActAlertResume
	if paused {
		act = ActAlertPause
	}

	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err != nil {
		return err
	}

	rules = slices.DeleteFunc(rules, func(r store.AlertRule) bool { return !slices.Contains(ids, r.ID) })
	if len(rules) == 0 {
		return errNoSuchAlert
	}

	rules = slices.DeleteFunc(rules, func(r store.AlertRule) bool { return r.Enabled != paused })
	if len(rules) == 0 {
		return nil // as asked already
	}

	if err := h.d.Alerts.PauseRules(ctx, s.TeamID, s.Plan, ruleIDs(rules), paused); err != nil {
		h.audit(ctx, s, act, targetAlert, rules[0].ID, "", err)

		return err
	}

	h.auditRules(ctx, s, act, rules, Detail{})

	if !paused {
		h.tellOngoing(ctx, s, rules)
	}

	return nil
}

// StopAlertsAbout pauses the alerts about one service, by any of its names.
func (h *Handlers) StopAlertsAbout(ctx context.Context, s *Session, name string) (ServiceRef, error) {
	if h.d.Alerts == nil {
		return ServiceRef{}, errNoAlerts
	}

	known, _ := h.namedServices([]string{name})
	if len(known) == 0 {
		return ServiceRef{}, httpx.NotFound("We know no service by that name. my_alerts lists what has an alert.")
	}

	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err != nil {
		return known[0], err
	}

	var ids []uint64

	for _, r := range rules {
		if r.ServiceID == known[0].ID {
			ids = append(ids, r.ID)
		}
	}

	if len(ids) == 0 {
		return known[0], httpx.NotFound("There is no alert about " + known[0].label() + ". my_alerts lists what has one.")
	}

	return known[0], h.PauseAlerts(ctx, s, ids, true)
}

// PausePlace stops sending to one of the account's channels, or starts again.
func (h *Handlers) PausePlace(ctx context.Context, s *Session, id uint64, paused bool) error {
	if h.d.Alerts == nil {
		return errNoAlerts
	}

	act := ActChannelResume
	if paused {
		act = ActChannelPause
	}

	chans, err := h.d.Alerts.Channels(ctx, s.TeamID)
	if err != nil {
		return err
	}

	i := slices.IndexFunc(chans, func(c store.AlertChannel) bool { return c.ID == id })
	if i < 0 {
		h.audit(ctx, s, act, targetChannel, id, "", errNoSuchPlace)

		return errNoSuchPlace
	}

	if chans[i].Enabled == !paused {
		return nil // as asked already
	}

	err = h.d.Alerts.PauseChannel(ctx, s.TeamID, id, paused)
	h.audit(ctx, s, act, targetChannel, id, channelHint(chans[i]), err)

	if err == nil && !paused {
		h.tellOngoing(ctx, s, h.rulesReaching(ctx, s, id))
	}

	return err
}

var (
	errNoSuchPlace = httpx.NotFound("There is no such place. my_alerts lists them with their numbers.")
	errPlaceNamed  = httpx.BadRequest("More than one place is called that. Give its number from my_alerts.")
	errPlaces      = httpx.TooMany("That is a lot of new places in an hour. Try again later.")
	errPlaceMail   = httpx.BadRequest("Alerts by email are set up by a person on the website, once they are signed in. Give a webhook address here.")
	errPlacePort   = httpx.BadRequest("The address has to be https on port 443.")
	errPlaceCode   = httpx.BadRequest("That is not the code we sent. Read it again in the newest message there, under “code”.")
	errPlaceOld    = httpx.BadRequest("There is no code waiting for that address, or it is too old. Call add_alert_place with the address alone and we send a new one.")
	errTakenOver   = httpx.BadRequest("A person took this account over just now, so the place was not added. Call add_alert_place again.")
	errPlacesOff   = httpx.BadRequest("Places for alerts can't be added here right now.")
)

// StopPlace pauses a place by its number, its name or what my_alerts calls it, and
// says which it was.
func (h *Handlers) StopPlace(ctx context.Context, s *Session, what string) (string, error) {
	if h.d.Alerts == nil {
		return "", errNoAlerts
	}

	chans, err := h.d.Alerts.Channels(ctx, s.TeamID)
	if err != nil {
		return "", err
	}

	what = strings.TrimSpace(what)

	for _, is := range []func(c store.AlertChannel) bool{
		func(c store.AlertChannel) bool { return idText(c.ID) == what },
		func(c store.AlertChannel) bool { return c.Name != "" && strings.EqualFold(c.Name, what) },
		func(c store.AlertChannel) bool { return c.Target == what },
		func(c store.AlertChannel) bool { return strings.EqualFold(ChannelLabel(c.Kind, c.Target), what) },
	} {
		var hits []store.AlertChannel

		for _, c := range chans {
			if is(c) {
				hits = append(hits, c)
			}
		}

		switch {
		case len(hits) > 1:
			return "", errPlaceNamed
		case len(hits) == 1:
			return hits[0].Target, h.PausePlace(ctx, s, hits[0].ID, true)
		}
	}

	return "", errNoSuchPlace
}

// PlaceAdded is what AddPlace did. Waiting: a code went to the address, and
// the place is added once that code comes back.
type PlaceAdded struct {
	ID          uint64
	Kind, Shown string
	Waiting     bool
	// Had: it was there already. Resumed: it was, paused.
	Had, Resumed bool
	// Secret signs what goes to a webhook. It is told once.
	Secret string
}

// AddPlace adds a place alerts go to. An address of Slack, Discord or Google
// Chat is a secret of its channel, so it is ready once it takes a first
// message. Anyone can type anyone's other address, so there a code is posted
// first and has to come back.
func (h *Handlers) AddPlace(ctx context.Context, s *Session, address, name, code string) (PlaceAdded, error) {
	if h.d.Alerts == nil || h.connect.guests == nil || !h.d.Cipher.Enabled() {
		return PlaceAdded{}, errPlacesOff
	}

	raw := strings.TrimSpace(address)

	switch u, err := url.Parse(raw); {
	case raw == "" || len(raw) > addressMax:
		return PlaceAdded{}, httpx.BadRequest("Give the whole webhook address, such as https://hooks.slack.com/services/…")
	case strings.Contains(raw, "@") && !strings.Contains(raw, "/"):
		return PlaceAdded{}, errPlaceMail
	case err == nil && u.Port() != "" && u.Port() != "443":
		return PlaceAdded{}, errPlacePort
	}

	kind, err := h.connect.guests.Address(ctx, raw)
	if err != nil {
		return PlaceAdded{}, err
	}

	out := PlaceAdded{Kind: kind, Shown: PlaceOf(raw)}

	had, there, err := h.d.Alerts.ChannelAt(ctx, s.TeamID, kind, raw)
	if err != nil {
		return out, err
	}

	if there {
		out.ID, out.Had, out.Resumed = had.ID, true, !had.Enabled

		return out, h.PausePlace(ctx, s, had.ID, false)
	}

	own, who := kind == ChannelWebhook && !IsGoogleChat(raw), idText(s.UserID)
	key := idText(s.TeamID) + " " + addressOf(raw)

	if own && code != "" {
		ok, waiting := h.connect.waiting.take(key, digits(code))

		switch {
		case !waiting:
			return out, errPlaceOld
		case !ok:
			return out, errPlaceCode
		}

		return h.storePlace(ctx, s, out, raw, name)
	}

	if !h.connect.places.Allow(who) {
		return out, errPlaces
	}

	if s.Unclaimed {
		chans, err := h.d.Alerts.Channels(ctx, s.TeamID)
		if err != nil {
			return out, err
		}

		if err := h.tryPlace(ctx, len(chans), raw, own); err != nil {
			return out, err
		}
	}

	if !own {
		if err := h.connect.guests.Greet(ctx, kind, raw); err != nil {
			return out, err
		}

		return h.storePlace(ctx, s, out, raw, name)
	}

	if !s.Unclaimed {
		if err := h.connect.allowCode("account "+who, raw); err != nil {
			return out, err
		}
	}

	sent, err := sixDigits()
	if err != nil {
		return out, err
	}

	if err := h.connect.guests.SendAccountCode(ctx, raw, sent); err != nil {
		return out, err
	}

	h.connect.waiting.put(key, sent)

	out.Waiting = true

	return out, nil
}

func (h *Handlers) storePlace(ctx context.Context, s *Session, out PlaceAdded, raw, name string) (PlaceAdded, error) {
	defer h.addingPlace(s.TeamID)()

	// Somebody else may have added it since this call looked.
	if had, there, err := h.d.Alerts.ChannelAt(ctx, s.TeamID, out.Kind, raw); err != nil {
		return out, err
	} else if there {
		out.ID, out.Had, out.Resumed = had.ID, true, !had.Enabled

		return out, h.PausePlace(ctx, s, had.ID, false)
	}

	if s.Unclaimed {
		if chans, err := h.d.Alerts.Channels(ctx, s.TeamID); err != nil {
			return out, err
		} else if len(chans) >= UnclaimedPlaces {
			return out, errUnclaimedPlaces
		}
	}

	secret, err := h.addChannel(ctx, s, NewChannel{Kind: out.Kind, Name: name, URL: raw})
	if err != nil {
		return out, err
	}

	out.Secret = secret

	c, there, err := h.d.Alerts.ChannelAt(ctx, s.TeamID, out.Kind, raw)

	// A person who took the account over while this ran did not see the place.
	if there && s.Unclaimed {
		if still, serr := h.d.Store.StillUnclaimed(ctx, s.TeamID); serr != nil || !still {
			_, derr := h.d.Alerts.RemoveChannel(ctx, s.TeamID, c.ID)

			return PlaceAdded{}, errors.Join(errTakenOver, serr, derr)
		}
	}

	if there {
		out.ID = c.ID
		h.tellOngoing(ctx, s, h.rulesReaching(ctx, s, c.ID))
	}

	return out, err
}

// AlertPlace is one place of an account's alerts, as an agent reads it.
type AlertPlace struct {
	ID                uint64
	Kind, Name, Shown string
	Paused, Left      bool
	// Last is how the newest message to it went, and Why what was wrong.
	Last, Why string
	LastAt    time.Time
}

// AlertAbout is one alert about a service.
type AlertAbout struct {
	Service ServiceRef
	From    string // "Any problem"
	Paused  bool
	// Quiet: the plan does not cover it. Nowhere: no place it goes to works.
	Quiet, Nowhere bool
	To             string
	// Mail: a working place it goes to is email. OnlyMail: every one is.
	Mail, OnlyMail bool
}

// AlertsNow is what an account's alerts about the services we track are.
type AlertsNow struct {
	Alerts []AlertAbout
	Places []AlertPlace
	Plan   string
	Limit  int // Unlimited for none
	// Covered is how many services count toward Limit.
	Covered int
	// Daily: email about these services comes once a day on this plan.
	Daily bool
	// Reaches: an outage of at least one service would reach a place now.
	Reaches bool
	// Websites is how many websites of the account's own are watched.
	Websites int
	// Claim is the link with which a person takes over an account that an
	// agent opened, and Ends when it ends if nobody uses it. Both are empty
	// for an account of a person.
	Claim string
	Ends  time.Time
}

// MyAlerts is what is set, and whether it would arrive.
func (h *Handlers) MyAlerts(ctx context.Context, s *Session) (AlertsNow, error) {
	out := AlertsNow{Plan: Name(s.Plan), Limit: LimitsFor(s.Plan).MaxAlertServices, Daily: !InstantEmail(s.Plan)}

	if h.d.Alerts == nil {
		return out, errNoAlerts
	}

	var err error
	if out.Claim, out.Ends, err = h.Unclaimed(ctx, s); err != nil {
		return out, err
	}

	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err != nil {
		return out, err
	}

	chans, err := h.d.Alerts.Channels(ctx, s.TeamID)
	if err != nil {
		return out, err
	}

	_, refs := h.serviceNames()
	quiet, _ := quietRules(s.Plan, rules)
	counted := map[uint32]bool{}

	for _, r := range rules {
		if r.Enabled {
			counted[r.ServiceID] = true
		}

		if r.Kind != store.RuleStatus {
			continue
		}

		i := slices.IndexFunc(refs, func(ref ServiceRef) bool { return ref.ID == r.ServiceID })
		if i < 0 {
			continue
		}

		a := AlertAbout{Service: refs[i], From: alertFrom(status.Status(r.MinSeverity)), Paused: !r.Enabled, Quiet: quiet[r.ID]}
		a.To, _ = sentTo(r.Channels, chans)

		goes := slices.DeleteFunc(reached(chans), func(c store.AlertChannel) bool { return r.Channels != nil && !slices.Contains(r.Channels, c.ID) })
		other := slices.ContainsFunc(goes, func(c store.AlertChannel) bool { return c.Kind != ChannelEmail })
		a.Mail = slices.ContainsFunc(goes, func(c store.AlertChannel) bool { return c.Kind == ChannelEmail })
		a.OnlyMail = a.Mail && !other

		if a.Nowhere = len(goes) == 0; a.Nowhere && len(chans) > 0 {
			a.To = "Nowhere"
		}

		out.Reaches = out.Reaches || !a.Paused && !a.Quiet && !a.Nowhere
		out.Alerts = append(out.Alerts, a)
	}

	out.Covered = len(counted)

	// An account nobody took over watches no website.
	if h.d.My != nil && !s.Unclaimed {
		own, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
		if err != nil {
			return out, err
		}

		for _, v := range own {
			if v.PausedAt.IsZero() {
				out.Websites++
			}
		}
	}

	for _, c := range chans {
		v := lastDelivery(s, c)
		out.Places = append(out.Places, AlertPlace{ID: c.ID, Kind: ChannelLabel(c.Kind, c.Target), Name: c.Name, Shown: c.Target,
			Paused: !c.Enabled, Left: c.Left, Last: v.Last, Why: v.LastError, LastAt: c.LastAt})
	}

	return out, nil
}

// AlertPause is POST /app/alerts/{id}/pause and /resume.
func (h *Handlers) AlertPause(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	paused, msg := strings.HasSuffix(httpx.From(ctx).Path, "/pause"), "alert_resumed"
	if paused {
		msg = "alert_paused"
	}

	id, err := pathID(ctx)
	if err == nil {
		err = h.PauseAlerts(ctx, s, []uint64{id}, paused)
	}

	return h.done(ctx, s, msg, err)
}

// websiteDown reports whether a website of the team's own that goes to this
// channel is not answering.
func (h *Handlers) websiteDown(ctx context.Context, s *Session, channel uint64) bool {
	if h.d.My == nil {
		return false
	}

	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))

	return err == nil && slices.ContainsFunc(list, func(v myservices.View) bool {
		return v.Shown() == "down" && (len(v.Channels) == 0 || slices.Contains(v.Channels, channel))
	})
}

// ChannelPause is POST /app/channels/{id}/pause and /resume.
func (h *Handlers) ChannelPause(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	paused, msg := strings.HasSuffix(httpx.From(ctx).Path, "/pause"), "channel_resumed"
	if paused {
		msg = "channel_paused"
	}

	id, err := pathID(ctx)
	if err == nil {
		err = h.PausePlace(ctx, s, id, paused)
	}

	if err == nil && !paused && h.websiteDown(ctx, s, id) {
		msg = "channel_resumed_down"
	}

	return h.done(ctx, s, msg, err)
}
