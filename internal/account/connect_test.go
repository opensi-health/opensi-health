package account

import (
	"context"
	"encoding/json"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// fakeGuests is an in-memory Guests. A URL of hooks.slack.com or discord.com
// is of that kind, as it is for notify.Guests.
type fakeGuests struct {
	made    map[string]*GuestInput // by token
	views   map[string]*GuestView
	codes   []string // each code sent, in order
	tests   []string
	dropped []string
	greeted []string
	failure error // what the next Connect or SendCode answers
}

func newFakeGuests() *fakeGuests {
	return &fakeGuests{made: map[string]*GuestInput{}, views: map[string]*GuestView{}}
}

func (f *fakeGuests) Address(_ context.Context, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return "", httpx.BadRequest("The address has to start with https://.")
	}

	switch u.Hostname() {
	case "hooks.slack.com":
		return ChannelSlack, nil
	case "discord.com":
		return ChannelDiscord, nil
	}

	return ChannelWebhook, nil
}

func (f *fakeGuests) SendCode(_ context.Context, _, code string) error {
	if f.failure != nil {
		return f.failure
	}

	f.codes = append(f.codes, code)

	return nil
}

// SendAccountCode is SendCode: what tells them apart is tested in notify.
func (f *fakeGuests) SendAccountCode(ctx context.Context, target, code string) error {
	return f.SendCode(ctx, target, code)
}

func (f *fakeGuests) Greet(_ context.Context, _, target string) error {
	if f.failure == nil {
		f.greeted = append(f.greeted, target)
	}

	return f.failure
}

func (f *fakeGuests) Connect(ctx context.Context, in GuestInput) (string, uint64, error) {
	if f.failure != nil {
		return "", 0, f.failure
	}

	kind, _ := f.Address(ctx, in.URL)
	token := "token-" + strconv.Itoa(len(f.made)+1)
	v := &GuestView{TeamID: uint64(900 + len(f.made)), Kind: kind, Place: in.Place, Serious: in.Serious}

	if v.Place == "" {
		v.Place = PlaceOf(in.URL)
	}

	for _, s := range in.Services {
		v.Services = append(v.Services, s.ID)
	}

	f.made[token], f.views[token] = &in, v

	return token, v.TeamID, nil
}

func (f *fakeGuests) Guest(_ context.Context, token string) (GuestView, error) {
	if v := f.views[token]; v != nil {
		return *v, nil
	}

	return GuestView{}, ErrNoGuest
}

func (f *fakeGuests) Set(_ context.Context, token string, services []uint32, serious bool) error {
	f.views[token].Services, f.views[token].Serious = services, serious

	return nil
}

func (f *fakeGuests) Test(_ context.Context, token string) error {
	if f.views[token] == nil {
		return ErrNoGuest
	}

	f.tests = append(f.tests, token)

	return f.failure
}

func (f *fakeGuests) Disconnect(_ context.Context, token string) error {
	delete(f.views, token)

	return nil
}

func (f *fakeGuests) DropWebhook(_ context.Context, target string) {
	f.dropped = append(f.dropped, target)
}

type connectRig struct {
	*listRig
	g *fakeGuests
	// told is each service a new set of alerts was announced for.
	told []uint32
}

func newConnectRig(t *testing.T) *connectRig {
	t.Helper()

	r := &connectRig{listRig: newListRig(t, 6, Free), g: newFakeGuests()}
	r.h.SetGuests(r.g)
	r.h.statusAlertAdded = func(_ context.Context, _ uint64, id uint32) { r.told = append(r.told, id) }

	return r
}

// ask runs a handler of the setup pages as a visitor.
func (r *connectRig) ask(path string, form url.Values, cookies ...*http.Cookie) (any, *httpx.Exchange, error) {
	r.t.Helper()

	path, query, _ := strings.Cut(path, "?")
	ex := exchange("", form)
	ex.Path = path
	ex.Query, _ = url.ParseQuery(query)

	for _, c := range cookies {
		ex.Header.Add("Cookie", c.Name+"="+c.Value)
	}

	kind := ""
	h := r.h.Setup

	switch {
	case path == connectPath:
		h = r.h.Connect
	case path == codePath:
		h = r.h.ConnectCode
	case path == managePath && form != nil:
		h = r.h.ManageDo
	case path == managePath:
		h = r.h.Manage
	case strings.HasPrefix(path, "/connect/"):
		kind = strings.Split(path, "/")[2]
		if h = r.h.Approve; strings.HasSuffix(path, "/callback") {
			h = r.h.Approved
		}
	}

	out, err := r.req(h, ex, kind)

	return out, ex, err
}

// see is ask for a page: its text, whatever its status.
func (r *connectRig) see(path string, form url.Values, cookies ...*http.Cookie) string {
	r.t.Helper()

	out, _, _ := r.ask(path, form, cookies...)

	return stdhtml.UnescapeString(html(r.t, out))
}

const (
	slackHook   = "https://hooks.slack.com/services/T0/B0/abcdefgh1234"
	discordHook = "https://discord.com/api/webhooks/1/abcdefgh1234"
	ownHook     = "https://alerts.example.com/in/abcdefgh1234"
)

func picksOf(slugs ...string) url.Values { return url.Values{"service": slugs} }

func with(v url.Values, kv ...string) url.Values {
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}

	return v
}

