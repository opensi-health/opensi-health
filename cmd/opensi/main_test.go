package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/testutil"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/api"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/sim"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/web"
)

// e2eNow is the clock of the end-to-end fixture.
var e2eNow = time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)

func e2eHolder(t *testing.T) *config.Holder {
	t.Helper()

	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	return holder
}

func TestSecurityHeaders(t *testing.T) {
	policy := func(embed bool) string {
		if embed {
			return "frame-ancestors *"
		}

		return "frame-ancestors 'none'"
	}

	tests := []struct {
		name      string
		baseURL   string
		path      string
		wantFrame string // X-Frame-Options
		wantCSP   string
		wantHSTS  string
	}{
		{"a page over https", "https://opensi.health", "/status/openai", "DENY", "frame-ancestors 'none'", "max-age=31536000"},
		{"the API over https", "https://opensi.health", "/api/v1/status", "DENY", "frame-ancestors 'none'", "max-age=31536000"},
		{"the widget may be framed", "https://opensi.health", "/embed/openai", "", "frame-ancestors *", "max-age=31536000"},
		{"a path that only starts like the widget's", "https://opensi.health", "/embedded", "DENY", "frame-ancestors 'none'", "max-age=31536000"},
		{"BASE_URL in upper case", "HTTPS://OpenSI.Health", "/", "DENY", "frame-ancestors 'none'", "max-age=31536000"},
		// Plain http: telling a browser to insist on https would lock a local
		// or private instance out for a year.
		{"plain http", "http://localhost:8000", "/", "DENY", "frame-ancestors 'none'", ""},
		{"plain http, the widget", "http://localhost:8000", "/embed/openai", "", "frame-ancestors *", ""},
		{"no BASE_URL", "", "/", "DENY", "frame-ancestors 'none'", ""},
		{"a BASE_URL that only mentions https", "http://https.example", "/", "DENY", "frame-ancestors 'none'", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			called := false

			securityHeaders(tc.baseURL, policy)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).
				ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))

			h := rec.Header()

			if !called {
				t.Fatal("the request did not reach the handler")
			}

			if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "strict-origin-when-cross-origin" {
				t.Errorf("nosniff %q, referrer %q", h.Get("X-Content-Type-Options"), h.Get("Referrer-Policy"))
			}

			if got := h.Get("X-Frame-Options"); got != tc.wantFrame {
				t.Errorf("X-Frame-Options = %q, want %q", got, tc.wantFrame)
			}

			if got := h.Get("Content-Security-Policy"); got != tc.wantCSP {
				t.Errorf("Content-Security-Policy = %q, want %q", got, tc.wantCSP)
			}

			if got := h.Get("Strict-Transport-Security"); got != tc.wantHSTS {
				t.Errorf("Strict-Transport-Security = %q, want %q", got, tc.wantHSTS)
			}
		})
	}
}

// GoFr starts the cron ticker inside AddCronJob (NewCron, cron.go), long
// before Run executes the OnStart hook that reads history and calls MarkRun.
// A minute boundary in that gap must not dispatch.
func TestDispatchWaitsForBoot(t *testing.T) {
	holder := e2eHolder(t)
	c := holder.Get().Catalog

	gen := &sim.Sim{Catalog: func() *catalog.Catalog { return c }, Getenv: func(string) string { return "" }}

	// Checks are planned, then abandoned: the context is already cancelled.
	root, cancel := context.WithCancel(context.Background())
	cancel()

	newScheduler := func() *sched.Scheduler {
		return sched.New(sched.Options{
			Config: holder, Sim: gen, Region: "bom", Now: func() time.Time { return e2eNow },
			Sleep: func(context.Context, time.Duration) {}, Sink: func(probe.Result) {},
		})
	}

	var all []uint32
	for _, m := range c.Monitors {
		all = append(all, m.ID)
	}

	// What boot is protecting against: a scheduler that has never run
	// anything starts every monitor in its first minute.
	cold := newScheduler()
	everything := cold.Dispatch(root)
	cold.Wait()

	if everything != len(c.Monitors) {
		t.Fatalf("a cold scheduler started %d of %d monitors; the fixture should cover them all", everything, len(c.Monitors))
	}

	// And MarkRun afterwards changes nothing: the monitors are already marked.
	cold.MarkRun(all, e2eNow.Add(-time.Minute))

	var (
		ready atomic.Bool
		sc    = newScheduler()
		job   = dispatch(&ready, sc, root)
	)

	// The cron fires while boot is still reading MySQL.
	for range 3 {
		job(&gofr.Context{})
	}

	sc.Wait()

	if !sc.Heartbeat().IsZero() || sc.LastDispatched() != 0 {
		t.Fatalf("a dispatch ran before boot finished: %d checks started, heartbeat %s", sc.LastDispatched(), sc.Heartbeat())
	}

	// Boot ends: the monitors seen in the last half hour are marked, then the
	// job is let through.
	sc.MarkRun(all, e2eNow.Add(-time.Minute))
	ready.Store(true)

	job(&gofr.Context{})
	sc.Wait()

	if sc.Heartbeat().IsZero() {
		t.Fatal("the job does not dispatch after boot")
	}

	if got := sc.LastDispatched(); got >= everything {
		t.Fatalf("the first dispatch after boot started %d checks, as many as a cold start (%d): MarkRun came too late", got, everything)
	}
}

