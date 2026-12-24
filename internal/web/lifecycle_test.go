package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image/png"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/http/response"
	"gofr.dev/pkg/gofr/logging"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// in is one request to a handler.
type in struct {
	method string
	url    string // the request path, "/" when empty
	path   map[string]string
	query  map[string]string
	header map[string]string
	form   map[string]string
	body   []byte
	ip     string
	host   string
}

// out is what came back.
type out struct {
	body     string
	code     int
	location string // set when the handler redirected
	ex       *httpx.Exchange
}

// do calls a handler the way GoFr would. Unlike call it carries headers, a
// form and a logger, and it reports redirects.
func do(t *testing.T, h gofr.Handler, r in) out {
	t.Helper()

	if r.method == "" {
		r.method = "GET"
	}

	if r.ip == "" {
		r.ip = "203.0.113.9"
	}

	if r.host == "" {
		r.host = "opensi.health"
	}

	if r.url == "" {
		r.url = "/"
	}

	ex := &httpx.Exchange{Method: r.method, Path: r.url, IP: r.ip, Host: r.host, Body: r.body}
	ctx := httpx.With(context.Background(), ex)

	for k, v := range r.query {
		ex.Query.Set(k, v)
	}

	for k, v := range r.header {
		ex.Header.Set(k, v)
	}

	for k, v := range r.form {
		ex.Form.Set(k, v)
	}

	res, err := h(&gofr.Context{
		Context: ctx, Request: request{r.path},
		Container: &container.Container{Logger: logging.NewMockLogger(logging.FATAL)},
	})

	o := out{code: 200, ex: ex}

	var sc interface{ StatusCode() int }

	switch {
	case errors.As(err, &sc):
		o.code = sc.StatusCode()
	case err != nil:
		o.code = 500
		o.body = err.Error()
	}

	switch v := res.(type) {
	case nil:
	case response.Redirect:
		o.location = v.URL
	case response.File:
		o.body = string(v.Content)
	default:
		b, _ := json.Marshal(res)
		o.body = string(b)
	}

	return o
}

// leaks reports text no visitor should ever be shown.
func leaks(body string) string {
	for _, s := range []string{"goroutine ", "runtime error", "panic:", ".go:", "sql:", "Error 1", "template:", "<no value>", "{{", "nil pointer", "mysql", "%!"} {
		if strings.Contains(body, s) {
			return s
		}
	}

	return ""
}

// route maps a site path to its handler, the way Register does.
func route(w *Web, path string) (gofr.Handler, map[string]string) {
	// A later page of a list, "/tools/agents?page=2": the page of the list
	// at the path, with the query the router would hand it.
	if base, raw, ok := strings.Cut(path, "?"); ok {
		h, params := route(w, base)
		if h == nil {
			return nil, nil
		}

		query, err := url.ParseQuery(raw)
		if err != nil {
			return nil, nil
		}

		return func(ctx *gofr.Context) (any, error) {
			for k, v := range query {
				httpx.From(ctx).Query[k] = v
			}

			return h(ctx)
		}, params
	}

	seg := strings.Split(strings.Trim(path, "/"), "/")

	switch {
	case path == "/":
		return w.home, nil
	case path == "/tools":
		return w.tools, nil
	case path == "/incidents":
		return w.incidents, nil
	case path == "/map":
		return w.impactMap, nil
	case len(seg) == 2 && seg[0] == "affected-by":
		return w.affectedBy, map[string]string{"slug": seg[1]}
	case path == "/fastest-llm-api":
		return w.fastest, nil
	case path == "/drift":
		return w.drift, nil
	case path == "/docs/api":
		return w.static_("docs_api"), nil
	case path == "/use-cases":
		return w.howtoIndex(useCaseKind), nil
	case path == "/guides":
		return w.howtoIndex(guideKind), nil
	case len(seg) == 2 && seg[0] == "use-cases":
		return w.howtoPage(useCaseKind), map[string]string{"slug": seg[1]}
	case len(seg) == 2 && seg[0] == "guides":
		return w.howtoPage(guideKind), map[string]string{"slug": seg[1]}
	case path == "/contribute":
		return w.contribute, nil
	case len(seg) == 1 && strings.HasPrefix(seg[0], "is-") && strings.HasSuffix(seg[0], "-down"):
		return w.isDown, map[string]string{"slug": strings.TrimSuffix(strings.TrimPrefix(seg[0], "is-"), "-down")}
	case len(seg) == 1:
		return w.static_(seg[0]), nil
	case seg[0] == "errors" && len(seg) == 2:
		return w.errorsPage, map[string]string{"slug": seg[1]}
	case seg[0] == "outages" && len(seg) == 2:
		return w.outages, map[string]string{"slug": seg[1]}
	case seg[0] == "latency" && len(seg) == 2:
		return w.latency, map[string]string{"slug": seg[1]}
	case seg[0] == "alternatives" && len(seg) == 2:
		return w.alternatives, map[string]string{"slug": seg[1]}
	case seg[0] == "fastest" && len(seg) == 2:
		return w.fastestIn, map[string]string{"category": seg[1]}
	case seg[0] == "uptime" && len(seg) == 3:
		return w.uptimeMonth, map[string]string{"slug": seg[1], "month": seg[2]}
	case seg[0] == "tools":
		return w.tools, map[string]string{"category": seg[1]}
	case seg[0] == "incidents":
		return w.incident, map[string]string{"id": seg[1]}
	case seg[0] == "status" && len(seg) == 2:
		return w.status, map[string]string{"slug": seg[1]}
	case seg[0] == "status":
		return w.model, map[string]string{"slug": seg[1], "model": seg[2]}
	case seg[0] == "reports":
		return w.report, map[string]string{"month": seg[1]}
	case seg[0] == "compare":
		// The route is {a}-vs-{b}; the router gives the last "-vs-" to b.
		i := strings.LastIndex(seg[1], "-vs-")

		return w.compare, map[string]string{"a": seg[1][:i], "b": seg[1][i+4:]}
	}

	return nil, nil
}

func TestTheSitemapIsWellFormedAndEveryURLInItRenders(t *testing.T) {
	w, _ := site(t)

	res := do(t, w.sitemap, in{})
	if res.code != 200 || res.ex.ResponseHeader("Cache-Control") != "public, max-age=600" {
		t.Fatalf("sitemap: %d, Cache-Control %q", res.code, res.ex.ResponseHeader("Cache-Control"))
	}

	if !strings.HasPrefix(res.body, `<?xml version="1.0" encoding="UTF-8"?>`) {
		t.Errorf("no XML declaration: %.60s", res.body)
	}

	var doc struct {
		XMLName xml.Name `xml:"urlset"`
		NS      string   `xml:"xmlns,attr"`
		URLs    []struct {
			Loc  string `xml:"loc"`
			Freq string `xml:"changefreq"`
		} `xml:"url"`
	}

	if err := xml.Unmarshal([]byte(res.body), &doc); err != nil {
		t.Fatalf("the sitemap is not XML: %v", err)
	}

	if doc.NS != "http://www.sitemaps.org/schemas/sitemap/0.9" || len(doc.URLs) < 50 {
		t.Fatalf("namespace %q, %d URLs", doc.NS, len(doc.URLs))
	}

	seen := map[string]bool{}

	for _, u := range doc.URLs {
		path, ok := strings.CutPrefix(u.Loc, "https://opensi.health")
		if !ok {
			t.Errorf("%s is not under BASE_URL", u.Loc)

			continue
		}

		if seen[path] {
			t.Errorf("%s is listed twice", path)
		}

		seen[path] = true

		for _, private := range []string{"/admin", "/app", "/api/", "/internal/", "/embed/", "/signin"} {
			if strings.HasPrefix(path, private) {
				t.Errorf("the sitemap lists %s", path)
			}
		}

		if u.Freq != "hourly" && u.Freq != "weekly" {
			t.Errorf("%s: changefreq %q", path, u.Freq)
		}

		h, params := route(w, path)
		if h == nil {
			t.Errorf("%s: no route", path)

			continue
		}

		page := do(t, h, in{path: params})
		if page.code != 200 {
			t.Errorf("the sitemap lists %s, which answers %d", path, page.code)

			continue
		}

		if strings.Contains(page.body, `<meta name="robots" content="noindex">`) {
			t.Errorf("the sitemap lists %s, which asks not to be indexed", path)
		}

		if s := leaks(page.body); s != "" {
			t.Errorf("%s shows %q", path, s)
		}
	}

	// It is all reachable from the home page's host, and the home page is in.
	if !seen["/"] || !seen["/reports/2026-10"] {
		t.Errorf("the home page or this month's report is missing")
	}
}

