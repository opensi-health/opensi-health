package smoke

import (
	"fmt"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

// TestMobile repeats the home, status and dashboard checks on a 390x844
// touch screen: nothing overflows sideways, the menu works, charts answer
// to a finger.
func TestMobile(t *testing.T) {
	s := discover(t)
	p := open(t, phone())

	fits := func(path string) {
		t.Helper()

		if w := p.num(`innerWidth`); w != 390 {
			fatalf(t, "%s: the viewport is %v wide, want 390", path, w)
		}

		if over := p.overflow(); over > 0 {
			wide := p.str(`(function(){ var w = document.documentElement.clientWidth, worst = null, by = 0;
				document.querySelectorAll("body *").forEach(function (e) { var r = e.getBoundingClientRect(); if (r.width && r.right - w > by) { by = r.right - w; worst = e; } });
				return worst ? worst.tagName.toLowerCase() + "." + String(worst.className).split(" ").slice(0, 3).join(".") + " sticks out by " + Math.round(by) + "px" : "nothing found"; })()`)
			bug(t, "%s at 390px: the page scrolls sideways by %vpx (%s)", path, over, wide)
		}
	}

	// --- every public page fits ---
	for _, path := range []string{
		"/", "/status/" + s.slug, "/status/" + s.slug + "/" + s.model, "/is-" + s.slug + "-down", "/tools",
		"/incidents", "/incidents/" + s.incident, "/compare/" + s.slug + "-vs-" + s.other, "/fastest-llm-api",
		"/drift", "/reports/" + s.month, "/pricing", "/methodology", "/docs/api", "/signin", "/about", "/privacy", "/terms",
	} {
		p.see(path+" at 390px", p.goTo(path), 200, "")
		p.page("mobile " + path)
		fits(path)
		p.clean(path + " at 390px")
	}

	// --- the menu ---
	p.goTo("/")

	if p.is(`getComputedStyle(document.querySelector('nav[aria-label="Main"]')).display !== "none"`) {
		failf(t, "/ at 390px: the desktop menu is still showing")
	}

	if !p.is(`getComputedStyle(document.querySelector("details.mobile-nav")).display !== "none" && !document.querySelector("details.mobile-nav").open`) {
		fatalf(t, "/ at 390px: no closed \"Menu\" control")
	}

	p.run("tap Menu", waitFor, chromedp.Tap(chromedp.CSS("details.mobile-nav summary")))
	p.until("/ at 390px, Menu: opens and shows its links",
		`document.querySelector("details.mobile-nav").open && document.querySelector('nav[aria-label="Main, mobile"] a[href="/tools"]').getBoundingClientRect().height >= 44`)

	if got, want := p.str(`[...document.querySelectorAll('nav[aria-label="Main, mobile"] a')].map(a => a.textContent.trim() + "=" + a.getAttribute("href")).join("|")`),
		"Status=/|Tools=/tools|Incidents=/incidents|Drift=/drift|Reports=/reports/"+s.month+"|API=/docs/api|Pricing=/pricing|Get alerts=/alerts|Sign in=/signin"; got != want {
		failf(t, "/ at 390px, Menu: the links are %q, want %q", got, want)
	}

	p.shot("mobile menu open")
	fits("/ with the menu open")

	ctx, cancel := contextFor(p, 20*time.Second)
	resp, err := chromedp.RunResponse(ctx, chromedp.Tap(chromedp.CSS(`nav[aria-label="Main, mobile"] a[href="/tools"]`)))

	cancel()

	if err != nil || resp == nil || resp.Status != 200 || p.location() != "/tools" {
		failf(t, "/ at 390px, Menu > Tools: did not open /tools (%v, at %s)", err, p.location())
	}

	if cur := p.str(`document.querySelector('nav[aria-label="Main, mobile"] a[aria-current="page"]').textContent.trim()`); cur != "Tools" {
		failf(t, "/tools at 390px: the menu marks %q as current, want Tools", cur)
	}

	p.clean("mobile menu")

	// --- charts answer to touch ---
	for _, c := range []struct{ path, sel, kind string }{
		{"/status/" + s.slug, `#ttft .chart[data-chart]`, "tall chart"},
		{"/compare/" + s.slug + "-vs-" + s.other, `.chart[data-chart]`, "sparkline"},
	} {
		where := fmt.Sprintf("%s %s at 390px", c.path, c.kind)

		p.goTo(c.path)

		d := p.chart(where, c.sel)

		for _, f := range []float64{0.7, 0.2} {
			x, y := p.point(where, c.sel, f, 0.5)
			p.touch(where+": finger down", input.DispatchTouchEventTypeTouchStart, x, y)
			p.hovered(fmt.Sprintf("%s, finger down at %.0f%%", where, f*100), c.sel, d, f)
			p.touch(where+": finger up", input.DispatchTouchEventTypeTouchEnd, x, y)
		}

		if p.location() != c.path {
			failf(t, "%s: touching the chart left the page for %s", where, p.location())
		}

		// The value stays readable for a moment after the finger lifts, then goes.
		if !p.is(`document.querySelector(` + q(c.sel) + `).classList.contains("chart-on")`) {
			bug(t, "%s: the value is only shown while the finger is on the chart and covering it; it vanishes the instant the finger lifts (charts.js means to keep it for 1.8s after a touch, but its document pointerleave listener fires right after every touch pointerup and hides it at once)", where)
		}

		p.notHovered(where+", three seconds after the finger lifted", c.sel)
		fits(c.path + " after touching the chart")
		p.clean(where)
	}

	// On the home page a sparkline sits inside a card that is a link: the
	// value shows while the finger is down.
	p.goTo("/")

	sel := `#status .chart[data-chart]`
	x, y := p.point("/ sparkline at 390px", sel, 0.5, 0.5)
	p.touch("/ sparkline: finger down", input.DispatchTouchEventTypeTouchStart, x, y)
	p.hovered("/ sparkline at 390px, finger down", sel, p.chart("/", sel), 0.5)
	p.touch("/ sparkline: finger moves off", input.DispatchTouchEventTypeTouchCancel, x, y)
	p.clean("/ sparkline at 390px")

	// --- the dashboard ---
	p.signIn(email("phone"))
	fits("/app")
	p.page("mobile dashboard")

	p.pick("/app alert form at 390px", "#alert-service", s.slug)

	ctx, cancel = contextFor(p, 20*time.Second)
	resp, err = chromedp.RunResponse(ctx, chromedp.Tap(chromedp.CSS(`form[action="/app/alerts"] button[type="submit"]`)))

	cancel()

	if err != nil || resp == nil || resp.Status != 200 || p.notice() != "Alert added." {
		failf(t, "/app at 390px, Add alert by touch: %v, notice %q", err, p.notice())
	}

	// With rows in the tables the page still fits; a table may scroll inside its own box.
	fits("/app with an alert and a channel")
	p.page("mobile dashboard with an alert added by touch")
	p.clean("/app at 390px")

	// The signed-in header, opened.
	p.goTo("/")
	fits("/ signed in")
	p.clean("/ signed in at 390px")
}
