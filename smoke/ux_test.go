package smoke

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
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

// U2. The first screen answers the question and offers one thing to do.
func TestUXFirstScreenHoldsTheAnswer(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/", p.goTo("/"), 200, "")

		fold := p.num(`innerHeight`)

		// The box for the visitor's own address stands only where the server
		// can watch it (SITES_PRIVATE); otherwise the apps stand there.
		first := map[string]string{
			"the headline":    "h1",
			"the line of now": "#now",
		}
		if sitesOn {
			first["the box for your app"], first["the button beside it"] = "#watch-url", "#watch .watch-form button"
		} else {
			first["the apps to ask"] = ".first-text .ai-row"

			if main := p.text("main"); p.has("#watch") || strings.Contains(main, "your app too") || strings.Contains(main, "Watch your own app") {
				failf(t, "/ at %s: the page offers to watch the visitor's own app, which this server can't", vp)
			}
		}

		for name, sel := range first {
			got := p.bottom(sel)
			if got < 0 || got > fold {
				failf(t, "/ at %s: %s ends at %vpx, below the first screen (%vpx)", vp, name, got, fold)
			}

			t.Logf("/ at %s: %s ends at %vpx of %vpx", vp, name, got, fold)
		}

		// The line of now says what is wrong, or that nothing is, in words.
		if now := unbroken(p.text("#now")); !strings.Contains(now, "problem") {
			failf(t, "/ at %s: the line of now reads %q", vp, now)
		}

		// What the page says, in its order. Each is looked for after the one
		// before it: the picture's own "All services" stands higher up once it
		// is drawn.
		main := unbroken(p.text("main"))
		at := 0

		for _, want := range []string{"See which SI services are down", "This week", "services we watch", "All services", "Know when something breaks", "How we measure"} {
			i := strings.Index(main[at:], want)
			if i < 0 {
				failf(t, "/ at %s: the page lost %q, or its place", vp, want)

				break
			}

			at += i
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

// U3. The refresh of the live block keeps what was typed, in the search box
// and, where there is one, in the box for the visitor's own address.
func TestUXLiveRefreshKeepsTyping(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/", p.goTo("/"), 200, "")

		boxes := map[string]string{strings.TrimPrefix(p.homeSearch(), "#"): "anthr"}
		if sitesOn {
			boxes["watch-url"] = "myapp.example"
		}

		for box, typed := range boxes {
			p.fill("/ "+box, "#"+box, typed)
			p.run("/ "+box+": focus", waitFor, script(`document.getElementById(`+q(box)+`).focus()`))

			p.refreshLive("/ at "+vp, "/")

			if got := p.str(`document.getElementById(` + q(box) + `).value`); got != typed {
				failf(t, "/ at %s: after the 30-second refresh #%s holds %q, want what was typed, %q", vp, box, got, typed)
			}

			if got := p.str(`document.activeElement.id`); got != box {
				failf(t, "/ at %s: after the refresh the focus is on %q, want #%s", vp, got, box)
			}
		}

		p.shot("home " + vp + ", after a refresh what was typed is kept")
		p.clean("/ live refresh at " + vp)
	})
}

// The building for the visitor's own app stands only where their website can
// be watched, and nothing that is hidden until an app was pressed shows before.
func TestUXHomeBoxOnlyWhereItWorks(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/", p.goTo("/"), 200, "")
		p.until("/: the city is drawn", `document.querySelector("#city[data-on], #city[data-off]")`)

		if got := p.has("#watch-url"); got != sitesOn {
			failf(t, "/ at %s: the box for an address is there: %v, want %v", vp, got, sitesOn)
		}

		if n := p.num(`[...document.querySelectorAll("[data-after], [data-after] a, [data-after] button")].filter(e => e.getClientRects().length).length`); n != 0 {
			failf(t, "/ at %s: %v parts of the line for after a press are shown before any press", vp, n)
		}

		// The picture's labels are not there where it could not be drawn.
		if p.has("#city[data-on]") {
			if got := p.is(`[...document.querySelectorAll(".city-tags *")].some(e => e.textContent === "Your app")`); got != sitesOn {
				failf(t, "/ at %s: the building called Your app is there: %v, want %v", vp, got, sitesOn)
			}
		}

		p.shot("home " + vp + ", the box for an address only where it works")
		p.clean("/ box at " + vp)
	})
}

