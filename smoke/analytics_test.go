package smoke

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	cdppage "github.com/chromedp/cdproto/page"
)

// Product analytics and the Content-Security-Policy, in a real browser.
//
// The default run has analytics off (run.sh blanks POSTHOG_KEY), and
// TestAnalyticsOff proves that nothing of it is on any page. The other half
// needs a server that was told where "PostHog" is before it started, so it
// is a run of its own:
//
//	bash smoke/run.sh --analytics
//
// which points POSTHOG_HOST at a port on 127.0.0.1 and runs only
// TestAnalyticsOn. That test listens on the port itself: a collector that
// stands in for PostHog's ingestion host and for the host its library is
// served from. Nothing leaves the machine, and no real PostHog code runs:
// what is proved is our side (the tag, the static bootstrap, the policy),
// not that PostHog's own library is content with the policy.

// analyticsAddr is the 127.0.0.1:port the server was started with as its
// PostHog host, or "" in the default run.
var analyticsAddr = os.Getenv("SMOKE_ANALYTICS_ADDR")

const (
	analyticsKey = "phc_smoke_not_a_real_key" // what run.sh --analytics sets

	cspOff = "base-uri 'self'; object-src 'none'; form-action 'self'; script-src 'self'; frame-ancestors 'none'"

	// Everything the browser refuses under the policy is collected here; a
	// document starts with an empty list.
	watchPolicy = `window.__csp = []; document.addEventListener('securitypolicyviolation', function (e) {
		window.__csp.push(e.effectiveDirective + ' blocked ' + (e.blockedURI || 'inline'));
	});`
)

// watchCSP makes every document of the tab record what its policy blocks.
func (p *tab) watchCSP() {
	p.t.Helper()
	p.run("watch the policy", waitFor, command(cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{Source: watchPolicy}))
}

// blocked is what the policy has refused on the current document.
func (p *tab) blocked() string {
	return p.str(`(window.__csp || ["the watcher is missing"]).join("; ")`)
}

// enforced proves the policy is applied by the browser, and that blocked
// would say so: a script put into the page is refused and recorded.
func (p *tab) enforced(where string) {
	p.t.Helper()

	before := p.num(`window.__csp.length`)

	p.run(where+": inject a script", waitFor, script(`(function () {
		var s = document.createElement('script');
		s.textContent = 'window.__injected = 1';
		document.head.appendChild(s);
		var f = document.createElement('script');
		f.src = 'http://127.0.0.1:9/evil.js';
		document.head.appendChild(f);
	})()`))

	if !p.soon(fmt.Sprintf(`window.__csp.length >= %v`, before+2), waitFor) || p.is(`window.__injected`) {
		failf(p.t, "%s: the browser ran or loaded an injected script; blocked so far: %s", where, p.blocked())
	}

	// The two refusals just provoked are not the page's fault.
	p.run(where+": reset", waitFor, script(`window.__csp = []`))
	p.clean(where, "Content Security Policy", "127.0.0.1:9/evil.js")
}

// scripts lists the page's script elements: "src" for a file, "inline" for
// executable text. Data blocks (JSON-LD) are not scripts and are left out.
func (p *tab) scripts() []string {
	p.t.Helper()

	list := p.str(`[...document.scripts].filter(function (s) {
		return !s.type || /javascript|module/.test(s.type);
	}).map(function (s) { return s.getAttribute('src') || 'inline'; }).join("\n")`)

	return strings.Fields(list)
}