// --- the whole site over HTTP ------------------------------------------------

type e2e struct {
	base string
	site *web.Web
	eng  *engine.Engine
	cat  *catalog.Catalog
	http *http.Client
}

// startSite runs the pages and the API on a real GoFr server, wired the way
// serve wires them, on a free local port. There is no database and nothing
// leaves the machine.
func startSite(t *testing.T) *e2e {
	t.Helper()

	holder := e2eHolder(t)
	b := holder.Get()
	start := e2eNow.Add(-2 * time.Hour)

	gen := &sim.Sim{
		Catalog: func() *catalog.Catalog { return b.Catalog }, Getenv: func(string) string { return "" },
		Force: "anthropic", ForceFrom: e2eNow.Add(-70 * time.Minute),
	}
	adaptive := sched.NewAdaptive()

	eng := engine.New(engine.Options{
		Config: holder, Region: "bom", Simulated: func(*catalog.Monitor) bool { return true },
		Heartbeat: func() time.Time { return e2eNow },
		OnTrigger: func(svc uint32, name string, at time.Time) { adaptive.Trigger(svc, name, at, b.Cost.Adaptive) },
	})

	ran := map[uint32]bool{}

	var fed []probe.Result

	for ts := start; ts.Before(e2eNow); ts = ts.Add(time.Minute) {
		for _, m := range b.Catalog.Monitors {
			every, ok := sched.Interval(m, b, sched.GuardNormal, adaptive.Active(m.ServiceID, ts, b.Cost.Adaptive))
			if !ok {
				continue
			}

			for _, off := range sched.Offsets(m.ID, every, ts.Unix()/60, !ran[m.ID]) {
				r := gen.Probe(m, ts.Add(off), "bom")
				eng.Ingest(r)
				fed = append(fed, r)
				ran[m.ID] = true
			}
		}

		eng.Step(ts.Add(59 * time.Second))
	}

	// Each rollup of this short run stands for ten times its calls, so that a
	// figure has enough of them (MinFigureCalls) and every share is as it was.
	for _, r := range store.MinuteRollups(fed) {
		r.Bucket.N, r.Bucket.OK = 10*r.Bucket.N, 10*r.Bucket.OK
		eng.History().AddMinute(r.Monitor, r.Bucket)
	}

	eng.SetDrift(map[uint32]engine.DriftScore{b.Catalog.Service("openai").Monitors[2].ID: {Score: 88.4, Avg14: 92.5, Delta: -4.1, Trend: []float64{92, 93, 88.4}, At: e2eNow}})
	eng.Build(e2eNow)

	now := func() time.Time { return e2eNow }
	s := settings{baseURL: "https://opensi.health", ingestSecret: "s3cret"}

	site, err := web.New(web.Deps{
		Engine: eng, Config: holder, Files: opensi.WebFS, BaseURL: s.baseURL, Region: "bom", Now: now,
		Reports: web.NewReports(), Caps: everythingLive, IngestSecret: s.ingestSecret, SessionCookie: "opensi_session",
		Viewer: func(ctx *gofr.Context) web.Viewer {
			switch httpx.From(ctx).Cookie("opensi_session") {
			case "admin":
				return web.Viewer{SignedIn: true, Admin: true, CSRF: "tok"}
			case "user":
				return web.Viewer{SignedIn: true, CSRF: "tok"}
			}

			return web.Viewer{}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ports := testutil.NewServerConfigs(t)

	t.Setenv("GOFR_TELEMETRY", "false")
	t.Setenv("LOG_LEVEL", "FATAL")

	app := gofr.New()

	harden(app, s, site, nil, nil)
	site.Register(app)

	api.New(api.Deps{
		Engine: eng, Store: &store.Store{}, Now: now, BaseURL: s.baseURL,
		Authorize: func(_ *gofr.Context, key string) (api.Access, error) {
			switch key {
			case "good":
				return api.Access{TeamID: 1, History: 24 * time.Hour}, nil
			case "spent":
				return api.Access{}, httpx.TooMany("monthly API quota used up")
			}

			return api.Access{}, httpx.Unauthorized("that API key is not valid")
		},
		Report: func(ctx *gofr.Context, slug string) error {
			_, err := site.Report(ctx, slug)

			return err
		},
	}).Register(app)

	site.RegisterNotFound(app)

	done := make(chan struct{})

	go func() {
		defer close(done)

		app.Run()
	}()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		_ = app.Shutdown(ctx)

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the server did not stop")
		}
	})

	e := &e2e{
		base: fmt.Sprintf("http://localhost:%d", ports.HTTPPort), site: site, eng: eng, cat: b.Catalog,
		http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}

	for i := 0; ; i++ {
		resp, err := e.http.Get(e.base + "/.well-known/alive")
		if err == nil {
			_ = resp.Body.Close()

			break
		}

		if i == 100 {
			t.Fatalf("the server did not start: %v", err)
		}

		time.Sleep(50 * time.Millisecond)
	}

	return e
}

