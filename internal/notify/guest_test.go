package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// places stands in for Slack, Discord and every other host: no test leaves
// this process.
type places struct {
	mu     sync.Mutex
	sent   []sentTo
	answer int // of a POST; a DELETE is answered 204
}

type sentTo struct{ method, url, body string }

func (p *places) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.sent = append(p.sent, sentTo{r.Method, r.URL.String(), string(body)})

	code := p.answer
	if r.Method == http.MethodDelete {
		code = http.StatusNoContent
	}

	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
}

func (p *places) all() []sentTo {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]sentTo(nil), p.sent...)
}

// guestRepo is fakeRepo with guests in it.
type guestRepo struct {
	*fakeRepo
	made    map[string]store.Guest // by the hash of the token
	where   map[string]string      // the hash of the place to that of the token
	failure error
	alive   bool // refuse a context that has ended
}

func (g *guestRepo) CreateGuest(ctx context.Context, token, where string, c store.AlertChannel, services []uint32, sev uint8, now time.Time) (store.Guest, error) {
	if g.failure != nil {
		return store.Guest{}, g.failure
	}

	if g.alive && ctx.Err() != nil {
		return store.Guest{}, ctx.Err()
	}

	var was []byte
	if old, ok := g.where[where]; ok {
		was = g.made[old].SecretEnc
		_, _ = g.DeleteGuest(ctx, g.made[old].TeamID)
	}

	team := uint64(500 + g.next)
	g.guests[team] = true
	c.TeamID = team
	id, _ := g.CreateAlertChannel(ctx, c, now)
	made := store.Guest{TeamID: team, ChannelID: id, Kind: c.Kind, Target: c.Target, SecretEnc: c.SecretEnc, Enabled: true, Replaced: was}
	g.made[token], g.where[where] = made, token

	return made, g.SetGuestRules(ctx, team, services, sev, now)
}

func (g *guestRepo) GuestByToken(_ context.Context, token string) (store.Guest, bool, error) {
	s, ok := g.made[token]

	return s, ok, nil
}

func (g *guestRepo) SetGuestRules(ctx context.Context, team uint64, services []uint32, sev uint8, now time.Time) error {
	g.drop(team)

	for _, id := range services {
		if _, err := g.CreateAlertRule(ctx, store.AlertRule{TeamID: team, ServiceID: id, Kind: store.RuleStatus, MinSeverity: sev}, now); err != nil {
			return err
		}
	}

	return nil
}

func (g *guestRepo) drop(team uint64) {
	rules, _ := g.AlertRules(context.Background(), team)
	for _, r := range rules {
		_, _ = g.DeleteAlertRules(context.Background(), team, []uint64{r.ID})
	}
}

func (g *guestRepo) DeleteGuest(_ context.Context, team uint64) (bool, error) {
	for k, s := range g.made {
		if s.TeamID == team {
			_, _ = g.RemoveAlertChannel(context.Background(), team, s.ChannelID, t0)
			g.drop(team)
			delete(g.made, k)

			return true, nil
		}
	}

	return false, nil
}

func (g *guestRepo) set(channel uint64, on bool) {
	for k, s := range g.made {
		if s.ChannelID == channel {
			s.Enabled = on
			g.made[k] = s

			g.mu.Lock()
			for i := range g.channels {
				if g.channels[i].ID == channel {
					g.channels[i].Enabled = on
				}
			}
			g.mu.Unlock()
		}
	}
}

func (g *guestRepo) StopGuest(_ context.Context, channel uint64) error {
	g.set(channel, false)

	return nil
}

// GuestsAt is store.GuestsAt.
func (g *guestRepo) GuestsAt(_ context.Context, host, except string) (int, error) {
	n := 0

	for place, token := range g.where {
		s, ok := g.made[token]
		if ok && place != except && s.Enabled && s.Kind == account.ChannelWebhook && strings.HasPrefix(s.Target, host+" ") {
			n++
		}
	}

	return n, nil
}