// TestAnalyticsOff: with POSTHOG_KEY empty, which is how this suite runs, no
// page carries an analytics tag, loads the bootstrap or talks to anyone, and
// the policy names no other origin. Scripts are files of ours and nothing
// else, signed out and signed in.
func TestAnalyticsOff(t *testing.T) {
	need(t)

	if analyticsAddr != "" {
		t.Skip("this run has analytics on (--analytics); the default run covers this")
	}

	if got := get(t, "/").Header.Get("Content-Security-Policy"); got != cspOff {
		t.Fatalf("Content-Security-Policy of / = %q\n                          want %q", got, cspOff)
	}

	p := open(t)
	p.watchCSP()

	look := func(where string) {
		t.Helper()

		for _, sel := range []string{`script[src*="analytics"]`, `script[src*="posthog"]`, `script[src*="array.js"]`, `[data-posthog-key]`, `[data-posthog-host]`, `[data-posthog-assets]`, `[data-posthog-id]`} {
			if p.has(sel) {
				failf(t, "%s: the page has %s although POSTHOG_KEY is empty", where, sel)
			}
		}

		if p.is(`window.posthog`) {
			failf(t, "%s: window.posthog exists although POSTHOG_KEY is empty", where)
		}

		if html := p.str(`document.documentElement.outerHTML`); strings.Contains(strings.ToLower(html), "posthog.com") || strings.Contains(html, "phc_") {
			failf(t, "%s: the document names a PostHog host or a project key", where)
		}

		// Scripts: our files only. The copy button's handler is one of them.
		list := p.scripts()
		if len(list) == 0 {
			failf(t, "%s: the page has no script at all", where)
		}

		site := false

		for _, src := range list {
			if !strings.HasPrefix(src, "/static/") || !strings.Contains(src, "?v=") {
				failf(t, "%s: a script that is not a versioned file of ours: %s", where, src)
			}

			site = site || strings.HasPrefix(src, "/static/site.js?v=")
		}

		if !site {
			failf(t, "%s: site.js is not loaded: %v", where, list)
		}

		// Nothing was asked of any other origin, and nothing was blocked.
		for _, h := range p.requests() {
			if !sameOrigin(h.URL) && !strings.HasPrefix(h.URL, "data:") && !strings.HasPrefix(h.URL, "blob:") {
				failf(t, "%s: a request to another origin: %s %s", where, h.Method, h.URL)
			}
		}

		if b := p.blocked(); b != "" {
			failf(t, "%s: the policy blocked something the page needs: %s", where, b)
		}

		p.clean(where)
	}

	p.see("/", p.goTo("/"), 200, "")
	look("/")

	service := p.str(`document.querySelector('a[href^="/status/"]').getAttribute("href")`)
	if service == "" {
		fatalf(t, "/: no link to a service page")
	}

	p.see(service, p.goTo(service), 200, "")
	look(service)

	p.see("/methodology", p.goTo("/methodology"), 200, "")
	look("/methodology")

	// The policy is the browser's to apply, not only a header we send.
	p.enforced("/methodology")

	p.signIn(email("analytics-off"))
	look("/app (signed in)")

	p.see("/ signed in", p.goTo("/"), 200, "")
	look("/ (signed in)")

	// The widget: framed by anyone, and still no script from anywhere else.
	embed := get(t, "/embed/"+strings.TrimPrefix(service, "/status/"))
	if got, want := embed.Header.Get("Content-Security-Policy"), strings.Replace(cspOff, "frame-ancestors 'none'", "frame-ancestors *", 1); embed.Status != 200 || got != want {
		failf(t, "/embed: HTTP %d, Content-Security-Policy %q, want %q", embed.Status, got, want)
	}
}

// --- the stand-in for PostHog ------------------------------------------------

// The library the bootstrap loads from <assets>/static/array.js. It has the
// four calls pulse.js makes and reports each to the ingestion host, the
// way the real one would: a request the policy must let through.
const standInLibrary = `window.posthog = (function () {
	var key = null, cfg = null, who = null;
	function send(event, props) {
		fetch(cfg.api_host + '/e/', { method: 'POST', keepalive: true, body: JSON.stringify({
			api_key: key, event: event, distinct_id: who, properties: props || {}, url: location.href,
			person_profiles: cfg.person_profiles
		}) });
	}
	return {
		init: function (k, c) { key = k; cfg = c; if (c.capture_pageview) send('$pageview'); },
		identify: function (id) { who = id; send('$identify'); },
		capture: send
	};
})();`

// seenRequest is one request the collector received, whole.
type seenRequest struct {
	Line string // method, URL and headers
	Body string
}

type browserEvent struct {
	Key        string         `json:"api_key"`
	Event      string         `json:"event"`
	ID         string         `json:"distinct_id"`
	Properties map[string]any `json:"properties"`
	URL        string         `json:"url"`
	Profiles   string         `json:"person_profiles"`
}

type collector struct {
	mu       sync.Mutex
	requests []seenRequest
	events   []browserEvent
	library  int

	// page says what the browser makes of it, for a failure message.
	page func() string
}

