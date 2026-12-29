package web

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/all"
	"github.com/opensi-health/opensi-health/internal/probe/sim"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// request is the smallest gofr.Request a page handler needs.
type request struct{ path map[string]string }

func (r request) Context() context.Context  { return context.Background() }
func (r request) Param(string) string       { return "" }
func (r request) PathParam(k string) string { return r.path[k] }
func (r request) Bind(any) error            { return nil }
func (r request) HostName() string          { return "localhost" }
func (r request) Params(string) []string    { return nil }

func call(t *testing.T, h gofr.Handler, path map[string]string, query string) (string, int, *httpx.Exchange) {
	t.Helper()

	ex := &httpx.Exchange{Method: "GET", Path: "/", IP: "203.0.113.9"}
	ctx := httpx.With(context.Background(), ex)

	if query != "" {
		k, v, _ := strings.Cut(query, "=")
		ex.Query.Set(k, v)
	}

	out, err := h(&gofr.Context{Context: ctx, Request: request{path}})

	code := 200

	var he httpx.Error
	if errors.As(err, &he) {
		code = he.Code
	} else if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	switch v := out.(type) {
	case nil:
		return "", code, ex
	case interface{ GetContent() []byte }:
		return string(v.GetContent()), code, ex
	}

	b, _ := json.Marshal(out)

	var f struct{ Content []byte }
	_ = json.Unmarshal(b, &f)

	if len(f.Content) > 0 {
		return string(f.Content), code, ex
	}

	return string(b), code, ex
}

// site builds the real embedded catalog and templates, replays two hours of
// simulated probes through the real engine (with one forced incident), and
// returns the site on top. No database, no network.
func site(t *testing.T) (*Web, time.Time) {
	t.Helper()

	return siteFrom(t, fixture{})
}

// fixture is what a test changes about site. silent services get no probe
// result at all: they are in the catalog and have nothing to show. With
// episode set, the forced episode starts that long before now instead of 70
// minutes: an episode lasts 40, so one that started later is still open.
type fixture struct {
	silent  []string
	episode time.Duration
	// unmeasured services get no result of ours: only their official status
	// page is read, as for a provider we hold no key for.
	unmeasured []string
	// real makes the generated results calls of ours that really ran: every
	// key is set, none is simulated, and the daily budget holds a day of all
	// of them. Without it every result is sample data, which no page may
	// present as a call (I29).
	real bool
	// shipped runs the site as it ships: only the Anthropic key is set, the
	// daily budget is the shipped one, and, as the scheduler does, a check
	// with no key and a model the budget can never pay for are not run.
	shipped bool
}

