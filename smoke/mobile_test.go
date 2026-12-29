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
		"/drift", "/reports/" + s.month, "/pricing", "/methodology", "/how-uptime-is-counted", "/docs/api", "/guides", "/guides/channels", "/guides/mcp", "/guides/own-calls", "/use-cases/model-teams", "/signin", "/alerts", "/about", "/privacy", "/terms",
	} {
		p.see(path+" at 390px", p.goTo(path), 200, "")
		p.page("mobile " + path)
		fits(path)
		p.clean(path + " at 390px")
	}

	// --- the bar at the bottom, and what is under "More" ---
	p.goTo("/")

	if p.is(`getComputedStyle(document.querySelector('nav[aria-label="Main"]')).display !== "none"`) {
		failf(t, "/ at 390px: the desktop menu is still showing")
	}

	if !p.is(`getComputedStyle(document.querySelector("nav.bar details.more")).display !== "none" && !document.querySelector("nav.bar details.more").open`) {
		fatalf(t, "/ at 390px: no closed \"More\" control in the bar")
	}

	p.run("tap More", waitFor, chromedp.Tap(chromedp.CSS("nav.bar details.more summary")))
	p.until("/ at 390px, Menu: opens and shows its links",
		`document.querySelector("nav.bar details.more").open && document.querySelector('nav[aria-label="Main, mobile"] a[href="/tools"]').getBoundingClientRect().height >= 44`)

	if got, want := p.str(`[...document.querySelectorAll('nav[aria-label="Main, mobile"] a')].map(a => a.textContent.trim() + "=" + a.getAttribute("href")).join("|")`),
		"Home=/|Services=/tools|Incidents=/incidents|Error help=/down-or-me|Pricing=/pricing|Who uses whom=/map|Monthly report=/reports/"+s.month+"|Fastest API=/fastest-llm-api|Model changes=/drift|Connect your AI=/ai|API=/docs/api|Guides=/guides|Source on GitHub=https://github.com/opensi-health/opensi-health|Talk to us=/contact|Sign in=/signin"; got != want {
		failf(t, "/ at 390px, Menu: the links are %q, want %q", got, want)
	}

	p.shot("mobile menu open")
	fits("/ with the menu open")

	ctx, cancel := contextFor(p, 20*time.Second)
	resp, err := chromedp.RunResponse(ctx, chromedp.Tap(chromedp.CSS(`nav[aria-label="Main, mobile"] a[href="/tools"]`)))

	cancel()

	if err != nil || resp == nil || resp.Status != 200 || p.location() != "/tools" {
		failf(t, "/ at 390px, Menu > Services: did not open /tools (%v, at %s)", err, p.location())
	}

	if cur := p.str(`document.querySelector('nav[aria-label="Main, mobile"] a[aria-current="page"]').textContent.trim()`); cur != "Services" {
		failf(t, "/tools at 390px: the menu marks %q as current, want Services", cur)
	}

	p.clean("mobile menu")

	// --- charts answer to touch ---
	for _, c := range []struct{ path, sel, kind string }{
		{"/status/" + s.slug, `#ttft .chart[data-chart]`, "tall chart"},
		{"/compare/" + s.slug + "-vs-" + s.other, `.chart[data-chart]`, "sparkline"},
	} {
		where := fmt.Sprintf("%s %s at 390px", c.path, c.kind)

		p.goTo(c.path)
		p.unfold(c.sel)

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

	// On the ranking a sparkline sits inside a card that is a link: the
	// value shows while the finger is down.
	p.goTo("/fastest-llm-api")

	sel := `#measured .chart[data-chart]`
	x, y := p.point("/fastest-llm-api sparkline at 390px", sel, 0.5, 0.5)
	p.touch("/fastest-llm-api sparkline: finger down", input.DispatchTouchEventTypeTouchStart, x, y)
	p.hovered("/fastest-llm-api sparkline at 390px, finger down", sel, p.chart("/fastest-llm-api", sel), 0.5)
	p.touch("/fastest-llm-api sparkline: finger moves off", input.DispatchTouchEventTypeTouchCancel, x, y)
	p.clean("/fastest-llm-api sparkline at 390px")

	// --- the dashboard ---
	p.signIn(email("phone"))
	fits("/app")
	p.page("mobile overview")

	// The sidebar is off the screen until the menu button opens it.
	if p.is(`document.querySelector(".side").getBoundingClientRect().right > 0`) {
		failf(t, "/app at 390px: the sidebar is on the screen with the menu closed")
	}

	if h := p.num(`document.querySelector('.bbar a[href="#menu"]').getBoundingClientRect().height`); h < 44 {
		failf(t, "/app at 390px: the menu button is %vpx tall, want at least 44", h)
	}

	p.run("tap the menu button", waitFor, chromedp.Tap(chromedp.CSS(`.bbar a[href="#menu"]`)))
	p.until("/app at 390px, menu: the sidebar slides in with tall links",
		`(function(){ var r = document.querySelector(".side").getBoundingClientRect(), a = document.querySelector('.side a[href="/app/alerts"]').getBoundingClientRect(); return r.left >= 0 && r.right > 200 && a.height >= 44; })()`)
	p.shot("mobile dashboard menu open")
	fits("/app with the menu open")

	ctx, cancel = contextFor(p, 20*time.Second)
	resp, err = chromedp.RunResponse(ctx, chromedp.Tap(chromedp.CSS(`.side a[href="/app/alerts"]`)))

	cancel()

	if err != nil || resp == nil || resp.Status != 200 || p.location() != "/app/alerts" || p.h1() != "Alerts" {
		failf(t, "/app at 390px, menu > Alerts: did not open /app/alerts (%v, at %s)", err, p.location())
	}

	// Every page of the dashboard fits.
	for _, path := range []string{"/app/alerts", "/app/channels", "/app/history", "/app/checks", "/app/keys", "/app/billing", "/app/settings", "/app/settings?tab=team", "/app/settings?tab=activity"} {
		p.see(path+" at 390px", p.goTo(path), 200, "")
		p.page("mobile " + path)
		fits(path)
		p.clean(path + " at 390px")
	}

	// A side panel takes the whole screen, and its controls are a thumb tall.
	p.goTo("/app/alerts#add-alert")

	if w := p.num(`document.querySelector("#add-alert .drawer").getBoundingClientRect().width`); w != 390 {
		failf(t, "/app/alerts at 390px: the Add alert panel is %vpx wide, want the whole screen", w)
	}

	// The whole dialog fits the screen: the list scrolls inside it, and the
	// toggles and the one primary button, Add alert, are in view.
	if off := p.str(`[...document.querySelectorAll("#add-alert .picker, #add-alert .tgl:not([hidden]), #add-alert .df .bt")].filter(e => e.getBoundingClientRect().bottom > innerHeight).map(e => e.textContent.trim().slice(0, 30) || e.className).join(" | ")`); off != "" {
		failf(t, "/app/alerts at 390px: parts of the Add alert panel are below the screen: %s", off)
	}

	if prim := p.str(`[...document.querySelectorAll("#add-alert .bt-p, #add-alert .bt-a")].map(e => e.textContent.trim()).join(" | ")`); prim != "Add alert" {
		failf(t, "/app/alerts at 390px: the Add alert panel's primary buttons are %q, want only Add alert", prim)
	}

	if short := p.str(`[...document.querySelectorAll("#add-alert .popt, #add-alert .tgl:not([hidden]), #add-alert .bt, #add-alert .ib")].filter(e => e.getBoundingClientRect().height && e.getBoundingClientRect().height < 44).map(e => e.textContent.trim().slice(0, 30)).join(" | ")`); short != "" {
		failf(t, "/app/alerts at 390px: controls in the Add alert panel are under 44px tall: %s", short)
	}

	p.run("tap a service", waitFor, chromedp.Tap(chromedp.CSS(`#add-alert label.popt:has(input[name="service"][value="`+s.slug+`"])`)))

	ctx, cancel = contextFor(p, 20*time.Second)
	resp, err = chromedp.RunResponse(ctx, chromedp.Tap(chromedp.CSS(`#alert-form button[type="submit"]`)))

	cancel()

	if err != nil || resp == nil || resp.Status != 200 || p.notice() != "Alert added." {
		failf(t, "/app/alerts at 390px, Add alert by touch: %v, notice %q", err, p.notice())
	}

	// With rows the tables stack: of the header only the box that selects the
	// page is left, and each row is a card.
	if !p.is(`getComputedStyle(document.querySelector("#alerts thead th:not(.ck)")).display === "none" && getComputedStyle(document.querySelector("#alerts tbody tr")).display === "flex" && [...document.querySelectorAll("#alerts tbody td")].every(d => getComputedStyle(d).display !== "table-cell")`) {
		failf(t, "/app/alerts at 390px: the alert table does not stack its rows")
	}

	fits("/app/alerts with an alert")
	p.page("mobile alerts with an alert added by touch")

	p.goTo("/app/channels")
	fits("/app/channels with a channel")
	p.clean("/app at 390px")

	// The signed-in header, opened.
	p.goTo("/")
	fits("/ signed in")
	p.clean("/ signed in at 390px")
}