// collect listens on addr, which must be loopback, until the test ends.
func collect(t *testing.T, addr string) *collector {
	t.Helper()

	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("SMOKE_ANALYTICS_ADDR=%q: the collector listens on 127.0.0.1 and nowhere else", addr)
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("cannot listen on %s: %v", addr, err)
	}

	c := &collector{}

	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body

		if r.Header.Get("Content-Encoding") == "gzip" {
			if gz, err := gzip.NewReader(r.Body); err == nil {
				body = gz
			}
		}

		raw, _ := io.ReadAll(io.LimitReader(body, 4<<20))

		line := r.Method + " " + r.URL.String()
		for k, v := range r.Header {
			line += "\n" + k + ": " + strings.Join(v, ", ")
		}

		c.mu.Lock()
		c.requests = append(c.requests, seenRequest{Line: line, Body: string(raw)})

		if r.URL.Path == "/static/array.js" {
			c.library++
		}

		var e browserEvent
		if r.URL.Path == "/e/" && json.Unmarshal(raw, &e) == nil {
			c.events = append(c.events, e)
		}
		c.mu.Unlock()

		// The page is another origin; it may read the answer. The harness adds
		// a header of its own to every request of the tab (X-Smoke-Client),
		// which makes the browser ask first.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)

			return
		}

		if r.URL.Path == "/static/array.js" {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = io.WriteString(w, standInLibrary)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":1}`)
	})}

	go func() { _ = srv.Serve(ln) }()

	t.Cleanup(func() { _ = srv.Close() })

	return c
}

// event waits for a browser event that matches and returns it.
func (c *collector) event(t *testing.T, what string, match func(browserEvent) bool) browserEvent {
	t.Helper()

	deadline := time.Now().Add(waitFor)

	for {
		c.mu.Lock()

		for _, e := range c.events {
			if match(e) {
				c.mu.Unlock()

				return e
			}
		}

		got := fmt.Sprintf("%+v", c.events)

		for _, r := range c.requests {
			first, _, _ := strings.Cut(r.Line, "\n")
			got += "\n    " + first + " " + fmt.Sprintf("%.200q", r.Body)
		}
		c.mu.Unlock()

		if time.Now().After(deadline) {
			fatalf(t, "the collector never received %s; it has %s\n    the page: %s", what, got, c.page())
		}

		time.Sleep(40 * time.Millisecond)
	}
}

func (c *collector) count(match func(browserEvent) bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	n := 0

	for _, e := range c.events {
		if match(e) {
			n++
		}
	}

	return n
}