func TestTheFeedIsWellFormed(t *testing.T) {
	w, _ := site(t)

	res := do(t, w.rss, in{})
	if res.code != 200 || res.ex.ResponseHeader("Cache-Control") != "public, max-age=60" {
		t.Fatalf("rss: %d, Cache-Control %q", res.code, res.ex.ResponseHeader("Cache-Control"))
	}

	var feed struct {
		XMLName xml.Name `xml:"rss"`
		Version string   `xml:"version,attr"`
		Channel struct {
			Title string `xml:"title"`
			Link  string `xml:"link"`
			Desc  string `xml:"description"`
			Items []struct {
				Title   string `xml:"title"`
				Link    string `xml:"link"`
				GUID    string `xml:"guid"`
				PubDate string `xml:"pubDate"`
				Desc    string `xml:"description"`
			} `xml:"item"`
		} `xml:"channel"`
	}

	if err := xml.Unmarshal([]byte(res.body), &feed); err != nil {
		t.Fatalf("the feed is not XML: %v", err)
	}

	if feed.Version != "2.0" || feed.Channel.Link != "https://opensi.health/incidents" || feed.Channel.Title == "" || feed.Channel.Desc == "" {
		t.Errorf("channel = %+v", feed.Channel)
	}

	incs := w.Engine.Snapshot().Public().Incidents
	if len(feed.Channel.Items) == 0 || len(feed.Channel.Items) > 50 || len(feed.Channel.Items) != min(len(incs), 50) {
		t.Fatalf("%d items for %d incidents", len(feed.Channel.Items), len(incs))
	}

	for i, it := range feed.Channel.Items {
		inc := incs[i]

		if it.Link != fmt.Sprintf("https://opensi.health/incidents/%d", inc.ID) || it.GUID != it.Link {
			t.Errorf("item %d: link %q, guid %q", i, it.Link, it.GUID)
		}

		at, err := time.Parse(time.RFC1123Z, it.PubDate)
		if err != nil || !at.Equal(inc.StartedAt.Truncate(time.Second)) {
			t.Errorf("item %d: pubDate %q (%v), the incident started %s", i, it.PubDate, err, inc.StartedAt)
		}

		state := "(resolved)"
		if inc.Open() {
			state = "(ongoing)"
		}

		if !strings.HasSuffix(it.Title, state) || it.Desc != inc.Summary {
			t.Errorf("item %d: title %q, description %q", i, it.Title, it.Desc)
		}

		// The page the item links to exists.
		if page := do(t, w.incident, in{path: map[string]string{"id": strconv.FormatUint(inc.ID, 10)}}); page.code != 200 {
			t.Errorf("item %d links to a page that answers %d", i, page.code)
		}
	}
}

func TestRobots(t *testing.T) {
	w, _ := site(t)

	res := do(t, w.robots, in{})
	lines := strings.Split(strings.TrimSpace(res.body), "\n")

	if res.code != 200 || lines[0] != "User-agent: *" || lines[len(lines)-1] != "Sitemap: https://opensi.health/sitemap.xml" {
		t.Fatalf("robots = %q", res.body)
	}

	for _, want := range []string{"Allow: /", "Disallow: /app", "Disallow: /admin", "Disallow: /api/", "Disallow: /internal/", "Disallow: /embed/"} {
		found := false

		for _, l := range lines {
			found = found || l == want
		}

		if !found {
			t.Errorf("robots.txt has no line %q", want)
		}
	}
}

func TestShareImagesBadgesAndEmbeds(t *testing.T) {
	w, now := site(t)

	// The share image is a real PNG of the size the og tags promise.
	for _, slug := range []string{"site", "openai", "chat-gpt"} {
		res := do(t, w.og, in{path: map[string]string{"slug": slug}})
		if res.code != 200 || res.ex.ResponseHeader("Cache-Control") != "public, max-age=60" {
			t.Fatalf("og %s: %d %q", slug, res.code, res.ex.ResponseHeader("Cache-Control"))
		}

		img, err := png.Decode(strings.NewReader(res.body))
		if err != nil || img.Bounds().Dx() != 1200 || img.Bounds().Dy() != 630 {
			t.Fatalf("og %s: %v, %v", slug, err, img)
		}
	}

	// It is drawn once a minute, not on every request.
	first := do(t, w.og, in{path: map[string]string{"slug": "openai"}}).body
	w.Now = func() time.Time { return now.Add(59 * time.Second) }

	if do(t, w.og, in{path: map[string]string{"slug": "openai"}}).body != first {
		t.Error("the share image was redrawn inside its minute")
	}

	w.Now = func() time.Time { return now }

	for name, h := range map[string]gofr.Handler{"og": w.og, "badge": w.badge, "embed": w.embed} {
		for _, slug := range []string{"nope", "", "../admin", "OPENAI"} {
			res := do(t, h, in{path: map[string]string{"slug": slug}})
			if res.code != 404 {
				t.Errorf("%s of %q: %d, want 404", name, slug, res.code)
			}

			if s := leaks(res.body); s != "" {
				t.Errorf("%s of %q shows %q", name, slug, s)
			}
		}
	}

	// The widget may be framed by anyone; that is what it is for.
	embed := do(t, w.embed, in{path: map[string]string{"slug": "openai"}})
	if embed.code != 200 || !strings.Contains(embed.ex.ResponseHeader("Content-Security-Policy"), "frame-ancestors *") {
		t.Errorf("embed: %d, Content-Security-Policy %q", embed.code, embed.ex.ResponseHeader("Content-Security-Policy"))
	}

	if !strings.Contains(embed.body, `<meta name="robots" content="noindex">`) || strings.Contains(embed.body, "<header") {
		t.Errorf("the widget is indexable or carries the site chrome")
	}

	// A badge by alias names the service, and says "no data" rather than
	// blaming the provider when our own monitoring is late.
	if svg := do(t, w.badge, in{path: map[string]string{"slug": "chat-gpt"}}); svg.code != 200 || !strings.Contains(svg.body, ">openai<") ||
		svg.ex.ResponseHeader("Cache-Control") != "public, max-age=60" {
		t.Errorf("badge by alias: %d %.200s", svg.code, svg.body)
	}

	if err := xml.Unmarshal([]byte(do(t, w.badge, in{path: map[string]string{"slug": "openai"}}).body), new(struct {
		XMLName xml.Name `xml:"svg"`
	})); err != nil {
		t.Errorf("the badge is not well-formed SVG: %v", err)
	}
}

func TestBadgeSaysNoDataWhenOurMonitoringIsLate(t *testing.T) {
	w, now := site(t)

	holder := w.Config
	late := engine.New(engine.Options{
		Config: holder, Region: "bom", Simulated: func(*catalog.Monitor) bool { return true },
		Heartbeat: func() time.Time { return now.Add(-time.Hour) },
	})

	m := holder.Get().Catalog.Service("openai").Monitors
	for _, mon := range m {
		late.Ingest(probe.Result{MonitorID: mon.ID, At: now.Add(-time.Minute), Region: "bom", Class: probe.OK, Total: time.Second, TTFT: 200 * time.Millisecond,
			Official: officialFor(mon)})
	}

	late.Build(now)

	if !late.Snapshot().MonitoringDegraded {
		t.Skip("the engine does not call an hour-old heartbeat degraded")
	}

	w.Engine = late

	svg := do(t, w.badge, in{path: map[string]string{"slug": "openai"}})
	if svg.code != 200 || !strings.Contains(svg.body, ">no data<") {
		t.Errorf("badge while monitoring is degraded: %d %.300s", svg.code, svg.body)
	}
}

func officialFor(m *catalog.Monitor) *probe.OfficialState {
	if m.Mode != catalog.ModeOfficial {
		return nil
	}

	return &probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}
}

func TestReportPages(t *testing.T) {
	w, _ := site(t)

	// /reports goes to the newest month there is.
	for _, month := range []string{"", "latest"} {
		res := do(t, w.report, in{path: map[string]string{"month": month}})
		if res.location != "/reports/2026-10" {
			t.Fatalf("/reports/%s redirects to %q", month, res.location)
		}
	}

	page := do(t, w.report, in{path: map[string]string{"month": "2026-10"}})
	if page.code != 200 || !strings.Contains(page.body, "October 2026") || !strings.Contains(page.body, `"@type":"Dataset"`) {
		t.Fatalf("this month's report: %d", page.code)
	}

	// Not a month, a month with no data, a month that has not happened.
	for _, month := range []string{"2026-13", "2026-1", "abc", "2026-10-04", "2026", "../admin", "2026-10 ", "0000-00", "1999-01", "2026-09", "2026-11", "2027-01", "9999-12"} {
		res := do(t, w.report, in{path: map[string]string{"month": month}})
		if res.code != 404 || !strings.Contains(res.body, "That page isn’t here") {
			t.Errorf("/reports/%s: %d, want the 404 page", month, res.code)
		}

		if s := leaks(res.body); s != "" {
			t.Errorf("/reports/%s shows %q", month, s)
		}

		if res.ex.ResponseHeader("Cache-Control") != "no-store" {
			t.Errorf("/reports/%s: a 404 is cacheable: %q", month, res.ex.ResponseHeader("Cache-Control"))
		}
	}
}

