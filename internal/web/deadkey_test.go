package web

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/store"
)

// deadKeySecret is the value of the one key the instance has. It must never
// reach a page, the admin page included.
const deadKeySecret = "sk-or-v1-0123456789abcdef-THIS-MUST-NOT-LEAK"

// refusing answers the way the live server's providers did with an
// OpenRouter key that had no credit: the model list is 200, the website is
// 200 (with a timeout now and then), every status page is read, and every
// inference call is HTTP 402 in about 50 ms.
type refusing struct {
	kind string
	now  func() time.Time

	mu sync.Mutex
	n  int
	// site counts the checks of OpenRouter's website alone, so that its
	// timeouts do not depend on how many other websites the catalog has.
	site int
}

func (p *refusing) Kind() string { return p.kind }

func (p *refusing) Probe(_ context.Context, m *catalog.Monitor) probe.Result {
	p.mu.Lock()
	p.n++
	n := p.n

	if m.Mode == catalog.ModeHTTP && m.Service == "openrouter" {
		p.site++
	}

	site := p.site
	p.mu.Unlock()

	r := probe.Result{MonitorID: m.ID, At: p.now(), Class: probe.OK, HTTP: 200, Total: 300 * time.Millisecond}

	switch m.Mode {
	case catalog.ModeInference:
		r.Class, r.HTTP, r.Total, r.TokensIn = probe.ClassifyStatus(402), 402, 50*time.Millisecond, probe.PromptTokens

		// A call that got no answer, as stored: class 1, http 0, 30,001 ms.
		if n%97 == 0 {
			r.Class, r.HTTP, r.Total = probe.Timeout, 0, 30001*time.Millisecond
		}
	case catalog.ModeHTTP:
		if m.Service == "openrouter" && site%13 == 0 {
			r.Class, r.HTTP, r.Total = probe.Timeout, 0, 30001*time.Millisecond
		}
	case catalog.ModeOfficial:
		state := probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}
		if m.Service == "openai" {
			state = probe.OfficialState{State: probe.OfficialDegraded, Description: "Degraded performance", IncidentTitle: "Elevated error rates"}
		}

		r.Official = &state
	}

	return r
}

// deadKeySite is an instance with the real catalog and one key,
// OPENROUTER_API_KEY, that every inference call refuses with 402. Nothing is
// simulated: three hours go through the real scheduler, engine and rollups.
//
// budget is the daily budget; 0 keeps the one the repository ships, under
// which none of these models is ever called.
func deadKeySite(t *testing.T, budget float64) (*Web, time.Time) {
	t.Helper()

	return keyedSite(t, budget, map[string]string{"OPENROUTER_API_KEY": deadKeySecret}, 0)
}

