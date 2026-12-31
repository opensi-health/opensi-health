package account

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

type event struct {
	name  string
	props map[string]any
}

type guideRig struct {
	*connectRig
	events []event
	tested []uint64
	fails  error
}

func newGuideRig(t *testing.T) *guideRig {
	t.Helper()

	r := &guideRig{connectRig: newConnectRig(t)}
	r.h.d.Track = func(_, name string, props map[string]any) { r.events = append(r.events, event{name, props}) }
	r.h.d.LastProblem = func(id uint32) (*Problem, time.Time) {
		if id != 101 {
			return nil, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
		}

		return &Problem{Name: "Service 001", State: "Partial outage", Has: "has a partial outage", Level: status.Partial, Title: "Elevated errors",
			Began: time.Date(2026, 9, 2, 10, 0, 0, 0, time.UTC), Seen: time.Date(2026, 9, 2, 10, 3, 0, 0, time.UTC), Length: "45 min"}, time.Time{}
	}
	r.h.channelTest = func(_ context.Context, team, id uint64, _ Plan) error {
		if r.fails != nil {
			return r.fails
		}

		r.tested = append(r.tested, id)

		for i := range r.alerts.channels {
			if r.alerts.channels[i].ID == id && r.alerts.channels[i].TeamID == team {
				r.alerts.channels[i].LastStatus, r.alerts.channels[i].LastAt = store.DeliverySent, r.clk.now()
			}
		}

		return nil
	}

	return r
}

// open is a page as a browser asks for it.
func (r *guideRig) open(address string, cookies ...string) string {
	r.t.Helper()

	path, query, _ := strings.Cut(address, "?")
	ex := exchange(r.cookie, nil)
	ex.Method, ex.Path = http.MethodGet, path
	ex.Query, _ = url.ParseQuery(query)

	for _, c := range cookies {
		ex.Header.Set("Cookie", ex.Header.Get("Cookie")+"; "+c)
	}

	out, err := r.req(r.h.Dashboard, ex, "")
	if err != nil {
		r.t.Fatalf("%s: %v", address, err)
	}

	return html(r.t, out)
}

// send posts a form of the guide: where it leads, or the page it answers with.
func (r *guideRig) send(h gofr.Handler, do string, form url.Values) (to, page string) {
	r.t.Helper()

	out, err := r.post(h, r.cookie, GuidePath+"/"+do, form, "")
	if rd, ok := out.(response.Redirect); ok && err == nil {
		return rd.URL, ""
	}

	return "", html(r.t, out)
}

func (r *guideRig) count(name string) int {
	n := 0

	for _, e := range r.events {
		if e.name == name {
			n++
		}
	}

	return n
}

// step is the step the card shows, "" where there is no card.
func (r *guideRig) step(page string) string {
	r.t.Helper()

	m := regexp.MustCompile(`<section class="gw-step" data-step="(\w+)">`).FindAllStringSubmatch(page, -1)
	if len(m) == 0 {
		return ""
	}

	if len(m) > 1 {
		r.t.Errorf("the card shows %d steps", len(m))
	}

	return m[0][1]
}

// known has two of the popular services on the site, the second with a problem.
func (r *guideRig) known() {
	list := []ServiceRef{{ID: 101, Slug: "openai", Name: "OpenAI"}, {ID: 102, Slug: "anthropic", Name: "Anthropic"}, {ID: 103, Slug: "svc-003", Name: "Service 003"}}
	r.h.d.ServiceList = func() []ServiceRef { return list }
	r.h.d.Services = func(slug string) (uint32, string, bool) {
		for _, v := range list {
			if v.Slug == slug {
				return v.ID, v.Name, true
			}
		}

		return 0, "", false
	}
}