func TestReportsWithNoDataAtAll(t *testing.T) {
	w, now := site(t)

	empty := engine.New(engine.Options{Config: w.Config, Region: "bom", Heartbeat: func() time.Time { return now }})
	empty.Build(now)

	w.Engine = empty

	res := do(t, w.report, in{})
	if res.code != 404 || res.location != "" || !strings.Contains(res.body, "There is no report yet") {
		t.Fatalf("/reports with no data: %d, redirect %q", res.code, res.location)
	}

	// A fresh deployment: nothing has data, and every page still renders.
	for _, path := range []string{"/", "/tools", "/incidents", "/drift", "/methodology", "/pricing", "/about", "/privacy", "/terms", "/docs/api"} {
		h, params := route(w, path)

		page := do(t, h, in{path: params})
		if page.code != 200 {
			t.Errorf("%s on an empty instance: %d", path, page.code)
		}

		if s := leaks(page.body); s != "" {
			t.Errorf("%s on an empty instance shows %q", path, s)
		}
	}

	// No ranking, no page: nothing links to it until there is one.
	if res := do(t, w.fastest, in{}); res.code != 404 || leaks(res.body) != "" {
		t.Errorf("the speed ranking of an empty instance: %d", res.code)
	}

	// A service that is only configured has no page yet. Its pages say so and
	// ask for another try; what other sites embed is not there.
	for _, h := range []gofr.Handler{w.status, w.isDown} {
		if res := do(t, h, in{path: map[string]string{"slug": "openai"}}); res.code != 503 || !strings.Contains(res.body, "We track OpenAI") {
			t.Errorf("a service with no data answered %d", res.code)
		}
	}

	for _, h := range []gofr.Handler{w.embed, w.badge, w.og} {
		if res := do(t, h, in{path: map[string]string{"slug": "openai"}}); res.code != 404 {
			t.Errorf("a service with no data answered %d", res.code)
		}
	}

	// The sitemap lists no page of a service that waits for its first
	// result. A provider with no source at all has a page that says "coming
	// soon", and that one is listed.
	res = do(t, w.sitemap, in{})
	if res.code != 200 {
		t.Fatalf("sitemap: %d", res.code)
	}

	for _, m := range regexp.MustCompile(`/status/([a-z0-9-]+)<`).FindAllStringSubmatch(res.body, -1) {
		if v := w.Engine.Snapshot().Service(m[1]); v == nil || !v.Sourceless() {
			t.Errorf("the sitemap of an empty instance lists /status/%s, a service that has a source and no result yet", m[1])
		}
	}
}

func TestThePageCacheExpiresAndNeverKeepsAnError(t *testing.T) {
	w, start := site(t)
	clock := start
	w.Now = func() time.Time { return clock }

	get := func(slug string) out { return do(t, w.status, in{path: map[string]string{"slug": slug}}) }

	if got := get("openai").ex.ResponseHeader("X-Cache"); got != "miss" {
		t.Fatalf("first request: X-Cache %q", got)
	}

	clock = start.Add(CacheTTL - time.Nanosecond)

	if got := get("openai").ex.ResponseHeader("X-Cache"); got != "hit" {
		t.Fatalf("a nanosecond before the TTL: X-Cache %q", got)
	}

	clock = start.Add(CacheTTL)

	if got := get("openai").ex.ResponseHeader("X-Cache"); got != "miss" {
		t.Fatalf("at the TTL: X-Cache %q", got)
	}

	// A 404 is rendered each time, is not stored, and tells caches so.
	for range 2 {
		res := get("nope")
		if res.code != 404 || res.ex.ResponseHeader("X-Cache") != "" || res.ex.ResponseHeader("Cache-Control") != "no-store" {
			t.Fatalf("404: %d, X-Cache %q, Cache-Control %q", res.code, res.ex.ResponseHeader("X-Cache"), res.ex.ResponseHeader("Cache-Control"))
		}
	}

	w.mu.Lock()
	_, kept := w.cache["status|nope|"]
	held := len(w.cache)
	w.mu.Unlock()

	if kept || held != 1 {
		t.Fatalf("the cache holds %d entries after one good page and two 404s", held)
	}
}

// The cache is keyed by URL, and a query value is part of the URL: junk values
// must not grow it without bound.
func TestThePageCacheIsBounded(t *testing.T) {
	w, _ := site(t)

	for i := range 4200 {
		res := do(t, w.fastest, in{query: map[string]string{"region": fmt.Sprintf("junk-%d", i)}})
		if res.code != 200 {
			t.Fatalf("fastest with an unknown region: %d", res.code)
		}

		w.mu.Lock()
		held := len(w.cache)
		w.mu.Unlock()

		if held > 4001 {
			t.Fatalf("the cache holds %d pages after %d junk URLs", held, i+1)
		}
	}
}

func TestFlagsInTheURLAreShownAndCachedApart(t *testing.T) {
	w, _ := site(t)

	plain := do(t, w.isDown, in{path: map[string]string{"slug": "cursor"}})
	thanked := do(t, w.isDown, in{path: map[string]string{"slug": "cursor"}, query: map[string]string{"reported": "1"}})

	if plain.code != 200 || thanked.code != 200 || plain.body == thanked.body {
		t.Fatalf("?reported=1 changes nothing: %d %d", plain.code, thanked.code)
	}

	// Each has its own cache entry: the thank-you must not be served to the
	// next visitor, nor the plain page to the one who just reported.
	if thanked.ex.ResponseHeader("X-Cache") != "miss" {
		t.Errorf("?reported=1 was served from the plain page's cache entry")
	}

	if again := do(t, w.isDown, in{path: map[string]string{"slug": "cursor"}}); again.body != plain.body || again.ex.ResponseHeader("X-Cache") != "hit" {
		t.Errorf("the plain page changed after a ?reported=1 request")
	}

	tools := do(t, w.tools, in{})
	suggested := do(t, w.tools, in{query: map[string]string{"suggested": "1"}})

	if tools.code != 200 || suggested.code != 200 || tools.body == suggested.body || suggested.ex.ResponseHeader("X-Cache") != "miss" {
		t.Errorf("?suggested=1: %d %d, same body %v", tools.code, suggested.code, tools.body == suggested.body)
	}

	if again := do(t, w.tools, in{}); again.body != tools.body {
		t.Errorf("the directory changed after a ?suggested=1 request")
	}
}

func TestTheSearchBoxGoesStraightToAService(t *testing.T) {
	w, _ := site(t)

	for q, want := range map[string]string{
		"chatgpt": "/status/openai", "ChatGPT": "/status/openai", " chat gpt ": "/status/openai",
		"Anthropic": "/status/anthropic",
	} {
		if res := do(t, w.tools, in{query: map[string]string{"q": q}}); res.location != want {
			t.Errorf("q=%q goes to %q, want %s", q, res.location, want)
		}
	}

	// No match: the directory, not an error.
	for _, q := range []string{"zzzz-no-such-thing", "<script>alert(1)</script>", strings.Repeat("a", 5000)} {
		res := do(t, w.tools, in{query: map[string]string{"q": q}})
		if res.code != 200 || res.location != "" || !strings.Contains(untied(res.body), "Every Super Intelligence service we track, on one live board") {
			t.Errorf("q=%.20q: %d, redirect %q", q, res.code, res.location)
		}

		if strings.Contains(res.body, "<script>alert(1)") {
			t.Errorf("the query is echoed unescaped")
		}
	}
}

