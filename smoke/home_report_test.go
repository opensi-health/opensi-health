package smoke

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const thanks = "Thanks, your report is counted"

// asking is the form that reports, as against the one that takes it back.
const asking = ` form:not([action$="/undo"])`

// TestHomeReportAProblem: "Report a problem" on the home page, in the hero,
// in its panel, and on every card of the ranking; with HTMX, without
// JavaScript, by plain POST, on a phone and from the keyboard.
//
// Every step reports a different service from a visitor of its own, so the
// per-visitor limit is never what is being tested.
func TestHomeReportAProblem(t *testing.T) {
	s := discover(t)
	p := open(t)

	const ranking = "/fastest-llm-api"

	p.see("/", p.goTo("/"), 200, "")

	// The services with a button in the section that is not behind "More
	// services", in page order.
	listed := strings.Fields(p.str(`[...document.querySelectorAll('#report form[action^="/report/"]')].filter(f => !f.closest("details")).map(f => f.getAttribute("action").slice(8)).join(" ")`))
	if len(listed) < 6 {
		fatalf(t, "/: the report section lists %d services %v; this test needs six", len(listed), listed)
	}

	// The keyboard reaches the first button first, so that one is its
	// service. The others leave out the two that TestReportProblem uses.
	byKeyboard := listed[0]

	// The phone taps a card nothing else here reports on, and one a phone
	// shows: of the providers measured directly it shows the first four.
	k0 := open(t)
	k0.see(ranking, k0.goTo(ranking), 200, "")

	onPhone := k0.str(`[...document.querySelectorAll('#direct .tile [id^="report-card-"]')].slice(0, 4).map(e => e.id.slice(12)).filter(slug => ` +
		`![` + q(byKeyboard) + `, ` + q(s.slug) + `, ` + q(s.other) + `].includes(slug)).pop() || ""`)
	if onPhone == "" {
		fatalf(t, "/: no card a phone shows is left to report on")
	}

	// The others have a button on a card too: Cursor, which the headline
	// names, is in the section and has no card.
	var free []string

	for _, slug := range listed[1:] {
		if slug != s.slug && slug != s.other && slug != onPhone && k0.has(`#report-card-`+slug) {
			free = append(free, slug)
		}
	}

	if len(free) < 4 {
		fatalf(t, "/: only %d services left to report on: %v", len(free), free)
	}

	inSection, onCard, noScriptSlug, plainSlug := free[0], free[1], free[2], free[3]

	steadyHour()

	before := map[string]int{}
	for _, slug := range []string{byKeyboard, inSection, onCard, noScriptSlug, plainSlug, onPhone} {
		before[slug] = reports(t, slug)
	}

	ask := func(slug string) string { return "#report-ask-" + slug }
	card := func(slug string) string { return "#report-card-" + slug }
	pill := func(wrap string) string { return wrap + ` .pill.ok[role="status"]` }

	// swapped waits for the thanks pill in place of a control's form, and
	// checks that it came by an HTMX POST with no page load.
	swapped := func(p *tab, where, wrap, slug, born, at string) {
		t.Helper()

		p.until(where+": the button becomes the thanks pill", `!document.querySelector(`+q(wrap+asking)+`) && document.querySelector(`+q(pill(wrap))+`)`)

		if got := p.text(pill(wrap)); got != thanks {
			failf(t, "%s: the pill reads %q, want %q", where, got, thanks)
		}

		if p.born() != born || p.location() != at {
			failf(t, "%s: the page reloaded or moved (now %s, was %s); HTMX should swap the button in place", where, p.location(), at)
		}

		posted := false

		for _, h := range p.requests() {
			if h.Method == "POST" && h.HTMX && h.Status == 200 && strings.HasSuffix(h.URL, "/report/"+slug) {
				posted = true
			}
		}

		if !posted {
			failf(t, "%s: no HTMX POST /report/%s answered 200", where, slug)
		}
	}

	// --- the hero ---------------------------------------------------------------

	const hero = `a[href="#report"]`

	p.shot("hero with report a problem 1280")

	if got := p.text(hero); got != "Report a problem" {
		fatalf(t, "/ hero: the link to #report reads %q, want \"Report a problem\"", got)
	}

	if !p.is(`document.querySelector(` + q(hero+` svg[aria-hidden="true"]`) + `) && document.querySelector(` + q(hero) + `).closest("#live")`) {
		failf(t, "/ hero: the report button has no decorative icon, or is not in the hero card")
	}

	// Neither it nor "Check status" is filled: the one filled button is the one
	// that takes an address (smoke/waitlist_test.go). "Report a problem" is the
	// quieter of the two, a button without a box.
	const search = `form[role="search"] button[type="submit"]`

	filled := func(sel string) string {
		return p.str(`getComputedStyle(document.querySelector(` + q(sel) + `)).backgroundColor`)
	}

	if got, quiet, full := filled(hero), filled(search), filled("header .btn"); got == full || quiet == full {
		failf(t, "/ hero: \"Report a problem\" is %s and \"Check status\" is %s; want neither filled like %s", got, quiet, full)
	}

	if a := p.num(`document.querySelector(` + q(hero) + `).getBoundingClientRect().height`); a < 44 {
		failf(t, "/ hero: \"Report a problem\" is %vpx tall, want 44px", a)
	}

	if p.has("a button, a form, button a") {
		failf(t, "/: a control sits inside a link: %s", p.str(`document.querySelector("a button, a form, button a").outerHTML.slice(0, 160)`))
	}

	born := p.born()

	p.click("/ hero Report a problem", hero)
	p.until("/ hero Report a problem: jumps to the report section", `location.hash === "#report" && (function(){ var r = document.getElementById("report").getBoundingClientRect(); return r.top >= 0 && r.top < innerHeight / 2; })()`)

	if p.born() != born {
		failf(t, "/ hero Report a problem: the page reloaded; it is a link to a section of the same page")
	}

	if got := p.text("#report h2"); got != "Having a problem with a Super Intelligence provider?" {
		failf(t, "/#report: the heading reads %q", got)
	}

	// --- the section --------------------------------------------------------------

	where := "/#report button for " + inSection

	if got := p.str(`document.querySelector(` + q(ask(inSection)+" button") + `).getAttribute("aria-label")`); !strings.HasPrefix(got, "Report a problem with ") {
		failf(t, "%s: its accessible name is %q", where, got)
	}

	p.shot("report section before a click")
	p.requests()
	p.click(where, ask(inSection)+` button[type="submit"]`)
	swapped(p, where, ask(inSection), inSection, born, "/#report")
	p.shot("report section after a click")

	// The block the section sits in is replaced every 30 seconds. The
	// thanks must still be there afterwards, and the other buttons too.
	p.run(where+": mark the live block", waitFor, script(`document.getElementById("live").setAttribute("data-smoke", "old")`))

	if _, err := eval[bool](p, `htmx.ajax("GET", "/", {source: "#live"}).then(function () { return true; })`); err != nil {
		fatalf(t, "%s: refreshing #live as its own poll does: %v", where, err)
	}

	p.until(where+": the live block is replaced by a fresh copy", `document.getElementById("live") && !document.getElementById("live").hasAttribute("data-smoke")`)

	if got := p.text(pill(ask(inSection))); got != thanks || p.has(ask(inSection)+asking) {
		failf(t, "%s: after the 30-second refresh of #live the thanks pill is gone (%q) and the button is back", where, got)
	}

	if !p.has(ask(onCard) + ` form button[type="submit"]`) {
		failf(t, "%s: after the refresh of #live the other report buttons are gone", where)
	}

	p.clean(where)

	// --- a provider card ------------------------------------------------------------

	c := open(t)
	c.goTo(ranking)

	where = ranking + " card report button for " + onCard
	link := `#measured a[href="/status/` + onCard + `"]`

	if got := c.text(card(onCard) + " button"); got != "Report" {
		failf(t, "%s: its visible label is %q, want \"Report\"", where, got)
	}

	if got := c.str(`document.querySelector(` + q(card(onCard)+" button") + `).getAttribute("aria-label")`); !strings.HasPrefix(got, "Report a problem with ") {
		failf(t, "%s: its accessible name is %q", where, got)
	}

	// The control is beside the card's link, inside the card's box.
	if !c.is(`(function(){ var b = document.querySelector(` + q(card(onCard)+" button") + `), a = document.querySelector(` + q(link) + `);
		var r = b.getBoundingClientRect(), k = a.closest(".tile").getBoundingClientRect();
		return !a.contains(b) && r.left >= k.left && r.right <= k.right && r.top >= k.top && r.bottom <= k.bottom; })()`) {
		failf(t, "%s: the control is inside the link, or outside the card", where)
	}

	c.point(where, card(onCard)+" button", 0.5, 0.5)
	c.shot("provider card before a click")

	born = c.born()

	c.requests()
	c.click(where, card(onCard)+` button[type="submit"]`)
	swapped(c, where, card(onCard), onCard, born, ranking)
	c.shot("provider card after a click")

	if !c.is(`(function(){ var r = document.querySelector(` + q(card(onCard)+" [data-report]") + `).getBoundingClientRect(), k = document.querySelector(` + q(link) + `).closest(".tile").getBoundingClientRect();
		return r.left >= k.left && r.right <= k.right - 8 && r.bottom <= k.bottom; })()`) {
		failf(t, "%s: the thanks pill and its Undo do not fit inside the card", where)
	}
	c.clean(where)

	// The card itself is still a link to the service.
	c.see("/ card link for "+onCard, c.clickThrough("/ card link for "+onCard, link), 200, "")

	if got := c.location(); got != "/status/"+onCard {
		failf(t, "/ card link for %s: landed on %s", onCard, got)
	}

	// --- without JavaScript -------------------------------------------------------------

	plainTab := open(t, noScript())
	plainTab.goTo("/")

	plainTab.click("/ hero Report a problem without JavaScript", hero)

	if got := plainTab.location(); got != "/#report" {
		failf(t, "/ hero Report a problem without JavaScript: at %s, want /#report", got)
	}

	// The section leads with the providers in trouble, so its order can have
	// changed since the test began. A service that has gone behind "More
	// services", which is closed here, cannot be clicked: take one that this
	// page shows and that nothing else here reports on.
	shownNow := strings.Fields(plainTab.str(`[...document.querySelectorAll('#report form[action^="/report/"]')].filter(f => !f.closest("details")).map(f => f.getAttribute("action").slice(8)).join(" ")`))
	if !slices.Contains(shownNow, noScriptSlug) {
		taken := []string{byKeyboard, inSection, onCard, plainSlug, onPhone, s.slug, s.other}

		i := slices.IndexFunc(shownNow, func(slug string) bool { return !slices.Contains(taken, slug) })
		if i < 0 {
			fatalf(t, "/#report without JavaScript: every service shown is used by another step: %v", shownNow)
		}

		delete(before, noScriptSlug)
		noScriptSlug = shownNow[i]
		before[noScriptSlug] = reports(t, noScriptSlug)
	}

	want := "/is-" + noScriptSlug + "-down?reported=1"

	if st := plainTab.clickThrough("/#report button without JavaScript", ask(noScriptSlug)+` button[type="submit"]`); st != 200 || plainTab.location() != want {
		failf(t, "/#report button for %s without JavaScript: HTTP %d at %s, want %s", noScriptSlug, st, plainTab.location(), want)
	}

	plainTab.shot("report from home without javascript, redirected with reported=1")

	want = "/is-" + plainSlug + "-down?reported=1"

	if a := call(t, "POST", "/report/"+plainSlug, url.Values{}, nil); (a.Status != 302 && a.Status != 303) || a.Location != want {
		failf(t, "plain POST /report/%s: HTTP %d to %q, want a redirect to %s", plainSlug, a.Status, a.Location, want)
	}

	// --- the keyboard -------------------------------------------------------------------

	k := open(t)
	k.goTo("/")

	where = "/ keyboard"
	born = k.born()

	// Enter on the hero button, then Tab: the first thing reached is a
	// report button.
	k.run(where+": focus the hero button", waitFor, script(`document.querySelector(`+q(hero)+`).focus()`))
	k.run(where+": Enter on the hero button", waitFor, chromedp.KeyEvent(kb.Enter))
	k.until(where+": Enter on the hero button jumps to the section", `location.hash === "#report"`)
	k.run(where+": Tab", waitFor, chromedp.KeyEvent(kb.Tab))

	focused := k.str(`(function(){ var e = document.activeElement, f = e && e.closest('#report form[action^="/report/"]'); return f && e.matches('button[type="submit"]') ? f.getAttribute("action").slice(8) : (e ? e.outerHTML.slice(0, 120) : ""); })()`)
	if focused != byKeyboard {
		fatalf(t, "%s: one Tab after the hero button focuses %q, want the report button for %s", where, focused, byKeyboard)
	}

	if !k.is(`document.activeElement.matches(":focus-visible") && getComputedStyle(document.activeElement).outlineStyle !== "none"`) {
		failf(t, "%s: the focused report button shows no focus ring", where)
	}

	k.requests()
	k.run(where+": Enter on the report button", waitFor, chromedp.KeyEvent(kb.Enter))
	swapped(k, where+" Enter on the report button for "+byKeyboard, ask(byKeyboard), byKeyboard, born, "/#report")
	k.shot("report section after enter on a focused button")
	k.clean(where)

	// --- a phone ------------------------------------------------------------------------

	m := open(t, phone())
	m.goTo("/")
	m.point("/ at 390px hero", hero, 0.5, 0.5)
	m.shot("hero with report a problem 390")

	where = "/ at 390px"

	if w := m.num(`innerWidth`); w != 390 {
		fatalf(t, "%s: the viewport is %v wide, want 390", where, w)
	}

	if over := m.overflow(); over > 0 {
		failf(t, "%s: the page scrolls sideways by %vpx", where, over)
	}

	m.run(where+": tap the hero button", waitFor, chromedp.Tap(chromedp.CSS(hero)))
	m.until(where+": the hero button jumps to the section", `location.hash === "#report" && document.getElementById("report").getBoundingClientRect().top < innerHeight / 2`)
	m.shot("report section 390")

	if m.has("#report details") {
		m.run(where+": tap More services", waitFor, chromedp.Tap(chromedp.CSS("#report details summary")))
		m.until(where+": More services opens", `document.querySelector("#report details").open`)
		m.shot("report section 390, more services open")
	}

	// Every control: at least 44px tall, inside the viewport and inside its
	// own box. The section and the cards do not spill.
	spills := func(least int) string {
		return m.str(`(function(){ var out = [], w = document.documentElement.clientWidth;
		var all = [...document.querySelectorAll('` + hero + `, #report button[type="submit"], #report summary, #report a, #measured [id^="report-card-"] button[type="submit"]')].filter(e => e.getClientRects().length);
		if (all.length < ` + strconv.Itoa(least) + `) out.push("only " + all.length + " controls found");
		all.forEach(function (e) { var r = e.getBoundingClientRect(), n = (e.getAttribute("aria-label") || e.textContent).trim();
			if (r.height < 44) out.push(n + " is " + Math.round(r.height) + "px tall");
			if (e.matches("button") && r.height > 56) out.push(n + " wraps its label (" + Math.round(r.height) + "px tall)");
			if (r.left < 0 || r.right > w) out.push(n + " leaves the viewport (" + Math.round(r.left) + ".." + Math.round(r.right) + ")");
			if (e.scrollWidth > e.clientWidth + 1) out.push(n + " clips its own label"); });
		[...document.querySelectorAll('#report, #measured [id^="report-card-"]')].filter(e => e.getClientRects().length).forEach(function (e) { var r = e.getBoundingClientRect(), box = (e.id === "report" ? e : e.parentElement).getBoundingClientRect();
			if (e.scrollWidth > e.clientWidth + 1) out.push("#" + e.id + " overflows by " + (e.scrollWidth - e.clientWidth) + "px");
			if (r.right > box.right + 1 || r.left < box.left - 1 || r.right > w) out.push("#" + e.id + " sticks out of its card"); });
		return out.join("; "); })()`)
	}

	if bad := spills(5); bad != "" {
		failf(t, "%s: %s", where, bad)
	}

	if over := m.overflow(); over > 0 {
		failf(t, "%s with More services open: the page scrolls sideways by %vpx", where, over)
	}

	// A card's thanks pill is wider than its button: it must still fit.
	m.clean(where)
	m.see(ranking, m.goTo(ranking), 200, "")

	where = ranking + " at 390px card report button for " + onPhone
	born = m.born()

	if bad := spills(5); bad != "" {
		failf(t, "%s: %s", where, bad)
	}

	x, y := m.point(where, card(onPhone)+" button", 0.5, 0.5)
	m.shot("provider card 390 before a tap")
	m.requests()
	m.run(where+": tap", waitFor, chromedp.TapXY(x, y))
	swapped(m, where, card(onPhone), onPhone, born, ranking)
	m.shot("provider card 390 after a tap")

	if !m.is(`(function(){ var r = document.querySelector(` + q(pill(card(onPhone))) + `).getBoundingClientRect(), k = document.querySelector('#measured a[href="/status/` + onPhone + `"]').closest(".tile").getBoundingClientRect();
		return r.left >= k.left && r.right <= k.right - 8 && r.bottom <= k.bottom; })()`) {
		failf(t, "%s: the thanks pill and its Undo do not fit inside the card", where)
	}

	if over := m.overflow(); over > 0 {
		failf(t, "%s: with the thanks pill the page scrolls sideways by %vpx", where, over)
	}

	m.clean(where)

	// --- every report is counted, once --------------------------------------------------

	counted := map[string]int{}

	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		done := true

		for slug, was := range before {
			counted[slug] = reports(t, slug) - was
			done = done && counted[slug] >= 1
		}

		if done || time.Now().After(deadline) {
			break
		}
	}

	for slug, how := range map[string]string{
		inSection: "the section button", onCard: "the card button", byKeyboard: "Enter on a focused button",
		noScriptSlug: "the section button without JavaScript", plainSlug: "a plain POST", onPhone: "a card button tapped on a phone",
	} {
		if counted[slug] != 1 {
			failf(t, "%s for %s: /api/v1/status shows user_reports.last_hour changed by %d, want exactly 1", how, slug, counted[slug])
		}
	}

}
