package account

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// readRepo counts the reads of a team's own services and of the connected
// apps, and fails them when told to.
type readRepo struct {
	myservices.Repo
	store       Repo
	own, apps   int
	ownErr, err error
}

func (r *readRepo) Services(ctx context.Context, team uint64) ([]store.Service, error) {
	r.own++
	if r.ownErr != nil {
		return nil, r.ownErr
	}

	return r.Repo.Services(ctx, team)
}

func (r *readRepo) AppGrants(ctx context.Context, user uint64, now time.Time) ([]store.AppGrant, error) {
	r.apps++
	if r.err != nil {
		return nil, r.err
	}

	return r.store.AppGrants(ctx, user, now)
}

// readsRig is a rig with services of one's own and apps, whose reads are
// counted.
func readsRig(t *testing.T) (*servicesRig, *readRepo) {
	t.Helper()

	r := newServicesRig(t)
	reads := &readRepo{Repo: r.repo, store: r.h.d.Store}
	r.h.d.My = myservices.NewManager(myservices.NewRunner(myservices.Options{Repo: reads, Checker: r.sites, Limits: ServiceLimits, Now: r.clk.now, Log: r.log,
		Own: []string{"health.example"}, Secret: "s3cret", TXT: func(context.Context, string) ([]string, error) { return nil, nil }}))
	r.h.d.Store = appStore{r.h.d.Store, reads.AppGrants}
	r.h.d.SessionSecret, r.h.caps.SignIn = "s3cret", true
	r.h.d.Services = func(string) (uint32, string, bool) { return 0, "", false }
	r.h.d.ServiceList = func() []ServiceRef { return nil }
	r.h.d.Renderer = &guideSeen{Renderer: r.h.d.Renderer}

	if !r.h.AppsOn() || !r.h.guideOn(&Session{}) {
		t.Fatal("the rig has no apps, or no guide")
	}

	return r, reads
}

// One read of one's own services for a page; none for a card that is closed
// or has nothing left, and no files of it.
func TestTheGuideReadsNoMoreThanItNeeds(t *testing.T) {
	r, reads := readsRig(t)
	cookie, s := r.teamOn("ada@example.com", "free")
	seen := r.h.d.Renderer.(*guideSeen)

	for _, path := range []string{"/app", "/app/services", "/app/billing"} {
		reads.own, reads.apps = 0, 0
		r.pages(cookie, path)

		// The services page lists the connected apps itself as well.
		if !seen.guide || reads.own != 1 || path != "/app/services" && reads.apps != 1 {
			t.Errorf("%s: own services read %d times, apps %d", path, reads.own, reads.apps)
		}
	}

	// Closed, with an alert set up: nothing is read for the card.
	r.alerts.rules = []store.AlertRule{{ID: 1, TeamID: s.TeamID, ServiceID: 101, Kind: store.RuleStatus}}
	reads.own, reads.apps = 0, 0
	closedBilling(r, cookie)

	if reads.own != 0 || reads.apps != 0 || seen.guide {
		t.Errorf("closed: %d and %d reads, guide %t", reads.own, reads.apps, seen.guide)
	}

	// With every step done, the first page finds that out and no other reads.
	r.add(cookie, "Shop", "https://shop.example.com/")
	r.alerts.channels = []store.AlertChannel{{ID: 9, TeamID: s.TeamID, Kind: ChannelSlack}}
	r.h.d.Store = appStore{reads.store, func(context.Context, uint64, time.Time) ([]store.AppGrant, error) {
		reads.apps++

		return []store.AppGrant{{ID: 1, TeamID: s.TeamID, Name: "Claude"}}, nil
	}}

	r.pages(cookie, "/app/billing")

	reads.own, reads.apps = 0, 0
	page := r.pages(cookie, "/app/billing")

	if reads.own != 0 || reads.apps != 0 || seen.guide || strings.Contains(page, `id="guide"`) {
		t.Errorf("done: %d and %d reads, guide %t", reads.own, reads.apps, seen.guide)
	}
}

// closedBilling opens the billing page in a browser that closed the card.
func closedBilling(r *servicesRig, cookie string) {
	ex := exchange(cookie, nil)
	ex.Method, ex.Path = http.MethodGet, "/app/billing"
	ex.Header.Set("Cookie", ex.Header.Get("Cookie")+"; "+guideCookie+"="+guideClosed)

	if _, err := r.req(r.h.Dashboard, ex, ""); err != nil {
		r.t.Fatal(err)
	}
}

// guideSeen notes whether a page was given the guide: with it the page has the
// card and loads its two files (web.Page).
type guideSeen struct {
	Renderer
	guide bool
}

