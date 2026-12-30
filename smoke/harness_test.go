// Package smoke drives OpenSI Health in a real, headless Chrome. It needs a
// running server: see run.sh, which builds one, isolates it and sets the
// SMOKE_* variables read here. Without SMOKE_URL every test skips.
package smoke

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const (
	clientHeader = "X-Smoke-Client" // CLIENT_IP_HEADER of the smoke server
	waitFor      = 10 * time.Second
	macChrome    = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
)

var (
	baseURL    = strings.TrimRight(os.Getenv("SMOKE_URL"), "/")
	logPath    = os.Getenv("SMOKE_LOG")
	adminEmail = os.Getenv("SMOKE_ADMIN_EMAIL")

	// sitesOn says that the server watches visitors' own websites
	// (SITES_PRIVATE=on): run.sh --sites. It is off in every other run.
	sitesOn = os.Getenv("SMOKE_SITES") == "1"

	chrome context.Context
	serial atomic.Int64
	runID  = strconv.FormatInt(time.Now().UnixNano()%2176782336, 36)

	started = time.Now().Unix()
)

func TestMain(m *testing.M) {
	if baseURL == "" {
		os.Exit(m.Run()) // every test skips
	}

	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.Headless,
		// The browser may reach the server under test and nothing else: an
		// external request does not resolve, fails, and is reported.
		chromedp.Flag("host-resolver-rules", "MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost"),
	)

	// With analytics on, the browser is a person's: our pages load no
	// analytics for a browser that says it is automated (navigator.webdriver,
	// which a headless Chrome sets) and the server sends no event for a
	// headless User-Agent (analytics.Automated). TestAnalyticsOn opens one tab
	// that says it is automated, to check that it is left out.
	if analyticsAddr != "" {
		opts = append(opts,
			chromedp.Flag("disable-blink-features", "AutomationControlled"),
			chromedp.UserAgent("Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"),
		)
	}

	if p := os.Getenv("SMOKE_CHROME"); p != "" {
		opts = append(opts, chromedp.ExecPath(p))
	} else if _, err := os.Stat(macChrome); err == nil {
		opts = append(opts, chromedp.ExecPath(macChrome))
	}

	alloc, stopAlloc := chromedp.NewExecAllocator(context.Background(), opts...)

	var stopChrome context.CancelFunc

	chrome, stopChrome = chromedp.NewContext(alloc)

	if err := chromedp.Do(chrome); err != nil {
		fmt.Fprintf(os.Stderr, "smoke: cannot start Chrome: %v\n", err)
		stopAlloc()
		os.Exit(1)
	}

	code := m.Run()

	stopChrome()
	stopAlloc()
	os.Exit(code)
}

// need skips a test when no server was given.
func need(t *testing.T) {
	t.Helper()

	if baseURL == "" {
		t.Skip("SMOKE_URL is not set; run `bash smoke/run.sh`")
	}
}

// unique is a name no other test, and no other run, uses.
func unique(what string) string {
	return fmt.Sprintf("%s-%s-%d", what, runID, serial.Add(1))
}

func email(who string) string { return unique("smoke-"+who) + "@example.test" }

// address is a client address of its own for each browser tab and each plain
// request. The server reads it from CLIENT_IP_HEADER (it must parse as an
// IP), so the per-visitor limits count per test and not for the whole run.
func address() string {
	n := serial.Add(1)

	return fmt.Sprintf("10.%d.%d.%d", 1+started%200, n/250%250, 1+n%250)
}

// --- the page under test -------------------------------------------------------

type hit struct {
	Method, URL string
	Status      int
	HTMX        bool
}

// tab is one browser tab in a browser context of its own (own cookies), with
// everything that went wrong on it collected as it happens.
type tab struct {
	t *testing.T
	// noScript: JavaScript is off in this tab.
	noScript bool
	ctx      context.Context
	client   string

	width, height int64

	mu     sync.Mutex
	issues []string
	sent   map[network.RequestID]hit
	hits   []hit
}

type tabOption func(*tabConfig)

type tabConfig struct {
	width, height int64
	mobile        bool
	fastPoll      bool
	noScript      bool
	person        bool
	stays         time.Duration
}

// person gives the tab the name of a browser that somebody sits at. The count
// of what people use (/admin/usage) leaves a headless one out.
func person() tabOption { return func(c *tabConfig) { c.person = true } }

