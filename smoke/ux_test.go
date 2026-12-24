package smoke

import (
	"regexp"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// The browser half of the usability review of the site. Each
// test runs at 1280x800 and at 390x844 and leaves a picture of both. The
// rendering half is internal/web/ux_test.go and internal/account/ux_test.go.

// atBoth runs a walk in a desktop tab and in a phone tab.
func atBoth(t *testing.T, walk func(t *testing.T, p *tab, vp string)) {
	t.Helper()
	need(t)

	if comingSoon {
		// The walks sign in and report; the coming-soon instance has its own
		// suite (waitlist_test.go). What these tests cover is the same there.
		t.Skip("covered in the default mode")
	}

	t.Run("1280", func(t *testing.T) { walk(t, open(t), "1280") })
	t.Run("390", func(t *testing.T) { walk(t, open(t, phone()), "390") })
}

// top is the distance of an element from the top of the page, or -1 when it
// is not shown.
func (p *tab) top(sel string) float64 {
	return p.num(`(function(){ var e = document.querySelector(` + q(sel) + `); if (!e) return -1; var r = e.getBoundingClientRect(); if (!r.width && !r.height) return -1; return Math.round(r.top + scrollY); })()`)
}

// bottom is where an element ends, from the top of the page.
func (p *tab) bottom(sel string) float64 {
	return p.num(`(function(){ var e = document.querySelector(` + q(sel) + `); if (!e) return -1; var r = e.getBoundingClientRect(); if (!r.width && !r.height) return -1; return Math.round(r.bottom + scrollY); })()`)
}

// refreshLive does what the page's own 30-second poll does, now.
func (p *tab) refreshLive(where, path string) {
	p.t.Helper()

	p.run(where+": mark the live block", waitFor, script(`document.getElementById("live").setAttribute("data-smoke", "old")`))

	if _, err := eval[bool](p, `htmx.ajax("GET", `+q(path)+`, {source: "#live"}).then(function () { return true; })`); err != nil {
		fatalf(p.t, "%s: refreshing #live as its own poll does: %v", where, err)
	}

	p.until(where+": the live block is replaced by a fresh copy", `document.getElementById("live") && !document.getElementById("live").hasAttribute("data-smoke")`)
}

// U1. What has a problem is the first content under the hero; the report
// section opens from the hero button and closes again.
func TestUXReportPanelOpensFromTheHero(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/", p.goTo("/"), 200, "")

		const hero, panel = `a[href="#report"]`, "#report"

		if got := p.top(panel); got != -1 {
			failf(t, "/ at %s: the report panel is shown (at %vpx) before anyone asked for it", vp, got)
		}

		// It starts within the second screen; before, the report section
		// pushed what came first to 1345px on a desktop and 2313px on a phone.
		limit := map[string]float64{"1280": 1000, "390": 1250}[vp]
		// The board comes first: what is down is what a visitor comes for,
		// and it holds the same limit.
		if got := p.top("#board h2"); got < 0 || got > limit {
			failf(t, "/ at %s: \"Problems now\" starts at %vpx, want within %vpx", vp, got, limit)
		}

		// Without opening anything the page asks for a report once, with
		// the hero button; the ranking asks on every card.
		shown := p.num(`[...document.querySelectorAll('` + hero + `, form[action^="/report/"] button')].filter(function (e) { var r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0; }).length`)
		if shown != 1 {
			failf(t, "/ at %s: %v report controls are shown, want the hero button alone", vp, shown)
		}

		p.shot("home " + vp + ", what is wrong follows the hero")

		born := p.born()

		if vp == "390" {
			p.run("/ hero Report a problem: tap", waitFor, chromedp.Tap(chromedp.CSS(hero)))
		} else {
			p.click("/ hero Report a problem", hero)
		}

		p.until("/ hero Report a problem: opens the panel", `location.hash === "#report" && document.getElementById("report").getBoundingClientRect().height > 100`)

		if p.born() != born {
			failf(t, "/ at %s: opening the report panel reloaded the page", vp)
		}

		// A count is in one box with its own button; a button without a
		// count has no box.
		bad := p.str(`(function(){ var out = [];
			[...document.querySelectorAll("#report .report-ask")].forEach(function (e) {
				var count = e.querySelector("[data-reports]"), boxed = getComputedStyle(e).backgroundColor !== "rgba(0, 0, 0, 0)";
				var name = e.querySelector("button").textContent.trim();
				if (!!count !== boxed) out.push(name + (count ? " has a count outside a box" : " is boxed without a count"));
				if (count) { var r = e.getBoundingClientRect(), c = count.getBoundingClientRect(), b = e.querySelector("button").getBoundingClientRect();
					if (c.left < r.left || c.right > r.right + 1 || c.top < r.top - 1 || c.bottom > r.bottom + 1 || b.left < r.left - 1) out.push(name + ": the count leaves its box"); }
			});
			return out.join("; "); })()`)
		if bad != "" {
			failf(t, "/#report at %s: %s", vp, bad)
		}

		if over := p.overflow(); over > 0 {
			failf(t, "/#report at %s: the page scrolls sideways by %vpx", vp, over)
		}

		p.shot("home " + vp + ", the report panel open")

		const closeLink = `#report a[href="#board"]`

		if got := p.text(closeLink); got != "Close" {
			fatalf(t, "/#report at %s: the link to #board reads %q, want \"Close\"", vp, got)
		}

		if h := p.num(`document.querySelector(` + q(closeLink) + `).getBoundingClientRect().height`); h < 44 {
			failf(t, "/#report at %s: Close is %vpx tall", vp, h)
		}

		if vp == "390" {
			p.run("/#report Close: tap", waitFor, chromedp.Tap(chromedp.CSS(closeLink)))
		} else {
			p.click("/#report Close", closeLink)
		}

		p.until("/#report Close: closes the panel", `location.hash === "#board" && document.getElementById("report").getBoundingClientRect().height === 0`)
		p.clean("/ report panel at " + vp)
	})
}