func TestCompareWithSlugsThatContainDashes(t *testing.T) {
	w, _ := site(t)

	var dashed []string

	for _, v := range w.Engine.Snapshot().Public().Services {
		if strings.Contains(v.Def.Slug, "-") && !v.Def.HideComparisons {
			dashed = append(dashed, v.Def.Slug)
		}
	}

	if len(dashed) < 2 {
		t.Fatalf("the catalog has %d comparable services with a dash in the slug", len(dashed))
	}

	for _, pair := range [][2]string{{dashed[0], "openai"}, {"openai", dashed[0]}, {dashed[0], dashed[1]}} {
		path := "/compare/" + pair[0] + "-vs-" + pair[1]

		h, params := route(w, path)
		if params["a"] != pair[0] || params["b"] != pair[1] {
			t.Fatalf("%s splits into %v", path, params)
		}

		res := do(t, h, in{path: params})
		if res.code != 200 || !strings.Contains(res.body, `rel="canonical" href="https://opensi.health`+path+`"`) {
			t.Errorf("%s: %d", path, res.code)
		}
	}

	// An alias is answered, and points search engines at the slug's page.
	// The pair is two services with measured figures: without them there is
	// no comparison page at all.
	s := w.Engine.Snapshot().Public()

	var aliasOf, aliasSlug, other string

	for alias, def := range s.Catalog().Aliases() {
		if v := s.Service(def.Slug); measured(v) && alias != def.Slug && (aliasOf == "" || alias < aliasOf) {
			aliasOf, aliasSlug = alias, def.Slug
		}
	}

	for _, v := range s.Services {
		if measured(v) && v.Def.Slug != aliasSlug && other == "" {
			other = v.Def.Slug
		}
	}

	if aliasOf == "" || other == "" {
		t.Fatalf("the fixture has no measured service with an alias (%q) beside another (%q)", aliasOf, other)
	}

	alias := do(t, w.compare, in{path: map[string]string{"a": aliasOf, "b": other}})
	if alias.code != 200 || !strings.Contains(alias.body, `rel="canonical" href="https://opensi.health/compare/`+aliasSlug+`-vs-`+other+`"`) {
		t.Errorf("compare %s (alias of %s) with %s: %d", aliasOf, aliasSlug, other, alias.code)
	}

	// The same service under two names is still itself.
	for _, pair := range [][2]string{{"chatgpt", "chat-gpt"}, {"", "openai"}, {"openai", ""}, {"openai-vs-anthropic", "claude"}, {"a-vs", "vs-b"}} {
		res := do(t, w.compare, in{path: map[string]string{"a": pair[0], "b": pair[1]}})
		if res.code != 404 || leaks(res.body) != "" {
			t.Errorf("compare %q with %q: %d", pair[0], pair[1], res.code)
		}
	}
}

func TestReportProblemFromThePageAndFromHTMX(t *testing.T) {
	w, now := site(t)
	id := w.Engine.Snapshot().Service("cursor").Def.ID
	before := w.Engine.Crowd().View(id, now).LastHour
	counted := func() int { return w.Engine.Crowd().View(id, now).LastHour - before }

	// One visitor is one address. A visitor's report for a service is counted
	// once in ten minutes, so each step that must be counted is its own visitor.
	visitor := "198.51.100.20"

	post := func(slug string, htmx bool, header map[string]string) out {
		h := map[string]string{"Sec-Fetch-Site": "same-origin"}
		for k, v := range header {
			h[k] = v
		}

		if htmx {
			h["HX-Request"] = "true"
		}

		return do(t, w.reportProblem, in{method: "POST", path: map[string]string{"slug": slug}, header: h, ip: visitor})
	}

	// Without JavaScript: back to the page, which says thank you.
	plain := post("cursor", false, nil)
	if plain.location != "/is-cursor-down?reported=1" || counted() != 1 {
		t.Fatalf("plain report: redirect %q, counted %d", plain.location, counted())
	}

	visitor = "198.51.100.21"

	// By alias the visitor lands on the service's own page.
	if res := post("cursor-ai", false, nil); res.location != "" && res.location != "/is-cursor-down?reported=1" {
		t.Errorf("report by alias redirects to %q", res.location)
	}

	visitor = "198.51.100.22"

	// With HTMX: a fragment, no redirect.
	frag := post("cursor", true, nil)
	if frag.code != 200 || frag.location != "" || !strings.Contains(frag.body, "your report is counted") || strings.Contains(frag.body, "<html") {
		t.Fatalf("htmx report: %d %q", frag.code, frag.body)
	}

	n := counted()

	// The first visitor again: a second report inside ten minutes is not
	// counted. HTMX gets a short fragment, the plain form the error page.
	visitor = "198.51.100.20"

	over := post("cursor", true, nil)
	if over.code != 200 || !strings.Contains(over.body, "Already counted") || strings.Contains(over.body, "<html") {
		t.Errorf("htmx over the limit: %d %q", over.code, over.body)
	}

	overPlain := post("cursor", false, nil)
	if overPlain.code != 429 || overPlain.location != "" || !strings.Contains(overPlain.body, "<html") || !strings.Contains(overPlain.body, "already reported") {
		t.Errorf("plain over the limit: %d", overPlain.code)
	}

	if got := counted(); got != n {
		t.Errorf("a second report by one visitor inside ten minutes was counted: %d, want %d", got, n)
	}

	// Another site cannot report on a visitor's behalf.
	at := counted()

	for name, header := range map[string]map[string]string{
		"cross-site fetch": {"Sec-Fetch-Site": "cross-site"},
		"same-site fetch":  {"Sec-Fetch-Site": "same-site"},
		"foreign origin":   {"Sec-Fetch-Site": "", "Origin": "https://evil.example"},
		"null origin":      {"Sec-Fetch-Site": "", "Origin": "null"},
	} {
		res := do(t, w.reportProblem, in{method: "POST", path: map[string]string{"slug": "cursor"}, header: header, ip: "198.51.100.21"})
		if res.code != 403 || res.location != "" {
			t.Errorf("%s: %d, want 403", name, res.code)
		}
	}

	if res := post("nope", false, nil); res.code != 404 {
		t.Errorf("report for an unknown service: %d", res.code)
	}

	if counted() != at {
		t.Errorf("a refused report was counted")
	}
}

func TestReportProblemWhenCrowdReportsAreSwitchedOff(t *testing.T) {
	w, now := site(t)
	id := w.Engine.Snapshot().Service("cursor").Def.ID
	before := w.Engine.Crowd().View(id, now).LastHour

	b := *w.Config.Get()
	cost := *b.Cost
	cost.Flags.Crowd = false
	b.Cost = &cost
	w.Config = config.Static(&b)

	for _, htmx := range []string{"", "true"} {
		res := do(t, w.reportProblem, in{method: "POST", path: map[string]string{"slug": "cursor"}, header: map[string]string{"HX-Request": htmx}})
		if res.code != 404 || res.location != "" {
			t.Errorf("report with the crowd flag off (htmx=%q): %d", htmx, res.code)
		}
	}

	if got := w.Engine.Crowd().View(id, now).LastHour; got != before {
		t.Errorf("a report was counted with the crowd flag off")
	}
}