// stays keeps a tab open for longer than the four minutes that any other gets.
func stays(d time.Duration) tabOption { return func(c *tabConfig) { c.stays = d } }

// phone is a 390x844 touch viewport.
func phone() tabOption {
	return func(c *tabConfig) { c.width, c.height, c.mobile = 390, 844, true }
}

// fastPoll shortens every 30-second timer on the page to 300 ms, so that the
// "every 30s" live refresh can be watched happening rather than waited for.
// Nothing else about the page's own polling code is touched.
func fastPoll() tabOption { return func(c *tabConfig) { c.fastPoll = true } }

// noScript turns JavaScript off, for the plain-form paths.
func noScript() tabOption { return func(c *tabConfig) { c.noScript = true } }

func open(t *testing.T, opts ...tabOption) *tab {
	t.Helper()
	need(t)

	cfg := tabConfig{width: 1280, height: 800, stays: 4 * time.Minute}
	for _, o := range opts {
		o(&cfg)
	}

	ctx, cancel := chromedp.NewContext(chrome, chromedp.WithNewBrowserContext())
	ctx, stop := context.WithTimeout(ctx, cfg.stays)

	t.Cleanup(func() { stop(); cancel() })

	p := &tab{t: t, ctx: ctx, client: address(), width: cfg.width, height: cfg.height, sent: map[network.RequestID]hit{}, noScript: cfg.noScript}
	p.touched()

	p.listen()

	setup := []chromedp.Action[chromedp.Void]{
		command(network.Enable, network.EnableParams{}),
		command(network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{Headers: network.Headers{clientHeader: p.client}}),
		command(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width: cfg.width, Height: cfg.height, DeviceScaleFactor: 1, Mobile: cfg.mobile,
		}),
		command(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
		// A marker that survives HTMX swaps and dies with a full page load:
		// how a test tells the two apart.
		command(cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{
			Source: `window.__smokeBorn = Date.now() + Math.random();`,
		}),
	}

	if cfg.person {
		setup = append(setup, command(emulation.SetUserAgentOverride, emulation.SetUserAgentOverrideParams{
			UserAgent: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		}), command(cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{
			Source: `Object.defineProperty(Navigator.prototype, 'webdriver', { get: function () { return false; } });`,
		}))
	}

	if cfg.mobile {
		setup = append(setup, command(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 1}))
	}

	if cfg.fastPoll {
		setup = append(setup, command(cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{Source: `(function () {
			var st = window.setTimeout;
			window.setTimeout = function (f, ms) {
				var a = Array.prototype.slice.call(arguments, 2);
				return st.apply(window, [f, ms === 30000 ? 300 : ms].concat(a));
			};
		})();`}))
	}

	if cfg.noScript {
		setup = append(setup, command(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}))
	}

	if err := chromedp.Do(ctx, setup...); err != nil {
		t.Fatalf("open a browser tab: %v", err)
	}

	return p
}

// command is a protocol command as a step.
func command[P, R any](cmd cdp.Command[P, R], params P) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, cmd, params)

		return err
	})
}

// request returns the request with the id. The events are read by several
// goroutines, so a response or a failure can be read before its request:
// give the request its turn first.
func (p *tab) request(id network.RequestID) hit {
	var h hit

	for range 250 {
		p.mu.Lock()
		h = p.sent[id]
		p.mu.Unlock()

		if h.Method != "" {
			break
		}

		time.Sleep(2 * time.Millisecond)
	}

	return h
}

func sameOrigin(u string) bool { return strings.HasPrefix(u, baseURL+"/") || u == baseURL }