// alertsAfterBoard is true where the alerts block comes after the providers
// people look at most, and next to the footer.
const alertsAfterBoard = `(function(){ var b = document.querySelector("#board #watched"), a = document.getElementById("hero-alerts"), f = document.querySelector("footer");
	return !!b && !!a && !!f && a.getBoundingClientRect().top >= b.getBoundingClientRect().bottom && f.getBoundingClientRect().top >= a.getBoundingClientRect().bottom; })()`

// heroChips is the hero's three chips as a visitor reads them, at either
// width: each name, then its status in words (a colour alone is not one).
var heroChips = regexp.MustCompile(`^ChatGPT\b[^|]*\b(Operational|Degraded|Partial outage|Major outage|Status unknown)\b[^|]*\|Claude\b[^|]*\b(Operational|Degraded|Partial outage|Major outage|Status unknown)\b[^|]*\|Cursor\b[^|]*\b(Operational|Degraded|Partial outage|Major outage|Status unknown)\b[^|]*$`)

// U2. The first screen answers the question and offers the two actions.
func TestUXFirstScreenHoldsTheAnswer(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/", p.goTo("/"), 200, "")

		fold := p.num(`innerHeight`)

		for name, sel := range map[string]string{
			"the live answer":   "#live .verdict b",
			"the search box":    "#provider-search",
			"Check status":      `form[role="search"] button[type="submit"]`,
			"Report a problem":  `a[href="#report"]`,
			"the hero headline": "h1",
			"the status chips":  "ul.hero-chips",
		} {
			got := p.bottom(sel)
			if got < 0 || got > fold {
				failf(t, "/ at %s: %s ends at %vpx, below the first screen (%vpx)", vp, name, got, fold)
			}

			t.Logf("/ at %s: %s ends at %vpx of %vpx", vp, name, got, fold)
		}

		// The three chips answer the headline's three names, each with its
		// status, before anything else is asked of the visitor.
		chips := p.str(`[...document.querySelectorAll("ul.hero-chips a")].map(a => a.innerText.replace(/\s+/g, " ").trim()).join("|")`)
		if !heroChips.MatchString(chips) {
			failf(t, "/ at %s: the status chips read %q, want ChatGPT, Claude and Cursor, each with its status in words", vp, chips)
		}

		// The alerts block asks once the visitor has seen the board: it
		// comes after the most-watched providers, not on the first screen.
		if !p.is(alertsAfterBoard) {
			failf(t, "/ at %s: the alerts block does not come after the board of the most-watched providers", vp)
		}

		// The owner's words are all still there, in their order.
		hero := unbroken(p.text("main"))
		at := -1

		for _, want := range []string{"See which AI services are down", "How we measure", "Get told when one breaks", "Problems now", "Hear when a service you use has trouble"} {
			i := strings.Index(hero, want)
			if i < 0 || i < at {
				failf(t, "/ at %s: the hero lost %q, or its place", vp, want)
			}

			at = i
		}

		if over := p.overflow(); over > 0 {
			failf(t, "/ at %s: the page scrolls sideways by %vpx", vp, over)
		}

		p.shot("home " + vp + ", the first screen")
	})
}

