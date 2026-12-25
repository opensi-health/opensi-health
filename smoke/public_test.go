package smoke

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// site is what the tests need to know about the running catalog. It is read
// from the site itself, so a catalog change does not break the tests.
type site struct {
	slugs    []string
	slug     string // a service with a first-token chart
	other    string // another service, for the comparison page
	model    string // /status/<slug>/<model>
	incident string // /incidents/<id>
	month    string // /reports/<month>
	category string // /tools/<category>
}

var (
	siteOnce sync.Once
	siteVal  site
	siteErr  string
)

func discover(t *testing.T) site {
	t.Helper()
	need(t)

	siteOnce.Do(func() {
		var st struct {
			Data struct {
				Services []struct {
					Slug     string `json:"slug"`
					Category string `json:"category"`
					TTFT     *int64 `json:"p95_ttft_ms"`
				} `json:"services"`
			} `json:"data"`
		}

		a := get(t, "/api/v1/status")
		if err := json.Unmarshal([]byte(a.Body), &st); err != nil || len(st.Data.Services) < 2 {
			siteErr = "/api/v1/status did not list at least two services: " + a.Body[:min(len(a.Body), 200)]

			return
		}

		for _, s := range st.Data.Services {
			siteVal.slugs = append(siteVal.slugs, s.Slug)

			if s.TTFT != nil && siteVal.slug == "" {
				siteVal.slug, siteVal.category = s.Slug, s.Category
			} else if s.TTFT != nil && siteVal.other == "" {
				siteVal.other = s.Slug
			}
		}

		if siteVal.slug == "" || siteVal.other == "" {
			siteErr = "no two services with first-token measurements; was the database seeded?"

			return
		}

		first := func(path, pattern string) string {
			m := regexp.MustCompile(pattern).FindStringSubmatch(get(t, path).Body)
			if m == nil {
				siteErr = path + " has no link matching " + pattern

				return ""
			}

			return m[1]
		}

		siteVal.model = first("/status/"+siteVal.slug, `href="/status/`+regexp.QuoteMeta(siteVal.slug)+`/([^"]+)"`)
		siteVal.incident = first("/incidents", `href="/incidents/([0-9]+)"`)

		r := get(t, "/reports")
		if m := regexp.MustCompile(`^/reports/([0-9]{4}-[0-9]{2})$`).FindStringSubmatch(r.Location); m != nil {
			siteVal.month = m[1]
		} else {
			siteErr = "/reports did not redirect to a month: HTTP " + r.Type + " " + r.Location
		}
	})

	if siteErr != "" {
		fatalf(t, "cannot read the catalog from the site: %s", siteErr)
	}

	return siteVal
}

// monthName is a month as a report's heading names it: "December 2026".
func monthName(month string) string {
	at, err := time.Parse("2006-01", month)
	if err != nil {
		return month
	}

	return at.Format("January 2006")
}