// listen collects, for the life of the tab, every request, response, failed
// load, console error and uncaught exception.
func (p *tab) listen() {
	note := func(format string, args ...any) {
		p.mu.Lock()
		p.issues = append(p.issues, fmt.Sprintf(format, args...))
		p.mu.Unlock()
	}

	sent := chromedp.Events(p.ctx, network.RequestWillBeSent)
	got := chromedp.Events(p.ctx, network.ResponseReceived)
	failed := chromedp.Events(p.ctx, network.LoadingFailed)
	console := chromedp.Console(p.ctx)

	go func() {
		for e, err := range sent {
			if err != nil || e.Request == nil {
				return
			}

			_, htmx := e.Request.Headers["HX-Request"]

			p.mu.Lock()
			p.sent[e.RequestID] = hit{Method: e.Request.Method, URL: e.Request.URL, HTMX: htmx}
			p.mu.Unlock()

			if u := e.Request.URL; !sameOrigin(u) && !strings.HasPrefix(u, "data:") && !strings.HasPrefix(u, "about:") && !strings.HasPrefix(u, "blob:") {
				note("request left the site: %s %s", e.Request.Method, u)
			}
		}
	}()

	go func() {
		for e, err := range got {
			if err != nil || e.Response == nil {
				return
			}

			h := p.request(e.RequestID)

			h.URL, h.Status = e.Response.URL, int(e.Response.Status)

			p.mu.Lock()
			p.hits = append(p.hits, h)
			p.mu.Unlock()

			if sameOrigin(h.URL) && h.Status >= 400 {
				note("HTTP %d for %s %s", h.Status, h.Method, strings.TrimPrefix(h.URL, baseURL))
			}
		}
	}()

	go func() {
		for e, err := range failed {
			if err != nil {
				return
			}

			// A request cut short by the next navigation is not a failure.
			if e.Canceled || e.ErrorText == "net::ERR_ABORTED" {
				continue
			}

			// A load the browser refused has no error text, only a reason.
			why := e.ErrorText
			if why == "" {
				why = "blocked: " + string(e.BlockedReason)
			}

			h := p.request(e.RequestID)
			note("request failed (%s): %s %s", why, h.Method, strings.TrimPrefix(h.URL, baseURL))
		}
	}()

	go func() {
		for m, err := range console {
			if err != nil {
				return
			}

			switch m.Type {
			case chromedp.ConsoleException:
				note("uncaught exception: %s", m.Text)
			case chromedp.ConsoleError, "assert":
				// The browser log repeats every 4xx/5xx as "Failed to load
				// resource"; those are collected from the responses above.
				if !strings.HasPrefix(m.Text, "Failed to load resource") {
					note("console error: %s", m.Text)
				}
			}
		}
	}()
}

// clean fails the test for anything the page did wrong since the last call:
// a console error, an uncaught exception, a failed or 4xx/5xx same-origin
// request, a request to another site. allow lists the substrings of issues
// this step expects (for example "HTTP 404" on a not-found page).
func (p *tab) clean(where string, allow ...string) {
	p.t.Helper()

	// The events of the last action are read on other goroutines.
	time.Sleep(80 * time.Millisecond)

	p.mu.Lock()
	issues := p.issues
	p.issues = nil
	p.mu.Unlock()

next:
	for _, is := range issues {
		for _, a := range allow {
			if strings.Contains(is, a) {
				continue next
			}
		}

		failf(p.t, "%s: the page is not clean: %s", where, is)
	}
}

// requests returns the responses seen since the last call.
func (p *tab) requests() []hit {
	time.Sleep(80 * time.Millisecond)

	p.mu.Lock()
	defer p.mu.Unlock()

	out := p.hits
	p.hits = nil

	return out
}

func (p *tab) run(what string, d time.Duration, actions ...chromedp.Action[chromedp.Void]) {
	p.t.Helper()

	ctx, cancel := context.WithTimeout(p.ctx, d)
	defer cancel()

	if err := chromedp.Do(ctx, actions...); err != nil {
		fatalf(p.t, "%s: %v (at %s)", what, err, p.location())
	}
}

// goTo navigates and returns the HTTP status of the document that answered.
// A path with a #fragment loads the page first and then names the fragment,
// as following a link to it on that page does: that also opens a side panel
// on the page already shown, which a navigation by fragment alone would not
// load again.
func (p *tab) goTo(path string) int {
	p.t.Helper()

	if base, frag, ok := strings.Cut(path, "#"); ok && strings.HasPrefix(path, "/") && frag != "" {
		st := p.goTo(base)
		p.run("open #"+frag, waitFor, script(`location.hash = `+q(frag)))

		return st
	}

	target := path
	if strings.HasPrefix(path, "/") {
		target = baseURL + path
	}

	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()

	p.touched()
	resp, err := chromedp.RunResponse(ctx, chromedp.Navigate(target))
	if err != nil {
		fatalf(p.t, "open %s: %v", path, err)
	}

	if resp == nil {
		fatalf(p.t, "open %s: no response", path)
	}

	return int(resp.Status)
}

