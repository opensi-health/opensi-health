package account

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// One way in, whoever asks: the page with an address on it, the form of My
// services, and Claude all call Watch. It takes an address, sees that the
// alerts have somewhere to go, and answers with the first check.

// firstWait is how long an answer waits for the first check.
const firstWait = 8 * time.Second

// UsesRepo stores what a team's own services use. *store.Store implements it.
type UsesRepo interface {
	SetServiceUses(ctx context.Context, teamID, id uint64, uses []uint32) error
	TeamUses(ctx context.Context, teamID uint64) (map[uint64][]uint32, error)
}

// WatchInput is what is asked for. Only the address is needed. Uses are the
// AI services it uses, by slug or by any name we know; nil leaves what was
// said before.
type WatchInput struct {
	Address, Name string
	Uses          []string
}

// Watched is a project as it is watched now.
type Watched struct {
	View myservices.View
	// Added: it was not watched before. Resumed: it was paused.
	Added, Resumed bool
	// Uses are the AI services it uses; Unknown, the names we have no
	// status for.
	Uses    []ServiceRef
	Unknown []string
	// Places are those its own alerts go to.
	Places Places
}

// Places are where alerts go, each kind named once: the working ones, the
// addresses of email among them, and the paused ones. MailOnly: the only
// working one is email.
type Places struct {
	Channels, Emails, Paused []string
	MailOnly                 bool
}

// placesFor are the places of an alert that picked these channels; none picked
// is all of them.
func placesFor(picks []uint64, chans []store.AlertChannel) Places {
	var out Places

	chans = slices.DeleteFunc(slices.Clone(chans), func(c store.AlertChannel) bool {
		return c.Left || len(picks) > 0 && !slices.Contains(picks, c.ID)
	})

	for _, c := range chans {
		if n := ChannelLabel(c.Kind, c.Target); !c.Enabled && !slices.Contains(out.Paused, n) {
			out.Paused = append(out.Paused, n)
		}
	}

	chans = switchedOn(chans)
	out.MailOnly = len(chans) > 0

	for _, c := range chans {
		if c.Kind == ChannelEmail {
			out.Emails = append(out.Emails, c.Target)
		} else {
			out.MailOnly = false
		}

		if n := ChannelLabel(c.Kind, c.Target); !slices.Contains(out.Channels, n) {
			out.Channels = append(out.Channels, n)
		}
	}

	return out
}

// WatchList is all of a team's projects, with where and how its alerts go.
type WatchList struct {
	Projects []Watched
	Limit    int
	Every    time.Duration
	// Channels are the places of the alerts, each named once. MailOnly: the
	// only place is email.
	Channels []string
	Emails   []string
	MailOnly bool
	Mail     OwnMail
	// Paused are the places that are paused, by kind.
	Paused []string
}

// ErrNoProject is a project that is not there, or not the team's.
var ErrNoProject = httpx.NotFound("You are not watching that. my_services lists what you watch.")

// sameAddress compares two addresses as a person means them.
func sameAddress(a, b string) bool {
	return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/")
}

// hostName is the name a project gets when nobody gave it one.
func hostName(address string) string {
	host, err := netguard.Host(address)
	if err != nil {
		return address
	}

	return strings.TrimPrefix(host, "www.")
}

// checkAddress is the address as it is watched, or what is wrong with it.
func checkAddress(typed string) (string, error) {
	if strings.TrimSpace(typed) == "" {
		return "", httpx.BadRequest("Type the address of your website or API, like myapp.com.")
	}

	address, err := netguard.Address(typed)
	if err != nil {
		text := err.Error()

		return "", httpx.BadRequest(strings.ToUpper(text[:1]) + text[1:] + ".")
	}

	return address, nil
}

// Watch adds a project, or says how it is doing when the team has it. One
// that was paused is checked again.
func (h *Handlers) Watch(ctx context.Context, s *Session, in WatchInput) (Watched, error) {
	uses, unknown, err := h.resolveUses(in.Uses)
	if err != nil {
		return Watched{}, err
	}

	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
	if err != nil {
		return Watched{}, err
	}

	out := Watched{Unknown: unknown}
	address, aerr := netguard.Address(in.Address)

	if i := slices.IndexFunc(list, func(v myservices.View) bool { return aerr == nil && sameAddress(v.Address, address) }); i >= 0 {
		out.View = list[i]

		if !out.View.PausedAt.IsZero() {
			_, err = h.d.My.Resume(ctx, s.TeamID, []uint64{out.View.ID})
			h.audit(ctx, s, ActServiceResume, targetService, out.View.ID, "", err)

			if err != nil {
				return Watched{}, err
			}

			out.Resumed = true
		}
	} else {
		id, err := h.addService(ctx, s, myservices.Input{Name: in.Name, Address: in.Address})
		if err != nil {
			return Watched{}, err
		}

		out.View.ID, out.Added = id, true
	}

	if in.Uses != nil {
		if err := h.d.Store.SetServiceUses(ctx, s.TeamID, out.View.ID, idsOfRefs(uses)); err != nil {
			return Watched{}, err
		}
	}

	if out.View, err = h.firstCheck(ctx, s, out.View.ID); err != nil {
		return Watched{}, err
	}

	all, err := h.d.Store.TeamUses(ctx, s.TeamID)
	out.Uses = h.usedRefs(all[out.View.ID])

	return out, err
}