// The setup page is one page for a visitor and the dashboard for whoever is
// signed in. Where nothing can be stored it is not offered at all.
func TestI141TheSetupPageNeedsNoAccount(t *testing.T) {
	r := newConnectRig(t)

	page := r.see("/alerts?service=svc-005&service=nothing", nil)
	for _, want := range []string{"<h1>Set up alerts</h1>", `value="slack"`, `value="discord"`, `value="webhook"`, `value="email"`,
		`value="svc-005" checked`, "need no account", "Free for 3 services"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %q", want)
		}
	}

	if strings.Count(page, " checked") != 1 {
		t.Error("something nobody picked is ticked")
	}

	ex := exchange(r.cookie, nil)
	ex.Path = SetupPath
	ex.Query = picksOf("svc-001", "svc-002")

	out, err := r.req(r.h.Setup, ex, "")
	if err != nil || location(t, out) != "/app/alerts?service=svc-001&service=svc-002" {
		t.Errorf("signed in: %v, %v", out, err)
	}

	for name, off := range map[string]func(){
		"no dispatcher": func() { r.h.SetGuests(nil) },
		"no key":        func() { r.h.SetGuests(r.g); r.h.d.Cipher = nil },
	} {
		off()

		for _, p := range []string{SetupPath, managePath, connectPath, codePath} {
			form := url.Values(nil)
			if p == connectPath || p == codePath {
				form = with(picksOf("svc-001"), "to", "slack", "url", slackHook)
			}

			if out, _, err := r.ask(p, form); err != nil || !strings.HasPrefix(location(t, out), "/signin") && !strings.HasPrefix(location(t, out), "/app") {
				t.Errorf("%s: %s: %v, %v", name, p, out, err)
			}
		}
	}

	if len(r.g.made) != 0 {
		t.Error("something was set up")
	}
}

// Picking a service, pressing Slack and pasting its address is all there is
// to it: the alerts are on, and the page they lead to manages them.
func TestI141APastedSlackAddressTurnsAlertsOn(t *testing.T) {
	r := newConnectRig(t)

	page := r.see(connectPath, with(picksOf("svc-001", "svc-002"), "to", "slack", "serious", "1"))
	for _, want := range []string{"Paste the Slack address", `name="service" value="svc-001"`, `name="service" value="svc-002"`,
		`name="serious" value="1"`, `href="/alerts?service=svc-001&service=svc-002"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the paste step has no %q", want)
		}
	}

	if strings.Contains(page, "notice-warn") {
		t.Error("the paste step opens with an error")
	}

	out, _, err := r.ask(connectPath, with(picksOf("svc-001", "svc-002"), "to", "slack", "serious", "1", "url", " "+slackHook+" "))
	if err != nil || location(t, out) != "/alerts/manage?token=token-1&new=1" {
		t.Fatalf("connected: %v, %v", out, err)
	}

	in := r.g.made["token-1"]
	if in.URL != slackHook || !in.Serious || len(in.Services) != 2 || in.Secret != "" || in.Ours {
		t.Errorf("stored %+v", in)
	}

	if !slices.Equal(r.told, []uint32{101, 102}) {
		t.Errorf("told about %v: a service already in trouble would not be", r.told)
	}

	page = r.see("/alerts/manage?token=token-1&new=1", nil)
	for _, want := range []string{"Connected to hooks.slack.com", "Service 001, Service 002", "Send again", "Anyone in that channel can use it"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page after it has no %q", want)
		}
	}

	if strings.Contains(page, slackHook) {
		t.Error("the page shows the whole address")
	}
}

// What cannot be set up says why, keeps the picks, and stores nothing.
func TestI141ASetupThatFailsKeepsThePicks(t *testing.T) {
	r := newConnectRig(t)

	for name, tc := range map[string]struct {
		form url.Values
		want string
	}{
		"nothing picked":  {with(url.Values{}, "to", "slack"), "Pick at least one service first."},
		"four picked":     {with(picksOf("svc-001", "svc-002", "svc-003", "svc-004"), "to", "slack"), "Free covers 3 services, and you picked 4."},
		"four and a link": {with(picksOf("svc-001", "svc-002", "svc-003", "svc-004"), "to", "slack", "url", slackHook), "you picked 4"},
		"empty address":   {with(picksOf("svc-001"), "to", "slack", "url", " "), "Paste the address first."},
		"bad address":     {with(picksOf("svc-001"), "to", "webhook", "url", "http://x.example"), "The address has to start with https"},
	} {
		page := r.see(connectPath, tc.form)
		if !strings.Contains(page, tc.want) || !strings.Contains(page, `role="alert"`) {
			t.Errorf("%s: no %q on the page", name, tc.want)
		}

		// Only the complaint a tick answers is marked to go away with one.
		if got := strings.Contains(page, "data-pick-one"); got != (name == "nothing picked") {
			t.Errorf("%s: marked %v", name, got)
		}

		for _, slug := range tc.form["service"] {
			if !strings.Contains(page, `value="`+slug+`"`) {
				t.Errorf("%s: the pick %s is lost", name, slug)
			}
		}
	}

	r.g.failure = httpx.BadRequest("The test did not arrive: endpoint answered 404. Nothing was saved.")
	if page := r.see(connectPath, with(picksOf("svc-001"), "to", "slack", "url", slackHook)); !strings.Contains(page, "endpoint answered 404") || !strings.Contains(page, slackHook) {
		t.Error("a failed test does not say so beside the address")
	}

	ex := exchange("", with(picksOf("svc-001"), "to", "slack", "url", slackHook))
	ex.Path = connectPath
	ex.Header.Set("Origin", "https://evil.example")
	r.g.failure = nil

	if out, err := r.req(r.h.Connect, ex, ""); statusOf(err) != http.StatusForbidden || !strings.Contains(html(t, out), "from this site") {
		t.Errorf("a form of another site: %v", err)
	}

	if len(r.g.made) != 0 || len(r.told) != 0 {
		t.Errorf("%d stored, %d told", len(r.g.made), len(r.told))
	}
}

// Email needs an account, because an address has to be shown to be the
// visitor's. The picks go along.
func TestI141EmailLeadsToSignInWithThePicks(t *testing.T) {
	r := newConnectRig(t)

	out, _, err := r.ask(connectPath, with(picksOf("svc-001", "svc-003"), "to", "email"))
	if err != nil {
		t.Fatal(err)
	}

	u, _ := url.Parse(location(t, out))
	if u.Path != "/signin" || u.Query().Get("next") != "/app/alerts?service=svc-001&service=svc-003" {
		t.Fatalf("leads to %s", u)
	}

	page := r.view(u.Query().Get("next"))
	for _, slug := range []string{"svc-001", "svc-003"} {
		if !regexp.MustCompile(`value="` + slug + `"[^>]* checked`).MatchString(page) {
			t.Errorf("%s is not ticked after signing in", slug)
		}
	}
}

// A link that names the services and the place is one press on our side. It
// stores nothing, and one that asks for too much or for nothing known opens
// the page with what it did name.
func TestI141ALinkGoesStraightToThePlace(t *testing.T) {
	r, site := newConnectRig(t), newApprovalSite(t)

	if page := r.see("/alerts?service=svc-001&service=svc-002&to=slack", nil); !strings.Contains(page, "Paste the Slack address") || !strings.Contains(page, `value="svc-002"`) {
		t.Error("without Slack's app the link does not ask for the address")
	}

	out, _, err := r.ask("/alerts?service=svc-001&to=email", nil)
	if err != nil || !strings.HasPrefix(location(t, out), "/signin?next=") {
		t.Errorf("email: %v, %v", out, err)
	}

	r.approvals(site)
	site.answer = slackAnswer

	out, ex, err := r.ask("/alerts?service=svc-001&service=svc-002&to=slack", nil)
	if err != nil || !strings.HasPrefix(location(t, out), "https://slack.example/authorize?") {
		t.Fatalf("Slack: %v, %v", out, err)
	}

	u, _ := url.Parse(location(t, out))

	if _, _, err = r.ask("/connect/slack/callback?code=c&state="+u.Query().Get("state"), nil, r.waiting(ex)); err != nil || len(r.g.made["token-1"].Services) != 2 {
		t.Errorf("back from Slack: %v", err)
	}

	for _, q := range []string{"to=slack", "service=svc-001&to=nowhere", "service=svc-001&service=svc-002&service=svc-003&service=svc-004&to=slack"} {
		if page := r.see("/alerts?"+q, nil); !strings.Contains(page, "<h1>Set up alerts</h1>") || strings.Contains(page, `role="alert"`) {
			t.Errorf("%s does not open the page", q)
		}
	}

	if len(r.g.made) != 1 || len(r.g.codes) != 0 {
		t.Error("a link alone stored or sent something")
	}
}

func pendingOf(t *testing.T, page string) string {
	t.Helper()

	m := regexp.MustCompile(`name="pending" value="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no code step: %s", page)
	}

	return m[1]
}