// clickThrough clicks a control that loads a new page and returns the HTTP
// status of that page.
func (p *tab) clickThrough(what, sel string) int {
	p.t.Helper()

	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()

	p.touched()
	resp, err := chromedp.RunResponse(ctx, chromedp.Click(chromedp.CSS(sel)))
	if err != nil {
		fatalf(p.t, "%s: clicking %q did not load a page: %v (at %s)", what, sel, err, p.location())
	}

	if resp == nil {
		fatalf(p.t, "%s: clicking %q gave no response", what, sel)
	}

	return int(resp.Status)
}

// enter presses Enter in a field whose form loads a page, and answers with
// that page's HTTP status.
func (p *tab) enter(what, sel string) int {
	p.t.Helper()
	p.run(what+": focus "+sel, waitFor, script(`document.querySelector(`+q(sel)+`).focus()`))

	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()

	p.touched()
	resp, err := chromedp.RunResponse(ctx, chromedp.KeyEvent(kb.Enter))
	if err != nil {
		fatalf(p.t, "%s: Enter in %q did not load a page: %v (at %s)", what, sel, err, p.location())
	}

	if resp == nil {
		fatalf(p.t, "%s: Enter in %q gave no response", what, sel)
	}

	return int(resp.Status)
}

// click is a real mouse click on a control that does not load a new page.
func (p *tab) click(what, sel string) {
	p.t.Helper()
	p.run(what+": click "+sel, waitFor, chromedp.Click(chromedp.CSS(sel)))
}

// unfold brings sel into view where the page keeps it folded, as a visitor
// does: with a press on the heading of a part that is one line until somebody
// wants it (.fold), or on "Show all" under a long list whose first rows stand
// there (.cut, and .rep-all of a monthly report). Where sel shows already, or is not there, nothing is pressed.
func (p *tab) unfold(sel string) {
	p.t.Helper()

	const mark = `[data-smoke-unfold]`

	for _, press := range []string{
		`e.closest(".fold > details:not([open])")?.querySelector(":scope > summary")`,
		`!e.checkVisibility() && e.closest(".cut")?.querySelector(":scope > .all")`,
		`!e.checkVisibility() && e.closest(".report") && document.querySelector(".rep-all")`,
	} {
		if !p.is(`(e => { const c = ` + press + `; if (!c) return false; c.setAttribute("data-smoke-unfold", ""); return true; })(document.querySelector(` + q(sel) + `))`) {
			continue
		}

		p.click("show "+sel, mark)
		p.str(`(document.querySelector(` + q(mark) + `)?.removeAttribute("data-smoke-unfold"), "")`)
		p.until(sel+" shows once its part is opened", `document.querySelector(`+q(sel)+`).checkVisibility()`)
	}
}

// homeSearch is the home page's search box at this width: from 1160px the
// header has it, below that it stands above the list of services. A visitor
// sees one of the two, never both and never none.
func (p *tab) homeSearch() string {
	p.t.Helper()

	shown := p.str(`["#top-q", "#provider-search"].filter(s => document.querySelector(s)?.checkVisibility()).join(" ")`)
	if shown != "#top-q" && shown != "#provider-search" {
		fatalf(p.t, "%s: the search boxes that show are %q, want one", p.location(), shown)
	}

	return shown
}

func (p *tab) fill(what, sel, value string) {
	p.t.Helper()
	p.run(what+": fill "+sel, waitFor, chromedp.WaitVisible(chromedp.CSS(sel)), chromedp.SetValue(chromedp.CSS(sel), value))
}

func (p *tab) pick(what, sel, value string) {
	p.t.Helper()
	p.fill(what, sel, value)

	if got := p.str(`document.querySelector(` + q(sel) + `).value`); got != value {
		fatalf(p.t, "%s: %s has no option %q (it shows %q)", what, sel, value, got)
	}
}

// eval runs JavaScript and decodes its value. A promise is awaited.
func eval[T any](p *tab, js string) (T, error) {
	p.touched()

	ctx, cancel := context.WithTimeout(p.ctx, waitFor)
	defer cancel()

	return chromedp.Run(ctx, chromedp.Evaluate[T](js, chromedp.EvalAwaitPromise))
}