// A new account sees the product, popular services as they are, with the card
// in the corner at its first step. Each step is done when the account says
// so, and the card then shows the next one.
func TestTheGuideLeadsFromANewAccountToAnAlertThatArrived(t *testing.T) {
	r := newGuideRig(t)
	r.known()

	page := r.open("/app")
	contains(t, page, "<h1>Overview</h1>", "Popular services", "All 3", "OpenAI", "Anthropic", `aria-label="Alert me about OpenAI"`, "<small>Last problem</small> 2 Sep 2026, 45 min",
		"What an alert looks like", "Partial outage", "Get started", "0 of 3", "Press Alert me beside a service your app uses.", "See all 3 services")

	if got := r.step(page); got != guideServices || strings.Contains(page, "Service 003") || strings.Contains(page, `id="weekly-offer"`) {
		t.Errorf("the first step is %q, or the page has more on it than that", got)
	}

	to, _ := r.send(r.h.GuideServices, "services", url.Values{"service": {"openai"}})
	if to != "/app?msg=guide_services" || len(r.alerts.rules) != 1 {
		t.Fatalf("Alert me leads to %q, %d alerts", to, len(r.alerts.rules))
	}

	page = r.open(to)
	contains(t, page, "Alert on. You hear from us when something changes.", "Your alerts", "Alert on</span>", "1 of 3", "ada@example.com", "On Free, email comes once a day and a chat hears at once.", "Send a test")

	if got := r.step(page); got != guidePlace || strings.Contains(page, "Alert me about OpenAI") {
		t.Errorf("after the first alert the card is at %q", got)
	}

	mail := r.alerts.channels[0].ID
	if to, _ = r.send(r.h.GuideTest, "test", url.Values{"at": {"/app/channels"}}); to != "/app/channels?msg=mail_tested" || !slices.Equal(r.tested, []uint64{mail}) {
		t.Fatalf("a test leads to %q, tested %v", to, r.tested)
	}

	page = r.open(to)
	if contains(t, page, "Look in your inbox", "2 of 3"); r.step(page) != guideAI {
		t.Errorf("after the test the card is at %q", r.step(page))
	}

	// What was done is counted where it was done, with nothing of what was
	// picked or typed.
	if r.count("alert_rule_created") != 1 || r.count("test_alert_sent") != 1 || r.count("guide_shown") != 2 {
		t.Errorf("events: %v", r.events)
	}

	for _, e := range r.events {
		for k, v := range e.props {
			if s, ok := v.(string); ok && (strings.Contains(s, "@") || strings.Contains(s, "openai") || strings.Contains(s, "http")) {
				t.Errorf("%s says %s=%q", e.name, k, s)
			}
		}
	}
}

// On the page where a step is done the card is about that step, and with it
// done about the first that is left. Its buttons lead to the page of a step.
func TestTheGuideIsAboutThePageItIsOn(t *testing.T) {
	r := newGuideRig(t)
	r.known()

	for path, want := range map[string]string{
		"/app": guideServices, "/app/alerts": guideServices, "/app/channels": guidePlace, "/app/keys": guideAI, "/app/history": guideServices, "/app/billing": guideServices, "/app/settings": guideServices,
	} {
		page := r.open(path)
		if got := r.step(page); got != want {
			t.Errorf("%s is about %q, want %q", path, got, want)
		}

		// It is open where its step is done, and small everywhere else.
		if open := path == "/app" || guideHere[strings.TrimPrefix(path, "/app/")] == want; open == strings.Contains(page, `class="gw small"`) {
			t.Errorf("%s: open %t", path, !open)
		}

		if (path == "/app") != strings.Contains(page, `id="popular"`) {
			t.Errorf("%s: the popular services are in the wrong place", path)
		}
	}

	contains(t, r.open("/app/alerts"), `href="#add-alert">Pick services</a>`)
	contains(t, r.open("/app/keys"), `href="/app#popular">Pick services</a>`, `href="/app/channels#add-channel"`, `href="/ai">Connect an SI app</a>`, `href="/app/keys#no-key"`, `id="no-key"`)

	r.approvals(newApprovalSite(t))
	contains(t, r.open("/app/channels"), `href="/connect/slack">Add Slack</a>`)

	r.watch(1)

	if got := r.step(r.open("/app/alerts")); got != guidePlace {
		t.Errorf("with an alert its page is about %q", got)
	}

	// Alerts are on every page of the signed-in app, and counted on one.
	if r.count("guide_shown") != 1 {
		t.Errorf("%d times counted, want 1", r.count("guide_shown"))
	}
}