// Anyone can type anyone's address, so alerts go to an address of one's own
// only after a code sent there has come back.
func TestI142AnOwnAddressIsProvenByACode(t *testing.T) {
	r := newConnectRig(t)
	paste := func() string {
		return r.see(connectPath, with(picksOf("svc-001"), "to", "webhook", "url", ownHook))
	}

	page := paste()
	sealed := pendingOf(t, page)

	if len(r.g.codes) != 1 || !regexp.MustCompile(`^[1-9]\d{5}$`).MatchString(r.g.codes[0]) {
		t.Fatalf("codes sent: %v", r.g.codes)
	}

	if strings.Contains(page, r.g.codes[0]) || strings.Contains(page, ownHook) || len(r.g.made) != 0 {
		t.Fatal("the page gives the code or the address away, or something is stored already")
	}

	if page := r.see(codePath, url.Values{"pending": {sealed}, "code": {"000000"}}); !strings.Contains(page, "not the code we sent") || pendingOf(t, page) != sealed {
		t.Error("a wrong code is not asked for again")
	}

	page = r.see(codePath, url.Values{"pending": {sealed}, "code": {r.g.codes[0][:3] + " " + r.g.codes[0][3:]}})
	in := r.g.made["token-1"]

	if in == nil || in.URL != ownHook || len(in.Secret) < 32 {
		t.Fatalf("stored %+v", in)
	}

	for _, want := range []string{in.Secret, "https://health.example/alerts/manage?token=token-1", "shown once"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page after the code has no %q", want)
		}
	}

	if later := r.see("/alerts/manage?token=token-1", nil); strings.Contains(later, in.Secret) {
		t.Error("the signing secret is shown a second time")
	}

	// A form connects once.
	first := url.Values{"pending": {sealed}, "code": {r.g.codes[0]}}
	if page := r.see(codePath, first); !strings.Contains(page, "no longer works") || len(r.g.made) != 1 {
		t.Error("a form was used twice")
	}

	// Five tries are taken for a code, right or wrong, however the form is
	// written.
	sealed = pendingOf(t, paste())
	for i := range codeTries {
		if page := r.see(codePath, url.Values{"pending": {sealed + strings.Repeat("\n", i)}, "code": {"000000"}}); !strings.Contains(page, "not the code we sent") {
			t.Fatalf("try %d is not taken", i+1)
		}
	}

	for _, form := range []string{sealed, "\r\n" + sealed, sealed[:9] + "\n" + sealed[9:]} {
		if page := r.see(codePath, url.Values{"pending": {form}, "code": {r.g.codes[1]}}); !strings.Contains(page, "no longer works") {
			t.Error("a sixth try is taken")
		}
	}

	// A code is good for its minutes, and a form nobody sealed for none.
	sealed = pendingOf(t, paste())
	r.clk.add(codeTTL + 1)

	if page := r.see(codePath, url.Values{"pending": {sealed}, "code": {r.g.codes[2]}}); !strings.Contains(page, "no longer works") || !strings.Contains(page, ownHook) {
		t.Error("an old code is taken, or the address is lost")
	}

	if page := r.see(codePath, url.Values{"pending": {"AAAA"}, "code": {"123456"}}); !strings.Contains(page, "Set up alerts") {
		t.Error("a made-up form is read")
	}

	if len(r.g.made) != 1 {
		t.Errorf("%d stored, want 1", len(r.g.made))
	}
}