// keyedSite is deadKeySite with the keys given. With days, each keyed
// service's reachability check also has that many days of history before
// the three hours, every check answered: a long-running instance that calls
// no model.
func keyedSite(t *testing.T, budget float64, keys map[string]string, days int) (*Web, time.Time) {
	t.Helper()

	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	b := holder.Get()
	if budget > 0 {
		b.Cost.Cost.DailyBudgetUSD, b.Cost.Cost.MaxCallUSD = budget, 0
	}

	now := time.Date(2026, 10, 5, 16, 0, 0, 0, time.UTC)
	end := now.Add(3 * time.Hour)
	getenv := func(k string) string { return keys[k] }
	clock := func() time.Time { return now }

	var (
		sc      *sched.Scheduler
		mu      sync.Mutex
		pending []probe.Result
	)

	adaptive := sched.NewAdaptive()
	eng := engine.New(engine.Options{
		Config: holder, Region: "bom", Getenv: getenv, Heartbeat: clock,
		OnTrigger: func(svc uint32, name string, at time.Time) { adaptive.Trigger(svc, name, at, b.Cost.Adaptive) },
		Every: func(m *catalog.Monitor) time.Duration {
			every, _ := sc.Effective(m, now)

			return every
		},
	})

	// What the rollups table held from before the fix: the only inference
	// results that were ever counted were timeouts, so each bucket is 0 of N.
	for _, m := range b.Catalog.Service("openrouter").Monitors {
		if m.Mode == catalog.ModeInference {
			for i := 1; i <= 12; i++ {
				eng.History().Load(m.ID, engine.Grain1m, engine.Bucket{At: now.Add(-time.Duration(i) * 97 * time.Minute), N: 1, OK: 0, T95: 30001})
			}

			eng.History().Load(m.ID, engine.Grain1d, engine.Bucket{At: now.Truncate(24 * time.Hour), N: 11, OK: 0})
		}
	}

	for _, m := range b.Catalog.Monitors {
		if m.Mode != catalog.ModeLiveness || keys[m.KeyEnv] == "" {
			continue
		}

		for i := 1; i <= days; i++ {
			eng.History().Load(m.ID, engine.Grain1d, engine.Bucket{At: now.Truncate(24 * time.Hour).Add(-time.Duration(i) * 24 * time.Hour), N: 1440, OK: 1440})
		}
	}

	probers := map[string]probe.Prober{}
	for _, k := range []string{"llm.openai", "llm.anthropic", "llm.gemini", "llm.bedrock", "http", "official"} {
		probers[k] = &refusing{kind: k, now: clock}
	}

	sc = sched.New(sched.Options{
		Config: holder, Probers: probers, Adaptive: adaptive, Workers: 8, Region: "bom", Getenv: getenv, Now: clock,
		Sleep: func(context.Context, time.Duration) {}, Jitter: func() time.Duration { return 0 },
		Sink: func(r probe.Result) {
			eng.Ingest(r)

			mu.Lock()
			pending = append(pending, r)
			mu.Unlock()
		},
	})

	for now.Before(end) {
		sc.Dispatch(context.Background())
		sc.Wait()

		now = now.Add(time.Minute)
		eng.Step(now)
	}

	// The batch writer: what the engine excuses is in no bucket.
	var counted []probe.Result

	for _, r := range pending {
		if !eng.Excused(r) {
			counted = append(counted, r)
		}
	}

	// Each rollup of this short run stands for ten times its calls, so that a
	// figure has enough of them (MinFigureCalls) and every share is as it was.
	for _, r := range store.MinuteRollups(counted) {
		r.Bucket.N, r.Bucket.OK = 10*r.Bucket.N, 10*r.Bucket.OK
		eng.History().AddMinute(r.Monitor, r.Bucket)
	}

	eng.Invalidate()
	eng.Build(now)

	w, err := New(Deps{
		Caps: testCaps, Sched: sc,
		Engine: eng, Config: holder, Files: opensi.WebFS, BaseURL: "https://opensi.health", Region: "bom",
		Now: clock, Reports: NewReports(),
		Plans: []Plan{{Name: "Free", Price: "$0", CTA: "Start free", Href: "/signin", Features: []string{"Email alerts for 3 services"}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	return w, now
}

// zeroPercent finds a figure of exactly 0.00%, not the tail of "100.00%".
var zeroPercent = regexp.MustCompile(`(^|[^0-9.])0\.00%`)

// card cuts one provider card out of a page.
func card(t *testing.T, page, slug string) string {
	t.Helper()

	i := strings.Index(page, `<a href="/status/`+slug+`" class="flex flex-col`)
	if i < 0 {
		t.Fatalf("no card for %s", slug)
	}

	return page[i : i+strings.Index(page[i:], "</a>")]
}

// cardOf renders the home page's card of one service, as the grid would.
func cardOf(t *testing.T, w *Web, slug string) string {
	t.Helper()

	v := w.Engine.Snapshot().Public().Service(slug)
	if v == nil {
		t.Fatalf("no service %s", slug)
	}

	var buf bytes.Buffer
	if err := w.sets["home"].ExecuteTemplate(&buf, "provider-card", map[string]any{"V": v}); err != nil {
		t.Fatal(err)
	}

	return card(t, buf.String(), slug)
}

func TestADeadKeyIsShownTruthfully(t *testing.T) { deadKeyPages(t, 100) }

// The same history under the shipped budget: the models are not refused any
// more, they are never called, and the old zeros must not come back.
func TestModelsTheBudgetCannotHoldShowNoFigure(t *testing.T) { deadKeyPages(t, 0) }

func deadKeyPages(t *testing.T, budget float64) {
	t.Helper()

	w, _ := deadKeySite(t, budget)

	home, code, _ := call(t, w.home, nil, "")
	if code != 200 {
		t.Fatalf("home: %d", code)
	}

	pages := map[string]string{"/": home}
	pages["/tools"] = do(t, w.tools, in{}).body

	for _, slug := range []string{"openrouter", "openai", "anthropic"} {
		pages["/status/"+slug] = do(t, w.status, in{path: map[string]string{"slug": slug}}).body
	}

	// Nothing to show is left out, never drawn as a zero. And no public
	// page talks about keys.
	for path, body := range pages {
		if body == "" {
			t.Errorf("%s: empty", path)
		}

		// The gateway's model list never failed, and the timeouts of its
		// website are a note, not a part of that figure. The figure is of
		// checks that its server answers, not uptime: no tile, no error
		// rate (I17).
		if path == "/status/openrouter" {
			if !strings.Contains(body, "API endpoint answered: 100.00% of checks") {
				t.Errorf("%s does not show that its API server answered every check", path)
			}

			if strings.Contains(body, "Errors · 24 hours") || strings.Contains(body, "Uptime ·") {
				t.Errorf("%s shows its endpoint checks as uptime or an error rate", path)
			}

			if !strings.Contains(body, `id="failures"`) {
				t.Errorf("%s does not list the failed website checks", path)
			}
		}

		if zeroPercent.MatchString(body) {
			t.Errorf("%s shows a 0.00%% figure: %q", path, zeroPercent.FindString(body))
		}

		for _, bad := range []string{"OPENROUTER_API_KEY", deadKeySecret, "HTTP 402", "refused", "no credit"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s shows %q", path, bad)
			}
		}
	}

	// Two providers have something to show: the gateway and OpenAI. That is
	// fewer than the grid needs, so the home page leaves the grid out; the
	// directory carries both. Their cards are rendered here as the grid
	// would, to check what a card says.
	var measured, reported []*engine.Service

	for _, v := range w.Engine.Snapshot().Public().Services {
		if v.Def.Category != catalog.CatLLM && v.Def.Category != catalog.CatGateway {
			continue
		}

		if (v.Source == engine.SourceMeasured && (v.HasUptime || v.P95Hour > 0)) || v.Status.Bad() {
			measured = append(measured, v)
		}
	}

	measured, reported = measuredApart(measured)
	route, _, direct := routes(measured, "")

	if gridShown(route, direct) {
		t.Fatalf("the dead-key site has a grid of %d and %d cards; this test expects fewer than %d", len(measured), len(reported), gridMin)
	}

	if strings.Contains(home, `id="status"`) || strings.Contains(home, "Measured by us right now") {
		t.Error("the home page shows a grid of fewer than three cards")
	}

	// The directory has a tile for each. The home page names a provider that
	// is down on its line of now, or lists it among its twelve, and at least
	// one of the two is there.
	snap := w.Engine.Snapshot().Public()
	ranked := w.board(snap, w.Now())
	onBoard := map[string]bool{}

	for _, tl := range ranked.Watched {
		onBoard[tl.V.Def.Slug] = true
	}

	for _, r := range nowOf(snap, w.hero(snap, w.Now()), ranked, w.Now()).Named {
		onBoard[r.Slug] = true
	}

	if !onBoard["openai"] && !onBoard["openrouter"] {
		t.Fatal("neither provider of the dead-key site is on the home page: the test proves nothing")
	}

	board, directory := nowPart(home)+section(home, `id="watched"`), section(do(t, w.tools, in{}).body, `id="live"`)
	for _, slug := range []string{"openrouter", "openai"} {
		if _, _, ok := tileWith(directory, slug); !ok {
			t.Errorf("the directory has no tile for %s", slug)
		}

		if _, _, ok := tileWith(board, slug); ok != onBoard[slug] {
			t.Errorf("the home page names %s: %v, want %v", slug, ok, onBoard[slug])
		}
	}

	// The gateway answers on its model list: operational on that, with the
	// share of checks its server answered (not uptime), and it says that
	// this is all it stands on.
	router := cardOf(t, w, "openrouter")
	for _, want := range []string{"OpenRouter", "Operational", "API endpoint answered · 24 h", "We can reach its API"} {
		if !strings.Contains(router, want) {
			t.Errorf("the OpenRouter card does not show %q:\n%s", want, router)
		}
	}

	if strings.Contains(router, "p95 first token") {
		t.Errorf("the OpenRouter card shows a first-token time although no model call was answered:\n%s", router)
	}

	// OpenAI is known only through its status page: no figure, no
	// sparkline, and not under "Measured directly".
	openai := cardOf(t, w, "openai")
	for _, want := range []string{"OpenAI", "Degraded", "From the official status page"} {
		if !strings.Contains(openai, want) {
			t.Errorf("the OpenAI card does not show %q:\n%s", want, openai)
		}
	}

	for _, bad := range []string{"Uptime", "polyline", "p95 first token", "%"} {
		if strings.Contains(openai, bad) {
			t.Errorf("the OpenAI card shows %q:\n%s", bad, openai)
		}
	}

	if len(direct) != 0 {
		t.Errorf(`%d providers are grouped as "Measured directly" although no provider is called directly`, len(direct))
	}

	var group []string
	for _, v := range reported {
		group = append(group, v.Def.Slug)
	}

	// No provider is measured by us: none of them had a model call. A
	// check that the server answers does not put OpenRouter under a
	// heading of ours (I17).
	if strings.Join(group, ",") != "openai,openrouter" {
		t.Errorf("with no model called, every provider of the grid is in the group not measured by us: %q", group)
	}

	// The service pages: OpenAI has no uptime figure at all, and no model
	// row is listed anywhere, since no model could be judged.
	if body := pages["/status/openai"]; strings.Contains(body, "Uptime ·") || strings.Contains(body, "of uptime") || strings.Contains(body, "Errors · 24") {
		t.Error("/status/openai shows an uptime figure")
	}

	for _, slug := range []string{"openrouter", "openai", "anthropic"} {
		if body := pages["/status/"+slug]; strings.Contains(body, "/models/") {
			t.Errorf("/status/%s lists a model although every model call was refused", slug)
		}
	}

	if body := pages["/status/openrouter"]; !strings.Contains(body, "API endpoint check") || !strings.Contains(body, reachNote) || strings.Contains(body, "Uptime · 24 hours") {
		t.Error("/status/openrouter must show its endpoint checks, say what they do not test, and call them no uptime")
	}
}

func TestAdminNamesTheRefusedKeyAndNeverShowsIt(t *testing.T) {
	t.Parallel()

	w, _ := deadKeySite(t, 100)
	w.Viewer = func(*gofr.Context) Viewer {
		return Viewer{SignedIn: true, Admin: true, Email: "ops@example.com", CSRF: "tok"}
	}

	page := do(t, w.admin, in{})
	if page.code != 200 {
		t.Fatalf("admin: %d", page.code)
	}

	i := strings.Index(page.body, "OpenRouter refuses our calls")
	if i < 0 {
		t.Fatal("the admin page names no refused key")
	}

	step := page.body[i:]
	step = step[:strings.Index(step, "</p>")]

	// Which key, which status, how many monitors, since when, the back-off.
	for _, want := range []string{"OPENROUTER_API_KEY", "the answer 402", "20 checks have failed since ", "We try again every 60 min.", "no credit", "Add credit"} {
		if !strings.Contains(step, want) {
			t.Errorf("the refused-key step does not show %q:\n%s", want, step)
		}
	}

	if strings.Contains(page.body, deadKeySecret) || strings.Contains(page.body, "sk-or-") {
		t.Error("the admin page shows the value of a key")
	}

	if s := leaks(page.body); s != "" {
		t.Errorf("the admin page shows %q", s)
	}

	// No burst is running for the gateway or the providers behind it.
	if _, after, _ := strings.Cut(page.body, "Checked more often for now"); strings.Contains(strings.SplitN(after, "</p>", 2)[0], "OpenRouter") {
		t.Error("OpenRouter is in a burst")
	}

	// With nothing refused no key is named.
	clean, _ := site(t)
	clean.Viewer = w.Viewer
	clean.Sched = sched.New(sched.Options{Config: clean.Config})

	if body := do(t, clean.admin, in{}).body; !strings.Contains(body, `id="attention"`) || strings.Contains(body, "refuses our calls") {
		t.Error("an instance with no refused key names one")
	}
}
