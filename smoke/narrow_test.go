package smoke

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
)

// TestNarrowLongWords signs in on the Free plan at phone width with an address
// that has no place to break, and checks that no page it is named on scrolls
// sideways. The addresses email() makes are full of hyphens, where a line may
// break, so no other test can see this: real addresses often have none.
func TestNarrowLongWords(t *testing.T) {
	s := discover(t)

	addr := fmt.Sprintf("alexandramargaretrichardson%s%d@engineeringexamplecompany.test", runID, serial.Add(1))

	p := open(t, phone())

	// fits checks the pages at each width. heading is not asserted: see()
	// only wants the page to have loaded with one.
	fits := func(state string, widths []int64, paths ...string) {
		t.Helper()

		for _, w := range widths {
			p.run("resize", waitFor, command(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
				Width: w, Height: 844, DeviceScaleFactor: 1, Mobile: w < 800,
			}))

			for _, path := range paths {
				where := fmt.Sprintf("%s, %s at %dpx", path, state, w)
				p.see(where, p.goTo(path), 200, "")

				if over := p.overflow(); over > 0 {
					failf(t, "%s: the page scrolls sideways by %vpx", where, over)
				}

				// Stacked, a table has nothing to scroll to inside its box either.
				if in := p.num(`Math.max(0, ...[...document.querySelectorAll(".tw")].map(e => e.scrollWidth - e.clientWidth))`); w < 800 && in > 0 {
					failf(t, "%s: a table scrolls sideways inside its box by %vpx", where, in)
				}

				p.clean(where)
			}
		}
	}
	phones := []int64{390, 360, 320}

	// add adds an alert for the first service the panel still offers, and
	// reports whether the plan had room for one.
	add := func() bool {
		t.Helper()
		p.goTo("/app/alerts#add-alert")

		const free = `#add-alert input[name="service"]:not([disabled])`
		if !p.has(free) {
			return false
		}

		p.click("Add alert: pick a service", `#add-alert label.popt:has(input[name="service"]:not([disabled]))`)
		p.submit("Add alert", `#alert-form button[type="submit"]`, 200)

		return true
	}

	// --- signed out, the page that says where the link went ---
	p.requestLink(addr)

	if over := p.overflow(); over > 0 {
		failf(t, "\"Check your inbox\" at 390px: the page scrolls sideways by %vpx", over)
	}

	p.signIn(addr)

	// --- Free, the weekly email offered ---
	p.goTo("/app/alerts")

	if !p.has("#weekly-offer") || !strings.Contains(p.text("#weekly-offer"), addr) {
		fatalf(t, "/app/alerts: the weekly email is not offered to %s", addr)
	}

	fits("offered, no alerts", phones, "/app", "/app/alerts", "/app/channels", "/app/checks", "/app/keys", "/app/billing", "/app/settings", "/app/settings?tab=team")

	if !add() {
		fatalf(t, "/app/alerts: a new Free team cannot add %s or any service", s.slug)
	}

	fits("offered, one alert", phones, "/app", "/app/alerts", "/app/channels")

	// --- answered: /app/alerts keeps the switch ---
	p.goTo("/app")
	p.clickThrough("turn on the weekly email", `#weekly-offer button[value="on"]`)
	fits("weekly email on", phones, "/app", "/app/alerts", "/app/settings")

	// --- at the plan's limit ---
	for n := 0; add(); n++ {
		if n > 20 {
			fatalf(t, "/app/alerts: the Free plan has no limit on alerts")
		}
	}

	fits("at the Free limit", phones, "/app", "/app/alerts", "/app/channels")

	// --- the tables of a paid plan, stacked on a phone and side by side above ---
	long := strings.Repeat("unbrokenname", 8)
	tables(t, p, addr, "bartholomewmaximilianfeatherstonehaugh"+runID+"@engineeringexamplecompany.test", long, long, long)

	paths := []string{"/app/channels", "/app/checks", "/app/keys", "/app/settings?tab=team"}
	fits("long names", []int64{390, 320, 900, 1024, 1280}, paths...)
	nameColumns(t, p, "long names", []int64{900, 1024})

	// Ordinary data, on the narrowest of the side-by-side widths: nothing to
	// break, and nothing may be broken or widen the page either.
	o := open(t)
	plain := fmt.Sprintf("jane.doe%d@example.test", serial.Add(1))
	o.signIn(plain)
	tables(t, o, plain, fmt.Sprintf("sam.lee%d@example.test", serial.Add(1)), "Production", "Chat in production", "gpt-4o-mini-2024-07-18")

	p = o
	fits("ordinary data", []int64{861, 900, 1024}, paths...)
	nameColumns(t, o, "ordinary data", []int64{861, 900, 1024})
}

// resize sets the viewport width: a phone below 800px, a desktop from there.
func resize(p *tab, w int64) {
	p.t.Helper()
	p.run("resize", waitFor, command(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
		Width: w, Height: 844, DeviceScaleFactor: 1, Mobile: w < 800,
	}))
}