// Slack, Discord and Google Chat addresses are secrets of their channel, so
// none of them is asked for a code.
func TestI142AChannelsAddressIsNotAskedForACode(t *testing.T) {
	r := newConnectRig(t)

	for i, raw := range []string{slackHook, discordHook, "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t"} {
		out, _, err := r.ask(connectPath, with(picksOf("svc-001"), "to", "webhook", "url", raw))
		if err != nil || !strings.HasPrefix(location(t, out), managePath) || len(r.g.made) != i+1 {
			t.Errorf("%s: %v, %v", raw, out, err)
		}
	}

	if len(r.g.codes) != 0 {
		t.Error("a code was sent")
	}
}

// Setups are bounded, so nobody can use the page to post tests at will.
func TestI142SetupsAreBounded(t *testing.T) {
	r := newConnectRig(t)

	// Each to another host, so that the limit of one host is not what stops
	// them.
	for i := range 10 {
		if _, _, err := r.ask(connectPath, with(picksOf("svc-001"), "to", "webhook", "url", "https://h"+strconv.Itoa(i)+".example.com/in")); err != nil {
			t.Fatal(err)
		}
	}

	// Addresses that are refused cost only whoever sends them.
	if !r.h.connect.sent.Allow("all") || !r.h.connect.perInstance.Allow("all") {
		t.Error("one visitor used up everybody's setups")
	}

	out, _, err := r.ask(connectPath, with(picksOf("svc-001"), "to", "webhook", "url", ownHook))
	if statusOf(err) != http.StatusTooManyRequests || !strings.Contains(html(t, out), "Try again later") || len(r.g.codes) != 10 {
		t.Errorf("an eleventh setup in an hour: %v, %d codes", err, len(r.g.codes))
	}
}

// Codes to one address are few an hour, whoever asks, and so are one
// visitor's to one host; a host that many people use takes many more. An IPv6
// /48 is bounded as a whole, and codes and set-ups have budgets of their own.
func TestI142CodesAndNetworksAreBounded(t *testing.T) {
	r := newConnectRig(t)

	from := func(ip, hook string) (string, error) {
		ex := exchange("", with(picksOf("svc-001"), "to", "webhook", "url", hook))
		ex.Path, ex.IP = connectPath, ip
		out, err := r.req(r.h.Connect, ex, "")

		if out == nil {
			return "", err
		}

		return stdhtml.UnescapeString(html(t, out)), err
	}

	host := func(n int) string { return "https://h" + strconv.Itoa(n) + ".example.com/in" }
	refused := func(what, ip, hook, say string) {
		t.Helper()

		sent := len(r.g.codes)
		if page, err := from(ip, hook); statusOf(err) != http.StatusTooManyRequests || !strings.Contains(page, say) || len(r.g.codes) != sent {
			t.Errorf("%s: %v", what, err)
		}
	}
	sends := func(ip, hook string) {
		t.Helper()

		if _, err := from(ip, hook); err != nil {
			t.Fatal(ip, hook, err)
		}
	}
	ip := func(n int) string { return "203.0.113." + strconv.Itoa(n) }

	for i := range 5 {
		sends(ip(i), ownHook)
	}

	refused("a sixth code to one address", ip(9), strings.Replace(ownHook, "alerts.example.com", "ALERTS.example.com.:443", 1)+"#x", "to that address")

	for i := range 5 {
		sends(ip(20), ownHook+strconv.Itoa(i))
	}

	refused("a sixth of one visitor's for one host", ip(20), ownHook+"other", "for that host")

	// Ten codes have gone to the host; others get theirs up to sixty.
	for i := range 50 {
		sends(ip(100+i), ownHook+"n"+strconv.Itoa(i))
	}

	refused("a 61st code to one host", ip(200), ownHook+"last", "many codes to that host")

	r = newConnectRig(t)

	for i := range 30 {
		if _, err := from("2001:db8:7:"+strconv.Itoa(i)+"::1", host(i)); err != nil {
			t.Fatal(i, err)
		}
	}

	if _, err := from("2001:db8:7:ff::1", host(30)); statusOf(err) != http.StatusTooManyRequests {
		t.Errorf("a 31st setup from one /48: %v", err)
	}

	if _, err := from("2001:db8:8::1", host(31)); err != nil {
		t.Errorf("another /48: %v", err)
	}

	// The budget for codes, used up, leaves set-ups alone, and the other way
	// round.
	r = newConnectRig(t)
	for r.h.connect.sent.Allow("all") {
	}

	if _, err := from("203.0.113.1", ownHook); statusOf(err) != http.StatusTooManyRequests {
		t.Errorf("no codes left: %v", err)
	}

	if _, _, err := r.ask(connectPath, with(picksOf("svc-001"), "to", "slack", "url", slackHook)); err != nil || len(r.g.made) != 1 {
		t.Errorf("a set-up with no codes left: %v", err)
	}

	r = newConnectRig(t)
	for r.h.connect.perInstance.Allow("all") {
	}

	page := r.see(connectPath, with(picksOf("svc-001"), "to", "webhook", "url", ownHook))
	if len(r.g.codes) != 1 {
		t.Fatal("no set-ups left, and no code either")
	}

	// The code is right and nothing can connect yet: the form stays good.
	form := url.Values{"pending": {pendingOf(t, page)}, "code": {r.g.codes[0]}}
	if page := r.see(codePath, form); !strings.Contains(page, "Many people are setting up") || pendingOf(t, page) != form.Get("pending") || len(r.g.made) != 0 {
		t.Error("a finished set-up is not counted")
	}

	r.h.connect.perInstance = httpx.NewLimiter(1, time.Hour)
	if r.see(codePath, form); len(r.g.made) != 1 {
		t.Error("the form was spent while nothing could connect")
	}
}