// GuestAnnounced is store.GuestAnnounced.
func (g *guestRepo) GuestAnnounced(_ context.Context, where string) ([]uint64, error) {
	s, ok := g.made[g.where[where]]
	if !ok {
		return nil, nil
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	var out []uint64

	for _, d := range g.deliveries {
		if d.TeamID == s.TeamID && d.IncidentID > 0 && d.status == store.DeliverySent && d.Event != string(incident.Resolved) {
			out = append(out, d.IncidentID)
		}
	}

	return out, nil
}

// silence is store.SilenceGuest.
func (g *guestRepo) silence(ctx context.Context, _, channel uint64) error {
	var last []*delivery

	g.mu.Lock()
	for _, d := range g.deliveries {
		if d.ChannelID == channel && d.status != store.DeliveryPending {
			last = append(last, d)
		}
	}
	g.mu.Unlock()

	slices.SortFunc(last, func(a, b *delivery) int { return int(b.id) - int(a.id) })

	isGone := func(d *delivery) bool {
		return d.status == store.DeliveryFailed && (strings.HasPrefix(d.err, store.AnsweredError+"404 ") ||
			strings.HasPrefix(d.err, store.AnsweredError+"410 "))
	}

	if len(last) >= guestGone && isGone(last[0]) && isGone(last[1]) {
		return g.StopGuest(ctx, channel)
	}

	n := slices.IndexFunc(last, func(d *delivery) bool { return d.status == store.DeliverySent })
	if n < 0 {
		n = len(last)
	}

	if n < guestFails || last[0].at.Sub(last[n-1].at) < store.GuestFailSpan {
		return nil
	}

	return g.StopGuest(ctx, channel)
}

func (g *guestRepo) WakeGuest(_ context.Context, channel uint64) error {
	g.set(channel, true)

	return nil
}

type guestRig struct {
	*rig
	g    *Guests
	repo *guestRepo
	out  *places
}

func newGuestRig(t *testing.T) *guestRig {
	t.Helper()

	r := &guestRig{rig: newRig(t), out: &places{answer: http.StatusOK}}
	r.repo = &guestRepo{fakeRepo: r.rig.repo, made: map[string]store.Guest{}, where: map[string]string{}}
	r.rig.repo.guests = map[uint64]bool{}
	r.d.o.HTTP = &http.Client{Transport: r.out}
	r.d.o.Silence = r.repo.silence
	r.d.o.BaseURL = "https://health.example"
	r.g = NewGuests(r.repo, r.d)
	r.g.Resolver = resolver{"hooks.slack.com": "34.0.0.1", "discord.com": "34.0.0.2", "chat.googleapis.com": "34.0.0.3",
		"hooks.example.com": "93.184.216.34", "HOOKS.example.com": "93.184.216.34", "intranet.example": "10.0.0.8"}

	return r
}

const (
	guestSlackURL   = "https://hooks.slack.com/services/T0/B0/abcdefgh1234"
	guestDiscordURL = "https://discord.com/api/webhooks/1/abcdefgh1234"
	guestChatURL    = "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t"
	ownURL          = "https://hooks.example.com/in/abcdefgh1234"
)

var two = []account.ServiceRef{{ID: 7, Name: "OpenAI API"}, {ID: 8, Name: "Claude"}}

func (r *guestRig) connect(t *testing.T, in account.GuestInput) string {
	t.Helper()

	if in.Services == nil {
		in.Services = two
	}

	token, _, err := r.g.Connect(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}

	return token
}

// The first message goes out before anything is stored, in the words of the
// place it goes to, with the link that manages it.
func TestI141TheFirstMessageComesBeforeAnythingIsStored(t *testing.T) {
	for raw, kind := range map[string]string{
		guestSlackURL: account.ChannelSlack, guestDiscordURL: account.ChannelDiscord, guestChatURL: account.ChannelWebhook, ownURL: account.ChannelWebhook,
	} {
		r := newGuestRig(t)
		token := r.connect(t, account.GuestInput{URL: raw, Secret: "signing"})
		sent := r.out.all()

		if len(sent) != 1 || sent[0].url != raw || len(token) < 32 {
			t.Fatalf("%s: sent %+v", raw, sent)
		}

		link := "https://health.example/alerts/manage?token=" + token
		if own := raw == ownURL; strings.Contains(sent[0].body, link) == own || strings.Contains(sent[0].body, "OpenAI API and Claude have trouble") == own {
			t.Errorf("%s was sent %s", raw, sent[0].body)
		}

		s, ok := r.repo.made[account.HashToken(token)]
		if !ok || s.Kind != kind || strings.Contains(s.Target, "/") || strings.Contains(string(s.SecretEnc), "abcdefgh") {
			t.Errorf("%s: stored %+v", raw, s)
		}

		if rules, _ := r.repo.AlertRules(context.Background(), s.TeamID); len(rules) != 2 || rules[0].MinSeverity != uint8(status.Degraded) {
			t.Errorf("%s: rules %+v", raw, rules)
		}
	}
}

// A place that does not answer, an address that is not public, or more than
// Free covers: nothing is stored, and the reason is in words.
func TestI141NothingIsStoredWhenTheTestDoesNotArrive(t *testing.T) {
	five := append(append([]account.ServiceRef{}, two...), account.ServiceRef{ID: 9, Name: "C"}, account.ServiceRef{ID: 10, Name: "D"})

	for name, tc := range map[string]struct {
		in     account.GuestInput
		answer int
		want   string
	}{
		"gone":               {account.GuestInput{URL: guestSlackURL, Services: two}, 404, "endpoint answered 404 (hooks.slack.com). Nothing was saved."},
		"down":               {account.GuestInput{URL: guestDiscordURL, Services: two}, 500, "endpoint answered 500"},
		"private":            {account.GuestInput{URL: "https://intranet.example/x", Services: two}, 200, "That address was refused"},
		"not https":          {account.GuestInput{URL: "http://hooks.example.com/x", Services: two}, 200, "That address was refused"},
		"none picked":        {account.GuestInput{URL: guestSlackURL}, 200, "Pick a service"},
		"too many":           {account.GuestInput{URL: guestSlackURL, Services: five}, 200, "3 services"},
		"not Slack's":        {account.GuestInput{URL: ownURL, Kind: account.ChannelSlack, Services: two}, 200, "held no Slack address"},
		"Slack, not Discord": {account.GuestInput{URL: guestSlackURL, Kind: account.ChannelDiscord, Services: two}, 200, "held no Discord address"},
	} {
		r := newGuestRig(t)
		r.out.answer = tc.answer

		_, _, err := r.g.Connect(context.Background(), tc.in)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}

		if len(r.repo.made) != 0 || len(r.repo.channels) != 0 {
			t.Errorf("%s: something was stored", name)
		}

		if tc.answer == 200 && len(r.out.all()) != 0 {
			t.Errorf("%s: something was sent", name)
		}
	}

	r := newGuestRig(t)
	r.repo.failure = errors.New("db down")

	if _, _, err := r.g.Connect(context.Background(), account.GuestInput{URL: guestSlackURL, Services: two}); err == nil {
		t.Error("a failed save is not told")
	}
}