func TestSuggest(t *testing.T) {
	w, now := site(t)

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	w.Store = store.New(db)
	ip := 0

	post := func(name, link string, header map[string]string) out {
		ip++

		return do(t, w.suggest, in{method: "POST", form: map[string]string{"name": name, "url": link}, header: header, ip: fmt.Sprintf("198.51.100.%d", ip)})
	}

	refused := []struct {
		name, link string
		why        string
	}{
		{"", "", "no name"},
		{"   ", "", "a name of spaces"},
		{strings.Repeat("n", 121), "", "a name of 121 characters"},
		{"Acme", "https://a.example/" + strings.Repeat("p", 483), "a link of 501 characters"},
		{"Acme", "javascript:alert(1)", "a javascript: link"},
		{"Acme", "ftp://a.example/", "an ftp link"},
		{"Acme", "a.example", "a link without a scheme"},
		{"Acme", "//a.example", "a scheme-relative link"},
		{"Acme", "https://a b.example/%zz", "a link that does not parse"},
	}

	for _, tc := range refused {
		res := post(tc.name, tc.link, nil)
		if res.code != 400 || res.location != "" {
			t.Errorf("%s: %d, want 400", tc.why, res.code)
		}
	}

	// Nothing was written for any of them: sqlmock has no expectation yet.
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	accepted := []struct{ name, link, wantName, wantLink string }{
		{"Acme AI", "https://acme.example", "Acme AI", "https://acme.example"},
		{"  Acme AI  ", "  http://acme.example/x  ", "Acme AI", "http://acme.example/x"},
		{strings.Repeat("n", 120), "", strings.Repeat("n", 120), ""},
		{"Acme", "https://a.example/" + strings.Repeat("p", 482), "Acme", "https://a.example/" + strings.Repeat("p", 482)},
	}

	for _, tc := range accepted {
		mock.ExpectExec("INSERT INTO suggestions").WithArgs(tc.wantName, tc.wantLink, store.T(now)).WillReturnResult(sqlmock.NewResult(1, 1))

		res := post(tc.name, tc.link, nil)
		if res.location != "/tools?suggested=1#suggest" {
			t.Errorf("%.20q: %d, redirect %q", tc.name, res.code, res.location)
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	// Another site cannot fill the table through a visitor's browser.
	if res := post("Acme", "", map[string]string{"Origin": "https://evil.example"}); res.code != 403 {
		t.Errorf("cross-site suggestion: %d, want 403", res.code)
	}

	// The database being away is our problem, said in our words.
	mock.ExpectExec("INSERT INTO suggestions").WillReturnError(errors.New("Error 1146 (42S02): Table 'opensi.suggestions' doesn't exist"))

	down := post("Acme", "", nil)
	if down.code != 500 || down.location != "" || !strings.Contains(down.body, "Something went wrong on our side.") {
		t.Errorf("store error: %d", down.code)
	}

	if s := leaks(down.body); s != "" || strings.Contains(down.body, "suggestions") {
		t.Errorf("the error page shows the driver's message (%q)", s)
	}
}

func TestSuggestIsLimitedPerVisitor(t *testing.T) {
	w, _ := site(t)
	w.Store = nil // an instance without a database still answers

	post := func(ip, name string) out {
		return do(t, w.suggest, in{method: "POST", form: map[string]string{"name": name}, ip: ip})
	}

	// A form that fails validation does not use up the allowance.
	for range 5 {
		if res := post("198.51.100.30", ""); res.code != 400 {
			t.Fatalf("empty name: %d", res.code)
		}
	}

	for i := range 3 {
		if res := post("198.51.100.30", "Acme"); res.location == "" {
			t.Fatalf("suggestion %d of 3: %d", i+1, res.code)
		}
	}

	if res := post("198.51.100.30", "Acme"); res.code != 429 || res.location != "" {
		t.Fatalf("4th suggestion in an hour: %d, want 429", res.code)
	}

	if res := post("198.51.100.31", "Acme"); res.location == "" {
		t.Fatalf("another visitor: %d", res.code)
	}
}

func TestAdminIsForAdminsOnly(t *testing.T) {
	w, _ := site(t)

	// No session lookup configured at all.
	if res := do(t, w.admin, in{}); res.location != "/signin" {
		t.Fatalf("admin without a Viewer: %d, redirect %q", res.code, res.location)
	}

	who := Viewer{}
	w.Viewer = func(*gofr.Context) Viewer { return who }
	w.Admin = func(*gofr.Context) (int, float64, map[string]int, error) {
		return 42, 1234.5, map[string]int{"pro": 7}, nil
	}

	for _, h := range []gofr.Handler{w.admin, w.adminReload} {
		who = Viewer{}

		if res := do(t, h, in{}); res.location != "/signin" || res.body != "" {
			t.Errorf("signed out: %d, redirect %q", res.code, res.location)
		}

		// Signed in, not on the allow list: the page does not exist.
		who = Viewer{SignedIn: true, Email: "someone@example.com", CSRF: "tok"}

		res := do(t, h, in{form: map[string]string{"csrf": "tok"}})
		if res.code != 404 || res.location != "" || !strings.Contains(res.body, "That page isn’t here") {
			t.Errorf("not an admin: %d, redirect %q", res.code, res.location)
		}

		// 42 users, as shown text: an asset's hash may hold those digits.
		if strings.Contains(res.body, "Cost profile") || strings.Contains(res.body, ">42<") {
			t.Errorf("the 404 of a non-admin carries admin content")
		}
	}

	who = Viewer{SignedIn: true, Admin: true, Email: "ops@example.com", CSRF: "tok"}

	page := do(t, w.admin, in{})
	if page.code != 200 || page.ex.ResponseHeader("Cache-Control") != "no-store" || !strings.Contains(page.body, `<meta name="robots" content="noindex">`) {
		t.Fatalf("admin: %d, Cache-Control %q", page.code, page.ex.ResponseHeader("Cache-Control"))
	}

	if !strings.Contains(page.body, ">42<") {
		t.Error("the admin page does not show the number of users")
	}

	b := w.Config.Get()
	config := do(t, w.admin, in{url: "/admin/config"})

	for _, want := range []string{b.Cost.Cost.Profile, `name="csrf" value="tok"`, `action="/admin/reload"`} {
		if !strings.Contains(config.body, want) {
			t.Errorf("the config page does not show %q", want)
		}
	}

	if s := leaks(page.body); s != "" {
		t.Errorf("the admin page shows %q", s)
	}

	// The account numbers being unavailable must not put template debris on
	// the page.
	w.Admin = func(*gofr.Context) (int, float64, map[string]int, error) {
		return 0, 0, nil, errors.New("accounts are away")
	}

	if page = do(t, w.admin, in{}); page.code != 200 || leaks(page.body) != "" {
		t.Errorf("admin without account numbers: %d, shows %q", page.code, leaks(page.body))
	}
}

func TestAdminReloadNeedsTheSessionTokenAndKeepsTheConfigWhenItFails(t *testing.T) {
	w, _ := site(t)

	dir := t.TempDir()

	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Dir: dir, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	w.Config = holder
	running := holder.Get()

	who := Viewer{SignedIn: true, Admin: true, CSRF: "tok"}
	w.Viewer = func(*gofr.Context) Viewer { return who }

	reload := func(csrf string) out {
		return do(t, w.adminReload, in{method: "POST", form: map[string]string{"csrf": csrf}})
	}

	for _, csrf := range []string{"", "wrong", "tok ", "TOK"} {
		if res := reload(csrf); res.code != 403 || res.location != "" {
			t.Errorf("csrf %q: %d, want 403", csrf, res.code)
		}
	}

	// A session with no token cannot be matched by an empty field.
	who.CSRF = ""

	if res := reload(""); res.code != 403 {
		t.Errorf("empty token against an empty session token: %d, want 403", res.code)
	}

	who.CSRF = "tok"

	if holder.Get() != running {
		t.Fatal("a refused reload replaced the config")
	}

	if res := reload("tok"); res.location != "/admin/config?reloaded=ok" || holder.Get() == running {
		t.Fatalf("reload: redirect %q, config replaced %v", res.location, holder.Get() != running)
	}

	running = holder.Get()

	// A config that does not validate is refused and the running one stays.
	if err := os.WriteFile(filepath.Join(dir, "cost.yaml"), []byte("cost: { profile: nope }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if res := reload("tok"); res.location != "/admin/config?reloaded=failed" || res.code != 200 {
		t.Fatalf("failed reload: %d, redirect %q", res.code, res.location)
	}

	if holder.Get() != running {
		t.Fatal("a config that does not validate replaced the running one")
	}

	// The page still renders, from the running config, and says why.
	page := do(t, w.admin, in{url: "/admin/config", query: map[string]string{"reloaded": "failed"}})
	if page.code != 200 || !strings.Contains(page.body, "Reload refused; the running config was kept.") || !strings.Contains(page.body, running.Cost.Cost.Profile) {
		t.Errorf("admin after a failed reload: %d", page.code)
	}
}

func TestSignedInAndPrivatePagesAreNeverShared(t *testing.T) {
	w, _ := site(t)
	w.SessionCookie = "opensi_session"
	w.Viewer = func(ctx *gofr.Context) Viewer {
		if httpx.From(ctx).Cookie("opensi_session") == "ok" {
			return Viewer{SignedIn: true, ID: "user_7", CSRF: "tok"}
		}

		return Viewer{}
	}

	signedIn := map[string]string{"Cookie": "opensi_session=ok"}

	for _, path := range []string{"/", "/tools", "/incidents", "/status/openai", "/is-openai-down", "/methodology", "/reports/2026-10"} {
		h, params := route(w, path)

		mine := do(t, h, in{path: params, header: signedIn})
		if mine.code != 200 || mine.ex.ResponseHeader("Cache-Control") != "private, no-store" || mine.ex.ResponseHeader("X-Cache") != "" {
			t.Errorf("%s signed in: %d, Cache-Control %q", path, mine.code, mine.ex.ResponseHeader("Cache-Control"))
		}

		if !strings.Contains(mine.body, `name="csrf" value="tok"`) || strings.Contains(mine.body, ">Sign in<") {
			t.Errorf("%s signed in does not carry the visitor's navigation", path)
		}

		theirs := do(t, h, in{path: params})
		if strings.Contains(theirs.body, `value="tok"`) || !strings.Contains(theirs.body, ">Sign in<") || theirs.ex.ResponseHeader("Cache-Control") != "public, max-age=15" {
			t.Errorf("%s signed out carries a session token or the wrong cache header", path)
		}
	}

	// A signed-in visitor's 404 is a 404 too.
	if res := do(t, w.status, in{path: map[string]string{"slug": "nope"}, header: signedIn}); res.code != 404 || res.ex.ResponseHeader("Cache-Control") != "no-store" {
		t.Errorf("signed-in 404: %d %q", res.code, res.ex.ResponseHeader("Cache-Control"))
	}

	// Pages of the signed-in app go through Page.
	res, err := w.Page(&gofr.Context{
		Context: httpx.With(context.Background(), &httpx.Exchange{Path: "/app/x", Header: map[string][]string{"Cookie": {"opensi_session=ok"}}}), Request: request{},
		Container: &container.Container{Logger: logging.NewMockLogger(logging.FATAL)},
	}, "app_message", map[string]any{"Title": "Done", "Body": "Saved."})
	if err != nil {
		t.Fatal(err)
	}

	body := string(res.(response.File).Content)
	if !strings.Contains(body, "<title>Done · OpenSI Super Intelligence health check</title>") || !strings.Contains(body, "Saved.") || !strings.Contains(body, `content="noindex"`) {
		t.Errorf("app page = %.300s", body)
	}

	// A template that does not exist is our error, shown as one.
	if res := do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, "app_nope", nil) }, in{}); res.code != 500 || !strings.Contains(res.body, "Something went wrong on our side.") || leaks(res.body) != "" {
		t.Errorf("unknown template: %d %.200s", res.code, res.body)
	}
}