const guard = `String((function(){ try { return %s } catch (e) { return "" } })() ?? "")`

func (p *tab) str(js string) string {
	p.t.Helper()

	s, err := eval[string](p, fmt.Sprintf(guard, js))
	if err != nil {
		fatalf(p.t, "evaluate %s: %v", js, err)
	}

	return s
}

// strSafe is str for use in failure messages: it never fails the test.
func (p *tab) strSafe(js string) string {
	s, _ := eval[string](p, fmt.Sprintf(guard, js))

	return s
}

func (p *tab) num(js string) float64 {
	p.t.Helper()

	n, err := eval[float64](p, `Number(`+js+`)`)
	if err != nil {
		fatalf(p.t, "evaluate %s: %v", js, err)
	}

	return n
}

func (p *tab) is(js string) bool {
	b, err := eval[bool](p, `!!(function(){ try { return `+js+` } catch (e) { return false } })()`)
	if err != nil {
		return false // mid-navigation: the old document is gone
	}

	return b
}

// until polls for a condition instead of sleeping. It fails with what was
// expected and where the browser actually is.
func (p *tab) until(what, js string) {
	p.t.Helper()

	if !p.soon(js, waitFor) {
		fatalf(p.t, "%s: never became true within %s: %s\n  at %s\n  h1=%q alert=%q", what, waitFor, js, p.location(), p.h1(), p.text(`[role="alert"]`))
	}
}

func (p *tab) soon(js string, d time.Duration) bool {
	deadline := time.Now().Add(d)

	for {
		if p.is(js) {
			return true
		}

		if time.Now().After(deadline) {
			return false
		}

		time.Sleep(40 * time.Millisecond)
	}
}

// location is the path, query and fragment the browser is on.
func (p *tab) location() string { return strings.TrimPrefix(p.strSafe(`location.href`), baseURL) }

// landed is where a form sent the browser, without the ?msg= that names the
// notice: the page drops it from the address once the notice is shown, so
// whether it is still there depends only on timing. The notice itself is
// read with notice().
func (p *tab) landed() string {
	u, err := url.Parse(p.location())
	if err != nil {
		return p.location()
	}

	q := u.Query()
	q.Del("msg")
	u.RawQuery = q.Encode()

	return u.String()
}

// text is the visible text of the first match, or "" when there is none. The
// non-breaking space that ties "Super Intelligence" together in a heading or
// a button is read as the space a reader sees.
func (p *tab) text(sel string) string {
	return strings.TrimSpace(strings.ReplaceAll(p.strSafe(`(document.querySelector(`+q(sel)+`) || {}).innerText`), "\u00a0", " "))
}

func (p *tab) h1() string { return p.text("h1") }

func (p *tab) body() string {
	return strings.ReplaceAll(p.strSafe(`document.body.innerText`), "\u00a0", " ")
}

func (p *tab) has(sel string) bool { return p.is(`document.querySelector(` + q(sel) + `)`) }

// born identifies the loaded document: it changes on a full page load and
// stays the same across an HTMX swap.
func (p *tab) born() string { return p.strSafe(`window.__smokeBorn`) }

// see asserts the page that just loaded: status, a title, a heading.
func (p *tab) see(where string, status, wantStatus int, heading string) {
	p.t.Helper()

	if status != wantStatus {
		failf(p.t, "%s: HTTP %d, want %d (h1 %q)", where, status, wantStatus, p.h1())
	}

	if title := p.strSafe(`document.title`); strings.TrimSpace(title) == "" {
		failf(p.t, "%s: the page has no <title>", where)
	}

	got := p.h1()
	if got == "" {
		failf(p.t, "%s: the page has no <h1>", where)
	}

	if heading != "" && !strings.Contains(got, heading) {
		failf(p.t, "%s: <h1> is %q, want it to contain %q", where, got, heading)
	}
}

// overflow reports how many pixels wider than the viewport the page is.
func (p *tab) overflow() float64 {
	return p.num(`document.documentElement.scrollWidth - document.documentElement.clientWidth`)
}