type reply struct {
	code   int
	header http.Header
	body   string
}

func (e *e2e) do(t *testing.T, method, path string, header map[string]string, body io.Reader) reply {
	t.Helper()

	req, err := http.NewRequest(method, e.base+path, body)
	if err != nil {
		t.Fatal(err)
	}

	for k, v := range header {
		req.Header.Set(k, v)
	}

	resp, err := e.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	b, _ := io.ReadAll(resp.Body)

	return reply{resp.StatusCode, resp.Header, string(b)}
}

func (e *e2e) get(t *testing.T, path string) reply { return e.do(t, "GET", path, nil, nil) }

func TestTheSiteOverHTTP(t *testing.T) {
	e := startSite(t)
	snap := e.eng.Snapshot().Public()

	var incID uint64

	for _, inc := range snap.Incidents {
		if inc.Service == "anthropic" {
			incID = inc.ID
		}
	}

	if incID == 0 {
		t.Fatal("the fixture opened no incident")
	}

	model := snap.Service("openai").Models[0].Slug

	var dashed string

	for _, v := range snap.Services {
		if strings.Contains(v.Def.Slug, "-") && !v.Def.HideComparisons && v.Def.Slug != "openai" {
			dashed = v.Def.Slug

			break
		}
	}

	if dashed == "" {
		t.Fatal("no service with a dash in its slug")
	}

	// A slug that names a product the official page leaves out is not the
	// badge's label.
	badgeLabel := dashed
	if v := snap.Service(dashed); v.Def.Unseen(dashed) != nil {
		badgeLabel = strings.ToLower(v.Def.Name)
	}

	page, app := e.site.CSP(false), e.site.CSP(true)

	t.Run("every route answers, with the security headers", func(t *testing.T) {
		tests := []struct {
			path string
			code int
			ct   string
			has  string
		}{
			{"/", 200, "text/html", "See which AI services are down"},
			{"/status/openai", 200, "text/html", "<h1"},
			{"/status/" + dashed, 200, "text/html", "<h1"},
			{"/status/openai/" + model, 200, "text/html", "<h1"},
			{"/is-openai-down", 200, "text/html", "down right now?"},
			// The slug sits between two literals; an alias with a dash in it
			// must still come out whole.
			{"/is-chat-gpt-down", 200, "text/html", "Is the OpenAI API down right now?"},
			// A named alias is a page under its own name.
			{"/is-chatgpt-down", 200, "text/html", "Is ChatGPT down right now?"},
			{"/status/chatgpt", 200, "text/html", "OpenAI status"},
			{"/is-" + dashed + "-down", 200, "text/html", "down right now?"},
			{"/tools", 200, "text/html", "Every Super Intelligence service"},
			{"/tools/gateway", 200, "text/html", "Gateways"},
			{"/incidents", 200, "text/html", "Incidents we recorded"},
			{"/incidents/" + strconv.FormatUint(incID, 10), 200, "text/html", "Timeline"},
			{"/compare/openai-vs-anthropic", 200, "text/html", "OpenAI vs Anthropic"},
			{"/compare/" + dashed + "-vs-openai", 200, "text/html", "vs OpenAI"},
			{"/compare/openai-vs-" + dashed, 200, "text/html", "OpenAI vs"},
			{"/fastest-llm-api", 200, "text/html", "Fastest LLM API"},
			{"/drift", 200, "text/html", "88.4"},
			{"/reports/2026-10", 200, "text/html", "October 2026"},
			// The file's route is before the page's, whose {month} takes a dot.
			{"/reports/2026-10.csv", 200, "text/csv", "service,title,start,end"},
			{"/methodology", 200, "text/html", "Three signals"},
			{"/pricing", 200, "text/html", "<h1"},
			{"/about", 200, "text/html", "<h1"},
			{"/privacy", 200, "text/html", "<h1"},
			{"/terms", 200, "text/html", "<h1"},
			{"/docs/api", 200, "text/html", "X-API-Key"},
			// A literal dot after the parameter.
			{"/badge/openai.svg", 200, "image/svg+xml", "<svg"},
			{"/badge/" + dashed + ".svg", 200, "image/svg+xml", badgeLabel},
			{"/og/openai.png", 200, "image/png", "PNG"},
			{"/og/site.png", 200, "image/png", "PNG"},
			{"/sitemap.xml", 200, "application/xml", "<urlset"},
			{"/robots.txt", 200, "text/plain", "User-agent"},
			{"/rss/incidents.xml", 200, "application/rss+xml", "<rss"},
			{"/static/app.css", 200, "text/css", "{"},
			{"/static/fonts/outfit.woff2", 200, "font/woff2", ""},
			{"/api/v1/openapi.json", 200, "application/json", `"openapi":"3.0.3"`},
			{"/api/v1/status", 200, "application/json", `"services"`},

			{"/status/nope", 404, "text/html", "That page isn’t here"},
			{"/status/openai/nope", 404, "text/html", "That page isn’t here"},
			{"/is-nope-down", 404, "text/html", "That page isn’t here"},
			{"/tools/robots", 404, "text/html", "That page isn’t here"},
			{"/incidents/42", 404, "text/html", "That page isn’t here"},
			{"/incidents/abc", 404, "text/html", "That page isn’t here"},
			{"/compare/openai-vs-openai", 404, "text/html", "That page isn’t here"},
			{"/compare/openai-vs-nope", 404, "text/html", "That page isn’t here"},
			{"/reports/2026-13", 404, "text/html", "That page isn’t here"},
			{"/reports/2027-01", 404, "text/html", "That page isn’t here"},
			{"/reports/2027-01.csv", 404, "text/html", "That page isn’t here"},
			{"/badge/nope.svg", 404, "application/json", "unknown service"},
			{"/og/nope.png", 404, "application/json", "unknown service"},
			{"/static/nope.css", 404, "application/json", "no such file"},
			{"/static/../templates/layout.html", 404, "", ""},
			{"/admin", 302, "", ""},
		}

		for _, tc := range tests {
			r := e.get(t, tc.path)

			if r.code != tc.code || !strings.HasPrefix(r.header.Get("Content-Type"), tc.ct) || !strings.Contains(untied(r.body), tc.has) {
				t.Errorf("%s: %d %s, want %d %s containing %q; body %.120q", tc.path, r.code, r.header.Get("Content-Type"), tc.code, tc.ct, tc.has, r.body)
			}

			for _, s := range []string{"goroutine ", "runtime error", ".go:", "<no value>", "template:"} {
				if strings.Contains(r.body, s) {
					t.Errorf("%s shows %q", tc.path, s)
				}
			}

			if r.header.Get("X-Content-Type-Options") != "nosniff" || r.header.Get("Strict-Transport-Security") != "max-age=31536000" ||
				r.header.Get("X-Frame-Options") != "DENY" || r.header.Get("Content-Security-Policy") != page {
				t.Errorf("%s: nosniff %q, HSTS %q, X-Frame-Options %q, CSP %q", tc.path, r.header.Get("X-Content-Type-Options"),
					r.header.Get("Strict-Transport-Security"), r.header.Get("X-Frame-Options"), r.header.Get("Content-Security-Policy"))
			}
		}
	})

	t.Run("www is sent to the site's own address, path and query kept (I35)", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, e.base+"/status/cursor?days=30", nil)
		if err != nil {
			t.Fatal(err)
		}

		req.Host = "www.opensi.health"

		resp, err := e.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()

		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "https://opensi.health/status/cursor?days=30" {
			t.Errorf("www: %d %q, want 301 to https://opensi.health/status/cursor?days=30", resp.StatusCode, resp.Header.Get("Location"))
		}
	})

	t.Run("the widget is the one thing that may be framed, cached or not", func(t *testing.T) {
		for _, want := range []string{"miss", "hit"} {
			r := e.get(t, "/embed/openai")

			if r.code != 200 || r.header.Get("X-Cache") != want {
				t.Fatalf("embed: %d, X-Cache %q, want %s", r.code, r.header.Get("X-Cache"), want)
			}

			if r.header.Get("X-Frame-Options") != "" || r.header.Get("Content-Security-Policy") != app || !strings.Contains(app, "frame-ancestors *") {
				t.Errorf("embed (%s): X-Frame-Options %q, CSP %q", want, r.header.Get("X-Frame-Options"), r.header.Get("Content-Security-Policy"))
			}

			if got := r.header.Values("Content-Security-Policy"); len(got) != 1 {
				t.Errorf("embed (%s): %d Content-Security-Policy headers; a browser applies every one of them", want, len(got))
			}
		}

		// A missing widget is not frameable by accident either way, and says so
		// as a page.
		if r := e.get(t, "/embed/nope"); r.code != 404 || r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("embed of an unknown service: %d, Cache-Control %q", r.code, r.header.Get("Cache-Control"))
		}
	})

	t.Run("cache headers are where they belong", func(t *testing.T) {
		for path, want := range map[string]string{
			"/status/openai": "public, max-age=15", "/status/nope": "no-store", "/sitemap.xml": "public, max-age=600",
			"/badge/openai.svg": "public, max-age=60", "/static/app.css": "public, max-age=3600",
			"/static/app.css?v=not-the-hash": "public, max-age=3600", "/static/fonts/outfit.woff2": "public, max-age=31536000, immutable",
			"/api/v1/status": "public, max-age=15", "/api/v1/openapi.json": "public, max-age=3600",
		} {
			if got := e.get(t, path).header.Get("Cache-Control"); got != want {
				t.Errorf("%s: Cache-Control %q, want %q", path, got, want)
			}
		}

		// A keyed answer belongs to the key's owner: nothing invites a shared
		// cache to keep it.
		r := e.do(t, "GET", "/api/v1/services/openai", map[string]string{"X-API-Key": "good"}, nil)
		if r.code != 200 || strings.Contains(r.header.Get("Cache-Control"), "public") {
			t.Errorf("keyed endpoint: %d, Cache-Control %q", r.code, r.header.Get("Cache-Control"))
		}

		// Signed in: a page of the visitor's own.
		r = e.do(t, "GET", "/status/openai", map[string]string{"Cookie": "opensi_session=user"}, nil)
		if r.code != 200 || r.header.Get("Cache-Control") != "private, no-store" || !strings.Contains(r.body, `name="csrf" value="tok"`) {
			t.Errorf("signed-in page: %d, Cache-Control %q", r.code, r.header.Get("Cache-Control"))
		}

		// /reports goes to the newest month.
		if r := e.get(t, "/reports"); r.code != 302 || r.header.Get("Location") != "/reports/2026-10" {
			t.Errorf("/reports: %d to %q", r.code, r.header.Get("Location"))
		}

		if r := e.get(t, "/tools?q=chatgpt"); r.code != 302 || r.header.Get("Location") != "/status/openai" {
			t.Errorf("/tools?q=chatgpt: %d to %q", r.code, r.header.Get("Location"))
		}
	})

	t.Run("admin", func(t *testing.T) {
		// A signed-out visitor is brought back to the admin page after
		// signing in.
		if r := e.get(t, "/admin"); r.code != 302 || r.header.Get("Location") != "/signin?next=%2Fadmin" {
			t.Errorf("signed out: %d to %q", r.code, r.header.Get("Location"))
		}

		if r := e.do(t, "GET", "/admin", map[string]string{"Cookie": "opensi_session=user"}, nil); r.code != 404 || !strings.Contains(r.body, "That page isn’t here") {
			t.Errorf("not an admin: %d", r.code)
		}

		// The reload button is on /admin/config, one of the three pages of
		// the operators' view.
		r := e.do(t, "GET", "/admin/config", map[string]string{"Cookie": "opensi_session=admin"}, nil)
		if r.code != 200 || r.header.Get("Cache-Control") != "no-store" || !strings.Contains(r.body, `action="/admin/reload"`) {
			t.Errorf("admin: %d, Cache-Control %q", r.code, r.header.Get("Cache-Control"))
		}

		post := func(cookie, csrf string) reply {
			return e.do(t, "POST", "/admin/reload", map[string]string{"Cookie": "opensi_session=" + cookie, "Content-Type": "application/x-www-form-urlencoded"},
				strings.NewReader(url.Values{"csrf": {csrf}}.Encode()))
		}

		if r := post("admin", "wrong"); r.code != 403 {
			t.Errorf("reload with a wrong token: %d, want 403", r.code)
		}

		if r := post("user", "tok"); r.code != 404 {
			t.Errorf("reload by a visitor who is not an admin: %d, want 404", r.code)
		}

		if r := post("", "tok"); r.code != 303 || r.header.Get("Location") != "/signin" {
			t.Errorf("reload signed out: %d to %q", r.code, r.header.Get("Location"))
		}

		if r := post("admin", "tok"); r.code != 303 || r.header.Get("Location") != "/admin/config?reloaded=ok" {
			t.Errorf("reload: %d to %q", r.code, r.header.Get("Location"))
		}
	})

	t.Run("the data API", func(t *testing.T) {
		var status struct {
			Data struct {
				Services []struct {
					Slug string `json:"slug"`
				} `json:"services"`
			} `json:"data"`
		}

		r := e.get(t, "/api/v1/status")
		if err := json.Unmarshal([]byte(r.body), &status); err != nil || len(status.Data.Services) != len(e.cat.Services) {
			t.Fatalf("status lists %d services, the catalog has %d (%v)", len(status.Data.Services), len(e.cat.Services), err)
		}

		if r.header.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("the public endpoint cannot be read from a browser on another origin: %q", r.header.Get("Access-Control-Allow-Origin"))
		}

		// Nothing else may be read by a script on another site: not a page,
		// and not an endpoint that takes a key.
		for _, path := range []string{"/", "/status/openai", "/api/v1/services/openai", "/api/v1/incidents", "/api/v1/openapi.json"} {
			if got := e.get(t, path).header.Get("Access-Control-Allow-Origin"); got != "" {
				t.Errorf("%s answers Access-Control-Allow-Origin %q; only /api/v1/status is open to other origins", path, got)
			}
		}

		// The OpenAPI document is the document, not {"data": document}.
		var doc map[string]any
		if err := json.Unmarshal([]byte(e.get(t, "/api/v1/openapi.json").body), &doc); err != nil || doc["openapi"] != "3.0.3" || doc["data"] != nil {
			t.Fatalf("openapi.json: %v, keys %v", err, doc)
		}

		// Every path it describes is a route, with its parameters filled in.
		fill := strings.NewReplacer("{slug}", "openai", "{id}", strconv.FormatUint(uint64(e.cat.Service("openai").Monitors[2].ID), 10),
			"{monitor_id}", strconv.FormatUint(uint64(e.cat.Service("openai").Monitors[2].ID), 10))

		for path, ops := range doc["paths"].(map[string]any) {
			for method := range ops.(map[string]any) {
				if path == "/monitors/{id}/metrics" || path == "/incidents" {
					continue // these read MySQL, which this fixture does not have
				}

				r := e.do(t, strings.ToUpper(method), "/api/v1"+fill.Replace(path), map[string]string{"X-API-Key": "good"}, nil)
				if r.code != 200 {
					t.Errorf("%s %s, as documented: %d %.200s", method, path, r.code, r.body)
				}
			}
		}

		for _, path := range []string{"/services/openai", "/monitors/1/metrics", "/incidents", "/drift/1"} {
			for key, want := range map[string]int{"": 401, "wrong": 401, "spent": 429} {
				r := e.do(t, "GET", "/api/v1"+path, map[string]string{"X-API-Key": key}, nil)

				var body struct {
					Error struct {
						Message string `json:"message"`
					} `json:"error"`
					Data any `json:"data"`
				}

				// Errors use the shape {"error":{"message":"…"}}, as the docs say.
				if err := json.Unmarshal([]byte(r.body), &body); r.code != want || err != nil || body.Error.Message == "" || body.Data != nil {
					t.Errorf("%s with key %q: %d %s, want %d and an error message", path, key, r.code, r.body, want)
				}
			}
		}

		for path, want := range map[string]int{
			"/services/nope": 404, "/monitors/abc/metrics": 400, "/monitors/7/metrics": 404, "/drift/abc": 400, "/drift/7": 404,
			"/incidents?from=never": 400, "/incidents?service=nope": 404, "/incidents?from=2026-01-01&to=2026-01-02": 403,
		} {
			if r := e.do(t, "GET", "/api/v1"+path, map[string]string{"X-API-Key": "good"}, nil); r.code != want {
				t.Errorf("%s: %d, want %d (%.120s)", path, r.code, want, r.body)
			}
		}

		// Sixty a minute from one address, then 429. The requests above count.
		limited := 0

		for range 70 {
			if e.get(t, "/api/v1/status").code == 429 {
				limited++
			}
		}

		if limited == 0 || limited > 20 {
			t.Errorf("%d of 70 status requests were limited; the limit is 60 a minute", limited)
		}
	})

	t.Run("a problem report through the API shares the page form's limit", func(t *testing.T) {
		id := e.cat.Service("cursor").ID
		before := e.eng.Crowd().View(id, e2eNow).LastHour

		first := e.do(t, "POST", "/api/v1/report/cursor", nil, nil)

		// 200, as the OpenAPI document says: GoFr's own answer to a POST
		// is 201.
		if first.code != 200 || !strings.Contains(first.body, `"counted":true`) {
			t.Fatalf("a report through the API: %d %s", first.code, first.body)
		}

		// One report for each visitor and service in ten minutes.
		if r := e.do(t, "POST", "/api/v1/report/cursor", nil, nil); r.code != 429 {
			t.Errorf("2nd report through the API: %d, want 429", r.code)
		}

		// The page form is the same counter: the visitor is already over.
		r := e.do(t, "POST", "/report/cursor", map[string]string{"HX-Request": "true"}, nil)
		if r.code != 200 || !strings.Contains(r.body, "Already counted") {
			t.Errorf("the page form after an API report: %d %s", r.code, r.body)
		}

		if r := e.do(t, "POST", "/report/cursor", nil, nil); r.code != 429 || !strings.HasPrefix(r.header.Get("Content-Type"), "text/html") {
			t.Errorf("the plain page form after an API report: %d", r.code)
		}

		if got := e.eng.Crowd().View(id, e2eNow).LastHour - before; got != 1 {
			t.Errorf("counted %d reports from one address, want 1", got)
		}

		// Another service has its own allowance, from the form this time.
		// The page of a named alias reports its provider and comes back.
		if r := e.do(t, "POST", "/report/claude", nil, nil); r.code != 303 || r.header.Get("Location") != "/is-claude-down?reported=1" {
			t.Errorf("page form: %d to %q", r.code, r.header.Get("Location"))
		}

		if r := e.get(t, "/is-claude-down?reported=1"); r.code != 200 {
			t.Errorf("the page the form redirects to: %d", r.code)
		}

		// One service, one allowance: the provider's own form is the same counter.
		if r := e.do(t, "POST", "/report/anthropic", nil, nil); r.code != 429 {
			t.Errorf("a second report of one provider, under its own name: %d, want 429", r.code)
		}

		for _, h := range []map[string]string{{"Origin": "https://evil.example"}, {"Sec-Fetch-Site": "cross-site"}} {
			if r := e.do(t, "POST", "/report/openai", h, nil); r.code != 403 {
				t.Errorf("cross-site report %v: %d, want 403", h, r.code)
			}

			if r := e.do(t, "POST", "/api/v1/report/openai", h, nil); r.code != 403 {
				t.Errorf("cross-site report through the API %v: %d, want 403", h, r.code)
			}
		}

		if r := e.do(t, "POST", "/api/v1/report/nope", nil, nil); r.code != 404 {
			t.Errorf("report for an unknown service: %d", r.code)
		}
	})

	t.Run("suggest", func(t *testing.T) {
		form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}

		r := e.do(t, "POST", "/suggest", form, strings.NewReader(url.Values{"name": {"Acme AI"}, "url": {"https://acme.example"}}.Encode()))
		if r.code != 303 || r.header.Get("Location") != "/tools?suggested=1#suggest" {
			t.Errorf("suggest: %d to %q", r.code, r.header.Get("Location"))
		}

		if r := e.do(t, "POST", "/suggest", form, strings.NewReader("name=")); r.code != 400 || !strings.Contains(r.body, "Please give the service a name") {
			t.Errorf("suggest with no name: %d", r.code)
		}

		form["Origin"] = "https://evil.example"

		if r := e.do(t, "POST", "/suggest", form, strings.NewReader("name=Acme")); r.code != 403 {
			t.Errorf("cross-site suggest: %d, want 403", r.code)
		}

		delete(form, "Origin")

		// The body cap: exactly at it the form is read (and refused for its
		// name), one byte over it is not read at all.
		at := "name=" + strings.Repeat("a", httpx.MaxBody-5)

		if r := e.do(t, "POST", "/suggest", form, strings.NewReader(at)); r.code != 400 {
			t.Errorf("a form of exactly MaxBody: %d, want 400 (name too long)", r.code)
		}

		if r := e.do(t, "POST", "/suggest", form, strings.NewReader(at+"a")); r.code != http.StatusRequestEntityTooLarge {
			t.Errorf("a form of MaxBody+1: %d, want 413", r.code)
		}
	})

	t.Run("ingest", func(t *testing.T) {
		m := e.cat.Service("openai").Monitors[2]

		body, _ := json.Marshal(sched.Batch{Results: []sched.Wire{
			sched.ToWire(probe.Result{MonitorID: m.ID, At: e2eNow, Region: "fra", Class: probe.OK, TTFT: 200 * time.Millisecond}),
			{MonitorID: 1, At: e2eNow, Region: "fra"},
			sched.ToWire(probe.Result{MonitorID: m.ID, At: e2eNow.Add(48 * time.Hour), Region: "fra", Class: probe.OK}),
		}})

		send := func(secret string, ts time.Time, body []byte) reply {
			return e.do(t, "POST", "/internal/ingest", map[string]string{
				"Content-Type": "application/json", sched.HeaderTimestamp: strconv.FormatInt(ts.Unix(), 10),
				sched.HeaderSignature: sched.Sign(secret, ts.Unix(), body),
			}, bytes.NewReader(body))
		}

		if r := e.do(t, "POST", "/internal/ingest", nil, bytes.NewReader(body)); r.code != 401 {
			t.Errorf("unsigned: %d, want 401", r.code)
		}

		if r := send("wrong", e2eNow, body); r.code != 401 {
			t.Errorf("wrong secret: %d, want 401", r.code)
		}

		// The raw bytes reach the handler, so the signature can be checked.
		r := send("s3cret", e2eNow, body)
		if r.code != 200 || !strings.Contains(r.body, `"accepted":1`) || !strings.Contains(r.body, `"dropped":2`) {
			t.Fatalf("signed ingest: %d %s", r.code, r.body)
		}

		if r := send("s3cret", e2eNow, body); r.code != 401 {
			t.Errorf("the same request again: %d, want 401", r.code)
		}

		if r := send("s3cret", e2eNow, []byte("{")); r.code != 400 {
			t.Errorf("signed, not JSON: %d, want 400", r.code)
		}

		big := bytes.Repeat([]byte("a"), httpx.MaxBody+1)
		if r := send("s3cret", e2eNow, big); r.code != http.StatusRequestEntityTooLarge {
			t.Errorf("MaxBody+1: %d, want 413", r.code)
		}
	})

	// A URL outside the registered routes carries no internals.
	t.Run("a URL that is not a route", func(t *testing.T) {
		r := e.get(t, "/no/such/page")
		if r.code != 404 || strings.Contains(r.body, ".go:") {
			t.Errorf("unknown URL: %d %s", r.code, r.body)
		}
	})

	// The catch-all sits in front of the routes GoFr adds for itself at
	// start-up, so both halves are checked through the real router: a page
	// that does not exist is the site's 404, while GoFr's own paths and
	// the API keep their own responses.
	t.Run("a path that is not a route gets the 404 page", func(t *testing.T) {
		for _, path := range []string{"/no-such-page", "/no/such/page", "/app/no-such-page", "/status/no-such-provider/x/y", "/tools/llm-api/x", "/favicon.icon", "/no-such-page/"} {
			r := e.get(t, path)
			if r.code != 404 || !strings.HasPrefix(r.header.Get("Content-Type"), "text/html") || !strings.Contains(r.body, "That page isn’t here") {
				t.Errorf("%s: %d %s %.80s", path, r.code, r.header.Get("Content-Type"), r.body)
			}

			if r.header.Get("Content-Security-Policy") != page || r.header.Get("Cache-Control") != "no-store" {
				t.Errorf("%s: policy %q, cache %q", path, r.header.Get("Content-Security-Policy"), r.header.Get("Cache-Control"))
			}
		}

		const bare = `{"error":{"message":"route not registered"}}`

		for _, path := range []string{"/api/v1/no-such", "/api/no-such", "/api"} {
			r := e.get(t, path)
			if r.code != 404 || strings.TrimSpace(r.body) != bare {
				t.Errorf("%s: %d %s, want the API's JSON", path, r.code, r.body)
			}
		}

		// The site's catch-all registers GET for this path. GoFr distinguishes
		// a method mismatch from a path outside the catch-all.
		const wrongMethod = `{"error":{"message":"method not allowed"}}`
		post := e.do(t, "POST", "/no-such-page", nil, nil)
		if post.code != http.StatusMethodNotAllowed || strings.TrimSpace(post.body) != wrongMethod {
			t.Errorf("POST /no-such-page: %d %s", post.code, post.body)
		}
		if allow := post.header.Get("Allow"); allow != "GET, HEAD, OPTIONS" {
			t.Errorf("POST /no-such-page: Allow %q, want GET, HEAD, OPTIONS", allow)
		}

		if r := e.do(t, "POST", "/.well-known/no-such", nil, nil); r.code != http.StatusNotFound || strings.TrimSpace(r.body) != bare {
			t.Errorf("POST /.well-known/no-such: %d %s", r.code, r.body)
		}

		for path, want := range map[string]string{
			"/.well-known/alive": `"status":"UP"`, "/.well-known/health": `"status"`, "/": "services we watch",
			"/tools": "Every Super Intelligence service", "/static/charts.js": "data-chart",
		} {
			if r := e.get(t, path); r.code != 200 || !strings.Contains(untied(r.body), want) {
				t.Errorf("%s: %d %.80s, want 200 with %s", path, r.code, r.body, want)
			}
		}

		// Ours, not the icon GoFr answers with when a site has none.
		icon, err := opensi.WebFS.ReadFile("web/static/favicon.ico")
		if err != nil {
			t.Fatal(err)
		}

		if r := e.get(t, "/favicon.ico"); r.code != 200 || r.header.Get("Content-Type") != "image/x-icon" || r.body != string(icon) {
			t.Errorf("/favicon.ico: %d %s, %d bytes, want our icon", r.code, r.header.Get("Content-Type"), len(r.body))
		}

		if r := e.get(t, "/.well-known/no-such"); strings.Contains(r.body, "That page isn’t here") {
			t.Errorf("/.well-known/no-such is answered by the site: %d", r.code)
		}
	})
}