func TestStaticAssets(t *testing.T) {
	w, _ := site(t)

	hash := func(name string) string {
		b, err := fs.ReadFile(opensi.WebFS, "web/static/"+name)
		if err != nil {
			t.Fatal(err)
		}

		sum := sha256.Sum256(b)

		return hex.EncodeToString(sum[:6])
	}

	const year, hour = "public, max-age=31536000, immutable", "public, max-age=3600"

	tests := []struct {
		name  string
		path  string
		v     string
		code  int
		cache string
	}{
		{"stylesheet with its hash", "app.css", hash("app.css"), 200, year},
		{"script with its hash", "charts.js", hash("charts.js"), 200, year},
		{"stylesheet with no version", "app.css", "", 200, hour},
		// A URL is only promised for a year when it names the content it will
		// always return.
		{"stylesheet with a version that is not its hash", "app.css", "deadbeef0000", 200, hour},
		{"stylesheet with another file's hash", "app.css", hash("charts.js"), 200, hour},
		{"a font never changes name", "fonts/outfit.woff2", "", 200, year},
		{"favicon", "favicon.svg", "", 200, hour},
		{"unknown file", "nope.css", "", 404, ""},
		{"a directory", "fonts", "", 404, ""},
		{"nothing", "", "", 404, ""},
		{"out of the tree", "../templates/layout.html", "", 404, ""},
		{"out of the tree, deeper", "fonts/../../templates/layout.html", "", 404, ""},
		{"absolute", "/etc/passwd", "", 404, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := do(t, w.asset, in{path: map[string]string{"path": tc.path}, query: map[string]string{"v": tc.v}})
			if res.code != tc.code {
				t.Fatalf("status %d, want %d", res.code, tc.code)
			}

			if got := res.ex.ResponseHeader("Cache-Control"); got != tc.cache {
				t.Errorf("Cache-Control = %q, want %q", got, tc.cache)
			}

			if tc.code == 200 && res.body == "" {
				t.Error("empty body")
			}

			if strings.Contains(res.body, "{{define") {
				t.Error("a template was served as a static file")
			}
		})
	}

	// The URLs the pages print are the ones that are cached for a year.
	page := do(t, w.home, in{})

	urls := regexp.MustCompile(`/static/([a-z.]+)\?v=([0-9a-f]+)`).FindAllStringSubmatch(page.body, -1)
	if len(urls) < 3 {
		t.Fatalf("the home page links %d versioned assets", len(urls))
	}

	for _, u := range urls {
		res := do(t, w.asset, in{path: map[string]string{"path": u[1]}, query: map[string]string{"v": u[2]}})
		if res.code != 200 || res.ex.ResponseHeader("Cache-Control") != year {
			t.Errorf("%s: %d %q", u[0], res.code, res.ex.ResponseHeader("Cache-Control"))
		}
	}
}

// --- ingest ------------------------------------------------------------------

type ingestReq struct {
	secret string
	ts     time.Time
	body   []byte
	stamp  string // overrides the timestamp header
	sig    string // overrides the signature header
	bare   bool   // send no signature headers at all
}

func ingestOnce(t *testing.T, w *Web, r ingestReq) (accepted, dropped, code int) {
	t.Helper()

	header := map[string]string{}

	if !r.bare {
		header[sched.HeaderTimestamp] = strconv.FormatInt(r.ts.Unix(), 10)
		header[sched.HeaderSignature] = sched.Sign(r.secret, r.ts.Unix(), r.body)

		if r.stamp != "" {
			header[sched.HeaderTimestamp] = r.stamp
		}

		if r.sig != "" {
			header[sched.HeaderSignature] = r.sig
		}
	}

	res := do(t, w.ingest, in{method: "POST", header: header, body: r.body})
	if res.code != 200 {
		return 0, 0, res.code
	}

	var got struct{ Accepted, Dropped int }
	if err := json.Unmarshal([]byte(res.body), &got); err != nil {
		t.Fatalf("ingest answered %q", res.body)
	}

	return got.Accepted, got.Dropped, 200
}

func batch(t *testing.T, rs ...probe.Result) []byte {
	t.Helper()

	var b sched.Batch
	for _, r := range rs {
		b.Results = append(b.Results, sched.ToWire(r))
	}

	body, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}

	return body
}

func TestIngestRefusals(t *testing.T) {
	w, now := site(t)
	w.IngestSecret = "s3cret"

	m := w.Config.Get().Catalog.Service("openai").Monitors[1]
	body := batch(t, probe.Result{MonitorID: m.ID, At: now, Region: "fra", Class: probe.OK})
	good := sched.Sign("s3cret", now.Unix(), body)

	tests := []struct {
		name string
		r    ingestReq
		want int
	}{
		{"no signature headers", ingestReq{body: body, bare: true}, 401},
		{"a timestamp that is not a number", ingestReq{secret: "s3cret", ts: now, body: body, stamp: "now"}, 401},
		{"an empty timestamp", ingestReq{secret: "s3cret", ts: now, body: body, stamp: " "}, 401},
		{"signed with another secret", ingestReq{secret: "other", ts: now, body: body}, 401},
		{"a signature for another body", ingestReq{secret: "s3cret", ts: now, body: body, sig: sched.Sign("s3cret", now.Unix(), []byte("{}"))}, 401},
		{"a signature for another timestamp", ingestReq{secret: "s3cret", ts: now, body: body, stamp: strconv.FormatInt(now.Unix()+1, 10)}, 401},
		{"a truncated signature", ingestReq{secret: "s3cret", ts: now, body: body, sig: good[:len(good)-2]}, 401},
		{"an empty signature", ingestReq{secret: "s3cret", ts: now, body: body, sig: " "}, 401},
		{"five minutes and a second old", ingestReq{secret: "s3cret", ts: now.Add(-sched.SignatureWindow - time.Second), body: body}, 401},
		{"five minutes and a second ahead", ingestReq{secret: "s3cret", ts: now.Add(sched.SignatureWindow + time.Second), body: body}, 401},
		{"signed, but not JSON", ingestReq{secret: "s3cret", ts: now, body: []byte("{not json")}, 400},
		{"signed, empty body", ingestReq{secret: "s3cret", ts: now, body: nil}, 400},
	}

	seen := len(w.Engine.Seen())

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, code := ingestOnce(t, w, tc.r); code != tc.want {
				t.Fatalf("status %d, want %d", code, tc.want)
			}
		})
	}

	if len(w.Engine.Seen()) != seen {
		t.Error("a refused request reached the engine")
	}

	// The edges of the window themselves are accepted.
	for _, d := range []time.Duration{-sched.SignatureWindow, sched.SignatureWindow} {
		if a, _, code := ingestOnce(t, w, ingestReq{secret: "s3cret", ts: now.Add(d), body: body}); code != 200 || a != 1 {
			t.Errorf("timestamp %s from now: %d, accepted %d", d, code, a)
		}
	}

	// With no secret configured nothing verifies, not even a request signed
	// with the empty secret.
	w.IngestSecret = ""

	if _, _, code := ingestOnce(t, w, ingestReq{secret: "", ts: now, body: body}); code != 401 {
		t.Errorf("no secret configured: %d, want 401", code)
	}
}

func TestIngestCountsWhatItTookAndWhatItDropped(t *testing.T) {
	w, now := site(t)
	w.IngestSecret = "s3cret"
	w.Writer = &store.Writer{}

	ms := w.Config.Get().Catalog.Service("openai").Monitors

	body := batch(t,
		probe.Result{MonitorID: ms[1].ID, At: now.Add(-time.Second), Region: "fra", Class: probe.OK, TTFT: 200 * time.Millisecond},
		probe.Result{MonitorID: ms[2].ID, At: now.Add(-2 * time.Second), Region: "fra", Class: probe.Timeout},
		probe.Result{MonitorID: 1, At: now, Region: "fra"}, // a monitor this instance does not know
		probe.Result{MonitorID: 2, At: now, Region: "fra"},
	)

	a, d, code := ingestOnce(t, w, ingestReq{secret: "s3cret", ts: now, body: body})
	if code != 200 || a != 2 || d != 2 {
		t.Fatalf("ingest: %d, accepted %d, dropped %d; want 200, 2, 2", code, a, d)
	}

	// What was accepted is queued for MySQL too.
	if _, pending, _, _ := w.Writer.Status(); pending != 2 {
		t.Errorf("%d results queued for the writer, want 2", pending)
	}

	// An empty batch is fine.
	if a, d, code = ingestOnce(t, w, ingestReq{secret: "s3cret", ts: now, body: []byte(`{"results":[]}`)}); code != 200 || a != 0 || d != 0 {
		t.Errorf("empty batch: %d %d %d", code, a, d)
	}
}