// The link is the only way in to alerts without an account: it changes them,
// tests them and stops them, and opening it does none of that.
func TestI143TheLinkManagesTheAlerts(t *testing.T) {
	r := newConnectRig(t)
	r.g.views["tok"] = &GuestView{TeamID: 5, Kind: ChannelSlack, Place: "#alerts", Services: []uint32{101}}

	do := func(what string, kv ...string) url.Values {
		return with(url.Values{"token": {"tok"}, "do": {what}}, kv...)
	}

	out, ex, err := r.ask("/alerts/manage?token=tok", nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	if !strings.Contains(page, "Alerts in #alerts") || !regexp.MustCompile(`value="svc-001" checked`).MatchString(page) {
		t.Error("the page does not show what is set up")
	}

	if got := ex.ResponseHeader("Referrer-Policy"); got != "strict-origin" {
		t.Errorf("Referrer-Policy %q: the pages it links to, and their analytics, would read the link", got)
	}

	if len(r.g.tests) != 0 || r.g.views["tok"] == nil {
		t.Error("opening the link did something")
	}

	form := do("save", "serious", "1")
	form["service"] = []string{"svc-001", "svc-002"}

	if out, _, err := r.ask(managePath, form); err != nil || location(t, out) != "/alerts/manage?token=tok&did=saved" {
		t.Errorf("save: %v, %v", out, err)
	}

	if v := r.g.views["tok"]; !slices.Equal(v.Services, []uint32{101, 102}) || !v.Serious || !slices.Equal(r.told, []uint32{102}) {
		t.Errorf("saved %+v, told about %v", v, r.told)
	}

	form["service"] = []string{"svc-001", "svc-002", "svc-003", "svc-004"}
	if page := r.see(managePath, form); !strings.Contains(page, "you picked 4") {
		t.Error("a fourth service is taken")
	}

	delete(form, "service")

	if page := r.see(managePath, form); !strings.Contains(page, "Pick at least one") || len(r.g.views["tok"].Services) != 2 {
		t.Error("alerts about nothing were saved")
	}

	if out, _, err := r.ask(managePath, do("test")); err != nil || location(t, out) != "/alerts/manage?token=tok&did=tested" || len(r.g.tests) != 1 {
		t.Errorf("test: %v, %v", out, err)
	}

	if page := r.see(managePath, do("ask")); !strings.Contains(page, "Stop alerts in #alerts?") || r.g.views["tok"] == nil {
		t.Error("disconnecting does not ask first")
	}

	if page := r.see(managePath, do("stop")); !strings.Contains(page, "Nothing more is sent to #alerts") || r.g.views["tok"] != nil {
		t.Error("it was not stopped")
	}

	for _, what := range []string{"", "save", "test", "ask", "stop"} {
		form := do(what)
		form["service"] = []string{"svc-001"}

		if out, _, err := r.ask(managePath, form); statusOf(err) != http.StatusNotFound || !strings.Contains(html(t, out), "This link no longer works") {
			t.Errorf("%q with a link that was stopped: %v", what, err)
		}
	}
}

// ---- Slack's and Discord's own pages ----

// approvalSite stands in for Slack and for Discord: it answers the exchange
// of a code with what a test says, and records what it was sent.
type approvalSite struct {
	*httptest.Server
	status int
	answer string
	got    []url.Values
	user   string
	pass   string
}

func newApprovalSite(t *testing.T) *approvalSite {
	t.Helper()

	s := &approvalSite{status: http.StatusOK}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		s.got = append(s.got, r.PostForm)
		s.user, s.pass, _ = r.BasicAuth()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.answer))
	}))
	t.Cleanup(s.Close)

	return s
}

const (
	slackAnswer = `{"ok":true,"access_token":"xoxb-never-kept","team":{"id":"T1","name":"Team"},
		"incoming_webhook":{"channel":"#outages","channel_id":"C1","configuration_url":"https://x.slack.com/services/B1","url":"` + slackHook + `"}}`
	discordAnswer = `{"access_token":"never-kept","token_type":"Bearer","webhook":{"id":"1","channel_id":"998877665544","url":"` + discordHook + `"}}`
)

func (r *connectRig) approvals(site *approvalSite) {
	r.h.connect.apps = map[string]*ApprovalApp{}
	for _, kind := range []string{ChannelSlack, ChannelDiscord} {
		r.h.connect.apps[kind] = &ApprovalApp{ClientID: kind + "-id", Secret: kind + "-secret", Scope: kind + "-scope",
			AuthURL: "https://" + kind + ".example/authorize", TokenURL: site.URL + "/" + kind}
	}
}

// leave presses a place on the setup page and returns the state that goes to
// the other site, and the cookie that waits here.
func (r *connectRig) leave(kind string, slugs ...string) (string, *http.Cookie) {
	r.t.Helper()

	out, ex, err := r.ask(connectPath, with(picksOf(slugs...), "to", kind))
	if err != nil {
		r.t.Fatal(err)
	}

	u, _ := url.Parse(location(r.t, out))
	q := u.Query()

	if u.Host != kind+".example" || q.Get("client_id") != kind+"-id" || q.Get("scope") != kind+"-scope" || q.Get("response_type") != "code" ||
		q.Get("redirect_uri") != "https://health.example/connect/"+kind+"/callback" || len(q.Get("state")) < 32 {
		r.t.Fatalf("leaves for %s", u)
	}

	return q.Get("state"), r.waiting(ex)
}