// addService stores a service and sees that its alerts have somewhere to go:
// a team with no channel gets the email address the person signs in with.
func (h *Handlers) addService(ctx context.Context, s *Session, in myservices.Input) (uint64, error) {
	if strings.TrimSpace(in.Name) == "" {
		if _, err := checkAddress(in.Address); err != nil {
			return 0, err
		}

		in.Name = cut(hostName(in.Address), myservices.MaxName)
	}

	id, err := h.d.My.Add(ctx, s.TeamID, string(s.Plan), in)
	h.audit(ctx, s, ActServiceAdd, targetService, id, "", err)

	if err != nil {
		return 0, err
	}

	if h.d.Alerts != nil {
		if _, err := h.firstChannel(ctx, s); err != nil {
			h.d.Logger.Errorf("account: the first channel of team %d: %v", s.TeamID, err)
		}
	}

	return id, nil
}

// firstCheck waits a little for the first result of a service, and returns
// it as it stands then.
func (h *Handlers) firstCheck(ctx context.Context, s *Session, id uint64) (myservices.View, error) {
	end := time.Now().Add(h.firstWait)

	for {
		v, err := h.d.My.Get(ctx, s.TeamID, string(s.Plan), id)
		if err != nil || !v.Live.LastAt.IsZero() || v.Live.OverPlan || v.Live.OwnerRefused || !time.Now().Before(end) {
			return v, err
		}

		select {
		case <-ctx.Done():
			return v, nil
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// resolveUses finds the AI services among the names given. A name we do not
// know is said, never guessed at.
func (h *Handlers) resolveUses(names []string) (known []ServiceRef, unknown []string, err error) {
	if len(names) > store.MaxUses {
		return nil, nil, httpx.BadRequest("Name up to 20 services it uses.")
	}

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

	return known, unknown, nil
}

func (h *Handlers) refNamed(refs []ServiceRef, name string) (ServiceRef, bool) {
	slug := strings.Join(strings.Fields(strings.ToLower(name)), "-")

	for _, r := range refs {
		if r.Slug == slug || strings.EqualFold(r.Name, name) || strings.EqualFold(r.Label, name) ||
			slices.ContainsFunc(r.Aliases, func(a string) bool { return strings.EqualFold(a, name) || a == slug }) {
			return r, !h.unwatched(r.Slug)
		}
	}

	if h.d.Services != nil {
		if id, _, ok := h.d.Services(slug); ok {
			if i := slices.IndexFunc(refs, func(r ServiceRef) bool { return r.ID == id }); i >= 0 {
				return refs[i], !h.unwatched(refs[i].Slug)
			}
		}
	}

	return ServiceRef{}, false
}

func idsOfRefs(refs []ServiceRef) []uint32 {
	out := make([]uint32, len(refs))
	for i, r := range refs {
		out[i] = r.ID
	}

	return out
}

// usedRefs are the services with these IDs that are still in the catalog.
func (h *Handlers) usedRefs(ids []uint32) []ServiceRef {
	if len(ids) == 0 {
		return nil
	}

	_, refs := h.serviceNames()

	return slices.DeleteFunc(slices.Clone(refs), func(r ServiceRef) bool { return !slices.Contains(ids, r.ID) })
}

// WatchList is what a team watches.
func (h *Handlers) WatchList(ctx context.Context, s *Session) (WatchList, error) {
	lim := LimitsFor(s.Plan)
	out := WatchList{Limit: lim.Services, Every: lim.FastestCheck, Mail: h.ownMail(ctx, s)}

	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
	if err != nil {
		return out, err
	}

	uses, err := h.d.Store.TeamUses(ctx, s.TeamID)
	if err != nil {
		return out, err
	}

	slices.SortStableFunc(list, func(a, b myservices.View) int { return rank(a) - rank(b) })

	for _, v := range list {
		out.Projects = append(out.Projects, Watched{View: v, Uses: h.usedRefs(uses[v.ID])})
	}

	if h.d.Alerts == nil {
		return out, nil
	}

	chans, err := h.d.Alerts.Channels(ctx, s.TeamID)

	all := placesFor(nil, chans)
	out.Channels, out.Emails, out.Paused, out.MailOnly = all.Channels, all.Emails, all.Paused, all.MailOnly

	for i, w := range out.Projects {
		out.Projects[i].Places = placesFor(w.View.Channels, chans)
	}

	return out, err
}

// ownMail is the team's email about its own projects today; the zero value
// says nothing.
func (h *Handlers) ownMail(ctx context.Context, s *Session) OwnMail {
	if h.mailLeft == nil {
		return OwnMail{Limit: LimitsFor(s.Plan).OwnEmails}
	}

	return h.mailLeft(ctx, s.TeamID, s.Plan)
}

// SetOwnMail wires what the sender of the alerts knows of a team's email.
func (h *Handlers) SetOwnMail(f func(ctx context.Context, teamID uint64, plan Plan) OwnMail) {
	h.mailLeft = f
}

// find is the team's project a person or an app means: by its address, its
// host, its name or its number.
func (h *Handlers) find(ctx context.Context, s *Session, what string) (myservices.View, error) {
	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
	if err != nil {
		return myservices.View{}, err
	}

	what = strings.TrimSpace(what)
	address, _ := netguard.Address(what)

	for _, is := range []func(v myservices.View) bool{
		func(v myservices.View) bool { return idText(v.ID) == what },
		func(v myservices.View) bool { return address != "" && sameAddress(v.Address, address) },
		func(v myservices.View) bool { return strings.EqualFold(v.Name, what) },
		func(v myservices.View) bool { return hostName(v.Address) == hostName(what) },
	} {
		var hits []myservices.View

		for _, v := range list {
			if is(v) {
				hits = append(hits, v)
			}
		}

		switch {
		case len(hits) == 1:
			return hits[0], nil
		case len(hits) > 1:
			return myservices.View{}, httpx.BadRequest("You watch more than one by that name. Say which address.")
		}
	}

	return myservices.View{}, ErrNoProject
}

// StopWatching pauses a project. Nothing is deleted, and Watch starts it
// again; an app has no way to remove one.
func (h *Handlers) StopWatching(ctx context.Context, s *Session, what string) (myservices.View, error) {
	v, err := h.find(ctx, s, what)
	if err != nil {
		return v, err
	}

	_, err = h.d.My.Pause(ctx, s.TeamID, []uint64{v.ID})
	h.audit(ctx, s, ActServicePause, targetService, v.ID, "", err)

	return v, err
}

// Tested is one place a test alert was sent to.
type Tested struct {
	Name, Target string
	Err          error
}

var errNoPlaceYet = httpx.BadRequest("There is nowhere to send a test yet. Add a place with add_alert_place first.")

var errNoPlace = httpx.BadRequest("There is nowhere to send a test yet. Watch a project first, and its alerts go to the address you signed in with.")

var errPlacesStopped = httpx.BadRequest("Every place for alerts is paused, so nothing is sent. Start one again first.")

// TestAlerts sends a test to each of the team's channels.
func (h *Handlers) TestAlerts(ctx context.Context, s *Session) ([]Tested, error) {
	if h.d.Alerts == nil || h.channelTest == nil {
		return nil, errNoAlerts
	}

	all, err := h.d.Alerts.Channels(ctx, s.TeamID)
	if err != nil {
		return nil, err
	}

	chans := switchedOn(all)
	if len(chans) == 0 {
		if slices.ContainsFunc(all, func(c store.AlertChannel) bool { return !c.Enabled && !c.Left }) {
			return nil, errPlacesStopped
		}

		if s.Unclaimed {
			return nil, errNoPlaceYet
		}

		return nil, errNoPlace
	}

	out := make([]Tested, 0, len(chans))

	for _, c := range chans {
		t := Tested{Name: ChannelLabel(c.Kind, c.Target), Target: c.Target, Err: h.channelTest(ctx, s.TeamID, c.ID, s.Plan)}

		var refusal httpx.Error
		if t.Err != nil && !errors.As(t.Err, &refusal) {
			t.Err = httpx.BadRequest("The test did not go through: " + strings.TrimSuffix(t.Err.Error(), ".") + ".")
		}

		out = append(out, t)
	}

	return out, nil
}

// switchedOn are the channels that alerts go to now: one to somebody who has
// left the team is skipped.
func switchedOn(chans []store.AlertChannel) []store.AlertChannel {
	return slices.DeleteFunc(slices.Clone(chans), func(c store.AlertChannel) bool { return !c.Enabled || c.Left })
}
