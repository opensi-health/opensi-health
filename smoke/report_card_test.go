package smoke

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const thanks = "Thanks, your report is counted"

// asking is the form that reports, as against the one that takes it back.
const asking = ` form:not([action$="/undo"])`

// TestReportFromACard: "Report a problem" on every card of the ranking; with
// HTMX, across the live refresh, without JavaScript, by plain POST, on a phone
// and from the keyboard.
//
// Every step reports a different service from a visitor of its own, so the
// per-visitor limit is never what is being tested.
func TestReportFromACard(t *testing.T) {
	s := discover(t)
	p := open(t)

	const ranking = "/fastest-llm-api"

	p.see(ranking, p.goTo(ranking), 200, "")

	// The services with a report control on a card, in page order.
	listed := strings.Fields(p.str(`[...document.querySelectorAll('#measured [id^="report-card-"]')].filter(e => e.getClientRects().length).map(e => e.id.slice(12)).join(" ")`))

	// The phone taps a card nothing else here reports on, and one a phone
	// shows: of the providers measured directly it shows the first four.
	onPhone := p.str(`[...document.querySelectorAll('#direct .tile [id^="report-card-"]')].slice(0, 4).map(e => e.id.slice(12)).filter(slug => ` +
		`![` + q(s.slug) + `, ` + q(s.other) + `].includes(slug)).pop() || ""`)
	if onPhone == "" {
		fatalf(t, "%s: no card a phone shows is left to report on", ranking)
	}

	// The others leave out the two that TestReportProblem uses.
	var free []string

	for _, slug := range listed {
		if slug != s.slug && slug != s.other && slug != onPhone {
			free = append(free, slug)
		}
	}

	if len(free) < 4 {
		fatalf(t, "%s: only %d services left to report on: %v", ranking, len(free), free)
	}

	onCard, byKeyboard, noScriptSlug, plainSlug := free[0], free[1], free[2], free[3]

	steadyHour()

	before := map[string]int{}
	for _, slug := range []string{byKeyboard, onCard, noScriptSlug, plainSlug, onPhone} {
		before[slug] = reports(t, slug)
	}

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

	// --- a provider card ------------------------------------------------------------

	c := open(t)
	c.goTo(ranking)

	if c.has("a button, a form, button a") {
		failf(t, "%s: a control sits inside a link: %s", ranking, c.str(`document.querySelector("a button, a form, button a").outerHTML.slice(0, 160)`))
	}

	where := ranking + " card report button for " + onCard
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

	born := c.born()

	c.requests()
	c.click(where, card(onCard)+` button[type="submit"]`)
	swapped(c, where, card(onCard), onCard, born, ranking)
	c.shot("provider card after a click")

	// The block the cards sit in is replaced every 30 seconds. The thanks must
	// still be there afterwards, and the other buttons too.
	c.refreshLive(where, ranking)

	if got := c.text(pill(card(onCard))); got != thanks || c.has(card(onCard)+asking) {
		failf(t, "%s: after the 30-second refresh of #live the thanks pill is gone (%q) and the button is back", where, got)
	}

	if !c.has(card(byKeyboard) + ` form button[type="submit"]`) {
		failf(t, "%s: after the refresh of #live the other report buttons are gone", where)
	}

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
	plainTab.goTo(ranking)

	want := "/is-" + noScriptSlug + "-down?reported=1"

	if st := plainTab.clickThrough("card report button without JavaScript", card(noScriptSlug)+` button[type="submit"]`); st != 200 || plainTab.location() != want {
		failf(t, "card report button for %s without JavaScript: HTTP %d at %s, want %s", noScriptSlug, st, plainTab.location(), want)
	}

	plainTab.shot("report from a card without javascript, redirected with reported=1")

	want = "/is-" + plainSlug + "-down?reported=1"

	if a := call(t, "POST", "/report/"+plainSlug, url.Values{}, nil); (a.Status != 302 && a.Status != 303) || a.Location != want {
		failf(t, "plain POST /report/%s: HTTP %d to %q, want a redirect to %s", plainSlug, a.Status, a.Location, want)
	}

	// --- the keyboard -------------------------------------------------------------------

	k := open(t)
	k.goTo(ranking)

	where = ranking + " keyboard"
	born = k.born()

	// From the card's link one Tab reaches its report button.
	k.run(where+": focus the card's link", waitFor, script(`document.querySelector('#measured a[href="/status/`+byKeyboard+`"]').focus()`))
	k.run(where+": Tab", waitFor, chromedp.KeyEvent(kb.Tab))

	if !k.is(`document.activeElement.matches(` + q(card(byKeyboard)+` button[type="submit"]`) + `)`) {
		fatalf(t, "%s: one Tab after the link of %s focuses %q, want its report button", where, byKeyboard, k.str(`document.activeElement.outerHTML.slice(0, 120)`))
	}

	if !k.is(`document.activeElement.matches(":focus-visible") && getComputedStyle(document.activeElement).outlineStyle !== "none"`) {
		failf(t, "%s: the focused report button shows no focus ring", where)
	}

	k.requests()
	k.run(where+": Enter on the report button", waitFor, chromedp.KeyEvent(kb.Enter))
	swapped(k, where+" Enter on the report button for "+byKeyboard, card(byKeyboard), byKeyboard, born, ranking)
	k.shot("provider card after enter on a focused button")
	k.clean(where)

	// --- a phone ------------------------------------------------------------------------

	m := open(t, phone())
	m.see(ranking, m.goTo(ranking), 200, "")

	where = ranking + " at 390px"

	if w := m.num(`innerWidth`); w != 390 {
		fatalf(t, "%s: the viewport is %v wide, want 390", where, w)
	}

	// Every control: at least 44px tall, inside the viewport and inside its
	// own card.
	bad := m.str(`(function(){ var out = [], w = document.documentElement.clientWidth;
		var all = [...document.querySelectorAll('#measured [id^="report-card-"] button[type="submit"]')].filter(e => e.getClientRects().length);
		if (all.length < 5) out.push("only " + all.length + " controls found");
		all.forEach(function (e) { var r = e.getBoundingClientRect(), n = (e.getAttribute("aria-label") || e.textContent).trim();
			if (r.height < 44) out.push(n + " is " + Math.round(r.height) + "px tall");
			if (e.matches("button") && r.height > 56) out.push(n + " wraps its label (" + Math.round(r.height) + "px tall)");
			if (r.left < 0 || r.right > w) out.push(n + " leaves the viewport (" + Math.round(r.left) + ".." + Math.round(r.right) + ")");
			if (e.scrollWidth > e.clientWidth + 1) out.push(n + " clips its own label"); });
		[...document.querySelectorAll('#measured [id^="report-card-"]')].filter(e => e.getClientRects().length).forEach(function (e) { var r = e.getBoundingClientRect(), box = e.parentElement.getBoundingClientRect();
			if (e.scrollWidth > e.clientWidth + 1) out.push("#" + e.id + " overflows by " + (e.scrollWidth - e.clientWidth) + "px");
			if (r.right > box.right + 1 || r.left < box.left - 1 || r.right > w) out.push("#" + e.id + " sticks out of its card"); });
		return out.join("; "); })()`)
	if bad != "" {
		failf(t, "%s: %s", where, bad)
	}

	if over := m.overflow(); over > 0 {
		failf(t, "%s: the page scrolls sideways by %vpx", where, over)
	}

	// A card's thanks pill is wider than its button: it must still fit.
	where = ranking + " at 390px card report button for " + onPhone
	born = m.born()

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
		onCard: "the card button", byKeyboard: "Enter on a focused button",
		noScriptSlug: "the card button without JavaScript", plainSlug: "a plain POST", onPhone: "a card button tapped on a phone",
	} {
		if counted[slug] != 1 {
			failf(t, "%s for %s: /api/v1/status shows user_reports.last_hour changed by %d, want exactly 1", how, slug, counted[slug])
		}
	}
}