func (g *guideSeen) Page(ctx *gofr.Context, name string, data map[string]any) (any, error) {
	g.guide = data["Guide"] != nil

	return g.Renderer.Page(ctx, name, data)
}

// appStore is the store with other connected apps.
type appStore struct {
	Repo
	apps func(context.Context, uint64, time.Time) ([]store.AppGrant, error)
}

func (s appStore) AppGrants(ctx context.Context, user uint64, now time.Time) ([]store.AppGrant, error) {
	return s.apps(ctx, user, now)
}

// A read that fails takes the card away and leaves the page as it is.
func TestAFailedReadTakesOnlyTheCardAway(t *testing.T) {
	r, reads := readsRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")

	for _, fail := range []func(error){func(err error) { reads.ownErr = err }, func(err error) { reads.err = err }} {
		reads.ownErr, reads.err = nil, nil
		fail(errors.New("the database is away"))

		page := r.pages(cookie, "/app/billing")
		if strings.Contains(page, `id="guide"`) || strings.Contains(page, "database") || strings.Contains(page, "site error page") ||
			strings.Contains(page, `class="toast bad`) {
			t.Errorf("after a failed read:\n%s", page)
		}

		contains(t, page, "Billing")
	}
}

func TestAPausedAlertIsNotOn(t *testing.T) {
	r := newGuideRig(t)
	r.known()
	r.alerts.rules = []store.AlertRule{{ID: 1, TeamID: r.s.TeamID, ServiceID: 101, Kind: store.RuleStatus}}
	r.alerts.paused = map[uint64]bool{1: true}

	page := r.open("/app")
	contains(t, page, `href="/app/alerts" aria-label="Alert paused for OpenAI`)

	if strings.Contains(page, "Alert on") {
		t.Error("a paused alert is shown as on")
	}

	r.alerts.paused = nil
	contains(t, r.open("/app"), "Alert on")
}

func TestWhatArrivedOnceStaysDone(t *testing.T) {
	for _, c := range []channelView{
		{Kind: ChannelEmail, Delivered: true, Pill: "pill-nodata"},
		{Kind: ChannelEmail, Delivered: true, Paused: true},
		{Kind: ChannelSlack, Delivered: true, Paused: true},
	} {
		if !placeDone([]channelView{c}) {
			t.Errorf("%+v is not done", c)
		}
	}
}

func TestTheTestGoesToNoPausedEmail(t *testing.T) {
	r := newGuideRig(t)
	r.known()
	r.alerts.channels = []store.AlertChannel{{ID: 5, TeamID: r.s.TeamID, Kind: ChannelEmail, Target: "ada@example.com"}}
	r.alerts.pausedChannels = map[uint64]bool{5: true}

	page := r.open("/app/channels")
	contains(t, page, "is paused, so no test can go there", "Resume it on Channels")

	if strings.Contains(page, `action="/app/start/test"`) {
		t.Error("a test is offered to a paused email")
	}

	_, answer := r.send(r.h.GuideTest, "test", url.Values{})
	contains(t, answer, "Your email is paused.")

	if len(r.tested) != 0 || len(r.alerts.channels) != 1 {
		t.Errorf("tested %v, channels %+v", r.tested, r.alerts.channels)
	}

	// Another email that is on takes it.
	r.alerts.channels = append(r.alerts.channels, store.AlertChannel{ID: 6, TeamID: r.s.TeamID, Kind: ChannelEmail, Target: "team@example.com"})
	r.send(r.h.GuideTest, "test", url.Values{})

	if len(r.tested) != 1 || r.tested[0] != 6 {
		t.Errorf("the test went to %v", r.tested)
	}
}

func TestARecoveringProblemIsNotSaidToBeGoingOn(t *testing.T) {
	r := newGuideRig(t)
	r.known()
	r.h.d.LastProblem = func(uint32) (*Problem, time.Time) {
		return &Problem{Name: "OpenAI", State: "Recovering", Has: "is recovering", Level: status.Partial,
			Seen: time.Date(2026, 9, 2, 10, 3, 0, 0, time.UTC), Recovering: true}, time.Time{}
	}

	for where, page := range map[string]string{"the overview": r.open("/app"), "setting up alerts": r.see(SetupPath+"?service=openai", nil)} {
		contains(t, page, "OpenAI: Recovering", "No problem at the last reading")

		for _, no := range []string{"Going on now", "Happening now", "Still going on"} {
			if strings.Contains(page, no) {
				t.Errorf("%s says %q", where, no)
			}
		}
	}

	contains(t, r.open("/app"), `<small>Last problem</small> Recovering`)
}