// point scrolls an element into view and returns a point inside its box, in
// viewport coordinates: fx and fy are fractions of its width and height.
func (p *tab) point(what, sel string, fx, fy float64) (x, y float64) {
	p.t.Helper()

	type rect struct{ X, Y, W, H float64 }

	js := `(function () {
		var el = document.querySelector(` + q(sel) + `);
		if (!el) return {X: 0, Y: 0, W: 0, H: 0};
		el.scrollIntoView({block: "center", inline: "nearest"});
		var r = el.getBoundingClientRect();
		return {X: r.left, Y: r.top, W: r.width, H: r.height};
	})()`

	box, err := eval[rect](p, js)
	if err != nil || box.W == 0 {
		fatalf(p.t, "%s: %s is not on the page or has no size (%v) at %s", what, sel, err, p.location())
	}

	return box.X + box.W*fx, box.Y + box.H*fy
}

func (p *tab) mouseTo(what string, x, y float64) {
	p.t.Helper()
	p.run(what, waitFor, chromedp.MouseEvent(chromedp.MouseMoved, x, y))
}

func (p *tab) touch(what string, kind input.DispatchTouchEventType, x, y float64) {
	p.t.Helper()

	pts := []*input.TouchPoint{{X: x, Y: y}}
	if kind == input.DispatchTouchEventTypeTouchEnd || kind == input.DispatchTouchEventTypeTouchCancel {
		pts = []*input.TouchPoint{}
	}

	p.run(what, waitFor, command(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: kind, TouchPoints: pts}))
}

// allowClipboard lets the page read and write the clipboard, as a visitor who
// clicked "Allow" would.
func (p *tab) allowClipboard() { p.t.Helper(); p.clipboard(browser.PermissionSettingGranted) }

// denyClipboard is the visitor who clicked "Block".
func (p *tab) denyClipboard() { p.t.Helper(); p.clipboard(browser.PermissionSettingDenied) }

func (p *tab) clipboard(setting browser.PermissionSetting) {
	p.t.Helper()

	c := chromedp.FromContext(p.ctx)

	// Writing is two permissions: "without sanitization" stands for the raw
	// clipboard, and what a page's writeText asks for is the one with it. Google
	// Chrome grants that one to a click by itself; a bare Chromium refuses it
	// until it is set.
	for _, d := range []*browser.PermissionDescriptor{
		{Name: "clipboard-read"}, {Name: "clipboard-write"}, {Name: "clipboard-write", AllowWithoutSanitization: true},
	} {
		_, err := chromedp.CallBrowser(p.ctx, browser.SetPermission, browser.SetPermissionParams{
			Permission: d, Setting: setting, Origin: baseURL, BrowserContextID: c.BrowserContextID,
		})
		if err != nil {
			fatalf(p.t, "set permission %s to %s: %v", d.Name, setting, err)
		}
	}
}

// cookies returns the cookies of the site, including the ones the page
// cannot read itself (HttpOnly).
func (p *tab) cookies() map[string]string {
	p.t.Helper()

	ctx, cancel := context.WithTimeout(p.ctx, waitFor)
	defer cancel()

	res, err := chromedp.Call(ctx, network.GetCookies, network.GetCookiesParams{URLs: []string{baseURL + "/"}})
	if err != nil {
		fatalf(p.t, "read cookies: %v", err)
	}

	out := map[string]string{}
	for _, c := range res.Cookies {
		out[c.Name] = c.Value
	}

	return out
}

// q quotes a string as a JavaScript literal.
func q(s string) string {
	b, _ := json.Marshal(s)

	return string(b)
}

// --- signing in for real -----------------------------------------------------------

// signIn goes through the sign-in page: the address is typed, the form is
// submitted, and the link the server "emailed" (the log mailer writes it to
// SMOKE_LOG) is opened in the same tab. It returns that link.
func (p *tab) signIn(addr string) string {
	p.t.Helper()

	link := p.requestLink(addr)
	p.useLink(addr, link)

	return link
}

// requestLink asks for a sign-in link on /signin and returns the link mailed.
func (p *tab) requestLink(addr string) string {
	p.t.Helper()

	p.see("/signin/link", p.goTo("/signin/link"), 200, "Sign in by email")
	p.fill("/signin/link", "#signin-email", addr)

	st := p.clickThrough("/signin: Email me a sign-in link", `form[action="/signin"] button[type="submit"]`)
	if st != 200 || !strings.Contains(p.h1(), "Check your inbox") {
		fatalf(p.t, "/signin: submitting %s gave HTTP %d and heading %q (alert %q), want the \"Check your inbox\" page", addr, st, p.h1(), p.text(`[role="alert"]`))
	}

	if body := p.body(); !strings.Contains(body, addr) {
		failf(p.t, "/signin: the \"Check your inbox\" page does not name %s", addr)
	}

	return mail(p.t, addr, "/auth/magic?token=")
}