// The code is in the test's body, and an ordinary test has none.
func TestI142TheCodeIsInTheBody(t *testing.T) {
	r := newGuestRig(t)

	if err := r.g.SendCode(context.Background(), ownURL, "123456"); err != nil {
		t.Fatal(err)
	}

	var p map[string]any
	if err := json.Unmarshal([]byte(r.out.all()[0].body), &p); err != nil || p["code"] != "123456" || p["event"] != EventTest {
		t.Errorf("sent %v, %v", p, err)
	}

	r.connect(t, account.GuestInput{URL: ownURL, Secret: "s"})

	if body := r.out.all()[1].body; strings.Contains(body, "code") {
		t.Errorf("a test without a code says %s", body)
	}

	r.out.answer = 403
	if err := r.g.SendCode(context.Background(), ownURL, "1"); err == nil || !strings.Contains(err.Error(), "answered 403") {
		t.Errorf("a refused code: %v", err)
	}
}

// An alert reaches a guest as it reaches any Free team, once, and says how to
// change or stop it.
func TestI143AnAlertCarriesTheLink(t *testing.T) {
	for _, raw := range []string{guestSlackURL, guestDiscordURL, guestChatURL} {
		r := newGuestRig(t)
		token := r.connect(t, account.GuestInput{URL: raw})

		for range 2 {
			r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
		}

		sent := r.out.all()
		if len(sent) != 2 || !strings.Contains(sent[1].body, "OpenAI") || !strings.Contains(sent[1].body, "/alerts/manage?token="+token) ||
			!strings.Contains(sent[1].body, manageLabel) {
			t.Errorf("%s: sent %+v", raw, sent)
		}
	}
}