// A form that is refused shows the page it was on, with why, and counts
// nothing.
func TestTheGuideSaysWhatIsWrongWhereItIs(t *testing.T) {
	r := newGuideRig(t)
	r.known()

	_, page := r.send(r.h.GuideServices, "services", url.Values{})
	contains(t, page, "<h1>Overview</h1>", "Pick a service to be alerted about.")

	r.fails = httpx.BadRequest("The mail server said no.")

	_, page = r.send(r.h.GuideTest, "test", url.Values{"at": {"/app/keys"}})
	contains(t, page, "<h1>API keys</h1>", "The mail server said no.")

	if n := strings.Count(page, `role="alert"`); n != 1 {
		t.Errorf("the reason stands %d times", n)
	}

	if r.count("alert_rule_created")+r.count("test_alert_sent") != 0 {
		t.Errorf("something was counted: %v", r.events)
	}

	// It comes back to a page of ours or to the overview, never elsewhere.
	r.fails = nil

	for _, at := range []string{"", "https://evil.example", "//evil.example", "/app/nothing", "/admin", "/app/alerts/7"} {
		if to, _ := r.send(r.h.GuideTest, "test", url.Values{"at": {at}}); to != "/app?msg=mail_tested" {
			t.Errorf("from %q it comes back to %q", at, to)
		}
	}

	if n := len(r.alerts.channels); n != 1 {
		t.Errorf("%d places after several tests, want the one email", n)
	}

	if _, err := r.post(r.h.GuideServices, r.cookie, "/app/start/services", url.Values{"service": {"openai"}, "csrf": {"forged"}}, ""); statusOf(err) != http.StatusForbidden || len(r.alerts.rules) != 0 {
		t.Errorf("a forged form: %v", err)
	}
}

// The popular services are there for somebody with few alerts and room for
// one more. A list of one's own takes their place.
func TestThePopularServicesMakeRoomForOnesOwn(t *testing.T) {
	r := newGuideRig(t)
	r.known()

	r.h.d.Shown = func(id uint32) (status.Status, bool) {
		return map[uint32]status.Status{101: status.Operational, 102: status.Degraded}[id], true
	}

	// A status is never shown without where it comes from.
	if page := r.open("/app"); strings.Contains(page, "pill-degraded") {
		t.Error("a status with no source is shown")
	}

	r.h.d.ShownFrom = func(uint32) string { return "From the official status page" }

	contains(t, r.open("/app"), "pill-degraded", "<small>From the official status page</small>")

	page := r.open("/app")
	if a, o := strings.Index(page, `data-slug="anthropic"`), strings.Index(page, `data-slug="openai"`); a < 0 || a > o {
		t.Error("the one with a problem does not come first")
	}

	r.watch(2)
	contains(t, r.open("/app"), `id="popular"`)

	r.alerts.rules = nil
	r.watch(3)

	if strings.Contains(r.open("/app"), `id="popular"`) {
		t.Error("they are still there with every place of the plan taken")
	}
}