// U2. A signed-in phone header still fits.
func TestUXSignedInHeaderFitsAPhone(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.signIn(email("ux-header"))
		p.see("/", p.goTo("/"), 200, "")

		if over := p.overflow(); over > 0 {
			failf(t, "/ signed in at %s: the page scrolls sideways by %vpx", vp, over)
		}

		// On a phone the account's links are in the menu.
		sels := []string{`header a.btn[href="/app"]`, `header form[action="/signout"] button`}
		if vp == "390" {
			p.str(`(document.querySelector("nav.bar details.more").open = true, "ok")`)
			sels = []string{`nav.bar a[href="/app"]`, `nav.bar form[action="/signout"] button`}
		} else {
			p.str(`(document.querySelector("header details.more").open = true, "ok")`)
		}

		for _, sel := range sels {
			if h := p.num(`document.querySelector(` + q(sel) + `).getBoundingClientRect().height`); h < 44 {
				failf(t, "/ signed in at %s: %s is %vpx tall", vp, sel, h)
			}
		}

		p.shot("home " + vp + ", signed in")
	})
}

// U3. The refresh of the live block keeps what was typed and opened.
func TestUXLiveRefreshKeepsTypingAndDisclosure(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/", p.goTo("/"), 200, "")

		const box = "#provider-search"

		p.run("/: open the report panel", waitFor, script(`location.hash = "#report"`))
		p.until("/: the report panel opens", `document.getElementById("report").getBoundingClientRect().height > 100`)

		more := p.has("#report details#report-more")
		if more {
			p.run("/#report: open More services", waitFor, script(`document.querySelector("#report-more summary").click()`))
			p.until("/#report: More services opens", `document.getElementById("report-more").open`)
		}

		p.fill("/ search box", box, "anthr")
		p.run("/ search box: focus", waitFor, script(`document.querySelector(`+q(box)+`).focus()`))

		p.refreshLive("/ at "+vp, "/")

		if got := p.str(`document.querySelector(` + q(box) + `).value`); got != "anthr" {
			failf(t, "/ at %s: after the 30-second refresh the search box holds %q, want what was typed, \"anthr\"", vp, got)
		}

		if got := p.str(`document.activeElement.id`); got != "provider-search" {
			failf(t, "/ at %s: after the refresh the focus is on %q, want the search box", vp, got)
		}

		if more && !p.is(`document.getElementById("report-more").open`) {
			failf(t, "/ at %s: after the refresh More services is closed again", vp)
		}

		p.shot("home " + vp + ", after a refresh the search and More services are kept")
		p.clean("/ live refresh at " + vp)
	})
}

