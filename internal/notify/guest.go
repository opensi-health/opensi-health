package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// GuestRepo is the storage of alerts set up without an account. *store.Store
// implements it.
type GuestRepo interface {
	AlertRules(ctx context.Context, teamID uint64) ([]store.AlertRule, error)
	CreateGuest(ctx context.Context, tokenHash, whereHash string, c store.AlertChannel, services []uint32, sev uint8, now time.Time) (store.Guest, error)
	GuestByToken(ctx context.Context, tokenHash string) (store.Guest, bool, error)
	SetGuestRules(ctx context.Context, teamID uint64, services []uint32, sev uint8, now time.Time) error
	DeleteGuest(ctx context.Context, teamID uint64) (bool, error)
	WakeGuest(ctx context.Context, channelID uint64) error
	GuestsAt(ctx context.Context, host, exceptWhere string) (int, error)
	GuestAnnounced(ctx context.Context, whereHash string) ([]uint64, error)
}

// guestsPerHost is how many sets of alerts may send to addresses of one's own
// on one host. Many hosts hold many people's webhooks, so it is high; Slack,
// Discord and Google Chat have no such limit.
const guestsPerHost = 500

// secretMax is the size of alert_channels.secret_enc.
const secretMax = 4096

var _ GuestRepo = (*store.Store)(nil)

// Guests sets up and manages alerts without an account. It implements
// account.Guests.
type Guests struct {
	repo GuestRepo
	d    *Dispatcher
	// Resolver checks an address at save time; nil is the system's.
	Resolver account.Resolver
}

var _ account.Guests = (*Guests)(nil)

// NewGuests builds it on the dispatcher, so that a first message goes out
// the way every alert does.
func NewGuests(repo GuestRepo, d *Dispatcher) *Guests { return &Guests{repo: repo, d: d} }

// Address says what kind of channel an address is, or why it is refused.
func (g *Guests) Address(ctx context.Context, raw string) (string, error) {
	u, err := account.CheckPublicURL(ctx, raw, g.Resolver)

	switch {
	case err != nil:
		return "", httpx.BadRequest(netguard.Say(err))
	case slackHost(u):
		return account.ChannelSlack, nil
	case discordHook(u):
		return account.ChannelDiscord, nil
	}

	return account.ChannelWebhook, nil
}

// SendCode posts a code to a webhook, once. Whoever reads it there controls
// the address, which nothing else about an address of one's own shows.
// Nothing is sent to an address that could not be saved afterwards.
func (g *Guests) SendCode(ctx context.Context, target, code string) error {
	if err := g.room(ctx, target); err != nil {
		return err
	}

	return g.SendAccountCode(ctx, target, code)
}

// SendAccountCode is SendCode for a place of an account.
func (g *Guests) SendAccountCode(ctx context.Context, target, code string) error {
	// As long as the signing secret and the link will be.
	long := strings.Repeat("x", 64)
	if _, err := g.seal(endpoint{URL: target, Secret: long, Manage: g.link(long)}); err != nil {
		return err
	}

	body, err := json.Marshal(Payload{Event: EventTest, SentAt: g.d.o.Now().UTC(), Code: code})
	if err != nil {
		return err
	}

	sending, cancel := context.WithTimeout(ctx, g.d.guestTimeout)
	defer cancel()

	if err := g.d.post(sending, target, body, nil); err != nil {
		return refused(err)
	}

	return nil
}

// room refuses an address of one's own on a host that has as many sets of
// alerts as it may.
func (g *Guests) room(ctx context.Context, target string) error {
	u, err := url.Parse(target)
	if err != nil || slackHost(u) || discordHost(account.HostOf(target)) || account.HostOf(target) == chatHost {
		return nil
	}

	n, err := g.repo.GuestsAt(ctx, account.HostOf(target), account.HashToken(samePlace(target)))
	if err != nil {
		return err
	}

	if n >= guestsPerHost {
		return httpx.TooMany("That host already has as many sets of alerts without an account as we take for one host. " +
			"Sign in to add the address to your channels instead. Nothing was saved.")
	}

	return nil
}