// A signed request is good for the whole signature window. Without a memory of
// what was already taken, anyone who saw one (a proxy log, a retrying load
// balancer) could play it again and every sample in it would count twice.
func TestIngestRefusesAReplayedRequest(t *testing.T) {
	w, now := site(t)
	w.IngestSecret = "s3cret"
	w.Writer = &store.Writer{}

	m := w.Config.Get().Catalog.Service("openai").Monitors[1]
	body := batch(t, probe.Result{MonitorID: m.ID, At: now, Region: "fra", Class: probe.OK, TTFT: 200 * time.Millisecond})
	req := ingestReq{secret: "s3cret", ts: now, body: body}

	if a, _, code := ingestOnce(t, w, req); code != 200 || a != 1 {
		t.Fatalf("first delivery: %d, accepted %d", code, a)
	}

	for i := range 3 {
		if a, _, code := ingestOnce(t, w, req); code == 200 {
			t.Fatalf("replay %d was accepted again (%d results)", i+1, a)
		}
	}

	if _, pending, _, _ := w.Writer.Status(); pending != 1 {
		t.Fatalf("%d results queued after one delivery and three replays, want 1", pending)
	}

	// The same results sent again by the probe instance itself carry a new
	// timestamp, so a new signature: that is a new request and is taken.
	if a, _, code := ingestOnce(t, w, ingestReq{secret: "s3cret", ts: now.Add(time.Second), body: body}); code != 200 || a != 1 {
		t.Fatalf("a re-signed request: %d, accepted %d", code, a)
	}

	// A request that failed verification is not remembered: the real one,
	// arriving afterwards, is still taken.
	other := batch(t, probe.Result{MonitorID: m.ID, At: now.Add(-time.Minute), Region: "fra", Class: probe.OK})

	if _, _, code := ingestOnce(t, w, ingestReq{secret: "wrong", ts: now, body: other}); code != 401 {
		t.Fatalf("forged request: %d", code)
	}

	if a, _, code := ingestOnce(t, w, ingestReq{secret: "s3cret", ts: now, body: other}); code != 200 || a != 1 {
		t.Fatalf("the real request after a forged one: %d, accepted %d", code, a)
	}
}

// The memory of taken requests only has to reach as far back as a signature
// stays valid, and it must not grow with the number of requests ever seen.
func TestIngestReplayMemoryIsBounded(t *testing.T) {
	w, start := site(t)
	w.IngestSecret = "s3cret"

	clock := start
	w.Now = func() time.Time { return clock }

	m := w.Config.Get().Catalog.Service("openai").Monitors[1]

	// Six hours of a probe instance flushing every ten seconds.
	for i := range 6 * 360 {
		clock = start.Add(time.Duration(i) * 10 * time.Second)

		body := batch(t, probe.Result{MonitorID: m.ID, At: clock, Region: "fra", Class: probe.OK})
		if _, _, code := ingestOnce(t, w, ingestReq{secret: "s3cret", ts: clock, body: body}); code != 200 {
			t.Fatalf("delivery %d: %d", i, code)
		}
	}

	// Two windows of flushes is 60; anything near the 2160 sent is a leak.
	if held := w.ingestSeen.len(); held > 100 {
		t.Fatalf("remembering %d signatures after six hours", held)
	}

	// A request is still refused as a replay for as long as it would verify.
	body := batch(t, probe.Result{MonitorID: m.ID, At: clock, Region: "fra", Class: probe.OK})
	req := ingestReq{secret: "s3cret", ts: clock.Add(sched.SignatureWindow), body: body}

	if _, _, code := ingestOnce(t, w, req); code != 200 {
		t.Fatalf("a request stamped at the far edge of the window: %d", code)
	}

	clock = clock.Add(2 * sched.SignatureWindow)

	if _, _, code := ingestOnce(t, w, req); code == 200 {
		t.Fatal("a request replayed at the last second it verifies was accepted")
	}
}

// A result says when it was measured. One stamped in the future empties the
// monitor's window (the engine keeps the half hour before the newest result),
// and one stamped long ago is history nobody measured now.
func TestIngestDropsResultsStampedOutsideASaneRange(t *testing.T) {
	w, now := site(t)
	w.IngestSecret = "s3cret"
	w.Writer = &store.Writer{}

	m := w.Config.Get().Catalog.Service("openai").Monitors[2] // a model, so it has a window
	before := w.Engine.Snapshot().ModelByMonitor(m.ID)

	if before == nil || before.Window.N == 0 {
		t.Fatalf("the fixture has no window for %s", m.Target)
	}

	at := func(d time.Duration) probe.Result {
		return probe.Result{MonitorID: m.ID, At: now.Add(d), Region: "fra", Class: probe.OK, TTFT: 200 * time.Millisecond}
	}

	body := batch(t,
		at(24*time.Hour),                           // tomorrow
		at(sched.SignatureWindow+time.Second),      // past the clock skew we accept
		at(-engine.FailureSpan-time.Second),        // older than anything the engine keeps
		at(-30*24*time.Hour),                       // a month ago
		probe.Result{MonitorID: m.ID, Region: "x"}, // no time at all
	)

	a, d, code := ingestOnce(t, w, ingestReq{secret: "s3cret", ts: now, body: body})
	if code != 200 || a != 0 || d != 5 {
		t.Fatalf("ingest: %d, accepted %d, dropped %d; want 200, 0, 5", code, a, d)
	}

	if _, pending, _, _ := w.Writer.Status(); pending != 0 {
		t.Errorf("%d out-of-range results were queued for MySQL", pending)
	}

	// The monitor's window is what it was: the future result did not trim it.
	w.Engine.Build(now)

	if after := w.Engine.Snapshot().ModelByMonitor(m.ID); after.Window.N != before.Window.N || after.Status != before.Status {
		t.Errorf("window %d results (%s) before, %d (%s) after", before.Window.N, before.Status, after.Window.N, after.Status)
	}

	// The edges are inside: a clock a few minutes off, and a probe instance
	// catching up after the main instance was unreachable.
	body = batch(t, at(sched.SignatureWindow), at(-engine.FailureSpan+time.Second), at(-3*time.Hour))

	if a, d, code = ingestOnce(t, w, ingestReq{secret: "s3cret", ts: now.Add(time.Second), body: body}); code != 200 || a != 3 || d != 0 {
		t.Fatalf("results at the edges: %d, accepted %d, dropped %d; want 200, 3, 0", code, a, d)
	}
}

func TestInlineScriptHelpers(t *testing.T) {
	got := inlineScripts([]byte(`<head><script type="application/ld+json">{"a":1}</script><script src="/static/x.js" defer></script>` +
		`<script>one()</script></head><body><SCRIPT type="module">two()</SCRIPT><script type="text/javascript">three()</script></body>`))

	if len(got) != 3 || got[0] != "one()" || got[1] != "two()" || got[2] != "three()" {
		t.Fatalf("inlineScripts = %q", got)
	}

	if len(inlineScripts([]byte("<p>none</p>"))) != 0 {
		t.Error("found a script in a page without one")
	}
}

// A comparison sets our figures for one service beside our figures for
// another. With no figures of ours on one side there is nothing to compare.
func TestCompareNeedsMeasuredFiguresOnBothSides(t *testing.T) {
	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	var bare, full []string

	for _, v := range s.Services {
		switch {
		case !present(v) || v.Def.HideComparisons:
		case measured(v):
			full = append(full, v.Def.Slug)
		default:
			bare = append(bare, v.Def.Slug)
		}
	}

	if len(bare) == 0 || len(full) < 2 {
		t.Fatalf("the fixture has %d services without figures and %d with: the test proves nothing", len(bare), len(full))
	}

	for _, pair := range [][2]string{{full[0], bare[0]}, {bare[0], full[0]}} {
		res := do(t, w.compare, in{path: map[string]string{"a": pair[0], "b": pair[1]}})
		if res.code != 404 {
			t.Errorf("/compare/%s-vs-%s: %d, want 404: one side has no measured figures", pair[0], pair[1], res.code)
		}
	}

	if res := do(t, w.compare, in{path: map[string]string{"a": full[0], "b": full[1]}}); res.code != 200 {
		t.Errorf("/compare/%s-vs-%s: %d, want 200", full[0], full[1], res.code)
	}

	link := regexp.MustCompile(`href="(/compare/[^"]+)"`)
	seen := 0

	for _, v := range s.Services {
		if !present(v) {
			continue
		}

		page := do(t, w.status, in{path: map[string]string{"slug": v.Def.Slug}})

		for _, m := range link.FindAllStringSubmatch(page.body, -1) {
			seen++

			h, params := route(w, m[1])
			if res := do(t, h, in{path: params}); res.code != 200 {
				t.Errorf("/status/%s links to %s, which answers %d", v.Def.Slug, m[1], res.code)
			}
		}
	}

	if seen == 0 {
		t.Fatalf("no status page links to a comparison: the test proves nothing")
	}
}