// U4. Search forgives a slip and says when nothing matches.
func TestUXSearchForgivesAndExplains(t *testing.T) {
	s := discover(t)

	atBoth(t, func(t *testing.T, p *tab, vp string) {
		search := func(words string) int {
			t.Helper()

			p.see("/", p.goTo("/"), 200, "")
			p.fill("/ search box", "#provider-search", words)

			return p.clickThrough("/ search "+words, `form[role="search"] button[type="submit"]`)
		}

		// One letter dropped from the name of a service the page lists.
		name := s.slug
		slip := name[:1] + name[2:]

		if st := search(strings.ToUpper(name)); st != 200 || p.location() != "/status/"+s.slug {
			failf(t, "/ at %s: searching %q gave HTTP %d at %s, want /status/%s", vp, strings.ToUpper(name), st, p.location(), s.slug)
		}

		// A slip is a guess of ours, so it is listed and not jumped to.
		if st := search(slip); st != 200 || p.location() != "/tools?q="+slip || !p.has(`#matches a[href="/status/`+s.slug+`"]`) {
			failf(t, "/ at %s: searching %q gave HTTP %d at %s, want %s listed", vp, slip, st, p.location(), s.slug)
		}

		const nothing = "notathing"

		if st := search(nothing); st != 200 || p.location() != "/tools?q="+nothing {
			fatalf(t, "/ at %s: searching %q gave HTTP %d at %s", vp, nothing, st, p.location())
		}

		if got := p.text(`#directory [role="status"]`); !strings.Contains(got, "We don’t track “"+nothing+"”") {
			failf(t, "/tools?q=%s at %s: the page says %q, want it to say that nothing matches", nothing, vp, got)
		}

		if got := p.top(`#directory [role="status"]`); got < 0 || got > p.num(`innerHeight`) {
			failf(t, "/tools?q=%s at %s: the notice is at %vpx, not on the first screen", nothing, vp, got)
		}

		if got := p.str(`document.querySelector("#suggest-name").value`); got != nothing {
			failf(t, "/tools?q=%s at %s: the suggest form holds %q, want the search words", nothing, vp, got)
		}

		if over := p.overflow(); over > 0 {
			failf(t, "/tools?q=%s at %s: the page scrolls sideways by %vpx", nothing, vp, over)
		}

		p.shot("tools " + vp + ", a search that found nothing says so")

		p.click("/tools notice: tell us which one is missing", `#directory [role="status"] a[href="#suggest"]`)
		p.until("/tools notice: jumps to the suggest form", `location.hash === "#suggest"`)
		p.clean("/tools search at " + vp)
	})
}

// U5. A tab says which page it is.
func TestUXAccountPagesNameThemselves(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/signin", p.goTo("/signin"), 200, "Sign in")

		if got := p.str(`document.title`); got != "Sign in · OpenSI Super Intelligence health check" {
			failf(t, "/signin at %s: the tab reads %q", vp, got)
		}

		p.signIn(email("ux-title"))

		if got := p.str(`document.title`); !strings.HasPrefix(got, "Overview · OpenSI Super Intelligence") {
			failf(t, "/app at %s: the tab reads %q", vp, got)
		}

		p.shot("dashboard " + vp + ", the tab is named Overview")

		// Each page of the dashboard names itself.
		for path, want := range map[string]string{"/app/alerts": "Alerts", "/app/keys": "API keys", "/app/settings": "Settings"} {
			p.goTo(path)

			if got := p.str(`document.title`); !strings.HasPrefix(got, want+" · OpenSI Super Intelligence") {
				failf(t, "%s at %s: the tab reads %q", path, vp, got)
			}
		}
	})
}