// seal is what a channel stores of an endpoint. JSON's escaping for HTML
// would write every & of an address as six bytes.
func (g *Guests) seal(ep endpoint) ([]byte, error) {
	var raw bytes.Buffer

	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(ep); err != nil {
		return nil, err
	}

	sealed, err := g.d.cipher.Seal(bytes.TrimSuffix(raw.Bytes(), []byte("\n")))
	if err == nil && len(sealed) > secretMax {
		err = httpx.BadRequest("That address is too long. Nothing was saved.")
	}

	return sealed, err
}

// Greet sends the test alert to an address that is not stored yet, once. An
// address of Slack, Discord or Google Chat is a secret of its channel, so one
// that takes the message is ready.
func (g *Guests) Greet(ctx context.Context, kind, target string) error {
	msg, err := testMessage(g.d.o.BaseURL, g.d.o.Now(), false, false)
	if err != nil {
		return err
	}

	sending, cancel := context.WithTimeout(ctx, g.d.guestTimeout)
	defer cancel()

	if err := g.d.sendTo(sending, kind, endpoint{URL: target}, msg); err != nil {
		return refused(err)
	}

	return nil
}

// refused is a send that failed, in words for the person at the form.
func refused(err error) error {
	return httpx.BadRequest("The test did not arrive: " + safeError(err) + ". Nothing was saved.")
}

// Connect sends the first message to a place and, once it has arrived,
// stores the alerts. It returns the token of the link that manages them, and
// the ID their events carry.
func (g *Guests) Connect(ctx context.Context, in account.GuestInput) (string, uint64, error) {
	if !g.d.cipher.Enabled() {
		return "", 0, httpx.BadRequest(account.NoKeyMessage)
	}

	if len(in.Services) == 0 {
		return "", 0, httpx.BadRequest("Pick a service to be alerted about.")
	}

	if free := account.LimitsFor(account.Free).MaxAlertServices; len(in.Services) > free {
		return "", 0, account.CanAddAlerts(account.Free, 0, len(in.Services))
	}

	kind, err := g.Address(ctx, in.URL)
	if err != nil {
		return "", 0, err
	}

	// A place approved on Slack's or Discord's own page comes back as an
	// address of theirs. Anything else is not theirs, whatever sent it.
	if in.Kind != "" && in.Kind != kind {
		return "", 0, httpx.BadRequest("The answer held no " + account.ChannelLabel(in.Kind, "") + " address. Nothing was saved.")
	}

	token := httpx.Token(32)
	ep := endpoint{URL: in.URL, Secret: in.Secret, Ours: in.Ours, Manage: g.link(token)}

	ids, names := make([]uint32, len(in.Services)), make([]string, len(in.Services))
	for i, s := range in.Services {
		ids[i], names[i] = s.ID, s.Name
	}

	msg, err := welcome(names, g.d.o.Now())
	if err != nil {
		return "", 0, err
	}

	// What can be refused is refused before anything is sent.
	sealed, err := g.seal(ep)
	if err != nil {
		return "", 0, err
	}

	if kind == account.ChannelWebhook {
		if err := g.room(ctx, in.URL); err != nil {
			return "", 0, err
		}
	}

	if err := g.d.retry(ctx, notTaken, func() error {
		sending, cancel := context.WithTimeout(ctx, g.d.guestTimeout)
		defer cancel()

		return g.d.sendTo(sending, kind, ep, msg)
	}); err != nil {
		return "", 0, refused(err)
	}

	place := in.Place
	if place == "" {
		place = account.PlaceOf(in.URL)
	}

	key := in.Key
	if key == "" {
		key = samePlace(in.URL)
	}

	// The message has arrived, so what it says has to become true even when
	// the visitor has left the page.
	rec, cancel := recording(ctx)
	defer cancel()

	// What this place was already told is under way, so that setting it up
	// again does not tell it a second time.
	told, err := g.repo.GuestAnnounced(rec, account.HashToken(key))
	if err != nil {
		g.d.o.Logger.Errorf("notify: what a place was told: %v", err)
	}

	made, err := g.repo.CreateGuest(rec, account.HashToken(token), account.HashToken(key),
		store.AlertChannel{Kind: kind, Target: place, SecretEnc: sealed}, ids, uint8(severityOf(in.Serious)), g.d.o.Now())
	if err != nil {
		return "", 0, err
	}

	for _, incidentID := range told {
		g.told(rec, made, incidentID)
	}

	if was, ok := g.endpoint(made.Replaced); ok && was.Ours && was.URL != in.URL {
		g.DropWebhook(ctx, was.URL)
	}

	return token, made.TeamID, nil
}