// tables puts one row in each table of a Team plan: a key, a check and a
// member (the channel is added with the alert the caller may already have).
func tables(t *testing.T, p *tab, addr, member, key, check, model string) {
	t.Helper()
	resize(p, 1280)

	p.goTo("/app/alerts#add-alert")

	if p.has(`#add-alert input[name="service"]:not([disabled])`) {
		p.click("Add alert: pick a service", `#add-alert label.popt:has(input[name="service"]:not([disabled]))`)
		p.submit("Add alert", `#alert-form button[type="submit"]`, 200)
	}

	promote(t, addr, "team")

	p.goTo("/app/settings?tab=team")
	p.fill("Invite", "#invite-email", member)
	p.submit("Invite", `form[action="/app/team/invite"] button[type="submit"]`, 200)
	p.goTo("/app/keys#add-key")
	p.fill("Add key", "#key-name", key)
	p.submit("Add key", `#add-key button[type="submit"]`, 200)
	p.goTo("/app/checks#add-check")
	p.fill("Add check", "#check-name", check)
	p.fill("Add check", "#check-model", model)
	p.submit("Add check", `#add-check button[type="submit"]`, 200)

	for path, want := range map[string]string{"/app/keys": key, "/app/checks": check, "/app/channels": addr, "/app/settings?tab=team": member} {
		p.goTo(path)

		if !strings.Contains(p.text("main"), want[:min(8, len(want))]) {
			fatalf(t, "%s: %q, just added, is not on the page", path, want)
		}
	}
}

// nameColumns checks, where the columns are side by side, that the column that
// names a row is wide enough to read: 150px for a check, which holds a name
// and a model, and 90px for a key.
func nameColumns(t *testing.T, p *tab, data string, widths []int64) {
	t.Helper()

	for _, w := range widths {
		resize(p, w)

		for _, c := range []struct {
			path, sel string
			least     float64
		}{
			{"/app/checks", `td[data-l="Check"]`, 150},
			{"/app/keys", `td[data-l="Name"]`, 90},
		} {
			p.goTo(c.path)

			if got := p.num(`document.querySelector(` + q(c.sel) + `).getBoundingClientRect().width`); got < c.least {
				failf(t, "%s, %s at %dpx: the name column is %.0fpx wide, want at least %.0f", c.path, data, w, got, c.least)
			}
		}
	}
}

// TestNarrowOperations: on a phone the labels under "In use" stand clear of the
// line below them, and a long function name under "Busy times" breaks, so that
// its share stays in view. The second is put on the page: a server is that busy
// only now and then.
func TestNarrowOperations(t *testing.T) {
	p := open(t)
	p.signIn(adminEmail)

	for _, width := range []int64{320, 390} {
		where := fmt.Sprintf("/admin at %dpx", width)

		resize(p, width)
		p.goTo("/admin")

		if tight := p.str(`[...document.querySelectorAll("#use dt")].filter(e => { const r = document.createRange(); r.selectNodeContents(e);
			return e.getBoundingClientRect().bottom - r.getBoundingClientRect().bottom < 8; }).map(e => e.textContent).join(", ")`); tight != "" {
			failf(t, "%s: labels that touch the next line: %s", where, tight)
		}

		p.str(`(document.querySelector("#busy")?.remove(), document.querySelector("#inside").insertAdjacentHTML("afterend",
			'<section class="pane" id="busy"><div class="tw"><table class="t"><thead><tr><th>Where the time went</th><th class="n">Share</th></tr></thead>' +
			'<tbody><tr><td class="mono">engine.(*Engine).forgiveFailuresOfTheWholeLastDay</td><td class="n">61%</td></tr></tbody></table></div></section>'), "")`)

		if over := p.num(`(b => b.scrollWidth - b.clientWidth)(document.querySelector("#busy .tw"))`); over > 0 {
			failf(t, "%s: the Busy times table is cut by %.0fpx", where, over)
		}

		p.shot(where)
	}
}

// On the narrowest phone a button's text stays inside it, and the thanks for a
// report stays on one line with its Undo.
func TestNarrowButtonAndThanks(t *testing.T) {
	s := discover(t)
	p := open(t, phone())
	resize(p, 320)

	// A service we have no source for: its button names it, which is long.
	const soon = "/is-midjourney-down"

	p.see(soon, p.goTo(soon), 200, "")

	// The text keeps clear of the button's edges.
	if room := p.num(`(function () { var b = document.querySelector('.service-alerts button[type="submit"]'), r = document.createRange();
		r.selectNodeContents(b); var t = r.getBoundingClientRect(), o = b.getBoundingClientRect();
		return Math.min(t.left - o.left, o.right - t.right); })()`); room < 8 {
		failf(t, "%s at 320px: the button's text has %.0fpx beside it, want 8 or more", soon, room)
	}

	path := "/status/" + s.slug

	steadyHour()
	p.see(path, p.goTo(path), 200, "")
	p.click(path+" report button", ".svc-report button")
	p.until(path+": the thanks", `document.querySelector('.svc-report .pill.ok') !== null`)

	if off := p.num(`(function () { var m = e => { var r = document.querySelector(e).getBoundingClientRect(); return r.top + r.height / 2; };
		return Math.abs(m('.svc-report .pill') - m('.svc-report .btn3')); })()`); off > 4 {
		failf(t, "%s at 320px: Undo is not beside the thanks, it is %.0fpx lower", path, off)
	}

	// Taken back, so that no other test counts it.
	// Pressed once htmx has taken the new button over: before that its form is
	// an ordinary one, which leads to the page that answers "is it down".
	p.until(path+": Undo is ready", `!!(document.querySelector('.svc-report .btn3').closest('form') || {})['htmx-internal-data']`)
	p.click(path+" Undo", ".svc-report .btn3")
	p.until(path+": taken back", `document.querySelector('.svc-report .pill.plain') !== null`)
	p.clean(path)
}