// The home page holds together at the widths between and below the two the
// other tests use.
func TestUXHomeLayout(t *testing.T) {
	need(t)

	p := open(t)

	for _, w := range []int64{320, 390, 768, 1440} {
		p.run("resize", waitFor, command(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: w, Height: 900, DeviceScaleFactor: 1}))
		p.see("/", p.goTo("/"), 200, "")

		if p.has(".first-text > .pill") && p.num(`document.querySelector(".first-text > .pill").offsetWidth`) > 200 {
			failf(t, "/ at %d: the Sample data pill is stretched", w)
		}

		// A tile whose sign is not the tick has its state in words that are seen:
		// they are looked for, never supplied. TestAHomeTileSaysThatItWasNotRead
		// makes such a tile, which these fixtures may not have.
		if got := p.str(`(function(){ return [...document.querySelectorAll(".wall-of li")].filter(e => e.offsetParent && e.querySelector("svg.g:not(.ok)"))
			.filter(e => { var s = e.querySelector("small"); return !s || !s.textContent.trim() || !s.getClientRects().length; })
			.map(e => e.querySelector("b").textContent).join(", "); })()`); got != "" {
			failf(t, "/ at %d: these tiles have a sign and no words for it: %s", w, got)
		}

		// No tile's words reach outside their tile, and no tile outside the
		// margins of the heading over the list. Which services stand there differs with
		// the hour, so every tile of a phone gets a long name and long words.
		// Where the list moves, it is the frame that keeps to the margins and
		// cuts what is outside it.
		if got := p.str(`(function(){ var h = document.querySelector(".home-services .sec-head").getBoundingClientRect(), out = [];
			var tiles = [...document.querySelectorAll(".wall-of li")].filter(e => e.offsetParent);
			if (!tiles.length) return "no tile is shown";
			var frame = document.querySelector("#watched [data-drift]"), f = frame && frame.getBoundingClientRect();
			if (f && (getComputedStyle(frame).overflowX !== "hidden" || f.left < h.left - 1 || f.right > h.right + 1)) return "the frame of the moving rows";
			tiles.forEach(function (li, i) {
				var name = li.querySelector("b"), state = li.querySelector("small");
				if (document.documentElement.clientWidth < 760) {
					// A tile that is well has no words for its state: it gets some, to be measured.
					if (!state && li.querySelector("svg.g.ok")) state = name.parentElement.appendChild(document.createElement("small"));
					name.textContent = ["GitHub Copilot", "Perplexity Search"][i % 2];
					if (state) state.textContent = ["Not measured yet", "Partial outage"][i % 2];
				}
				var box = li.getBoundingClientRect(), g = document.createRange();
				[name, state].filter(Boolean).forEach(function (e) { g.selectNodeContents(e); var r = g.getBoundingClientRect();
					if (r.left < box.left - 1 || r.right > box.right + 1 || !f && (r.left < h.left - 1 || r.right > h.right + 1)) out.push(e.textContent); });
			});
			return out.join(", "); })()`); got != "" {
			failf(t, "/ at %d: these words leave their tile or the page's margins: %s", w, got)
		}

		if w >= 760 {
			// The points under "Know when something breaks" fill their row.
			if gap := p.num(`(function(){ var u = document.querySelector(".what-we-do ul"), l = u.lastElementChild; return u.children.length < 2 ? 0 : u.getBoundingClientRect().right - l.getBoundingClientRect().right; })()`); gap > 1 {
				failf(t, "/ at %d: %vpx of the row of points is empty", w, gap)
			}
		}

		// Where the caption shows, beside the words of the first screen, it stays
		// inside the picture and off those words.
		if w == 1440 && !p.is(`(function(){ var c = document.getElementById("city"); if (!c.getClientRects().length) return true;
			var n = c.querySelector(".city-note"); if (!n.getClientRects().length) return false;
			var b = n.getBoundingClientRect(), box = c.getBoundingClientRect(), t = document.querySelector(".first-text").getBoundingClientRect();
			return b.left >= box.left - 1 && b.right <= box.right + 1 && b.bottom <= box.bottom + 1 && (b.left >= t.right || b.top >= t.bottom || b.bottom <= t.top); })()`) {
			failf(t, "/ at %d: the caption is missing, leaves the picture or covers the words", w)
		}

		// The quiet link beside the line of now, which stands there only while
		// an older incident is open: a finger's height, and none of it over
		// the words above it.
		if got := p.str(`(function(){ var n = document.getElementById("now"), was = n.innerHTML, g = document.createRange();
			n.innerHTML = n.querySelector("svg").outerHTML + '<span>No problems reported right now</span><span class="rest"><a href="/incidents">1 open incident</a></span>';
			g.selectNodeContents(n.querySelector("span"));
			var t = g.getBoundingClientRect(), a = n.querySelector(".rest a").getBoundingClientRect(); n.innerHTML = was;
			return a.height < 44 ? "it is " + a.height + "px high" : t.bottom - a.top > 4 ? "it covers " + (t.bottom - a.top) + "px of the line above" : ""; })()`); got != "" {
			failf(t, "/ at %d: the link to the open incidents: %s", w, got)
		}

		if over := p.overflow(); over > 0 {
			failf(t, "/ at %d: the page scrolls sideways by %vpx", w, over)
		}

		p.shot(fmt.Sprintf("home at %d", w))
	}
}