func (r *connectRig) waiting(ex *httpx.Exchange) *http.Cookie {
	r.t.Helper()

	for _, c := range ex.ResponseCookies() {
		if c.Name == stateCookie {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/connect" {
				r.t.Errorf("the state's cookie is %s", c)
			}

			return c
		}
	}

	r.t.Fatal("no cookie holds the state")

	return nil
}

// Pressing Slack and then Allow is all: nothing is pasted, and what comes
// back is a channel by its name.
func TestI144AllowOnSlacksPageConnectsTheChannel(t *testing.T) {
	r, site := newConnectRig(t), newApprovalSite(t)
	r.approvals(site)

	if page := r.see(SetupPath, nil); !strings.Contains(page, "press Allow") || !strings.Contains(page, "press Authorize") || !strings.Contains(page, "ask an admin") {
		t.Error("the page does not say how the two work now")
	}

	site.answer = slackAnswer
	state, cookie := r.leave(ChannelSlack, "svc-001", "svc-002")

	out, ex, err := r.ask("/connect/slack/callback?code=c0de&state="+state, nil, cookie)
	if err != nil || location(t, out) != "/alerts/manage?token=token-1&new=1" {
		t.Fatalf("back from Slack: %v, %v", out, err)
	}

	in := r.g.made["token-1"]
	if in.Kind != ChannelSlack || in.URL != slackHook || in.Place != "#outages" || in.Key != "slack T1 C1" || in.Ours || len(in.Services) != 2 {
		t.Errorf("stored %+v", in)
	}

	if len(site.got) != 1 || site.got[0].Get("code") != "c0de" || site.got[0].Get("grant_type") != "authorization_code" ||
		site.got[0].Get("redirect_uri") != "https://health.example/connect/slack/callback" || site.user != "slack-id" || site.pass != "slack-secret" {
		t.Errorf("Slack was sent %v by %s", site.got, site.user)
	}

	if c := r.cleared(ex); !c {
		t.Error("the state can be used again")
	}

	site.answer = discordAnswer
	state, cookie = r.leave(ChannelDiscord, "svc-001")

	if out, _, err = r.ask("/connect/discord/callback?code=c&state="+state, nil, cookie); err != nil || !strings.HasPrefix(location(t, out), managePath) {
		t.Fatalf("back from Discord: %v, %v", out, err)
	}

	if in := r.g.made["token-2"]; in.URL != discordHook || !in.Ours || in.Place != "Discord channel ••••5544" || in.Key != "discord 998877665544" {
		t.Errorf("stored %+v", in)
	}
}

func (r *connectRig) cleared(ex *httpx.Exchange) bool {
	for _, c := range ex.ResponseCookies() {
		if c.Name == stateCookie && c.MaxAge < 0 {
			return true
		}
	}

	return false
}

// An approval that did not happen, or that this visitor did not start,
// connects nothing and keeps the picks.
func TestI145AnApprovalThatWasNotGivenConnectsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		query  string // STATE is the right state
		cookie bool
		later  bool
		status int
		answer string
		want   string
		picks  bool
	}{
		"cancelled":              {query: "error=access_denied&state=STATE", cookie: true, want: "cancelled or not allowed", picks: true},
		"cancelled, no state":    {query: "error=access_denied", cookie: true, want: "cancelled or not allowed", picks: true},
		"wrong state":            {query: "code=c&state=other", cookie: true, answer: slackAnswer, want: "began in another browser", picks: true},
		"no state":               {query: "code=c", cookie: true, answer: slackAnswer, want: "began in another browser", picks: true},
		"somebody else's link":   {query: "code=c&state=STATE", answer: slackAnswer, want: "began in another browser"},
		"too late":               {query: "code=c&state=STATE", cookie: true, later: true, answer: slackAnswer, want: "took too long", picks: true},
		"no code":                {query: "state=STATE", cookie: true, answer: slackAnswer, want: "did not hand over a channel", picks: true},
		"Slack says no":          {query: "code=c&state=STATE", cookie: true, answer: `{"ok":false,"error":"invalid_code"}`, want: "did not hand over a channel", picks: true},
		"an error page":          {query: "code=c&state=STATE", cookie: true, status: 500, answer: `<html>`, want: "did not hand over a channel", picks: true},
		"an answer with no hook": {query: "code=c&state=STATE", cookie: true, answer: `{"ok":true,"access_token":"xoxb-never-kept"}`, want: "did not hand over a channel", picks: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, site := newConnectRig(t), newApprovalSite(t)
			log := &capLog{}
			r.h.d.Logger = log
			r.approvals(site)

			site.answer = tc.answer
			if tc.status != 0 {
				site.status = tc.status
			}

			state, cookie := r.leave(ChannelSlack, "svc-002")

			var cookies []*http.Cookie
			if tc.cookie {
				cookies = append(cookies, cookie)
			}

			if tc.later {
				r.clk.add(stateTTL + 1)
			}

			page := r.see("/connect/slack/callback?"+strings.ReplaceAll(tc.query, "STATE", state), nil, cookies...)
			if !strings.Contains(page, tc.want) {
				t.Errorf("the page does not say %q", tc.want)
			}

			if strings.Contains(page, `value="svc-002" checked`) != tc.picks {
				t.Errorf("picks kept: %v", !tc.picks)
			}

			if len(r.g.made) != 0 {
				t.Error("something was connected")
			}

			if all := strings.Join(log.lines(), "\n"); strings.Contains(all, "never-kept") || strings.Contains(all, "code=c") {
				t.Errorf("the log holds a secret: %s", all)
			}
		})
	}
}