// TestPublicPagesLoad opens every public page route in the browser: HTTP 200,
// a title, a heading, no console error and no failed request.
func TestPublicPagesLoad(t *testing.T) {
	s := discover(t)
	p := open(t)

	pages := []struct{ path, heading string }{
		{"/", "See which AI services are down"},
		{"/status/" + s.slug, ""},
		{"/status/" + s.slug + "/" + s.model, ""},
		{"/is-" + s.slug + "-down", "down right now?"},
		{"/tools", "Every Super Intelligence service"},
		{"/tools/" + s.category, "live status"},
		{"/incidents", "Incidents we recorded"},
		{"/incidents/" + s.incident, ""},
		{"/compare/" + s.slug + "-vs-" + s.other, " vs "},
		{"/fastest-llm-api", "Fastest LLM API"},
		{"/drift", "Did your model quietly change?"},
		{"/reports/" + s.month, monthName(s.month)},
		{"/methodology", ""},
		{"/how-uptime-is-counted", "How uptime is counted"},
		{"/pricing", "Pricing"},
		{"/about", ""},
		{"/privacy", ""},
		{"/terms", ""},
		{"/docs/api", "Data API"},
		{"/guides/mcp", "MCP"},
		{"/signin", "Sign in"},
	}

	for _, pg := range pages {
		p.see(pg.path, p.goTo(pg.path), 200, pg.heading)
		p.page("page " + pg.path)

		if loc := p.location(); loc != pg.path {
			failf(t, "%s: the browser ended on %s", pg.path, loc)
		}

		// Sign-in stands on its own, centered, with the logo as its way home.
		if pg.path == "/signin" {
			if p.has("header") || p.has("footer") || !p.has(`.auth > a.brand[href="/"]`) {
				failf(t, "/signin: want its own layout, with the logo and no site header or footer")
			}
		} else if !p.has(`header a[href="/"]`) || !p.has(`footer nav[aria-label^="Footer"]`) {
			failf(t, "%s: the page is missing the site header or footer", pg.path)
		}

		if !p.is(`getComputedStyle(document.body).fontFamily.length > 0 && document.styleSheets.length > 0`) {
			failf(t, "%s: no stylesheet applied", pg.path)
		}

		if bad := p.str(`[...document.querySelectorAll("[data-chart]")].filter(function (c) { try { var d = JSON.parse(c.getAttribute("data-chart")); return !(d.x.length >= 2 && d.label.length === d.x.length && d.value.length === d.name.length && d.value.every(v => v.length === d.x.length) && c.querySelector("svg polyline")); } catch (e) { return true; } }).length`); bad != "0" {
			failf(t, "%s: %s charts carry a data-chart that charts.js cannot use", pg.path, bad)
		}

		if p.is(`window.posthog`) || p.has(`script[src*="posthog"]`) {
			failf(t, "%s: analytics is loaded although POSTHOG_KEY is empty", pg.path)
		}

		p.clean(pg.path)
	}

	// /reports is a redirect to the newest month.
	p.see("/reports", p.goTo("/reports"), 200, monthName(s.month))

	if loc := p.location(); loc != "/reports/"+s.month {
		failf(t, "/reports: landed on %s, want /reports/%s", loc, s.month)
	}

	p.clean("/reports")

	// A model's figure and the day bars under it count the same days (I40).
	path := "/status/" + s.slug + "/" + s.model
	p.see(path, p.goTo(path), 200, "")

	figure := p.str(`(([...document.querySelectorAll("main dl.facts dt")].map(e => e.textContent.trim()).find(x => x.startsWith("Uptime · ") && !x.endsWith("hours")) || "").match(/(\d+) days?$/) || ["", ""])[1]`)
	strip := p.str(`(([...document.querySelectorAll("main h2")].map(e => e.textContent.trim()).find(x => x.startsWith("Status by day · ")) || "").match(/(\d+) days?$/) || ["", ""])[1]`)

	if figure != "" && figure != strip {
		failf(t, "%s: the figure says %s days and the day bars %s", path, figure, strip)
	}

	p.clean(path)
}

// TestEverySitemapURLLoads asks for every URL the site itself advertises.
func TestEverySitemapURLLoads(t *testing.T) {
	discover(t)

	sm := get(t, "/sitemap.xml")
	locs := regexp.MustCompile(`<loc>([^<]+)</loc>`).FindAllStringSubmatch(sm.Body, -1)

	if len(locs) < 50 {
		fatalf(t, "/sitemap.xml lists %d URLs, want the whole site", len(locs))
	}

	type result struct{ path, problem string }

	var (
		wg   sync.WaitGroup
		work = make(chan string)
		out  = make(chan result, len(locs))
	)

	for range 6 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for path := range work {
				a, err := request("GET", path, nil, nil)

				switch {
				case err != nil:
					out <- result{path, err.Error()}
				case a.Status != 200:
					out <- result{path, fmt.Sprintf("HTTP %d %s", a.Status, a.Location)}
				case !strings.Contains(a.Body, "<h1"):
					out <- result{path, "no <h1>"}
				}
			}
		}()
	}

	for _, l := range locs {
		u := l[1]
		if !strings.HasPrefix(u, baseURL+"/") && u != baseURL && u != baseURL+"/" {
			failf(t, "/sitemap.xml: %s is not under BASE_URL %s", u, baseURL)

			continue
		}

		path := strings.TrimPrefix(u, baseURL)
		if path == "" {
			path = "/"
		}

		work <- path
	}

	close(work)
	wg.Wait()
	close(out)

	bad := 0

	for r := range out {
		bad++

		failf(t, "sitemap URL %s: %s", r.path, r.problem)
	}

	t.Logf("%d of %d sitemap URLs answered 200 with a heading", len(locs)-bad, len(locs))
}