// openLink fetches a sign-in link without a browser, as a mail scanner does:
// the GET hands over to the confirm page and signs nobody in.
func openLink(t *testing.T, addr, link string) {
	t.Helper()

	r := call(t, http.MethodGet, strings.TrimPrefix(link, baseURL), nil, nil)
	if r.Status != http.StatusSeeOther && r.Status != http.StatusFound {
		fatalf(t, "magic link for %s, fetched: HTTP %d, want a redirect to /auth/magic/confirm", addr, r.Status)
	}

	if loc := r.Location; !strings.HasPrefix(loc, "/auth/magic/confirm") || strings.Contains(loc, "token") {
		fatalf(t, "magic link for %s, fetched: redirect to %q, want /auth/magic/confirm without the token", addr, loc)
	}

	for _, c := range r.Header.Values("Set-Cookie") {
		if strings.HasPrefix(c, "opensi_session=") && !strings.Contains(c, "Max-Age=0") {
			fatalf(t, "magic link for %s, fetched: the GET set a session cookie", addr)
		}
	}
}

// useLink opens a sign-in link in the browser, as a person does: the page
// it opens finishes signing in on its own and lands on the overview.
func (p *tab) useLink(addr, link string) {
	p.t.Helper()

	p.goTo(link)

	// Without JavaScript the page cannot sign in on its own: the person
	// presses its Sign in button.
	if p.noScript {
		p.clickThrough("sign-in link without JavaScript: Sign in", `form#magic-confirm button[type="submit"]`)
	}

	// So does whoever opens a link that another browser asked for.
	const waits = `form[action="/auth/magic/confirm"]:not(#magic-confirm) button[type="submit"]`
	if p.has(waits) {
		p.clickThrough("sign-in link of another browser: Sign in", waits)
	}

	p.until("signed in by the link", `location.pathname === "/app" && document.querySelector("h1") !== null`)

	if h := p.h1(); h != "Overview" {
		fatalf(p.t, "magic link for %s: /app heading is %q, want \"Overview\"", addr, h)
	}

	p.shot("signed in, the overview")
}

// csrf is the token in the dashboard's forms.
func (p *tab) csrf() string {
	p.t.Helper()

	tok := p.str(`document.querySelector('input[name="csrf"]').value`)
	if tok == "" {
		fatalf(p.t, "no CSRF token in a form at %s", p.location())
	}

	return tok
}

type posted struct {
	Status int
	URL    string
	Title  string
	Alert  string
	Text   string
}

// post submits a form with fetch from the page, so it carries the session
// cookie and the browser's own same-origin headers, and returns the page
// that answered without navigating to it.
func (p *tab) post(path string, form url.Values) posted {
	p.t.Helper()

	js := `(async function () {
		var r = await fetch(` + q(path) + `, {method: "POST", credentials: "same-origin",
			headers: {"Content-Type": "application/x-www-form-urlencoded"}, body: ` + q(form.Encode()) + `});
		var doc = new DOMParser().parseFromString(await r.text(), "text/html");
		var h = doc.querySelector("h1"), a = doc.querySelector('[role="alert"]');
		return {Status: r.status, URL: r.url, Title: h ? h.textContent.trim() : "", Alert: a ? a.textContent.trim() : "",
			Text: doc.body ? doc.body.textContent.replace(/\s+/g, " ") : ""};
	})()`

	out, err := eval[posted](p, js)
	if err != nil {
		fatalf(p.t, "POST %s: %v", path, err)
	}

	out.URL = strings.TrimPrefix(out.URL, baseURL)

	return out
}

// --- mail, straight from the server log --------------------------------------------

var linkRE = regexp.MustCompile(`https?://[^\s"\\]+`)