// Discord makes the webhook when Authorize is pressed. One that is not kept
// is deleted there, so no unused one is left behind.
func TestI145AWebhookThatIsNotKeptIsDeleted(t *testing.T) {
	r, site := newConnectRig(t), newApprovalSite(t)
	r.approvals(site)

	site.answer = discordAnswer
	state, cookie := r.leave(ChannelDiscord, "svc-001")
	r.g.failure = httpx.BadRequest("The test did not arrive: endpoint answered 500. Nothing was saved.")

	page := r.see("/connect/discord/callback?code=c&state="+state, nil, cookie)
	if !strings.Contains(page, "The test did not arrive") || !slices.Equal(r.g.dropped, []string{discordHook}) {
		t.Errorf("dropped %v", r.g.dropped)
	}
}

// Without the app's two values its page is not offered, and its addresses
// are not there.
func TestI144NoKeysNoApproval(t *testing.T) {
	r := newConnectRig(t)
	r.h.d.Renderer = errorPage{newRenderer(t)}

	for _, p := range []string{"/connect/slack", "/connect/slack/callback?code=c", "/connect/discord", "/connect/other", "/connect/webhook/callback"} {
		out, _, err := r.ask(p, nil)
		if statusOf(err) != http.StatusNotFound {
			t.Errorf("%s: %v", p, err)
		}

		if !strings.Contains(html(t, out), "site error page 404") {
			t.Errorf("%s: a person gets no page", p)
		}
	}

	if page := r.see(connectPath, with(picksOf("svc-001"), "to", "slack")); !strings.Contains(page, "Paste the Slack address") {
		t.Error("Slack without its app does not ask for an address")
	}

	if page := r.view("/app/channels"); strings.Contains(page, "/connect/") {
		t.Error("the dashboard offers it")
	}

	env := map[string]string{"SLACK_CLIENT_ID": "id", "DISCORD_CLIENT_ID": " d ", "DISCORD_CLIENT_SECRET": " s "}

	apps := approvalApps(getter(env))
	if apps[ChannelSlack] != nil || apps[ChannelDiscord] == nil || apps[ChannelDiscord].ClientID != "d" || apps[ChannelDiscord].Secret != "s" {
		t.Errorf("apps %+v", apps)
	}

	if hosts := ApprovalHosts(getter(env)); !slices.Equal(hosts, []string{"https://discord.com"}) {
		t.Errorf("hosts %v", hosts)
	}
}

type getter map[string]string

func (g getter) Get(k string) string { return g[k] }

func (g getter) GetOrDefault(k, d string) string {
	if v := g[k]; v != "" {
		return v
	}

	return d
}

// Signed in, the channel is added to the team that asked for it, and tested.
func TestI144ASignedInTeamAddsTheChannelToItself(t *testing.T) {
	r, site := newConnectRig(t), newApprovalSite(t)
	r.approvals(site)
	site.answer = slackAnswer

	var tested []uint64

	r.h.channelTest = func(_ context.Context, team, id uint64, _ Plan) error {
		if team != r.s.TeamID {
			t.Errorf("tested for team %d", team)
		}

		tested = append(tested, id)

		return nil
	}

	if page := r.view("/app/channels"); !strings.Contains(page, `href="/connect/slack"`) || !strings.Contains(page, `href="/connect/discord"`) {
		t.Error("the dashboard does not offer the two")
	}

	mine := &http.Cookie{Name: SessionCookie, Value: r.cookie}

	start := func() (string, *http.Cookie) {
		out, ex, err := r.ask("/connect/slack", nil, mine)
		if err != nil {
			t.Fatal(err)
		}

		u, _ := url.Parse(location(t, out))

		return u.Query().Get("state"), r.waiting(ex)
	}

	state, wait := start()

	out, _, err := r.ask("/connect/slack/callback?code=c&state="+state, nil, mine, wait)
	if err != nil || location(t, out) != "/app/channels?msg=channel_connected" {
		t.Fatalf("back from Slack: %v, %v", out, err)
	}

	if len(r.alerts.channels) != 1 || r.alerts.channels[0].TeamID != r.s.TeamID || len(tested) != 1 || len(r.g.made) != 0 {
		t.Errorf("channels %+v, tested %v", r.alerts.channels, tested)
	}

	if rows := r.audits(); len(rows) == 0 || rows[len(rows)-1].Action != ActChannelAdd {
		t.Error("the audit log does not say so")
	}

	// A channel whose test did not arrive is added, and not called tested.
	r.h.channelTest = func(context.Context, uint64, uint64, Plan) error { return ErrNoGuest }
	state, wait = start()

	if out, _, err := r.ask("/connect/slack/callback?code=c&state="+state, nil, mine, wait); err != nil || location(t, out) != "/app/channels?msg=channel_untested" || len(r.alerts.channels) != 2 {
		t.Errorf("a failed test: %v, %v", out, err)
	}

	// Signed out on the way: nobody is there to add it to, and the webhook
	// that Discord has made by then goes.
	site.answer = discordAnswer
	out, ex, err := r.ask("/connect/discord", nil, mine)
	if err != nil {
		t.Fatal(err)
	}

	u, _ := url.Parse(location(t, out))
	if page := r.see("/connect/discord/callback?code=c&state="+u.Query().Get("state"), nil, r.waiting(ex)); !strings.Contains(page, "signed out") || !slices.Equal(r.g.dropped, []string{discordHook}) {
		t.Errorf("dropped %v", r.g.dropped)
	}

	site.answer = slackAnswer
	state, wait = start()
	if page := r.see("/connect/slack/callback?code=c&state="+state, nil, wait); !strings.Contains(page, "signed out") || len(r.alerts.channels) != 2 {
		t.Error("a channel was added for nobody")
	}

	// Cancelled: back on the dashboard, with a word about it.
	state, wait = start()
	if page := r.see("/connect/slack/callback?error=access_denied&state="+state, nil, mine, wait); !strings.Contains(page, "cancelled or not allowed") || !strings.Contains(page, "<h1>Channels</h1>") {
		t.Error("a cancelled approval does not lead back to the channels")
	}

	if out, _, err := r.ask("/connect/slack", nil); err != nil || location(t, out) != SetupPath {
		t.Errorf("signed out: %v, %v", out, err)
	}
}