// TestMachineEndpoints covers what is served to programs rather than people.
func TestMachineEndpoints(t *testing.T) {
	s := discover(t)

	check := func(path, wantType string, markers ...string) answer {
		t.Helper()

		a := get(t, path)
		if a.Status != 200 {
			failf(t, "%s: HTTP %d, want 200", path, a.Status)
		}

		if !strings.HasPrefix(a.Type, wantType) {
			failf(t, "%s: Content-Type %q, want %s", path, a.Type, wantType)
		}

		for _, m := range markers {
			if !strings.Contains(a.Body, m) {
				failf(t, "%s: the body does not contain %q", path, m)
			}
		}

		return a
	}

	check("/badge/"+s.slug+".svg", "image/svg+xml", "<svg", s.slug)
	check("/embed/"+s.slug, "text/html", "<title>", `href="`+baseURL+`/status/`+s.slug+`"`, `target="_blank"`, "OpenSI Health")

	for _, path := range []string{"/og/" + s.slug + ".png", "/og/site.png"} {
		if a := check(path, "image/png"); !strings.HasPrefix(a.Body, "\x89PNG\r\n") {
			failf(t, "%s: the body is not a PNG", path)
		}
	}

	check("/sitemap.xml", "application/xml", "<urlset", "<loc>"+baseURL+"/status/"+s.slug+"</loc>")
	check("/robots.txt", "text/plain", "User-agent:", "Sitemap: "+baseURL+"/sitemap.xml")
	check("/rss/incidents.xml", "application/rss+xml", "<rss", "<item>", baseURL+"/incidents/")
	check("/docs/api", "text/html", "Data API", "/api/v1/openapi.json")

	var spec struct {
		OpenAPI string `json:"openapi"`
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths map[string]map[string]any `json:"paths"`
	}

	oa := check("/api/v1/openapi.json", "application/json")
	if err := json.Unmarshal([]byte(oa.Body), &spec); err != nil || !strings.HasPrefix(spec.OpenAPI, "3.") {
		failf(t, "/api/v1/openapi.json: not an OpenAPI 3 document (openapi=%q, err=%v)", spec.OpenAPI, err)
	}

	if len(spec.Servers) == 0 || spec.Servers[0].URL != baseURL+"/api/v1" {
		failf(t, "/api/v1/openapi.json: servers is %+v, want %s/api/v1", spec.Servers, baseURL)
	}

	for _, path := range []string{"/status", "/services/{slug}", "/incidents", "/monitors/{id}/metrics", "/drift/{monitor_id}", "/report/{slug}"} {
		if _, ok := spec.Paths[path]; !ok {
			failf(t, "/api/v1/openapi.json: does not describe %s", path)
		}
	}

	var st struct {
		Data struct {
			Sample   bool `json:"sample_data"`
			Services []struct {
				Slug, Status, URL string
			} `json:"services"`
		} `json:"data"`
	}

	sa := check("/api/v1/status", "application/json")
	if err := json.Unmarshal([]byte(sa.Body), &st); err != nil || len(st.Data.Services) == 0 {
		fatalf(t, "/api/v1/status: no services in the answer: %v", err)
	}

	if !st.Data.Sample {
		failf(t, "/api/v1/status: sample_data is false on a server running only simulated probes")
	}

	if svc := st.Data.Services[0]; svc.Status == "" || svc.URL != baseURL+"/status/"+svc.Slug {
		failf(t, "/api/v1/status: first service is %+v, want a status and its page URL", svc)
	}

	// The keyed endpoints refuse without a key, as JSON.
	for _, path := range []string{"/api/v1/services/" + s.slug, "/api/v1/incidents", "/api/v1/monitors/1/metrics", "/api/v1/drift/1"} {
		a := get(t, path)
		if a.Status != 401 || !strings.Contains(a.Body, "X-API-Key") {
			failf(t, "%s without a key: HTTP %d %q, want 401 naming the X-API-Key header", path, a.Status, a.Body)
		}
	}

	// Static files: hashed URLs are cacheable for good.
	home := get(t, "/").Body

	m := regexp.MustCompile(`href="(/static/look\.css\?v=[0-9a-f]+)"`).FindStringSubmatch(home)
	if m == nil {
		fatalf(t, "/: no hashed stylesheet link")
	}

	css := check(m[1], "text/css")
	if cc := css.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		failf(t, "%s: Cache-Control %q, want immutable", m[1], cc)
	}

	check("/static/charts.js", "text/javascript", "data-chart")
	check("/static/htmx.min.js", "text/javascript", "htmx")
	check("/static/favicon.svg", "image/svg+xml", "<svg")
	check("/static/apple-touch-icon.png", "image/png", "PNG")
	check("/favicon.ico", "image/x-icon", "PNG")

	if a := get(t, "/static/nope.css"); a.Status != 404 {
		failf(t, "/static/nope.css: HTTP %d, want 404", a.Status)
	}

	// Sign-in routes that are off or need a token answer as a page, not a 500.
	if a := get(t, "/auth/google"); a.Status != 404 {
		failf(t, "/auth/google with Google sign-in unconfigured: HTTP %d, want 404", a.Status)
	}

	if a := get(t, "/auth/google/callback?code=x&state=y"); a.Status != 404 {
		failf(t, "/auth/google/callback with Google sign-in unconfigured: HTTP %d, want 404", a.Status)
	}

	if a := get(t, "/.well-known/alive"); a.Status != 200 {
		failf(t, "/.well-known/alive: HTTP %d", a.Status)
	}
}