// told records that a guest's channel has had the alert about an incident
// that was already open.
func (g *Guests) told(ctx context.Context, made store.Guest, incidentID uint64) {
	j := job{match: store.RuleMatch{TeamID: made.TeamID}, channel: store.AlertChannel{ID: made.ChannelID}}

	id, fresh := g.d.claim(ctx, j, incidentID, string(Ongoing), ongoingKey(made.ChannelID, incidentID))
	if !fresh {
		return
	}

	if err := g.d.repo.FinishDelivery(ctx, id, store.DeliverySent, "", g.d.o.Now()); err != nil {
		g.d.o.Logger.Errorf("notify: recording delivery %d: %v", id, err)
	}
}

// endpoint opens what a channel's secret holds.
func (g *Guests) endpoint(sealed []byte) (endpoint, bool) {
	var ep endpoint

	if len(sealed) == 0 {
		return ep, false
	}

	raw, err := g.d.cipher.Open(sealed)

	return ep, err == nil && json.Unmarshal(raw, &ep) == nil
}

// chatHost is the host of Google Chat's incoming webhooks.
const chatHost = "chat.googleapis.com"

// discordPath is a Discord webhook's path: its number and its token, with or
// without the API's version, and whatever follows them.
var discordPath = regexp.MustCompile(`^/api(?:/v\d+)?/webhooks/0*(\d+)/([^/]+)`)

func discordHost(h string) bool {
	switch h {
	case "discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com":
		return true
	}

	return false
}

// samePlace names the place an address leads to, so that two spellings of it
// are one place. For Slack, Discord and Google Chat only what picks the
// channel counts. Of an address of one's own, what a server never sees, the
// fragment, is left out.
func samePlace(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}

	host, clean := account.HostOf(raw), path.Clean("/"+u.Path)

	switch m := discordPath.FindStringSubmatch(clean); {
	case slackHost(&url.URL{Host: host}):
		return "slack " + host + clean
	case discordHost(host) && m != nil:
		// A thread is a place of its own.
		return "discord " + m[1] + " " + m[2] + " " + u.Query().Get("thread_id")
	case host == chatHost && strings.HasPrefix(clean, "/v1/spaces/"):
		space, _, _ := strings.Cut(strings.TrimPrefix(clean, "/v1/spaces/"), "/")
		q := u.Query()

		return "chat " + space + " " + q.Get("key") + " " + q.Get("token") + " " + q.Get("threadKey")
	}

	u.Fragment, u.RawFragment, u.User = "", "", nil
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = host

	if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}

	if port := strings.TrimLeft(portOf(raw), "0"); port != "" && port != "443" {
		u.Host += ":" + port
	}

	if u.Path == "" {
		u.Path = "/"
	}

	return u.String()
}

func portOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}

	return u.Port()
}

func severityOf(serious bool) status.Status {
	if serious {
		return status.Partial
	}

	return status.Degraded
}

func (g *Guests) link(token string) string { return g.d.o.BaseURL + account.GuestPath + token }

func (g *Guests) byToken(ctx context.Context, token string) (store.Guest, error) {
	if token == "" || len(token) > 128 {
		return store.Guest{}, account.ErrNoGuest
	}

	s, ok, err := g.repo.GuestByToken(ctx, account.HashToken(token))
	if err == nil && !ok {
		err = account.ErrNoGuest
	}

	return s, err
}

// Guest is what a link opens.
func (g *Guests) Guest(ctx context.Context, token string) (account.GuestView, error) {
	s, err := g.byToken(ctx, token)
	if err != nil {
		return account.GuestView{}, err
	}

	rules, err := g.repo.AlertRules(ctx, s.TeamID)
	if err != nil {
		return account.GuestView{}, err
	}

	v := account.GuestView{TeamID: s.TeamID, Kind: s.Kind, Place: s.Target, Stopped: !s.Enabled}

	for _, r := range rules {
		v.Services = append(v.Services, r.ServiceID)
		v.Serious = r.MinSeverity >= uint8(status.Partial)
	}

	return v, nil
}