func (r *connectRig) audits() []store.AuditRow { return r.audit.all() }

// One connection has a whole IPv6 /64 to itself, so it is counted as one.
func TestI142AVisitorIsCountedByConnection(t *testing.T) {
	for ip, want := range map[string]string{
		"203.0.113.9": "203.0.113.9", "2001:db8:1:2::9": "2001:db8:1:2::/64", "2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
		"fe80::1%eth0": "fe80::/64", "::ffff:203.0.113.9": "::ffff:203.0.113.9", "": "",
	} {
		if got := httpx.Network(ip); got != want {
			t.Errorf("%q is counted as %q, want %q", ip, got, want)
		}
	}
}

// The state travels sealed: nobody can write one that names a team.
func TestI145TheStateCannotBeWritten(t *testing.T) {
	r, site := newConnectRig(t), newApprovalSite(t)
	r.approvals(site)
	site.answer = slackAnswer

	raw, _ := json.Marshal(approvalState{State: "s", Kind: ChannelSlack, Team: 1, Until: r.clk.now().Add(stateTTL)})
	page := r.see("/connect/slack/callback?code=c&state=s", nil, &http.Cookie{Name: stateCookie, Value: strings.Trim(url.QueryEscape(string(raw)), " ")})

	if !strings.Contains(page, "began in another browser") || len(site.got) != 0 {
		t.Error("a state nobody sealed was read")
	}
}

// The budget of finished set-ups is spent by set-ups that connected, not by
// tries; each visitor's tries are bounded before it.
func TestI142OnlyAConnectedSetUpIsCounted(t *testing.T) {
	r := newConnectRig(t)
	r.h.connect.perInstance = httpx.NewLimiter(1, time.Hour)
	paste := func() string {
		return r.see(connectPath, with(picksOf("svc-001"), "to", "slack", "url", slackHook))
	}

	r.g.failure = httpx.BadRequest("The test did not arrive: endpoint answered 404. Nothing was saved.")
	for range 3 {
		if page := paste(); !strings.Contains(page, "did not arrive") {
			t.Fatal("a try that fails uses up the budget")
		}
	}

	r.g.failure = nil
	if _, _, err := r.ask(connectPath, with(picksOf("svc-001"), "to", "slack", "url", slackHook)); err != nil {
		t.Fatal(err)
	}

	if page := paste(); !strings.Contains(page, "Many people are setting up") || len(r.g.made) != 1 {
		t.Errorf("%d connected", len(r.g.made))
	}

	// Ten tries an hour from one visitor, whatever came of them.
	for range 5 {
		paste()
	}

	if page := paste(); !strings.Contains(page, "a lot of setups from here") {
		t.Error("tries are not bounded by visitor")
	}
}

// The posts of the managing page are bounded by visitor.
func TestI143TheManagingPostsAreBounded(t *testing.T) {
	r := newConnectRig(t)
	r.g.views["tok"] = &GuestView{TeamID: 5, Kind: ChannelSlack, Place: "#alerts", Services: []uint32{101}}
	test := url.Values{"token": {"tok"}, "do": {"test"}}

	for i := range 60 {
		if _, _, err := r.ask(managePath, test); err != nil {
			t.Fatal(i, err)
		}
	}

	for _, what := range []string{"test", "save", "stop"} {
		form := url.Values{"token": {"tok"}, "do": {what}, "service": {"svc-002"}}
		if out, _, err := r.ask(managePath, form); statusOf(err) != http.StatusTooManyRequests || !strings.Contains(html(t, out), "a lot of changes") {
			t.Errorf("%s after sixty: %v", what, err)
		}
	}

	if v := r.g.views["tok"]; v == nil || len(r.g.tests) != 60 || !slices.Equal(v.Services, []uint32{101}) {
		t.Error("something was done past the limit")
	}

	if page := r.see("/alerts/manage?token=tok", nil); !strings.Contains(page, "Alerts in #alerts") {
		t.Error("the page no longer opens")
	}
}

// However often a request repeats a service, the list is built once for it
// and no more than askedMax values are looked up.
func TestI141RepeatedValuesCostOneList(t *testing.T) {
	r := newConnectRig(t)
	r.g.views["tok"] = &GuestView{TeamID: 5, Kind: ChannelSlack, Place: "#alerts", Services: []uint32{101}}

	builds, lookups := 0, 0
	list, find := r.h.d.ServiceList, r.h.d.Services
	r.h.d.ServiceList = func() []ServiceRef {
		builds++

		return list()
	}
	r.h.d.Services = func(slug string) (uint32, string, bool) {
		lookups++

		return find(slug)
	}

	same, different := url.Values{}, url.Values{}
	for i := range 10_000 {
		same.Add("service", "svc-001")
		different.Add("service", "nothing-"+strconv.Itoa(i))
	}

	for name, values := range map[string]url.Values{"one value": same, "many values": different} {
		form := func(kv ...string) url.Values {
			v := with(url.Values{}, kv...)
			v["service"] = values["service"]

			return v
		}

		for what, ask := range map[string]func(){
			"GET /alerts": func() { r.see("/alerts?"+values.Encode()+"&to=slack", nil) },
			"connect":     func() { _, _, _ = r.ask(connectPath, form("to", "slack", "url", slackHook)) },
			"manage":      func() { _, _, _ = r.ask(managePath, form("token", "tok", "do", "save")) },
		} {
			builds, lookups = 0, 0
			ask()

			// The popular ones are looked up too, to be shown first.
			if builds > 1 || lookups > askedMax+len(popular) {
				t.Errorf("%s, %s: the list built %d times, %d lookups", name, what, builds, lookups)
			}
		}
	}
}