// Discord takes 2,000 characters: a long alert loses words, never the link.
func TestI143TheLinkFitsInADiscordMessage(t *testing.T) {
	link := "https://health.example/alerts/manage?token=" + strings.Repeat("t", 43)

	m := Message{Discord: strings.Repeat("é", discordMax)}.managedAt(link)
	if n := len([]rune(m.Discord)); n != discordMax || !strings.HasSuffix(m.Discord, "](<"+link+">)") {
		t.Errorf("%d characters, ends %q", n, m.Discord[len(m.Discord)-20:])
	}

	if m := (Message{Slack: "a", Discord: "b", Chat: "c"}).managedAt(""); m.Slack != "a" || m.Discord != "b" || m.Chat != "c" {
		t.Error("a signed-in team's message has a link")
	}
}

// The link changes what is heard, and stops it. The webhook that Discord made
// for us goes with it; one that a person made stays.
func TestI143TheLinkChangesAndStops(t *testing.T) {
	ctx := context.Background()

	for _, ours := range []bool{true, false} {
		r := newGuestRig(t)
		token := r.connect(t, account.GuestInput{URL: guestDiscordURL, Kind: account.ChannelDiscord, Ours: ours, Place: "Discord channel ••••5544"})

		if err := r.g.Set(ctx, token, []uint32{8}, true); err != nil {
			t.Fatal(err)
		}

		v, err := r.g.Guest(ctx, token)
		if err != nil || len(v.Services) != 1 || v.Services[0] != 8 || !v.Serious || v.Stopped || v.Place != "Discord channel ••••5544" {
			t.Errorf("after a change: %+v, %v", v, err)
		}

		if err := r.g.Set(ctx, token, nil, false); err == nil {
			t.Error("alerts about nothing are taken")
		}

		if err := r.g.Set(ctx, token, []uint32{1, 2, 3, 4}, false); err == nil {
			t.Error("four services are taken")
		}

		if err := r.g.Test(ctx, token); err != nil || !strings.Contains(r.out.all()[1].body, token) {
			t.Errorf("a test: %v", err)
		}

		if err := r.g.Disconnect(ctx, token); err != nil {
			t.Fatal(err)
		}

		last := r.out.all()[len(r.out.all())-1]
		if deleted := last.method == http.MethodDelete && last.url == guestDiscordURL; deleted != ours {
			t.Errorf("made by us %v, deleted at Discord %v", ours, deleted)
		}

		for name, err := range map[string]error{
			"set": r.g.Set(ctx, token, []uint32{7}, false), "test": r.g.Test(ctx, token), "stop": r.g.Disconnect(ctx, token),
		} {
			if !errors.Is(err, account.ErrNoGuest) {
				t.Errorf("%s after the end: %v", name, err)
			}
		}
	}

	r := newGuestRig(t)
	for _, bad := range []string{"", "x", strings.Repeat("x", 200)} {
		if _, err := r.g.Guest(ctx, bad); !errors.Is(err, account.ErrNoGuest) {
			t.Errorf("token %q: %v", bad, err)
		}
	}
}