// TestNotFoundIsAStyledPage: a URL that names nothing gets the site's own
// 404 page, never a 500 and never a bare error.
func TestNotFoundIsAStyledPage(t *testing.T) {
	s := discover(t)
	p := open(t)

	for _, path := range []string{
		"/status/no-such-service",
		"/status/" + s.slug + "/no-such-model",
		"/is-no-such-service-down",
		"/tools/no-such-category",
		"/incidents/999999999",
		"/incidents/not-a-number",
		"/reports/1999-01",
		"/compare/no-such-service-vs-" + s.slug,
		"/embed/no-such-service",
	} {
		st := p.goTo(path)
		p.page("not found " + path)
		if st != 404 {
			failf(t, "%s: HTTP %d, want 404", path, st)
		}

		if h := p.h1(); h != "That page isn’t here" {
			failf(t, "%s: the answer is not the styled 404 page: heading %q, body starts %q", path, h, firstLine(p.body()))
		}

		if !p.has(`main a[href="/"]`) || !p.has(`main a[href="/tools"]`) {
			failf(t, "%s: the 404 page offers no way back (links to / and /tools)", path)
		}

		p.clean(path, "HTTP 404")
	}

	// The two links on the 404 page work.
	p.goTo("/status/no-such-service")
	p.see("404 page: Live status", p.clickThrough("404 page: Live status", `main a[href="/"]`), 200, "See which AI services are down")
	p.goTo("/status/no-such-service")
	p.see("404 page: All Super Intelligence services", p.clickThrough("404 page: All Super Intelligence services", `main a[href="/tools"]`), 200, "Every Super Intelligence service")
	p.clean("404 page links", "HTTP 404")

	// A missing image is a 404 too, whatever its body.
	if a := get(t, "/badge/no-such-service.svg"); a.Status != 404 {
		failf(t, "/badge/no-such-service.svg: HTTP %d, want 404", a.Status)
	}

	if a := get(t, "/og/no-such-service.png"); a.Status != 404 && a.Status != 200 {
		failf(t, "/og/no-such-service.png: HTTP %d, want 404 or the site image", a.Status)
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}

	if len(s) > 120 {
		s = s[:120]
	}

	return s
}

// TestCrossSitePostsRefused: the public forms carry no token (their pages are
// cached), so a POST that a browser marks as cross-site must be refused.
func TestCrossSitePostsRefused(t *testing.T) {
	s := discover(t)
	evil := map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}

	for path, form := range map[string]url.Values{
		"/signin":           {"email": {email("xsite")}},
		"/newsletter":       {"email": {email("xsite")}},
		"/suggest":          {"name": {"Cross-site"}},
		"/report/" + s.slug: {},
	} {
		a := call(t, "POST", path, form, evil)
		if a.Status != 403 {
			failf(t, "cross-site POST %s: HTTP %d, want 403", path, a.Status)
		}

		if !strings.Contains(a.Body, "<h1") {
			failf(t, "cross-site POST %s: the refusal is not a page: %q", path, firstLine(a.Body))
		}
	}

	// Unsigned webhooks and ingest batches are refused, not processed.
	for _, path := range []string{"/webhooks/stripe", "/webhooks/razorpay", "/internal/ingest"} {
		a := call(t, "POST", path, url.Values{"x": {"y"}}, nil)
		if a.Status < 400 || a.Status >= 500 {
			failf(t, "unsigned POST %s: HTTP %d, want a 4xx refusal", path, a.Status)
		}
	}
}