// mail returns the newest link containing part in a message the log mailer
// wrote for to. It polls: the line is written by the request that was just
// answered, but the file is another process's.
func mail(t *testing.T, to, part string) string {
	t.Helper()

	if logPath == "" {
		t.Fatalf("SMOKE_LOG is not set, so the link mailed to %s cannot be read", to)
	}

	deadline := time.Now().Add(waitFor)

	for {
		if l := mailOnce(to, part); l != "" {
			return l
		}

		if time.Now().After(deadline) {
			t.Fatalf("no mail to %s with a %q link appeared in %s within %s", to, part, logPath, waitFor)
		}

		time.Sleep(50 * time.Millisecond)
	}
}

func mailOnce(to, part string) string {
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	found := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 8<<20)

	for sc.Scan() {
		line := sc.Text()
		if !strings.Contains(line, "email not sent") || !strings.Contains(line, "to="+to+" ") {
			continue
		}

		// GoFr logs JSON when it is not writing to a terminal.
		var rec struct {
			Message string `json:"message"`
		}

		if json.Unmarshal([]byte(line), &rec) == nil && rec.Message != "" {
			line = rec.Message
		}

		for _, l := range linkRE.FindAllString(line, -1) {
			if strings.Contains(l, part) {
				found = l
			}
		}
	}

	return found
}

// mailCount is how many messages the log mailer has written for to.
func mailCount(to string) int {
	b, err := os.ReadFile(logPath)
	if err != nil {
		return 0
	}

	return strings.Count(string(b), "to="+to+" ")
}

// --- plain HTTP, for what is not a page --------------------------------------------

type answer struct {
	Status   int
	Type     string
	Location string
	Header   http.Header
	Body     string
}

var plain = &http.Client{
	Timeout:       20 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// call makes one request without following redirects.
func call(t *testing.T, method, path string, form url.Values, headers map[string]string) answer {
	t.Helper()
	need(t)

	a, err := request(method, path, form, headers)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}

	return a
}

func request(method, path string, form url.Values, headers map[string]string) (answer, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}

	req, err := http.NewRequest(method, baseURL+path, body)
	if err != nil {
		return answer{}, err
	}

	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	req.Header.Set(clientHeader, address())

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := plain.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()

	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))

	return answer{
		Status: resp.StatusCode, Type: resp.Header.Get("Content-Type"),
		Location: strings.TrimPrefix(resp.Header.Get("Location"), baseURL), Header: resp.Header, Body: string(b),
	}, nil
}

func get(t *testing.T, path string) answer { return call(t, http.MethodGet, path, nil, nil) }

// --- the one fixture no page can make ------------------------------------------------

// promote puts the team of addr on a paid plan. Billing is unconfigured on
// the smoke server (no provider may be contacted), so no page can do this;
// it is the only time a test writes to the database, and it is the smoke
// database run.sh created.
func promote(t *testing.T, addr, plan string) {
	t.Helper()

	name := os.Getenv("SMOKE_DB_NAME")
	if !regexp.MustCompile(`^opensi_smoke_[0-9]+$`).MatchString(name) {
		t.Skipf("SMOKE_DB_NAME is %q, not a smoke database: the paid-plan checks need run.sh", name)
	}

	if !regexp.MustCompile(`^[a-z0-9@.\-]+$`).MatchString(addr) || !regexp.MustCompile(`^(pro|team)$`).MatchString(plan) {
		t.Fatalf("refusing to build SQL from %q / %q", addr, plan)
	}

	stmt := fmt.Sprintf(`UPDATE teams t JOIN users u ON u.id = t.owner_id SET t.plan = '%s' WHERE u.email = '%s'; SELECT ROW_COUNT();`, plan, addr)

	cmd := exec.Command("mysql", "--protocol=TCP", "-N", "-B",
		"-h", os.Getenv("SMOKE_DB_HOST"), "-P", os.Getenv("SMOKE_DB_PORT"), "-u", os.Getenv("SMOKE_DB_USER"), "-D", name, "-e", stmt)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("promote %s to %s: %v: %s", addr, plan, err, out)
	}

	if strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("promote %s to %s: changed %q teams, want 1", addr, plan, strings.TrimSpace(string(out)))
	}
}

// script runs JavaScript on the page as a step.
func script(js string) chromedp.Action[chromedp.Void] { return chromedp.Evaluate[chromedp.Void](js) }

// contextFor is the tab's context with a deadline, for steps that wait for a page.
func contextFor(p *tab, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(p.ctx, d)
}