// The same channel approved twice is one set of alerts: the newer.
func TestI143OnePlaceHasOneSetOfAlerts(t *testing.T) {
	r := newGuestRig(t)
	first := r.connect(t, account.GuestInput{URL: guestSlackURL, Key: "slack T1 C1"})
	second := r.connect(t, account.GuestInput{URL: guestSlackURL + "5", Key: "slack T1 C1"})

	if _, err := r.g.Guest(context.Background(), first); !errors.Is(err, account.ErrNoGuest) || len(r.repo.made) != 1 {
		t.Errorf("the first set is still there: %v", err)
	}

	if _, err := r.g.Guest(context.Background(), second); err != nil {
		t.Error(err)
	}
}

// Nobody looks after a guest's channel. One whose address says twice in a row
// that it is gone, or that fails five times in a row in any way, is stopped,
// until a test arrives again. A single failure stops nothing.
func TestI146AnAddressThatIsGoneIsNotTriedForever(t *testing.T) {
	ctx := context.Background()

	for code, after := range map[int]int{404: guestGone, 410: guestGone, 403: guestFails, 500: guestFails} {
		r := newGuestRig(t)
		now := t0
		r.d.o.Now = func() time.Time { return now }

		token := r.connect(t, account.GuestInput{URL: guestSlackURL})
		r.team(1, "free", 7)
		theirs := r.channel(t, 1, account.ChannelSlack, guestSlackURL, "")

		alert := func(id uint64) {
			// Five failures have to be a day apart from first to last.
			now = now.Add(6 * time.Hour)
			ev := event(incident.Opened, status.Major)
			ev.Incident.ID = id
			r.d.HandleIncident(ctx, ev)
		}

		r.out.answer = code

		for n := 1; n <= after; n++ {
			if v, _ := r.g.Guest(ctx, token); v.Stopped {
				t.Fatalf("a %d stopped it after %d of %d", code, n-1, after)
			}

			alert(uint64(n))
		}

		if v, _ := r.g.Guest(ctx, token); !v.Stopped {
			t.Errorf("still tried after %d answers of %d", after, code)
		}

		if cs, _ := r.rig.repo.EnabledChannels(ctx, 1); len(cs) != 1 || cs[0].ID != theirs {
			t.Error("a signed-in team's channel was stopped")
		}

		if err := r.g.Test(ctx, token); err == nil {
			t.Error("a test that fails says nothing")
		}

		if v, _ := r.g.Guest(ctx, token); !v.Stopped {
			t.Error("a test that failed turned the alerts on")
		}

		// One test a minute goes to a channel, and one refused for that
		// does not undo the one that arrived.
		r.out.answer, now = 200, now.Add(2*time.Minute)

		if err := r.g.Test(ctx, token); err != nil {
			t.Error(err)
		}

		if v, _ := r.g.Guest(ctx, token); v.Stopped {
			t.Error("a test that arrived did not turn the alerts on")
		}

		if err := r.g.Test(ctx, token); !errors.Is(err, ErrTestTooSoon) {
			t.Errorf("a second test at once: %v", err)
		}

		if v, _ := r.g.Guest(ctx, token); v.Stopped {
			t.Error("a test refused as too soon turned the alerts off")
		}

		r.repo.set(r.repo.made[account.HashToken(token)].ChannelID, false)

		if err := r.g.Test(ctx, token); !errors.Is(err, ErrTestTooSoon) {
			t.Errorf("a third test at once: %v", err)
		}

		if v, _ := r.g.Guest(ctx, token); !v.Stopped {
			t.Error("a test refused as too soon turned stopped alerts on")
		}
	}
}