// The pages about the visitor's own website, in both states of the server.
func TestOwnWebsite(t *testing.T) {
	need(t)

	p := open(t)

	if sitesOn {
		p.see("/watch", p.goTo("/watch"), 200, "")
	} else if a := call(t, "GET", "/watch", nil, nil); a.Status != 404 {
		failf(t, "/watch answers %d on a server that watches no visitor's website, want 404", a.Status)
	}

	for _, path := range []string{"/ai", "/ai/claude", "/ai/claude-code", "/guides/mcp"} {
		p.see(path, p.goTo(path), 200, "")

		if p.has(`a[href="/watch"]`) && !sitesOn {
			failf(t, "%s leads to /watch, which is not there", path)
		}

		if path == "/ai/claude-code" {
			if got := strings.Contains(p.body(), "claude mcp login"); got != sitesOn {
				failf(t, "%s: the line asks for a sign-in: %v, want %v", path, got, sitesOn)
			}
		}

		p.clean(path)
	}
}

// U4. Search forgives a slip and says when nothing matches.
func TestUXSearchForgivesAndExplains(t *testing.T) {
	s := discover(t)

	atBoth(t, func(t *testing.T, p *tab, vp string) {
		search := func(words string) int {
			t.Helper()

			p.see("/", p.goTo("/"), 200, "")
			box := p.homeSearch()
			p.fill("/ search box", box, words)

			return p.enter("/ search "+words, box)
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

		// It stands with the sources, under the figures: under the buttons
		// there is one quiet link and no stack of them.
		if n := p.num(`document.querySelectorAll(".svc-text a.quiet, .svc-text .svc-means a").length`); n > 1 {
			failf(t, "%s at %s: %v links stand under the buttons, want one", path, vp, n)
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

		if st := p.clickThrough("/ How we measure", `#what a[href="/methodology"]`); st != 200 || p.location() != "/methodology" {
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

		for _, want := range []string{"Remove button", "Revoke button", "Delete account"} {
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

			// The report's rows with no incident are in a list to open, and a
			// service's models in a part of its page that is one line until then.
			bad := p.str(`(function(){ var out = [], n = 0;
				document.querySelectorAll("details.quiet-fold, .fold > details").forEach(function (d) { d.open = true; });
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