// U6. What a status means is one click from the status.
func TestUXStatusLinksToItsMeaning(t *testing.T) {
	s := discover(t)

	atBoth(t, func(t *testing.T, p *tab, vp string) {
		path := "/status/" + s.slug
		p.see(path, p.goTo(path), 200, "")

		const link = `#live a[href="/methodology#statuses"]`

		if got := p.text(link); !strings.HasPrefix(got, "What “") || !strings.Contains(got, "” means") {
			fatalf(t, "%s at %s: the link to the meaning of the status reads %q", path, vp, got)
		}

		if got := p.bottom(link); got > p.num(`innerHeight`) {
			failf(t, "%s at %s: the link ends at %vpx, below the first screen", path, vp, got)
		}

		if h := p.num(`document.querySelector(` + q(link) + `).getBoundingClientRect().height`); h < 44 {
			failf(t, "%s at %s: the link is %vpx tall", path, vp, h)
		}

		p.shot("status " + vp + ", what the status means is beside it")

		if st := p.clickThrough(path+": what the status means", link); st != 200 || p.location() != "/methodology#statuses" {
			fatalf(t, "%s at %s: the link gave HTTP %d at %s", path, vp, st, p.location())
		}

		p.until("/methodology#statuses: the heading is on screen", `(function(){ var r = document.getElementById("statuses").getBoundingClientRect(); return r.top >= 0 && r.top < innerHeight / 2; })()`)

		if got := p.text("#statuses"); got != "What the statuses mean" {
			failf(t, "/methodology#statuses at %s: the heading reads %q", vp, got)
		}

		p.shot("methodology " + vp + ", landed on what the statuses mean")

		p.see("/", p.goTo("/"), 200, "")

		if st := p.clickThrough("/ How we measure", `.hero a[href="/methodology"]`); st != 200 || p.location() != "/methodology" {
			failf(t, "/ at %s: How we measure gave HTTP %d at %s", vp, st, p.location())
		}

		p.clean("status meaning at " + vp)
	})
}

// U7. The privacy page says what can be deleted today, and sends nobody to
// an address that is not there.
func TestUXPrivacySaysWhatCanBeDeleted(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/privacy", p.goTo("/privacy"), 200, "Privacy")

		body := p.body()

		if strings.Contains(body, "address on the about page") {
			failf(t, "/privacy at %s: it still sends the reader to an address on the about page", vp)
		}

		for _, want := range []string{"Remove button", "Revoke button", "no button that deletes the account itself yet"} {
			if !strings.Contains(body, want) {
				failf(t, "/privacy at %s: it does not say %q", vp, want)
			}
		}

		p.run("/privacy: scroll to Deleting your data", waitFor, script(`[...document.querySelectorAll("h2")].pop().scrollIntoView()`))
		p.shot("privacy " + vp + ", deleting your data")
	})
}

// U8. Links in table rows are full-size touch targets, and the rows are no
// taller for it.
func TestUXTableLinksAreTouchTargets(t *testing.T) {
	s := discover(t)

	atBoth(t, func(t *testing.T, p *tab, vp string) {
		for _, path := range []string{"/drift", "/reports", "/status/" + s.slug} {
			if st := p.goTo(path); st != 200 {
				fatalf(t, "%s at %s: HTTP %d", path, vp, st)
			}

			// On a phone the report's rows with no incident are in a list to open.
			bad := p.str(`(function(){ var out = [], n = 0;
				document.querySelectorAll("details.quiet-fold").forEach(function (d) { d.open = true; });
				[...document.querySelectorAll(".quiet-fold li a")].forEach(function (a) {
					var h = a.getBoundingClientRect().height;
					if (a.getClientRects().length && h < 44) out.push(a.textContent.trim() + " is " + Math.round(h) + "px tall in the folded list"); });
				[...document.querySelectorAll(".table td > a")].forEach(function (a) { if (!a.getClientRects().length) return; n++;
					var r = a.getBoundingClientRect(), tr = a.closest("tr"), with44 = tr.getBoundingClientRect().height;
					if (r.height < 44) out.push(a.textContent.trim() + " is " + Math.round(r.height) + "px tall");
					// The same row with the link as plain text: the target must not have made it taller.
					a.style.cssText = "display:inline;min-height:0;margin:0";
					var plain = tr.getBoundingClientRect().height;
					a.style.cssText = "";
					if (with44 > plain + 0.5) out.push("the row of " + a.textContent.trim() + " grew from " + Math.round(plain) + " to " + Math.round(with44) + "px"); });
				if (!n) out.push("no link in a table row");
				return out.slice(0, 4).join("; "); })()`)
			if bad != "" {
				failf(t, "%s at %s: %s", path, vp, bad)
			}

			if vp == "390" {
				if over := p.overflow(); over > 0 {
					failf(t, "%s at %s: the page scrolls sideways by %vpx", path, vp, over)
				}
			}
		}

		p.run("/status: scroll to the models", waitFor, script(`document.querySelector(".table").scrollIntoView()`))
		p.shot("status " + vp + ", model links are full-size targets")
	})
}