// The last flush is a cron job that waits for the stop signal: it must flush
// exactly once, when the signal comes, and the copies the cron starts every
// minute after the first must not pile up behind it.
func TestLastFlushWaitsForTheStopSignalAndRunsOnce(t *testing.T) {
	var (
		parked  atomic.Bool
		flushes atomic.Int32
	)

	stopping := make(chan os.Signal, 1)
	job := lastFlush(&parked, stopping, func(*gofr.Context) { flushes.Add(1) })

	first := make(chan struct{})

	go func() {
		job(nil)
		close(first)
	}()

	// Wait until the first run holds the place, then the later ticks return
	// at once without flushing.
	for i := 0; !parked.Load(); i++ {
		if i > 2000 {
			t.Fatal("the first run never parked")
		}

		time.Sleep(time.Millisecond)
	}

	for range 3 {
		done := make(chan struct{})

		go func() {
			job(nil)
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("a later tick waited behind the parked one")
		}
	}

	select {
	case <-first:
		t.Fatal("flushed before any stop signal")
	default:
	}

	if n := flushes.Load(); n != 0 {
		t.Fatalf("%d flushes before the stop signal", n)
	}

	stopping <- syscall.SIGTERM

	select {
	case <-first:
	case <-time.After(2 * time.Second):
		t.Fatal("the stop signal did not release the job")
	}

	if n := flushes.Load(); n != 1 {
		t.Fatalf("%d flushes after the stop signal, want 1", n)
	}
}

// untied reads the non-breaking space that ties "Super Intelligence" together
// in a heading as the space it is.
func untied(body string) string {
	return strings.NewReplacer("&nbsp;", " ", " ", " ").Replace(body)
}

// The minute job that mails starts before boot has read history. A mail built
// then would call the week empty and be marked as sent.
func TestMailWaitsForBoot(t *testing.T) {
	var (
		ready atomic.Bool
		ran   int
		job   = whenBooted(&ready, func(*gofr.Context) { ran++ })
	)

	job(&gofr.Context{})

	if ran != 0 {
		t.Fatal("mail ran before boot finished")
	}

	ready.Store(true)
	job(&gofr.Context{})

	if ran != 1 {
		t.Fatalf("mail ran %d times after boot, want 1", ran)
	}
}