// Made small it stays small in that browser, closed it stays away. Closed or
// not, an account with nothing in it sees the popular services.
func TestTheGuideCanBeMadeSmallAndClosed(t *testing.T) {
	r := newGuideRig(t)
	r.known()

	press := func(form url.Values) (string, *http.Cookie) {
		form.Set("csrf", r.s.CSRF)

		ex := exchange(r.cookie, form)
		ex.Path = GuidePath + "/close"

		out, err := r.req(r.h.GuideClose, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		for _, c := range ex.ResponseCookies() {
			if c.Name == guideCookie {
				return location(t, out), c
			}
		}

		t.Fatal("no cookie")

		return "", nil
	}

	to, kept := press(url.Values{"at": {"/app/alerts"}, "do": {"small"}})
	if to != "/app/alerts" || kept.Value != "small" {
		t.Errorf("small: %q, %+v", to, kept)
	}

	contains(t, r.open("/app", "opensi_guide=small"), `class="gw beside small"`)

	if to, kept = press(url.Values{"at": {"/app"}, "do": {"open"}}); to != "/app?guide=open" || kept.MaxAge >= 0 {
		t.Errorf("open: %q, %+v", to, kept)
	}

	contains(t, r.open("/app?guide=open"), `class="gw beside open"`)

	if to, kept = press(url.Values{"at": {"/app"}, "step": {"services"}}); to != "/app" || kept.Value != "closed" || !kept.HttpOnly || kept.MaxAge != 365*24*3600 {
		t.Errorf("closed: %q, %+v", to, kept)
	}

	page := r.open("/app", "opensi_guide=closed")
	if contains(t, page, `id="popular"`); r.step(page) != "" || strings.Contains(page, `class="gw`) {
		t.Error("the card is still there once closed")
	}

	r.watch(1)

	for _, path := range []string{"/app", "/app/alerts"} {
		if page := r.open(path, "opensi_guide=closed"); strings.Contains(page, `class="gw`) || strings.Contains(page, `id="popular"`) {
			t.Errorf("%s still has something of it", path)
		}
	}

	if r.count("guide_closed") != 1 {
		t.Errorf("events: %v", r.events)
	}
}

// guide.js tells once that a step was begun. It is counted by its name, for
// the session it came from only.
func TestTheGuideCountsThatAStepWasBegun(t *testing.T) {
	r := newGuideRig(t)

	for _, form := range []url.Values{{"step": {"place"}, "csrf": {"forged"}}, {"step": {"my address"}}, {"step": {"place"}}} {
		_, _ = r.post(r.h.GuideBegan, r.cookie, GuidePath+"/began", form, "")
	}

	if r.count("guide_step_started") != 1 || r.events[len(r.events)-1].props["step"] != "place" {
		t.Errorf("events: %v", r.events)
	}
}

// The example follows a pick, for a visitor who is signed out as well. A
// service with no problem says since when, and one we don't know nothing.
func TestTheExampleOfAnAlertIsARealOne(t *testing.T) {
	r := newGuideRig(t)

	get := func(slug string) (e exampleView, code int) {
		ex := exchange("", nil)
		ex.Query = url.Values{"service": {slug}}

		out, err := r.req(r.h.GuideExample, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		_ = json.Unmarshal([]byte(html(t, out)), &e)

		return e, ex.Status()
	}

	if e, _ := get("svc-001"); e.Title != "Service 001: Partial outage" || e.Text != "Elevated errors." || e.Level != "partial-outage" || e.Label != "Its last problem" || len(e.Line) != 3 {
		t.Errorf("the example is %+v", e)
	}

	if e, _ := get("svc-002"); e.Title != "Service 002" || !strings.Contains(e.Text, "no problem since 1 Sep 2026") || e.Level != "none" || e.Label != "" || len(e.Line) != 0 {
		t.Errorf("a service with no problem: %+v", e)
	}

	if e, code := get("nothing"); code != http.StatusNotFound || e.Title != "" {
		t.Errorf("an unknown service: %d %+v", code, e)
	}

	// Set up without an account, the page shows it too.
	contains(t, r.see(SetupPath+"?service=svc-001", nil), "Service 001: Partial outage", "What an alert looks like")
}

// The short address leads to the overview with the card on it, closed before
// or not; signed out to where alerts are set up without an account.
func TestStartLeadsToTheGuide(t *testing.T) {
	r := newGuideRig(t)

	for cookie, want := range map[string]string{"": "/alerts?service=svc-001", r.cookie: "/app/start"} {
		ex := exchange(cookie, nil)
		ex.Query = url.Values{"service": {"svc-001"}}

		if out, err := r.req(r.h.GuideStart, ex, ""); err != nil || location(t, out) != want {
			t.Errorf("leads to %v, want %s", out, want)
		}
	}

	ex := exchange(r.cookie, nil)

	out, err := r.req(r.h.GuideReopen, ex, "")
	if err != nil || location(t, out) != "/app" || len(ex.ResponseCookies()) != 1 || ex.ResponseCookies()[0].MaxAge >= 0 {
		t.Errorf("/app/start leads to %v with %v, %v", out, ex.ResponseCookies(), err)
	}
}

// Done on another page, by anybody, counts as well. With every step done
// there is no card.
func TestTheGuideReadsWhatIsDoneFromTheAccount(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")

	contains(t, r.pages(cookie, "/app/services"), "Watch your own app", "0 of 4", `href="/app/services#add-service"`)

	r.add(cookie, "Shop", "https://shop.example.com/")
	contains(t, r.pages(cookie, "/app"), "Get started", "1 of 4")

	g := &guideView{}
	g.add(guideServices, true)
	g.add(guidePlace, false)
	g.add(guideApp, false)

	if g.pick("overview"); g.Step != guidePlace || g.Done != 1 || len(g.Todo()) != 2 {
		t.Errorf("%+v", g)
	}

	all := &guideView{}
	all.add(guideServices, true)
	all.pick("alerts")

	var b strings.Builder
	if err := newRenderer(t).t.ExecuteTemplate(&b, "guide-card", map[string]any{"Guide": all, "CSRF": "x"}); err != nil || strings.TrimSpace(b.String()) != "" {
		t.Errorf("with all done the card still says %q, %v", b.String(), err)
	}

	for _, c := range []struct {
		v    channelView
		want bool
	}{
		{channelView{Kind: ChannelEmail}, false}, {channelView{Kind: ChannelEmail, Pill: "pill-ok"}, true}, {channelView{Kind: ChannelSlack}, true},
		{channelView{Kind: ChannelSlack, Paused: true}, false}, {channelView{Kind: ChannelEmail, Pill: "pill-ok", Left: true}, false},
	} {
		if placeDone([]channelView{c.v}) != c.want {
			t.Errorf("%+v: done %t", c.v, !c.want)
		}
	}
}