// U9. The API page's link to the keys lands on the keys.
func TestUXAPIDocsLandOnTheKeys(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.signIn(email("ux-keys"))
		p.see("/docs/api", p.goTo("/docs/api"), 200, "Data API")

		const link = `main a[href="/app/keys"]`

		if st := p.clickThrough("/docs/api: your account", link); st != 200 || p.location() != "/app/keys" || p.h1() != "API keys" {
			fatalf(t, "/docs/api at %s: \"your account\" gave HTTP %d at %s, heading %q, want /app/keys", vp, st, p.location(), p.h1())
		}

		p.until("/app/keys: the API keys section is on screen", `(function(){ var r = document.getElementById("keys").getBoundingClientRect(); return r.top >= -1 && r.top < innerHeight; })()`)
		p.shot("dashboard " + vp + ", landed on API keys from the docs")

		// An old link to the keys' section of the one-page dashboard still
		// lands on them.
		p.goTo("/docs/api")
		p.run("open /app#keys", waitFor, script(`location.href = "/app#keys"`))
		p.until("/app#keys: moved on to /app/keys", `location.pathname === "/app/keys" && document.readyState === "complete" && !!document.getElementById("keys")`)
	})
}

// U11. The alerts block asks for alerts first and says what they are; the
// weekly email is the second choice, folded.
func TestUXAlertsBoxLeadsToServiceAlerts(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/", p.goTo("/"), 200, "")

		const link = `#hero-alerts a.btn[href="/alerts"]`

		if !p.has(link) {
			fatalf(t, "/ at %s: the alerts block has no link to service alerts", vp)
		}

		if n := p.num(`document.querySelectorAll("#hero-alerts a.btn, #hero-alerts button.btn").length`); n != 1 {
			failf(t, "/ at %s: the alerts block has %v filled buttons, want one", vp, n)
		}

		if p.is(`document.getElementById("weekly-box").open`) || p.text("#weekly-box summary") != "Or get one email a week" {
			failf(t, "/ at %s: the weekly email is not a folded second choice: %q", vp, p.text("#weekly-box summary"))
		}

		if h := p.num(`document.querySelector(` + q(link) + `).getBoundingClientRect().height`); h < 44 {
			failf(t, "/#alerts at %s: the sign-in link is %vpx tall", vp, h)
		}

		p.run("/#alerts: scroll to the box", waitFor, script(`document.getElementById("hero-alerts").scrollIntoView()`))
		p.shot("home " + vp + ", the alerts box says where service alerts are")

		if st := p.clickThrough("/ alerts block: Email", link); st != 200 || !strings.HasPrefix(p.location(), "/signin") {
			failf(t, "/#alerts at %s: the link gave HTTP %d at %s, want /signin", vp, st, p.location())
		}

		p.clean("/#alerts at " + vp)
	})
}