func siteFrom(t *testing.T, f fixture) (*Web, time.Time) {
	t.Helper()

	silent := f.silent

	if f.episode == 0 {
		f.episode = 70 * time.Minute
	}

	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	b := holder.Get()
	now := time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)
	start := now.Add(-2 * time.Hour)

	gen := &sim.Sim{
		Catalog: func() *catalog.Catalog { return b.Catalog }, Getenv: func(string) string { return "" },
		Force: "anthropic", ForceFrom: flagshipMinute(t, b, "anthropic", now.Add(-f.episode)),
	}
	adaptive := sched.NewAdaptive()

	simulated, getenv := true, func(string) string { return "" }
	if f.real {
		simulated, getenv = false, func(string) string { return "test-key" }
		b.Cost.Cost.DailyBudgetUSD, b.Cost.Cost.MaxCallUSD = 1e6, 0
	}

	if f.shipped {
		simulated, getenv = false, func(k string) string {
			if k == "ANTHROPIC_API_KEY" {
				return "test-key"
			}

			return ""
		}
	}

	eng := engine.New(engine.Options{
		Config: holder, Region: "bom", Simulated: func(*catalog.Monitor) bool { return simulated }, Getenv: getenv,
		Heartbeat: func() time.Time { return now },
		OnTrigger: func(svc uint32, name string, at time.Time) { adaptive.Trigger(svc, name, at, b.Cost.Adaptive) },
	})

	mute := map[string]bool{}

	for _, slug := range silent {
		mute[slug] = true
	}

	officialOnly := map[string]bool{}

	for _, slug := range f.unmeasured {
		officialOnly[slug] = true
	}

	ran := map[uint32]bool{}

	var pending []probe.Result

	for ts := start; ts.Before(now); ts = ts.Add(time.Minute) {
		for _, m := range b.Catalog.Monitors {
			if mute[m.Service] || mute[m.Provider] || officialOnly[m.Provider] || (officialOnly[m.Service] && m.Mode != catalog.ModeOfficial) {
				continue
			}

			every, ok := sched.Interval(m, b, sched.GuardNormal, adaptive.Active(m.ServiceID, ts, b.Cost.Adaptive))
			if !ok || (f.shipped && (!m.Keyed(getenv) || (m.Mode == catalog.ModeInference && !sched.Affordable(m, b.Cost)))) {
				continue
			}

			for _, off := range sched.Offsets(m.ID, every, ts.Unix()/60, !ran[m.ID]) {
				r := gen.Probe(m, ts.Add(off), "bom")
				eng.Ingest(r)
				pending = append(pending, r)
				ran[m.ID] = true
			}
		}

		eng.Step(ts.Add(59 * time.Second))
	}

	// The fixture runs for minutes, not a day: each rollup stands for ten
	// times its calls, so that a figure has enough of them (MinFigureCalls)
	// and every share is as it was.
	rollups := store.MinuteRollups(pending)
	minutes := make([]engine.MonitorMinute, len(rollups))

	for i, r := range rollups {
		r.Bucket.N, r.Bucket.OK = 10*r.Bucket.N, 10*r.Bucket.OK
		minutes[i] = engine.MonitorMinute{Monitor: r.Monitor, Bucket: r.Bucket}
	}

	eng.History().AddMinutes(minutes)

	eng.SetDrift(map[uint32]engine.DriftScore{b.Catalog.Service("openai").Monitors[2].ID: {Score: 88.4, Avg14: 92.5, Delta: -4.1, Trend: []float64{92, 93, 92.5, 88.4}, At: now}})
	eng.Build(now)

	w, err := New(Deps{
		Caps:   testCaps,
		Engine: eng, Config: holder, Files: opensi.WebFS, BaseURL: "https://opensi.health", Region: "bom",
		Now: func() time.Time { return now }, Reports: NewReports(), Interest: engine.NewInterest(),
		Plans: []Plan{{Name: "Free", Price: "$0", CTA: "Start free", Href: "/signin", Features: []string{"Email alerts for 3 services"}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	return w, now
}

// flagshipMinute moves from forward to the next minute in which the
// service's flagship check runs at its normal interval. The scheduler places
// each monitor by its ID, and the ID hashes the model name, so without this a
// renamed flagship model moves its first call after the official page's
// acknowledgement and the forced episode opens from the official page instead
// of from our own calls.
func flagshipMinute(t *testing.T, b *config.Bundle, slug string, from time.Time) time.Time {
	t.Helper()

	from = from.Truncate(time.Minute)

	for _, m := range b.Catalog.Monitors {
		if m.Service != slug || m.Mode != catalog.ModeInference || m.Tier != catalog.TierFlagship {
			continue
		}

		every, ok := sched.Interval(m, b, sched.GuardNormal, false)
		if !ok {
			continue
		}

		k := int64((every + time.Minute - 1) / time.Minute)
		minute := from.Unix() / 60

		for minute%k != int64(m.ID)%k {
			minute++
		}

		return time.Unix(minute*60, 0).UTC()
	}

	t.Fatalf("%s has no flagship check", slug)

	return from
}

func TestEveryPublicPageRenders(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	snap := w.Engine.Snapshot()

	var inc *incident.Incident
	for _, i := range snap.Incidents {
		if i.Service == "anthropic" {
			inc = i
		}
	}

	if inc == nil {
		t.Fatalf("the forced episode opened no incident for anthropic (incidents: %d)", len(snap.Incidents))
	}

	model := snap.Service("openai").Models[0].Slug

	tests := []struct {
		name  string
		h     gofr.Handler
		path  map[string]string
		query string
		want  []string
	}{
		{"home", w.home, nil, "", []string{"See which AI services are down", "No problems reported right now", "services we watch", `"@type":"WebSite"`, "Sample data", "Not affiliated with any provider"}},
		{"status", w.status, map[string]string{"slug": "openai"}, "", []string{"<h1", "OpenAI", "Time to first token", "Models we call", "via OpenRouter", "badge/openai.svg", `rel="canonical" href="https://opensi.health/status/openai"`, `"@type":"BreadcrumbList"`}},
		// The fixture holds two hours of data, too little for a 7-day line;
		// what must hold is that the 7-day tab is the selected one.
		{"status range", w.status, map[string]string{"slug": "openai"}, "range=7d", []string{`/status/openai?range=7d#ttft" aria-current="true"`}},
		{"status of an official-only service", w.status, map[string]string{"slug": "cloudflare-ai-gateway"}, "", []string{"Cloudflare AI Gateway", "from the official status page"}},
		{"status by a named alias", w.status, map[string]string{"slug": "chatgpt"}, "", []string{"OpenAI status", "OpenAI API and ChatGPT", `rel="canonical" href="https://opensi.health/status/openai"`}},
		{"model", w.model, map[string]string{"slug": "openai", "model": model}, "", []string{"Quality drift", "Drift leaderboard"}},
		{"is it down", w.isDown, map[string]string{"slug": "chatgpt"}, "", []string{"Is ChatGPT down right now?", "No, ChatGPT is working", "I’m having a problem", `"@type":"FAQPage"`, "If ChatGPT isn’t working for you"}},
		{"is it down via alias", w.isDown, map[string]string{"slug": "chat-gpt"}, "", []string{`rel="canonical" href="https://opensi.health/status/openai"`, "Is the OpenAI API down right now?"}},
		{"tools", w.tools, nil, "", []string{"Every Super Intelligence service we track, on one live board", "Cursor", "Suggest a service", "Measured by us"}},
		{"tools category", w.tools, map[string]string{"category": "gateway"}, "", []string{"Gateways: live status", "OpenRouter"}},
		{"incidents", w.incidents, nil, "", []string{"Incidents we recorded", "Anthropic"}},
		{"incident", w.incident, map[string]string{"id": jsonNumber(inc.ID)}, "", []string{"Timeline", "Success rate during the incident", "Incident opened: our checks showed a problem on 2 readings in a row", "Copy link to this incident", "data-chart="}},
		{"compare", w.compare, map[string]string{"a": "openai", "b": "anthropic"}, "", []string{"OpenAI vs Anthropic", "Uptime · 24 hours"}},
		{"fastest", w.fastest, nil, "", []string{"Fastest LLM API right now", "Ranking from Mumbai"}},
		{"drift", w.drift, nil, "", []string{"Did your model quietly change?", "88.4", "−4.1"}},
		{"methodology", w.static_("methodology"), nil, "", []string{"Three signals, always labelled", "is not retried"}},
		{"pricing", w.static_("pricing"), nil, "", []string{"Pro covers every service we track and sends each email alert as it happens.", "Start free"}},
		{"api docs", w.static_("docs_api"), nil, "", []string{"X-API-Key", "/api/v1/openapi.json"}},
		{"privacy", w.static_("privacy"), nil, "", []string{"not the address it came from"}},
		{"embed", w.embed, map[string]string{"slug": "openai"}, "", []string{"OpenSI Health", "https://opensi.health/status/openai"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, code, _ := call(t, tc.h, tc.path, tc.query)
			if code != 200 {
				t.Fatalf("status %d", code)
			}

			for _, want := range tc.want {
				if !strings.Contains(untied(body), want) {
					t.Errorf("page does not contain %q", want)
				}
			}

			// Readable with JavaScript off: nothing a visitor needs is left
			// as an unrendered template action.
			if strings.Contains(body, "{{") || strings.Contains(body, "<no value>") {
				t.Errorf("page contains unrendered template output")
			}
		})
	}
}

func jsonNumber(v uint64) string {
	b, _ := json.Marshal(v)

	return string(b)
}

func TestNotFoundAndRefusals(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	tests := []struct {
		name string
		h    gofr.Handler
		path map[string]string
		code int
	}{
		{"unknown service", w.status, map[string]string{"slug": "nope"}, 404},
		{"unknown model", w.model, map[string]string{"slug": "openai", "model": "nope"}, 404},
		{"unknown is-down", w.isDown, map[string]string{"slug": "nope"}, 404},
		{"unknown category", w.tools, map[string]string{"category": "robots"}, 404},
		{"incident id not a number", w.incident, map[string]string{"id": "abc"}, 404},
		{"unknown incident", w.incident, map[string]string{"id": "42"}, 404},
		{"compare with itself", w.compare, map[string]string{"a": "openai", "b": "openai"}, 404},
		{"compare with an unknown service", w.compare, map[string]string{"a": "openai", "b": "nope"}, 404},
		{"unknown badge", w.badge, map[string]string{"slug": "nope"}, 404},
		{"unknown report month", w.report, map[string]string{"month": "1999-01"}, 404},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, code, _ := call(t, tc.h, tc.path, "")
			if code != tc.code {
				t.Fatalf("status %d, want %d", code, tc.code)
			}

			if tc.name != "unknown badge" && !strings.Contains(body, "That page isn’t here") {
				t.Errorf("no friendly error page: %.80s", body)
			}
		})
	}
}

func TestPagesAreCachedPerURL(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	_, _, first := call(t, w.status, map[string]string{"slug": "openai"}, "")
	_, _, second := call(t, w.status, map[string]string{"slug": "openai"}, "")
	_, _, other := call(t, w.status, map[string]string{"slug": "anthropic"}, "")

	if first.ResponseHeader("X-Cache") != "miss" || second.ResponseHeader("X-Cache") != "hit" || other.ResponseHeader("X-Cache") != "miss" {
		t.Fatalf("X-Cache = %q, %q, %q; want miss, hit, miss",
			first.ResponseHeader("X-Cache"), second.ResponseHeader("X-Cache"), other.ResponseHeader("X-Cache"))
	}

	if got := second.ResponseHeader("Cache-Control"); got != "public, max-age=15" {
		t.Fatalf("Cache-Control = %q", got)
	}
}

func TestBadgeSitemapAndRSS(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	snap := w.Engine.Snapshot()

	svg, code, _ := call(t, w.badge, map[string]string{"slug": "openai"}, "")
	if code != 200 || !strings.HasPrefix(svg, "<svg") || !strings.Contains(svg, "openai") || !strings.Contains(svg, strings.ToLower(snap.Service("openai").Status.Label())) {
		t.Fatalf("badge = %d %.120s", code, svg)
	}

	if got := string(Badge("a<b", "x&y", "#000")); strings.Contains(got, "a<b") || strings.Contains(got, "x&y") {
		t.Fatalf("badge text is not escaped: %s", got)
	}

	paths := w.SitemapPaths(snap)
	has := func(p string) bool {
		for _, x := range paths {
			if x == p {
				return true
			}
		}

		return false
	}

	// An alias page answers and points at its main page; a sitemap lists
	// canonical pages only.
	if has("/is-chat-gpt-down") {
		t.Error("the sitemap lists /is-chat-gpt-down, whose canonical page is /status/openai")
	}

	for _, p := range []string{"/", "/status/openai", "/is-chatgpt-down", "/tools/gateway", "/compare/openai-vs-anthropic", "/methodology"} {
		if !has(p) {
			t.Errorf("sitemap is missing %s", p)
		}
	}

	if has("/admin") || has("/app") {
		t.Error("sitemap lists a private page")
	}

	rss, _, _ := call(t, w.rss, nil, "")
	if !strings.Contains(rss, "<rss") || !strings.Contains(rss, "Anthropic") {
		t.Fatalf("rss = %.200s", rss)
	}

	robots, _, _ := call(t, w.robots, nil, "")
	if !strings.Contains(robots, "Disallow: /admin") || !strings.Contains(robots, "Sitemap: https://opensi.health/sitemap.xml") {
		t.Fatalf("robots = %s", robots)
	}
}

func TestReportIsLimitedPerVisitorAndRefusesOtherSites(t *testing.T) {
	t.Parallel()

	w, now := site(t)

	post := func(ip, origin string) error {
		ex := &httpx.Exchange{Method: "POST", IP: ip, Host: "opensi.health"}
		ctx := httpx.With(context.Background(), ex)

		if origin != "" {
			ex.Header.Set("Origin", origin)
		}

		_, err := w.Report(&gofr.Context{Context: ctx, Request: request{}}, "cursor")

		return err
	}

	id := w.Engine.Snapshot().Service("cursor").Def.ID
	before := w.Engine.Crowd().View(id, now).LastHour

	if err := post("198.51.100.7", "https://opensi.health"); err != nil {
		t.Fatalf("a first report: %v", err)
	}

	var he httpx.Error
	if err := post("198.51.100.7", "https://opensi.health"); !errors.As(err, &he) || he.Code != 429 {
		t.Fatalf("2nd report from one visitor: %v, want 429", err)
	}

	if err := post("198.51.100.8", "https://evil.example"); !errors.As(err, &he) || he.Code != 403 {
		t.Fatalf("cross-site report: %v, want 403", err)
	}

	if err := post("198.51.100.8", ""); err != nil {
		t.Fatalf("another visitor: %v", err)
	}

	if got := w.Engine.Crowd().View(id, now).LastHour - before; got != 2 {
		t.Fatalf("counted %d reports, want 2: one from each visitor", got)
	}
}

func TestIngestNeedsAValidSignature(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	w.IngestSecret = "s3cret"

	m := w.Config.Get().Catalog.Service("openai").Monitors[1]
	body, _ := json.Marshal(sched.Batch{Results: []sched.Wire{
		sched.ToWire(probe.Result{MonitorID: m.ID, At: now, Region: "fra", Class: probe.OK, TTFT: 200 * time.Millisecond}),
		{MonitorID: 1, At: now, Region: "fra"}, // a monitor this instance does not know
	}})

	send := func(secret string, ts time.Time) (string, int) {
		ex := &httpx.Exchange{Method: "POST", Body: body}
		ctx := httpx.With(context.Background(), ex)
		stamp := jsonNumber(uint64(ts.Unix()))
		ex.Header.Set(sched.HeaderTimestamp, stamp)
		ex.Header.Set(sched.HeaderSignature, sched.Sign(secret, ts.Unix(), body))

		out, err := w.ingest(&gofr.Context{Context: ctx, Request: request{}})

		var he httpx.Error
		if errors.As(err, &he) {
			return "", he.Code
		}

		b, _ := json.Marshal(out)

		return string(b), 200
	}

	if _, code := send("wrong", now); code != 401 {
		t.Fatalf("wrong secret: %d, want 401", code)
	}

	if _, code := send("s3cret", now.Add(-10*time.Minute)); code != 401 {
		t.Fatalf("stale timestamp: %d, want 401", code)
	}

	out, code := send("s3cret", now)
	if code != 200 || out != `{"accepted":1,"dropped":1}` {
		t.Fatalf("valid ingest: %d %s", code, out)
	}

	w.IngestSecret = ""

	if _, code := send("", now); code != 401 {
		t.Fatalf("no secret configured must refuse everything: %d", code)
	}
}

func TestAnswer(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	v := *w.Engine.Snapshot().Service("chatgpt")

	if v.Def.Slug != "openai" || v.Def.ShortName() != "OpenAI API" {
		t.Fatalf("the fixture's chatgpt is not a name of the OpenAI API: %+v", v.Def)
	}

	for st, want := range map[string]string{
		"operational": "No, %s is working", "degraded": "Partly: %s is degraded",
		"partial-outage": "Partly: %s has a partial outage", "major-outage": "Yes, %s is down",
		"no-data": "We couldn’t read OpenAI’s status page",
	} {
		// Our own word: enough calls of ours, each of which succeeded.
		v.Status, v.Measured, v.Official = statusOf(st), statusOf(st), statusOf(st)
		v.Source, v.HasUptime, v.Uptime24h = engine.SourceMeasured, true, 1

		// Under its own name the service takes its article; under the
		// name of a named alias the same status is said of the alias.
		if got, own := Answer(&v, false), strings.ReplaceAll(want, "%s", "the OpenAI API"); got != own {
			t.Errorf("%s: %q, want %q", st, got, own)
		}

		if got, named := answerFor(&v, "ChatGPT", false), strings.ReplaceAll(want, "%s", "ChatGPT"); got != named {
			t.Errorf("%s under a named alias: %q, want %q", st, got, named)
		}
	}

	// When our own monitoring is late we do not blame the provider.
	v.Status = statusOf("major-outage")
	if got := Answer(&v, true); got != "We can’t tell right now" {
		t.Errorf("monitoring degraded: %q", got)
	}
}

func TestSignedInVisitorsBypassTheSharedCacheAndPaidPlansSeeNoAds(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.AdsProvider, w.AdsID, w.SessionCookie = "example", "slot-1", "opensi_session"
	w.Viewer = func(ctx *gofr.Context) Viewer {
		switch httpx.From(ctx).Cookie("opensi_session") {
		case "paid":
			return Viewer{SignedIn: true, NoAds: true}
		case "free":
			return Viewer{SignedIn: true}
		}

		return Viewer{}
	}

	get := func(cookie string) (string, *httpx.Exchange) {
		ex := &httpx.Exchange{Method: "GET"}
		ctx := httpx.With(context.Background(), ex)

		if cookie != "" {
			ex.Header.Set("Cookie", "opensi_session="+cookie)
		}

		out, err := w.status(&gofr.Context{Context: ctx, Request: request{map[string]string{"slug": "openai"}}})
		if err != nil {
			t.Fatal(err)
		}

		b, _ := json.Marshal(out)

		var f struct{ Content []byte }
		_ = json.Unmarshal(b, &f)

		return string(f.Content), ex
	}

	anon, ex := get("")
	if !strings.Contains(anon, `aria-label="Sponsored"`) || !strings.Contains(anon, ">Sign in<") || ex.ResponseHeader("Cache-Control") != "public, max-age=15" {
		t.Fatalf("anonymous page: ads=%v cache=%q", strings.Contains(anon, "Sponsored"), ex.ResponseHeader("Cache-Control"))
	}

	paid, ex := get("paid")
	if strings.Contains(paid, `aria-label="Sponsored"`) || !strings.Contains(paid, "Your alerts") || ex.ResponseHeader("Cache-Control") != "private, no-store" {
		t.Fatalf("paid page: ads=%v cache=%q", strings.Contains(paid, "Sponsored"), ex.ResponseHeader("Cache-Control"))
	}

	free, _ := get("free")
	if !strings.Contains(free, `aria-label="Sponsored"`) {
		t.Fatal("a signed-in free visitor still sees the sponsor slot")
	}

	// The paid visitor's page must not have been cached for everyone else.
	again, _ := get("")
	if !strings.Contains(again, `aria-label="Sponsored"`) || strings.Contains(again, "Your alerts") {
		t.Fatal("a signed-in page leaked into the shared cache")
	}

	// A stale or forged cookie is just an anonymous visitor.
	stale, ex := get("garbage")
	if !strings.Contains(stale, ">Sign in<") || ex.ResponseHeader("Cache-Control") != "public, max-age=15" {
		t.Fatal("an invalid session cookie must fall back to the shared page")
	}
}

// Drift is linked only once a model has a score. With nothing connected the
// entry points to alerts and pricing stay, as "coming soon"
// (TestEntryPointsAreLiveOrComingSoon). The link to a sign-in that cannot
// complete is left out, and the weekly email that is not sent says so.
func TestEntryPointsWithNothingBehindThemAreHidden(t *testing.T) {
	t.Parallel()

	w, now := callingSite(t)
	w.Caps = nil
	w.Engine.SetDrift(nil)
	w.Engine.Build(now)

	home, code, _ := call(t, w.home, nil, "")
	if code != 200 {
		t.Fatalf("home = %d", code)
	}

	for _, gone := range []string{`href="/drift"`, "Quality drift", ">—<", "We notice first", "What is quality drift?", "Yes. Pro and Team plans", "Not monitored", "yet.", ">Sign in<", `id="weekly"`, `id="pricing"`} {
		if strings.Contains(home, gone) {
			t.Errorf("home still shows %q", gone)
		}
	}

	for _, kept := range []string{`href="/tools"`, `href="/incidents"`, `<a class="btn" data-alerts href="/waitlist?feature=alerts">Alerts waitlist</a>`, `href="/pricing"`, `<a href="/waitlist?feature=weekly_email">Weekly email (coming soon)</a>`} {
		if !strings.Contains(home, kept) {
			t.Errorf("home lost %q", kept)
		}
	}

	paths := w.SitemapPaths(w.Engine.Snapshot().Public())
	for _, p := range paths {
		if p == "/drift" {
			t.Errorf("sitemap lists %s", p)
		}
	}
}

func TestRangeTabsOfferOnlyRangesWithAChart(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	line := []engine.Pt{{P95: 1}, {P95: 2}}

	rng, tabs := w.rangeTabs("7d", "/status/x", map[string][]engine.Pt{engine.Range24h: line})
	if rng != engine.Range24h || tabs != nil {
		t.Errorf("one range: picked %q with %d tabs, want 24h and no tabs", rng, len(tabs))
	}

	rng, tabs = w.rangeTabs("7d", "/status/x", map[string][]engine.Pt{engine.Range24h: line, engine.Range7d: line, engine.Range30d: line[:1]})
	if rng != engine.Range7d || len(tabs) != 2 {
		t.Errorf("two ranges: picked %q with %d tabs, want 7d and 2 tabs", rng, len(tabs))
	}

	if rng, tabs = w.rangeTabs("", "/status/x", nil); rng != engine.Range24h || tabs != nil {
		t.Errorf("no data: picked %q with %d tabs", rng, len(tabs))
	}
}

func TestKnownDaysTrimsTheStripToTheHistoryThereIs(t *testing.T) {
	t.Parallel()

	strip := func(known int) []engine.Day {
		days := make([]engine.Day, 90)
		for i := range days {
			days[i].Status = status.NoData
			if i >= 90-known {
				days[i].Status = status.Operational
			}
		}

		return days
	}

	// One correct day is enough to show; ninety are not required.
	for known, want := range map[int]int{0: 0, 1: 1, 2: 2, 30: 30, 90: 90} {
		if got := len(KnownDays(strip(known))); got != want {
			t.Errorf("%d days of history: strip shows %d bars, want %d", known, got, want)
		}
	}

	// A gap inside the history stays: only the leading blank is trimmed.
	gap := strip(10)
	gap[85].Status = status.NoData

	if got := len(KnownDays(gap)); got != 10 {
		t.Errorf("history with a gap shows %d bars, want 10", got)
	}

	if DaySpan(1) != "1 day" || DaySpan(37) != "37 days" {
		t.Error("the span must be worded for one day and for many")
	}

	if TipSide(0, 1) != "tip-l" || TipSide(4, 5) != "tip-l" || TipSide(0, 90) != "tip-l" || TipSide(89, 90) != "tip-r" || TipSide(45, 90) != "" {
		t.Error("tooltips at the edges must open inwards")
	}
}

func TestTheGridShowsOnlyProvidersWithFigures(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	home, _, _ := call(t, w.fastest, nil, "")

	grid := home[strings.Index(home, "Measured by us right now"):]
	grid = grid[:strings.Index(grid, "</section>")]

	cards := strings.Count(grid, `href="/status/`)
	if cards == 0 {
		t.Fatal("the grid is empty")
	}

	// Every card carries at least one figure; none is a bare status.
	if figures := strings.Count(grid, "Uptime · 24 h") + strings.Count(grid, "p95 first token"); figures < cards {
		t.Errorf("%d cards but only %d figures: some card is empty", cards, figures)
	}

	if strings.Contains(grid, "From the official status page") {
		t.Error("a provider known only through its official page has a card while it is operational")
	}
}

func TestFailTextSaysWhatHappened(t *testing.T) {
	t.Parallel()

	cases := map[string]engine.Failure{
		"No answer within 30.0 s":                  {Class: probe.Timeout, Took: 30 * time.Second},
		"Could not connect (gave up after 16.4 s)": {Class: probe.Network, Took: 16400 * time.Millisecond},
		"Could not connect (refused at once)":      {Class: probe.Network, Took: 12 * time.Millisecond},
		"Could not connect (gave up after 0.1 s)":  {Class: probe.Network, Took: 90 * time.Millisecond},
		"Server error, HTTP 503":                   {Class: probe.ServerError, HTTP: 503},
		"Unexpected reply, HTTP 404":               {Class: probe.BadResponse, HTTP: 404},
		"Answered, but not with what we asked for": {Class: probe.BadResponse, HTTP: 200},
	}

	for want, f := range cases {
		if got := FailText(f); got != want {
			t.Errorf("FailText(%+v) = %q, want %q", f, got, want)
		}
	}
}

func TestTheGridIsSplitByHowProvidersWereMeasured(t *testing.T) {
	t.Parallel()

	svc := func(slug, name string, cat catalog.Category, via string) *engine.Service {
		return &engine.Service{Def: &catalog.Service{Slug: slug, Name: name, Category: cat}, MeasuredVia: via}
	}

	openai := svc("openai", "OpenAI", catalog.CatLLM, "OpenRouter")
	mistral := svc("mistral", "Mistral", catalog.CatLLM, "OpenRouter")
	router := svc("openrouter", "OpenRouter", catalog.CatGateway, "")
	groq := svc("groq", "Groq", catalog.CatLLM, "")

	// One gateway: its section, the gateway first, no switcher; the directly
	// measured provider is kept apart.
	route, tabs, direct := routes([]*engine.Service{openai, router, groq, mistral}, "")
	if route == nil || route.Name != "OpenRouter" || len(route.Items) != 3 || route.Items[0] != router {
		t.Fatalf("route = %+v, want OpenRouter leading its two providers", route)
	}

	if tabs != nil {
		t.Errorf("one gateway got %d tabs", len(tabs))
	}

	if len(direct) != 1 || direct[0] != groq {
		t.Errorf("direct = %+v, want Groq alone", direct)
	}

	// A second gateway brings the switcher; ?via= picks the section.
	cohere := svc("cohere", "Cohere", catalog.CatLLM, "Vercel AI Gateway")
	vercel := svc("vercel-ai-gateway", "Vercel AI Gateway", catalog.CatGateway, "")

	route, tabs, _ = routes([]*engine.Service{openai, router, cohere, vercel}, "vercel-ai-gateway")
	if route.Name != "Vercel AI Gateway" || len(route.Items) != 2 || route.Items[0] != vercel {
		t.Errorf("picked route = %+v, want Vercel leading Cohere", route)
	}

	if len(tabs) != 2 || tabs[0].On || !tabs[1].On || tabs[1].URL != "/fastest-llm-api?via=vercel-ai-gateway" {
		t.Errorf("tabs = %+v", tabs)
	}

	// Nothing through a gateway: no section at all.
	if route, _, direct = routes([]*engine.Service{groq}, ""); route != nil || len(direct) != 1 {
		t.Errorf("direct only: route = %+v, direct = %d", route, len(direct))
	}
}

// matureDrift gives the fixture a drift leaderboard that is put forward:
// driftModels models with driftWeeks weeks of runs each.
func matureDrift(t *testing.T, w *Web, now time.Time) {
	t.Helper()

	scores := map[uint32]engine.DriftScore{}

	for _, v := range w.Engine.Snapshot().Services {
		for _, m := range v.Models {
			if m.Via == "" && m.Present() && !v.Def.HideComparisons && len(scores) < driftModels {
				scores[m.Monitor.ID] = engine.DriftScore{Score: 88.4, Avg14: 92.5, Delta: -4.1, Trend: []float64{92, 93, 92.5, 88.4},
					At: now, First: now.Add(-(driftWeeks*7 + 1) * 24 * time.Hour)}
			}
		}
	}

	w.Engine.SetDrift(scores)
	w.Engine.Build(now)

	if !driftReady(w.Engine.Snapshot()) {
		t.Fatalf("the fixture has %d models to give drift to, want %d", len(scores), driftModels)
	}

	w.mu.Lock()
	w.cache = map[string]cached{}
	w.mu.Unlock()
}

// One model's drift, or a few days of it, is not put forward: the home page
// has no drift section and the sitemap no /drift.
func TestYoungDriftIsNotPutForward(t *testing.T) {
	t.Parallel()

	w, now := site(t)

	if driftReady(w.Engine.Snapshot()) || strings.Contains(do(t, w.home, in{}).body, `href="/drift"`) {
		t.Fatal("the fixture's one model of drift is put forward")
	}

	matureDrift(t, w, now)

	if !strings.Contains(do(t, w.home, in{}).body, `href="/drift"`) {
		t.Fatal("a mature leaderboard is not in the menu")
	}
}

// Every account page has a meta description, and sign-in names the Terms and
// the Privacy policy.
func TestAccountPagesAreDescribed(t *testing.T) {
	t.Parallel()

	for name := range pageNames {
		if pageDescs[name] == "" {
			t.Errorf("%s has no meta description", name)
		}
	}

	page, err := os.ReadFile("../../web/templates/app_signin.html")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(page), `href="/terms"`) || !strings.Contains(string(page), `href="/privacy"`) {
		t.Error("the sign-in page does not link the Terms and the Privacy policy")
	}
}

// A range someone chose without scripts opens the part that its chart is in.
func TestAChosenRangeOpensItsPart(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	const shut = `<section id="ttft" class="fold"><details><summary>`

	get := func(rng string) string {
		return do(t, w.status, in{path: map[string]string{"slug": "openai"}, query: map[string]string{"range": rng}}).body
	}

	if !strings.Contains(get(""), shut) {
		t.Error("the latency part is open before anyone asks for it")
	}

	if body := get("7d"); strings.Contains(body, shut) || !strings.Contains(body, `<section id="ttft" class="fold"><details open>`) {
		t.Error("the latency part stays shut after a range is chosen")
	}
}