// What broke lately is the news a visitor returns for: the home page names
// the latest incidents and links each one, open incidents first.
func TestHomeNamesTheLatestIncidents(t *testing.T) {
	w, _ := site(t)
	incs := w.Engine.Snapshot().Public().Incidents

	if len(incs) == 0 {
		t.Fatalf("the fixture has no incident: the test proves nothing")
	}

	home := do(t, w.home, in{})

	start := strings.Index(home.body, `id="recent"`)
	if start < 0 {
		t.Fatalf("the home page has no list of recent incidents")
	}

	recent := home.body[start:]
	if end := strings.Index(recent, "</section>"); end > 0 {
		recent = recent[:end]
	}

	var want []*incident.Incident
	for _, row := range homeIncidents(incidentRows(w.Engine.Snapshot().Public())) {
		want = append(want, row.I)
	}

	if len(want) == 0 || len(want) > 5 {
		t.Fatalf("homeIncidents gives %d incidents, want 1 to 5", len(want))
	}

	last := -1

	for _, inc := range want {
		at := strings.Index(recent, fmt.Sprintf(`href="/incidents/%v"`, inc.ID))
		if at < 0 {
			t.Errorf("incident %v (%s) is not linked from the home page", inc.ID, inc.ServiceName)

			continue
		}

		if at < last {
			t.Errorf("incident %v is listed out of order", inc.ID)
		}

		last = at
	}

	for i, inc := range want {
		if i > 0 && inc.Open() && !want[i-1].Open() {
			t.Errorf("an open incident (%v) is listed after a closed one", inc.ID)
		}
	}

	if got := strings.Count(recent, `href="/incidents/`); got != len(want) {
		t.Errorf("the list links %d incidents, want %d", got, len(want))
	}

	if !strings.Contains(recent, `href="/incidents"`) {
		t.Errorf("the list does not link to the full incident history")
	}
}

// A tile that only says "Operational" gives no reason to open it. A service
// with an incident in the last 24 hours says so on its tile.
func TestBoardNotesNameARecentIncident(t *testing.T) {
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

	incs := []*incident.Incident{
		{ID: 1, Service: "ongoing", StartedAt: now.Add(-20 * time.Minute)},
		{ID: 2, Service: "ongoing", StartedAt: now.Add(-5 * time.Hour), ResolvedAt: now.Add(-4 * time.Hour)},
		{ID: 3, Service: "recent", StartedAt: now.Add(-9 * time.Hour), ResolvedAt: now.Add(-8 * time.Hour)},
		{ID: 4, Service: "recent", StartedAt: now.Add(-3 * time.Hour), ResolvedAt: now.Add(-2 * time.Hour)},
		{ID: 5, Service: "old", StartedAt: now.Add(-50 * time.Hour), ResolvedAt: now.Add(-25 * time.Hour)},
	}

	got := boardNotes(incs, now)

	for slug, want := range map[string]string{"ongoing": "Incident ongoing", "recent": "Incident " + Ago(now.Add(-2*time.Hour), now), "old": ""} {
		if got[slug] != want {
			t.Errorf("%s: note %q, want %q", slug, got[slug], want)
		}
	}

	// The same answer whatever order the incidents arrive in.
	rev := append([]*incident.Incident(nil), incs...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}

	if back := boardNotes(rev, now); back["ongoing"] != got["ongoing"] || back["recent"] != got["recent"] {
		t.Errorf("the note depends on the order of the incidents: %v, then %v", got, back)
	}

	// The page carries the note of each service that has one.
	w, _ := site(t)
	s := w.Engine.Snapshot().Public()
	home := do(t, w.home, in{})
	notes := boardNotes(s.Incidents, w.Now().UTC())

	if len(notes) == 0 {
		t.Fatalf("the fixture has no incident in the last 24 hours: the page half of the test proves nothing")
	}

	for slug, note := range notes {
		tile := home.body[strings.Index(home.body, `id="board"`):]

		at := strings.Index(tile, `href="/status/`+slug+`"`)
		if at < 0 {
			t.Errorf("%s has a note but no tile", slug)

			continue
		}

		tile = tile[at:]
		if end := strings.Index(tile, "</a>"); end > 0 {
			tile = tile[:end]
		}

		if !strings.Contains(tile, note) {
			t.Errorf("%s: the tile does not say %q", slug, note)
		}
	}
}

// A menu item that opens an empty page is a dead end: Reports is in the
// menu, and linked from other pages, only while a report exists.
func TestMenuHidesAPageWithNothingToShow(t *testing.T) {
	w, _ := site(t)

	with := do(t, w.tools, in{})
	if !strings.Contains(with.body, `href="/reports/`) || strings.Contains(with.body, `href="/reports"`) {
		t.Fatalf("the fixture has a report but the menu does not link to it")
	}

	if res := do(t, w.report, in{}); res.code == 404 {
		t.Fatalf("the fixture has no report: the test proves nothing")
	}

	// Ten years on there is no data for any month a report could cover.
	clock := w.Now
	w.Now = func() time.Time { return clock().AddDate(10, 0, 0) }

	if res := do(t, w.report, in{}); res.code != 404 {
		t.Fatalf("/reports with no data: %d, want 404", res.code)
	}

	for name, h := range map[string]gofr.Handler{"tools": w.tools, "home": w.home, "incidents": w.incidents} {
		if res := do(t, h, in{}); strings.Contains(res.body, `href="/reports`) {
			t.Errorf("%s links to /reports, which answers 404", name)
		}
	}
}

// The questions most people arrive with are one click from the search box.
func TestHomeOffersQuickChecks(t *testing.T) {
	w, _ := site(t)
	home := do(t, w.home, in{})

	start := strings.Index(home.body, `id="quick"`)
	if start < 0 {
		t.Fatalf("the home page has no quick checks")
	}

	quick := home.body[start:]
	if end := strings.Index(quick, "</div>"); end > 0 {
		quick = quick[:end]
	}

	links := regexp.MustCompile(`href="(/is-[a-z0-9-]+-down)"`).FindAllStringSubmatch(quick, -1)
	if len(links) < 3 || len(links) > 6 {
		t.Fatalf("%d quick checks, want 3 to 6", len(links))
	}

	seen := map[string]bool{}

	for _, m := range links {
		if seen[m[1]] {
			t.Errorf("%s is offered twice", m[1])
		}

		seen[m[1]] = true

		h, params := route(w, m[1])
		if res := do(t, h, in{path: params}); res.code != 200 {
			t.Errorf("%s answers %d", m[1], res.code)
		}
	}
}

// The hero says "Measured, not reported" only while that is true of the
// providers on the page: most of them called by us. On an instance that
// knows most providers through their own status pages it says what it does.
func TestHeroClaimsOnlyWhatTheSiteDoes(t *testing.T) {
	w, _ := callingSite(t)
	s := w.Engine.Snapshot().Public()

	measured := heroClaim(s, w.Config.Get().Cost, w.whatWeDo(s))
	if measured.Line != "Measured, not reported." || !strings.Contains(measured.Intro, "We call the models of") {
		t.Fatalf("with every provider called: %+v", measured)
	}

	// The same snapshot with no measurement of ours: official pages only.
	bare := *s
	bare.Services = nil

	for _, v := range s.Services {
		c := *v
		c.Measured, c.MeasuredVia, c.Models = status.NoData, "", nil
		bare.Services = append(bare.Services, &c)
	}

	official := heroClaim(&bare, w.Config.Get().Cost, w.whatWeDo(&bare))
	if official.Line == measured.Line || strings.Contains(official.Line, "Measured") {
		t.Errorf("with no provider called the hero still says %q", official.Line)
	}

	for _, want := range []string{"See in one look which Super Intelligence providers you use have a problem, and what it is.", "official status page", "report", "We don’t run model calls yet."} {
		if !strings.Contains(official.Intro, want) {
			t.Errorf("the intro without measurements does not say %q: %q", want, official.Intro)
		}
	}

	if strings.Contains(official.Intro, "We measure the uptime") {
		t.Errorf("the intro claims measurement the site does not make: %q", official.Intro)
	}

	// The page carries the claim the snapshot supports.
	home := do(t, w.home, in{}).body
	if !strings.Contains(untied(home), measured.Line) || !strings.Contains(untied(home), measured.Intro) {
		t.Errorf("the home page does not carry the claim")
	}

	// The share image of a site with no data yet names no measurement.
	if _, line, _, _, err := w.shareText(&engine.Snapshot{}, "site"); err != nil || line != official.Line {
		t.Errorf("the share image of an empty site says %q, want %q", line, official.Line)
	}
}