// An address that never answers holds one of the guests' workers, never one
// of the workers of signed-in teams.
func TestI146SlowGuestsDoNotHoldUpATeam(t *testing.T) {
	r := newGuestRig(t)

	for i := range 3 * workers {
		r.connect(t, account.GuestInput{URL: guestSlackURL + strings.Repeat("x", i+1)})
	}

	r.team(1, "free", 7)
	r.channel(t, 1, account.ChannelSlack, guestSlackURL, "")

	release, told := make(chan struct{}), make(chan struct{})
	r.d.o.HTTP = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == guestSlackURL {
			close(told)
		} else {
			<-release
		}

		return r.out.RoundTrip(req)
	})}

	done := make(chan struct{})

	go func() {
		r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
		close(done)
	}()

	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Error("the team waits for addresses that do not answer")
	}

	close(release)
	<-done
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Two spellings of an address are one place.
func TestI143OneAddressIsOnePlaceHoweverItIsWritten(t *testing.T) {
	r := newGuestRig(t)
	for _, raw := range []string{ownURL, ownURL + "#1", ownURL + "#2", strings.Replace(ownURL, "hooks.", "HOOKS.", 1), strings.Replace(ownURL, ".com/", ".com:443/", 1)} {
		r.connect(t, account.GuestInput{URL: raw, Secret: "s"})
	}

	if len(r.repo.made) != 1 {
		t.Errorf("%d sets of alerts for one address", len(r.repo.made))
	}

	r.connect(t, account.GuestInput{URL: ownURL + "?other", Secret: "s"})

	if len(r.repo.made) != 2 {
		t.Error("another address is taken for the same place")
	}
}

// Approving the same Discord channel again makes a second webhook there: the
// first goes. One that a person made stays.
func TestI145AReplacedWebhookIsDeleted(t *testing.T) {
	for _, ours := range []bool{true, false} {
		r := newGuestRig(t)
		r.connect(t, account.GuestInput{URL: guestDiscordURL, Ours: ours, Key: "discord 1"})
		r.connect(t, account.GuestInput{URL: guestDiscordURL + "5", Ours: ours, Key: "discord 1"})

		last := r.out.all()[len(r.out.all())-1]
		if deleted := last.method == http.MethodDelete && last.url == guestDiscordURL; deleted != ours {
			t.Errorf("made by us %v, deleted at Discord %v", ours, deleted)
		}
	}
}

// The message says "Connected", so the alerts are stored even when the
// visitor closes the page as it arrives.
func TestI141LeavingThePageDoesNotUndoTheSetup(t *testing.T) {
	r := newGuestRig(t)
	ctx, leave := context.WithCancel(context.Background())

	r.d.o.HTTP = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		defer leave()

		return r.out.RoundTrip(req)
	})}
	r.repo.alive = true

	if _, _, err := r.g.Connect(ctx, account.GuestInput{URL: guestSlackURL, Services: two}); err != nil || len(r.repo.made) != 1 {
		t.Errorf("%d stored, %v", len(r.repo.made), err)
	}
}

// A signed-in team's channel picked on Slack's page is known by the channel,
// not by its name, which another workspace can have too.
func TestI144AChannelIsKnownByItsKeyNotItsName(t *testing.T) {
	m, _ := newManager(t)
	add := func(url, place, key string) error {
		_, err := m.AddChannel(context.Background(), account.ChannelInput{TeamID: 1, Plan: account.Free, Kind: account.ChannelSlack, URL: url, Place: place, Key: key})

		return err
	}

	if err := add(guestSlackURL, "#alerts", "slack T1 C1"); err != nil {
		t.Fatal(err)
	}

	if err := add(guestSlackURL+"2", "#alerts", "slack T2 C1"); err != nil {
		t.Errorf("the same name in another workspace: %v", err)
	}

	if err := add(guestSlackURL+"3", "#renamed", "slack T1 C1"); err == nil {
		t.Error("the same channel is added twice")
	}
}

var _ GuestRepo = (*guestRepo)(nil)