// Set makes services all that the guest hears about.
func (g *Guests) Set(ctx context.Context, token string, services []uint32, serious bool) error {
	s, err := g.byToken(ctx, token)
	if err != nil {
		return err
	}

	switch free := account.LimitsFor(account.Free).MaxAlertServices; {
	case len(services) == 0:
		return httpx.BadRequest("Pick at least one service, or press Disconnect to stop.")
	case len(services) > free:
		return account.CanAddAlerts(account.Free, 0, len(services))
	}

	return g.repo.SetGuestRules(ctx, s.TeamID, services, uint8(severityOf(serious)), g.d.o.Now())
}

// Test sends a test to the guest's channel. A channel that was stopped
// starts again only when the test has arrived: not when it fails, and not
// when it is refused as too soon after another.
func (g *Guests) Test(ctx context.Context, token string) error {
	s, err := g.byToken(ctx, token)
	if err != nil {
		return err
	}

	c := store.AlertChannel{ID: s.ChannelID, TeamID: s.TeamID, Kind: s.Kind, Target: s.Target, SecretEnc: s.SecretEnc}
	if err := g.d.testChannel(ctx, c, account.Free, g.d.attemptGuest); err != nil || s.Enabled {
		return err
	}

	rec, cancel := recording(ctx)
	defer cancel()

	return g.repo.WakeGuest(rec, s.ChannelID)
}

// Disconnect stops the alerts and deletes what is stored. A Discord webhook
// that Discord made for us is deleted there too; one that a person made and
// pasted is theirs and stays.
func (g *Guests) Disconnect(ctx context.Context, token string) error {
	s, err := g.byToken(ctx, token)
	if err != nil {
		return err
	}

	if _, err := g.repo.DeleteGuest(ctx, s.TeamID); err != nil {
		return err
	}

	if ep, ok := g.endpoint(s.SecretEnc); ok && ep.Ours {
		g.DropWebhook(ctx, ep.URL)
	}

	return nil
}

// DropWebhook deletes a Discord webhook. It is best effort: a webhook left
// behind hears nothing more from us.
func (g *Guests) DropWebhook(ctx context.Context, target string) {
	ctx, cancel := recording(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, target, http.NoBody)
	if err != nil {
		return
	}

	resp, err := g.d.o.HTTP.Do(req)
	if err != nil {
		g.d.o.Logger.Errorf("notify: deleting a Discord webhook: %s", safeError(err))

		return
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotFound {
		g.d.o.Logger.Errorf("notify: deleting a Discord webhook: answered %d", resp.StatusCode)
	}
}

// welcome is the first message to a place: that it works, what it will hear
// about, and, through managedAt, how to change or stop it.
func welcome(names []string, now time.Time) (Message, error) {
	raw, err := json.Marshal(Payload{Event: EventTest, SentAt: now.UTC()})
	if err != nil {
		return Message{}, err
	}

	verb := "has"
	if len(names) > 1 {
		verb = "have"
	}

	subject := "Connected. This is a test alert."
	body := "OpenSI Health will tell you here when " + andList(names) + " " + verb + " trouble, and when it is over."

	return Message{
		Subject: subject, Text: body,
		Slack:   "*" + slackEscape(subject) + "*\n" + slackEscape(body),
		Discord: discordText(subject, body),
		Chat:    chatText(subject, body),
		Payload: raw,
	}, nil
}

func andList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}

	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// manageLabel is the text of the link on each message to a guest.
const manageLabel = "Change or stop these alerts"

// managedAt is the message with the link that manages it, where the reader
// is a person. A webhook's body is for a program and stays as it is.
func (m Message) managedAt(link string) Message {
	if link == "" {
		return m
	}

	m.Slack += "\n<" + link + "|" + manageLabel + ">"
	m.Chat += "\n<" + link + "|" + manageLabel + ">"

	// The angle brackets keep Discord from drawing a preview of the page.
	tail := []rune("\n[" + manageLabel + "](<" + link + ">)")
	if r := []rune(m.Discord); len(r)+len(tail) > discordMax {
		m.Discord = string(r[:discordMax-len(tail)-1]) + "…"
	}

	m.Discord += string(tail)

	return m
}