// TestUnknownPathIsAStyledPage: a mistyped address, one that matches no
// route at all, is still answered by the site.
func TestUnknownPathIsAStyledPage(t *testing.T) {
	need(t)
	p := open(t)

	for _, path := range []string{"/no-such-page", "/app/no-such-page", "/status/no-such-provider/x/y"} {
		st := p.goTo(path)
		p.page("not found " + path)
		if st != 404 {
			failf(t, "%s: HTTP %d, want 404", path, st)
		}

		if h := p.h1(); h != "That page isn’t here" {
			bug(t, "%s: a visitor gets a bare JSON error instead of the site's 404 page: HTTP %d, body %q (routes that match nothing fall through to GoFr's default handler; the styled page is only used when a registered route does not find its slug)", path, st, firstLine(p.body()))
		}

		p.clean(path, "HTTP 404")
	}
}

// The addresses people type or guess for a part of their account lead to
// that part of the dashboard, never to a 404; with nobody signed in a page of
// the dashboard goes on to the sign-in page, which comes back to it.
func TestAccountAddressesLeadToTheDashboard(t *testing.T) {
	for path, want := range map[string]string{
		"/account":    "/app/settings",
		"/app/alerts": "/signin?next=%2Fapp%2Falerts", "/app/billing": "/signin?next=%2Fapp%2Fbilling",
		"/app/settings": "/signin?next=%2Fapp%2Fsettings", "/app/keys": "/signin?next=%2Fapp%2Fkeys",
	} {
		a := call(t, "GET", path, nil, nil)
		if a.Status/100 != 3 || a.Location != want {
			failf(t, "GET %s = %d to %q, want a redirect to %s", path, a.Status, a.Location, want)
		}
	}

	// /alerts needs no account: it is the page that sets alerts up.
	if a := call(t, "GET", "/alerts", nil, nil); a.Status != 200 || !strings.Contains(a.Body, "<h1>Set up alerts</h1>") {
		failf(t, "GET /alerts = %d to %q, want the page that sets up alerts", a.Status, a.Location)
	}
}

// The top of each family of pages leads to the page that answers it, not to a 404; /report goes to the
// reports.
func TestHubsAnswer(t *testing.T) {
	for path, to := range map[string]string{
		"/status": "/tools", "/outages": "/incidents", "/uptime": "/reports", "/latency": "/fastest-llm-api",
		"/errors": "/down-or-me#codes", "/alternatives": "/compare", "/use-cases": "/guides",
	} {
		// The two that come and go with the data are kept by no browser.
		want := 301
		if path == "/uptime" || path == "/latency" {
			want = 302
		}

		a := call(t, "GET", path, nil, nil)
		// Straight to the newest report, not by way of /reports.
		if path == "/uptime" && strings.HasPrefix(a.Location, "/reports/2") {
			to = a.Location
		}

		if a.Status != want || a.Location != to {
			failf(t, "GET %s = %d to %q, want %d to %s", path, a.Status, a.Location, want, to)
		}
	}

	if a := call(t, "GET", "/compare?a=openai&b=anthropic", nil, nil); a.Status != 303 || a.Location != "/compare/openai-vs-anthropic" {
		failf(t, "two services picked on /compare = %d to %q, want their page", a.Status, a.Location)
	}

	if a := call(t, "GET", "/compare", nil, nil); a.Status != 200 || !strings.Contains(a.Body, `<select id="pick-a"`) {
		failf(t, "GET /compare = %d, want two services to pick", a.Status)
	}

	if a := call(t, "GET", "/report", nil, nil); a.Status != 301 || a.Location != "/reports" {
		failf(t, "GET /report = %d to %q, want 301 to /reports", a.Status, a.Location)
	}
}

// The pages with code and wide tables hold them, and a Copy button stands
// under the code it copies, not over it.
func TestCodeAndTablesKeepToTheirPage(t *testing.T) {
	p := open(t)

	const covered = `[...document.querySelectorAll("main pre + button[data-copy]")].filter(b => b.getBoundingClientRect().top < b.previousElementSibling.getBoundingClientRect().bottom).length`

	for _, path := range []string{"/docs/api", "/guides/mcp"} {
		for _, w := range []int64{390, 768, 1280} {
			p.wide(w)
			p.goTo(path)

			if over := p.num(`document.documentElement.scrollWidth - innerWidth`); over > 0 {
				failf(t, "%s at %dpx scrolls sideways by %v px", path, w, over)
			}

			if n := p.num(covered); n != 0 {
				failf(t, "%s at %dpx: %v Copy buttons cover the code above them", path, w, n)
			}
		}

		if path == "/guides/mcp" && !p.has(`main pre + button[data-copy]`) {
			failf(t, "%s has no code with a Copy button", path)
		}
	}
}