// TestAnalyticsOn runs only under `bash smoke/run.sh --analytics`: the server
// has a project key and a PostHog host, which is this test's collector on
// 127.0.0.1. Under the real policy header, in a real browser: the static
// bootstrap loads the library from the one origin the policy names, a page
// view, a copy click and an HTMX navigation are reported to the one origin
// the policy lets the page connect to, a signed-in visitor is identified by
// the opaque user_<id>, the address never leaves the site, and the policy
// blocks nothing the page needs while still refusing an injected script.
func TestAnalyticsOn(t *testing.T) {
	need(t)

	if analyticsAddr == "" {
		t.Skip("analytics is off in this run, as it should be; `bash smoke/run.sh --analytics` runs this test")
	}

	origin := "http://" + analyticsAddr
	c := collect(t, analyticsAddr)

	// The header, as sent.
	// The library and the events go through this site (/pulse), so the
	// policy names no other origin.
	want := "base-uri 'self'; object-src 'none'; form-action 'self'; script-src 'self'; connect-src 'self'; worker-src 'self' blob: data:; frame-ancestors 'none'"
	if got := get(t, "/").Header.Get("Content-Security-Policy"); got != want {
		t.Fatalf("Content-Security-Policy of / = %q\n                          want %q", got, want)
	}

	// A first visit on a phone: the menu opens over the cookie choices, so
	// every link of it can be pressed.
	small := open(t, phone())
	small.goTo("/")
	small.until("the cookie choices show", `!!document.querySelector("#consent") && !document.querySelector("#consent").hidden`)
	small.click("More", `.bar .more > summary`)
	small.until("the menu is open", `!!document.querySelector(".bar .more[open]")`)
	small.shot("first visit at 390 the menu over the cookie choices")

	if under := small.str(`[...document.querySelectorAll(".bar .menu a, .bar .menu button")].filter(e => { const r = e.getBoundingClientRect(); return !e.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)); }).map(e => e.textContent.trim()).join(", ")`); under != "" {
		failf(t, "/ at 390, first visit: the cookie choices lie over these links of the menu: %s", under)
	}

	p := open(t)
	p.watchCSP()
	p.allowClipboard()

	c.page = func() string {
		p.mu.Lock()
		defer p.mu.Unlock()

		return fmt.Sprintf("at %s; the policy blocked %q; the tab reports %q", p.location(), p.blocked(), p.issues)
	}

	// A page asks nothing of any other origin: the collector is reached
	// through this site.
	fine := func(where string) {
		t.Helper()

		if b := p.blocked(); b != "" {
			failf(t, "%s: the policy blocked something the page needs: %s", where, b)
		}

		for _, src := range p.scripts() {
			if src == "inline" {
				failf(t, "%s: the page has an inline script", where)
			}
		}

		p.clean(where)
	}

	tag := func(attr string) string {
		return p.str(`document.querySelector('script[src^="/static/pulse.js?v="]').getAttribute(` + q(attr) + `)`)
	}

	// --- signed out: a page view, no identity ---------------------------------
	p.see("/", p.goTo("/"), 200, "")

	if !p.soon(`window.posthog`, waitFor) {
		p.mu.Lock()
		issues := strings.Join(p.issues, "; ")
		p.mu.Unlock()

		c.mu.Lock()
		n := len(c.requests)
		c.mu.Unlock()

		fatalf(t, "/: the library never loaded from %s (the collector saw %d requests); the policy blocked: %q; the tab reports: %s; scripts: %v", origin, n, p.blocked(), issues, p.scripts())
	}

	view := c.event(t, "a page view of /", func(e browserEvent) bool { return e.Event == "$pageview" && e.URL == baseURL+"/" })
	if view.Key != analyticsKey || view.ID != "" || view.Profiles != "identified_only" {
		failf(t, "/: the page view is %+v, want the project key, no identity, identified_only", view)
	}

	if tag("data-posthog-key") != analyticsKey || tag("data-posthog-host") != "/pulse" || tag("data-posthog-assets") != "/pulse" {
		failf(t, "/: the analytics tag carries key %q, host %q, assets %q", tag("data-posthog-key"), tag("data-posthog-host"), tag("data-posthog-assets"))
	}

	if p.is(`document.querySelector('script[src^="/static/pulse.js?v="]').hasAttribute("data-posthog-id")`) {
		failf(t, "/: a signed-out visitor is given an identity: %q", tag("data-posthog-id"))
	}

	if !p.is(`window.posthog && document.querySelector('script[src="/pulse/static/array.js"]')`) {
		failf(t, "/: the library was not loaded through /pulse (collector %s)", origin)
	}

	fine("/ signed out")

	// --- a copy click: the button's own event, and the copy itself ------------
	p.see("/docs/api", p.goTo("/docs/api"), 200, "")

	name := p.str(`document.querySelector("button[data-copy]").getAttribute("data-event")`)
	if name == "" {
		fatalf(t, "/docs/api: the copy button names no event")
	}

	p.click("/docs/api", "button[data-copy]")

	click := c.event(t, "the copy click ("+name+")", func(e browserEvent) bool { return e.Event == name })
	if click.Properties["path"] != "/docs/api" || click.ID != "" {
		failf(t, "/docs/api: the copy click is %+v, want path /docs/api and no identity", click)
	}

	// Both listeners are on the same click: analytics must not cost the copy.
	p.until("/docs/api: the button shows its done state", `document.querySelector("button[data-copy]").textContent.trim() !== "" && document.querySelector("button[data-copy]").textContent.trim() === (document.querySelector("button[data-copy]").getAttribute("data-done") || "Copied")`)

	if got, err := eval[string](p, `navigator.clipboard.readText()`); err != nil || got != p.str(`document.querySelector("button[data-copy]").getAttribute("data-copy")`) {
		failf(t, "/: the clipboard holds %q (%v), not the snippet", got, err)
	}

	fine("/ after a click")

	// --- an HTMX navigation is a page view ------------------------------------
	// A range tab of a status page swaps the chart in place and pushes its URL
	// (hx-push-url): no document loads, so the library's own page view does
	// not happen and pulse.js reports one.
	const status, tab = "/status/openai", `[role="group"][aria-label="Range"] a:not([aria-current])`

	p.see(status, p.goTo(status), 200, "")
	c.event(t, "a page view of "+status, func(e browserEvent) bool { return e.Event == "$pageview" && e.URL == baseURL+status })

	// A tab is there once its range has data.
	for deadline := time.Now().Add(45 * time.Second); !p.has(tab) && time.Now().Before(deadline); time.Sleep(time.Second) {
		p.goTo(status)
	}

	if !p.has(tab) {
		fatalf(t, "%s: no range tab to follow", status)
	}

	to := p.str(`document.querySelector(` + q(tab) + `).getAttribute("hx-get")`)
	born := p.born()

	// The chart and its ranges are folded until somebody wants them.
	p.unfold(tab)
	p.click(status, tab)
	p.until(status+": the tab's URL is pushed", `location.pathname + location.search === `+q(to))
	c.event(t, "a page view of "+to+" after the swap", func(e browserEvent) bool { return e.Event == "$pageview" && strings.HasPrefix(e.URL, baseURL+to) })

	if p.born() != born {
		failf(t, "%s: following the tab loaded a new document, so the page view above proves nothing about HTMX", status)
	}

	fine(status + " after an HTMX navigation")

	// --- the policy is enforced, with analytics on -----------------------------
	p.enforced("/tools")

	// --- signed in: identified by the opaque id --------------------------------
	addr := email("analytics-on")
	link := p.signIn(addr)
	_, token, _ := strings.Cut(link, "token=")
	token, _, _ = strings.Cut(token, "&")

	who := c.event(t, "an identify call", func(e browserEvent) bool { return e.Event == "$identify" })
	if !regexp.MustCompile(`^user_[0-9]+$`).MatchString(who.ID) || who.ID != tag("data-posthog-id") {
		failf(t, "/app: the visitor is identified as %q; the tag says %q; want user_<id>", who.ID, tag("data-posthog-id"))
	}

	fine("/app signed in")

	// A public page, signed in. Not "/": the browser may still hold the copy
	// it was given signed out (Cache-Control: public, max-age=15).
	p.see("/incidents signed in", p.goTo("/incidents"), 200, "")
	c.event(t, "an identify call on /incidents for the same visitor", func(e browserEvent) bool {
		return e.Event == "$identify" && e.ID == who.ID && e.URL == baseURL+"/incidents"
	})
	fine("/incidents signed in")

	// --- a browser driven by a program is not a visitor ------------------------
	// Our release walks run headless browsers against the live site; their
	// page views are not a person's. A tab that says it is automated
	// (navigator.webdriver) loads no PostHog library and sends no event.
	time.Sleep(1500 * time.Millisecond) // let the person's tab settle

	c.mu.Lock()
	loads, sent := c.library, len(c.events)
	c.mu.Unlock()

	robot := open(t)
	robot.run("say it is automated", waitFor, command(cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{
		Source: `Object.defineProperty(Navigator.prototype, 'webdriver', { get: function () { return true; } });`,
	}))
	robot.see("/pricing as an automated browser", robot.goTo("/pricing"), 200, "")
	time.Sleep(1500 * time.Millisecond)

	c.mu.Lock()
	if c.library != loads || len(c.events) != sent {
		failf(t, "an automated browser loaded the library %d times and sent %d events; want none", c.library-loads, len(c.events)-sent)
	}
	c.mu.Unlock()

	// --- nothing that reached "PostHog" names the address -----------------------
	// That is every request of the browser and every batch of the server
	// (posthog-go posts to the same host), headers and bodies.
	time.Sleep(1500 * time.Millisecond) // let the server's own batch arrive, if it sends one

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.library == 0 || len(c.requests) < 5 {
		failf(t, "the collector saw %d requests and %d loads of the library: the check below would check nothing", len(c.requests), c.library)
	}

	local, _, _ := strings.Cut(addr, "@")

	for _, r := range c.requests {
		for _, part := range []string{r.Line, r.Body} {
			low := strings.ToLower(part)
			if strings.Contains(low, strings.ToLower(addr)) || strings.Contains(low, strings.ToLower(local)) || strings.Contains(low, "%40example.test") || strings.Contains(low, "@example.test") {
				failf(t, "a request to the analytics host carries the email address: %.300s", part)
			}

			// The confirm page loads analytics; its address holds no token.
			if token != "" && strings.Contains(part, token) {
				failf(t, "a request to the analytics host carries the sign-in link's token: %.300s", part)
			}
		}
	}
}
