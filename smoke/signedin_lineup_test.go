package smoke

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
)

// The signed-in pages, looked at closely: every page for every kind of
// account, at six widths, in the light and the dark theme. A measurement
// that fails names the element, and the page is photographed as it was.
//
// What is measured (lineup, below):
//   - the page does not scroll sideways, and on a phone no table does;
//   - no text is cut off, or runs over the button or card it is in;
//   - buttons and fields side by side have one height and one line;
//   - the sidebar's icons, the page's blocks and the contents of a card each
//     start on one left edge, and a row's action ends on the right one;
//   - the blocks of a page have one gap, and cards in a row one height;
//   - a row's background stays inside the card's round corner;
//   - no focus ring or hover box is clipped by the box it is in;
//   - no sentence is on a page twice;
//   - no icon is missing, and on a phone every control is 44px tall.

// longEmail is an address with no place to break, of a length people have.
func longEmail(who string) string {
	return unique("maximiliana.featherstonehaugh-wolfe."+who) + "@platform-operations.international-example-company.test"
}

var lineupWidths = []int64{320, 390, 768, 1024, 1280, 1440}

// scheme is the theme the device asks for.
func (p *tab) scheme(theme string) {
	p.t.Helper()
	p.run("a "+theme+" device", waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: theme}},
	}))
}

// width sets the size of the window; the page lays itself out again.
func (p *tab) wide(w int64) {
	p.t.Helper()

	h := int64(900)
	if w < 861 {
		h = 844
	}

	p.width, p.height = w, h
	p.run(fmt.Sprintf("a window %dpx wide", w), waitFor, command(emulation.SetDeviceMetricsOverride,
		emulation.SetDeviceMetricsOverrideParams{Width: w, Height: h, DeviceScaleFactor: 1, Mobile: false}))
	p.until(fmt.Sprintf("the page is %dpx wide", w), fmt.Sprintf(`innerWidth === %d && document.fonts.status === "loaded"`, w))
}

// lineup loads each page once and measures it at every width and in both
// themes. A picture is taken at a phone's and a laptop's width in both
// themes, and of every page that fails.
func (p *tab) lineup(who string, paths ...string) {
	p.t.Helper()

	for _, path := range paths {
		p.wide(1280)
		p.scheme("light")

		if st := p.goTo(path); st != 200 {
			failf(p.t, "%s, %s: HTTP %d", who, path, st)

			continue
		}

		for _, theme := range []string{"light", "dark"} {
			p.scheme(theme)

			for _, w := range lineupWidths {
				picture := w == 390 || w == 1280
				if theme == "dark" && !picture {
					continue // only colours change, so two widths are enough
				}

				p.wide(w)

				at := fmt.Sprintf("%s, %s at %dpx, %s", who, path, w, theme)

				found, err := eval[[]string](p, lineupJS)
				if err != nil {
					failf(p.t, "%s: the page could not be measured: %v", at, err)

					continue
				}

				if len(found) > 0 {
					failf(p.t, "%s: %d faults:\n    %s", at, len(found), strings.Join(found, "\n    "))
				}

				if picture {
					p.lookAt(at, strings.Contains(path, "#"))
				}
			}
		}

		p.clean(who + ", " + path)
	}
}

// lookAt takes the picture: the whole page, or what is on the screen when a
// side panel covers it.
func (p *tab) lookAt(step string, panel bool) {
	if panel {
		p.shot(step)
	} else {
		p.page(step)
	}
}

// must posts a form the way the page does and expects the page back.
func (p *tab) must(path string, form url.Values) {
	p.t.Helper()
	form.Set("csrf", p.csrf())

	if r := p.post(path, form); r.Status != 200 {
		fatalf(p.t, "POST %s: HTTP %d (%s)", path, r.Status, r.Alert)
	}
}

// services are the first n services an alert can be for.
func (p *tab) services(n int) []string {
	p.t.Helper()
	p.goTo("/app/alerts")

	return strings.Fields(p.str(fmt.Sprintf(`[...document.querySelectorAll('#add-alert input[name="service"]')].slice(0, %d).map(e => e.value).join(" ")`, n)))
}

var account = []string{
	"/app", "/app/alerts", "/app/channels", "/app/history", "/app/checks", "/app/keys", "/app/billing",
	"/app/settings", "/app/settings?tab=activity",
}

func TestSignedInPagesLineUp(t *testing.T) {
	discover(t)

	if comingSoon {
		t.Skip("the signed-in pages need sign-in; covered in the default mode")
	}

	t.Run("a new account", func(t *testing.T) {
		p := open(t)
		p.signIn(email("lineup-new"))
		p.lineup("a new account", account...)
	})

	t.Run("a free account with alerts", func(t *testing.T) {
		p := open(t)
		p.signIn(longEmail("free"))
		p.must("/app/alerts", url.Values{"service": p.services(3)})
		p.lineup("a free account", append([]string{"/app/alerts#add-alert", "/app/channels#add-channel"}, account...)...)
	})

	// A paid team with long names in every place a person types one, seen by
	// its owner and by a member.
	owner, member := longEmail("owner"), longEmail("member")

	t.Run("a team's owner", func(t *testing.T) {
		p := open(t)
		p.signIn(owner)
		setPlan(t, owner, "team")

		p.must("/app/alerts", url.Values{"service": p.services(30), "drift": {"1"}})
		p.must("/app/checks", url.Values{"name": {"Chat in production"}, "service": {"openai"}, "model": {"smoke-model"}})
		p.must("/app/checks", url.Values{"name": {"Nightly summaries for the customer support inbox, European region, second attempt after the migration"},
			"service": {"anthropic"}, "model": {"smoke-model-with-a-long-name-2026-10-01-preview"}})
		p.must("/app/keys", url.Values{"name": {"CI pipeline"}})
		p.must("/app/keys", url.Values{"name": {"A longer key name for the nightly evaluation job in the second cluster"}})
		p.must("/app/team/invite", url.Values{"email": {member}})

		p.goTo("/app/keys")

		if id := regexp.MustCompile(`/app/keys/(\d+)/revoke`).FindStringSubmatch(p.str(`document.querySelector("#keys").innerHTML`)); id != nil {
			p.must("/app/keys/"+id[1]+"/revoke", url.Values{})
		}

		setup := p.setupPanel()
		p.lineup("a team's owner", append([]string{
			"/app/settings?tab=team", "/app/alerts?q=nothing-has-this-name", "/app/alerts?page=2",
			"/app/alerts#add-alert", "/app/channels#add-channel", "/app/checks#add-check", "/app/checks#add-probe",
			"/app/checks#" + setup, "/app/keys#add-key",
		}, account...)...)

		// The question asked before something is removed.
		p.wide(390)
		p.goTo("/app/keys")
		p.submit("/app/keys: Revoke asks first", `#keys tbody form[action$="/revoke"] button[type="submit"]`, 200)

		for _, w := range lineupWidths {
			p.wide(w)

			if found, err := eval[[]string](p, lineupJS); err != nil || len(found) > 0 {
				failf(t, "Revoke asks first at %dpx: %v\n    %s", w, err, strings.Join(found, "\n    "))
			}
		}
	})

	t.Run("a team's member", func(t *testing.T) {
		p := open(t)
		p.signIn(member)
		p.lineup("a team's member", append([]string{"/app/settings?tab=team"}, account...)...)
	})

	// Twelve alerts and a key from Pro, on Free since.
	t.Run("an account back on Free", func(t *testing.T) {
		addr := email("lineup-down")
		p := open(t)
		p.signIn(addr)
		setPlan(t, addr, "pro")
		p.lineup("a Pro account", "/app", "/app/checks", "/app/keys", "/app/billing")
		p.must("/app/alerts", url.Values{"service": p.services(12)})
		p.must("/app/keys", url.Values{"name": {"Dashboard"}})
		setPlan(t, addr, "free")
		p.lineup("an account back on Free", account...)
	})

	t.Run("an admin", func(t *testing.T) {
		if adminEmail == "" {
			t.Skip("SMOKE_ADMIN_EMAIL is not set")
		}

		p := open(t)
		p.signIn("lineup-" + adminEmail) // run.sh lists it beside the first
		p.lineup("an admin", "/app", "/admin", "/admin/spend", "/admin/config", "/admin/issues", "/admin/waitlist", "/admin/free-pro", "/admin/offers", "/admin/owners", "/admin/audit",
			"/admin/audit?action=nothing", "/admin/audit#filters", "/admin/digest")
	})
}

// setupPanel is the id of the first check's setup panel.
func (p *tab) setupPanel() string {
	p.t.Helper()
	p.goTo("/app/checks")

	id := p.str(`(document.querySelector('.panel[id^="setup-"]') || {}).id`)
	if id == "" {
		fatalf(p.t, "/app/checks: a check has no setup panel")
	}

	return id
}

// The phone menu and a dropdown are open only after a press, so they are
// looked at on their own.
func TestSignedInMenusLineUp(t *testing.T) {
	discover(t)

	if comingSoon {
		t.Skip("the signed-in pages need sign-in; covered in the default mode")
	}

	p := open(t)
	p.signIn(longEmail("menus"))
	p.must("/app/alerts", url.Values{"service": p.services(3)})

	for _, w := range []int64{320, 390, 768} {
		p.wide(w)
		p.goTo("/app")
		p.click("the menu button", `.bbar a[href="#menu"]`)
		p.until("the menu is open", `document.querySelector(".side").getBoundingClientRect().left === 0`)

		if found, err := eval[[]string](p, lineupJS); err != nil || len(found) > 0 {
			failf(t, "the menu open at %dpx: %v\n    %s", w, err, strings.Join(found, "\n    "))
		}

		p.shot(fmt.Sprintf("the signed-in menu open at %dpx", w))
	}

	for _, w := range lineupWidths {
		p.wide(w)
		// The filters show on a filtered list, however short.
		p.goTo("/app/alerts?q=a")

		for _, sel := range []string{"#alert-status", "#alert-category", "#bulk-sev"} {
			// The bulk bar is there once an alert is ticked.
			if sel == "#bulk-sev" {
				p.click("tick an alert", `input[name="id"][form="bulk-form"]`)
			}

			p.click("open the dropdown "+sel, sel+"-dd")

			// The list is on the screen, as wide as its button or wider, and
			// every option is one line inside it.
			got := p.str(`(function () {
				var d = document.querySelector(` + q(sel) + `).closest(".dd"), l = d.querySelector(".dd-p").getBoundingClientRect(), b = d.querySelector(".dd-b").getBoundingClientRect(), o = [];
				if (!d.classList.contains("open")) o.push("it did not open");
				if (l.left < 0 || l.right > document.documentElement.clientWidth + 1) o.push("the list leaves the screen: " + Math.round(l.left) + " to " + Math.round(l.right));
				if (Math.abs(l.left - b.left) > 1 && Math.abs(l.right - b.right) > 1) o.push("the list lines up with neither side of its button");
				if (l.width < b.width - 1) o.push("the list is narrower than its button");
				d.querySelectorAll(".dd-l li").forEach(function (li) { if (li.getClientRects().length && li.scrollWidth > li.clientWidth + 1) o.push("cut off: " + li.textContent); });
				return o.join("; "); })()`)
			if got != "" {
				failf(t, "/app/alerts at %dpx, dropdown %s: %s", w, sel, got)
			}

			if w == 390 || w == 1280 {
				p.shot(fmt.Sprintf("dropdown %s open at %dpx", sel, w))
			}

			p.run("close the dropdown", waitFor, script(`document.querySelector(`+q(sel)+`).closest(".dd").ddClose(false)`))
		}
	}
}

// lineupJS measures what is on the screen and returns its faults in words.
// With a side panel open only the panel is measured: it covers the page.
const lineupJS = `(function () {
	"use strict";
	var out = [], vw = document.documentElement.clientWidth;
	var root = document.querySelector(".panel:target .drawer, .panel.open .drawer") || document.body, panel = root !== document.body;
	var main = document.querySelector("main.page"), top = document.querySelector(".topbar");
	// The layout of a phone and a tablet: the sidebar is behind a button.
	var small = !!top && getComputedStyle(top).display !== "none";

	function all(sel, from) { return Array.prototype.slice.call((from || root).querySelectorAll(sel)).filter(shown); }
	function box(e) { return e.getBoundingClientRect(); }
	function css(e) { return getComputedStyle(e); }
	function px(v) { return parseFloat(v) || 0; }
	function shown(e) {
		var r = box(e);
		if (r.width < 1 || r.height < 1 || e.closest(".sr, .toast") || (!panel && e.closest(".panel"))) return false;
		var s = css(e);
		return s.visibility !== "hidden" && s.opacity !== "0";
	}
	function name(e) {
		var t = (e.innerText || e.getAttribute("aria-label") || "").replace(/\s+/g, " ").trim().slice(0, 40);
		return e.tagName.toLowerCase() + (e.id ? "#" + e.id : "") + (e.classList.length ? "." + Array.prototype.join.call(e.classList, ".") : "") + (t ? " “" + t + "”" : "");
	}
	function say(what) { if (out.length < 30 && out.indexOf(what) < 0) out.push(what); }
	function off(a, b, by) { return Math.abs(a - b) > by; }
	function r1(n) { return Math.round(n * 10) / 10; }

	/* 1. Nothing scrolls sideways that should not. */
	var over = document.documentElement.scrollWidth - vw;
	if (over > 0) say("the page scrolls sideways by " + over + "px");
	if (vw < 720) all(".tw").forEach(function (e) {
		if (e.querySelector("table.st") && e.scrollWidth > e.clientWidth + 1) say("on a phone the table scrolls sideways by " + (e.scrollWidth - e.clientWidth) + "px: " + name(e.closest(".pane") || e));
	});

	/* 2. Text is whole and inside its box. */
	all("*").forEach(function (e) {
		if (e.closest("svg, select, pre") || e.classList.contains("sr") || css(e).clipPath === "inset(50%)") return; // for a screen reader alone
		var own = Array.prototype.some.call(e.childNodes, function (n) { return n.nodeType === 3 && n.nodeValue.trim(); });
		if (!own) return;
		var g = document.createRange();
		g.selectNodeContents(e);
		var t = g.getBoundingClientRect(), a;
		if (t.width < 1) return;
		for (a = e; a && a !== document.documentElement; a = a.parentElement) {
			var s = css(a), b = box(a), x = s.overflowX;
			if (x === "auto" || x === "scroll") break; // it can be scrolled to
			if (x === "hidden" && (t.right > b.right + 1 || t.left < b.left - 1)) {
				// Cut with an ellipsis is fine when the whole of it is in a
				// title, or in the list the button opens.
				if (s.textOverflow === "ellipsis" && (a.closest("[title]") || a.closest(".dd-b"))) break;
				say("text is cut off: " + name(e));
				break;
			}
			if (a.matches(".bt, .badge, .pill, .pane, .stat, .choice, .drawer, .side, .nav") && (t.right > b.right + 1 || t.left < b.left - 1)) {
				say("text runs over the edge of " + name(a) + " by " + r1(Math.max(t.right - b.right, b.left - t.left)) + "px");
				break;
			}
		}
	});
	all(".bt, .badge, .pill, .nav, .tabs a").forEach(function (e) {
		var g = document.createRange(), lines = {};
		g.selectNodeContents(e);
		Array.prototype.forEach.call(g.getClientRects(), function (r) { if (r.width > 1 && r.height > 8) lines[Math.round(r.top / 12)] = 1; });
		if (e.scrollHeight > e.clientHeight + 2 && Object.keys(lines).length > 1 && css(e).overflowY !== "auto") say("the words of a control do not fit it: " + name(e));
	});

	/* 3. Controls side by side have one height and one line; nothing in a row
	   lies over its neighbour. */
	all(".filters, .bulk, .bulk-acts, .pane-row, .acts, .df, .chips, .pages, .pick-row, .row-acts, .pane-h, .pane-f, .step, .dh, .me, .ws, .ph, .op .go, td.r").forEach(function (row) {
		var c = all(".bt, input.in, .dd-b, .ib, .sg", row).filter(function (e) { return !e.closest(".codebox"); });
		c.forEach(function (a, i) {
			c.slice(i + 1).forEach(function (b) {
				var p = box(a), q = box(b);
				var overlap = Math.min(p.bottom, q.bottom) - Math.max(p.top, q.top);
				if (overlap < Math.min(p.height, q.height) / 2) return; // not in one line
				if (off(p.top + p.height / 2, q.top + q.height / 2, 1)) say("not on one line, by " + r1(Math.abs(p.top + p.height / 2 - q.top - q.height / 2)) + "px: " + name(a) + " and " + name(b));
				else if (!a.matches(".ib, .sg") && !b.matches(".ib, .sg") && off(p.height, q.height, 1)) say("side by side but " + r1(p.height) + "px and " + r1(q.height) + "px tall: " + name(a) + " and " + name(b));
				if (Math.min(p.right, q.right) - Math.max(p.left, q.left) > 1) say("one lies over the other: " + name(a) + " and " + name(b));
				else if (row.matches(".op .go, .row-acts") && Math.max(p.left, q.left) - Math.min(p.right, q.right) < 4) say("no room between " + name(a) + " and " + name(b));
			});
		});
		var k = Array.prototype.filter.call(row.children, shown);
		k.forEach(function (a, i) {
			var b = k[i + 1];
			if (!b || css(a).position === "absolute" || css(b).position === "absolute") return;
			var p = box(a), q = box(b);
			if (Math.min(p.right, q.right) - Math.max(p.left, q.left) > 1 && Math.min(p.bottom, q.bottom) - Math.max(p.top, q.top) > 1) say("one lies over the other: " + name(a) + " and " + name(b));
		});
	});

	/* Where the first thing one can see in e starts. */
	function start(e) {
		var l = Infinity;
		// A block of code is a box of its own: its edge is what lines up.
		if (e.firstElementChild && e.children.length === 1 && e.firstElementChild.matches("pre")) return box(e.firstElementChild).left;
		var w = document.createTreeWalker(e, NodeFilter.SHOW_TEXT);
		while (w.nextNode()) {
			var n = w.currentNode;
			if (!n.nodeValue.trim() || !n.parentElement || !shown(n.parentElement)) continue;
			var g = document.createRange();
			g.selectNodeContents(n);
			Array.prototype.forEach.call(g.getClientRects(), function (r) { if (r.width > 1) l = Math.min(l, r.left); });
		}
		all(".bt, .in, .ib, svg.i, img.mark, .n, .av, .pill, input", e).forEach(function (x) { l = Math.min(l, box(x).left); });
		return l;
	}
	function edge(what, list) {
		list = list.filter(function (x) { return isFinite(x[1]); });
		if (list.length < 2) return;
		// The edge most of them share.
		var n = {}, best = list[0][1];
		list.forEach(function (x) { var k = Math.round(x[1]); n[k] = (n[k] || 0) + 1; if (n[k] > (n[Math.round(best)] || 0)) best = x[1]; });
		list.forEach(function (x) { if (off(x[1], best, 1)) say(what + ": " + x[0] + " starts " + r1(x[1] - best) + "px off the others"); });
	}

	/* 4. One left edge: the sidebar, the page, each card. */
	var side = document.querySelector(".side");
	if (!panel && side && shown(side)) {
		edge("the sidebar", all(".brand svg, .ws > .av, .nav > svg.i, .me > .av", side).map(function (e) { return [name(e.parentElement), box(e).left]; })
			.concat(all(".grp", side).map(function (e) { return [name(e), start(e)]; })));
		var ends = all(".nav > .badge", side).map(function (e) { return box(e).right; });
		ends.forEach(function (e) { if (off(e, ends[0], 1)) say("the sidebar's badges do not end on one edge"); });
	}
	if (!panel && main) {
		var kids = Array.prototype.filter.call(main.children, function (e) { var s = css(e); return s.display !== "none" && s.position !== "fixed" && s.position !== "absolute"; });
		var gap = px(css(main).rowGap);
		kids.forEach(function (e, i) {
			if (box(e).height < 1) { say("an empty " + name(e) + " adds a gap to the page"); return; }
			var n = kids[i + 1];
			if (n && box(n).height >= 1 && off(box(n).top - box(e).bottom, gap, 1)) say("the gap after " + name(e) + " is " + r1(box(n).top - box(e).bottom) + "px, the others " + gap + "px");
		});
		edge("the page", kids.filter(shown).map(function (e) { return [name(e), box(e).left]; })
			.concat(all("h1, .tabs a:first-child", main).map(function (e) { return [name(e), start(e)]; })));
		var full = kids.filter(function (e) { return shown(e) && e.matches("section, form, details, .stats, .plans, .choices, .two"); });
		full.forEach(function (e) { if (off(box(e).right, box(full[0]).right, 1)) say("the right edge of " + name(e) + " is " + r1(box(e).right - box(full[0]).right) + "px off the others"); });
	}
	all(".pane:not(.lock)").forEach(function (p) {
		// The foot of a list may hold only its buttons, which stand at the end.
		var parts = all(":scope > .pane-h, :scope > .pane-b, :scope > .pane-f:not(:has(> span:first-child:empty)), :scope > .filters, :scope > .help, :scope > .steps > .step, :scope > .wl > summary, :scope > .wl-head", p)
			.concat(all(":scope > .dl > dt", p).slice(0, 1));
		var cell = all("th", p).concat(small ? all("tbody tr", p) : [])[0];
		if (cell && !cell.closest(".wl")) parts.push(cell);
		edge("the card " + name(p).slice(0, 60), parts.map(function (e) { return [name(e), start(e)]; }));
	});

	/* 5. A row's action ends where the cell does. */
	all("table.t tbody td.r").forEach(function (td) {
		var c = all(".bt, .ib, .pill, .faint", td), last = c.sort(function (a, b) { return box(b).right - box(a).right; })[0];
		if (last && off(box(last).right, box(td).right - px(css(td).paddingRight), 1)) say("a row's action ends " + r1(box(td).right - px(css(td).paddingRight) - box(last).right) + "px before the edge: " + name(last));
	});

	/* 6. Cards in a row have one height, and the lists of the plans start
	   together. */
	all(".stats, .plans, .choices, .two, .grid2").forEach(function (g) {
		var c = Array.prototype.filter.call(g.children, shown);
		c.forEach(function (e, i) {
			var n = c[i + 1];
			if (n && Math.abs(box(n).top - box(e).top) < 1 && off(box(n).height, box(e).height, 1)) say("cards side by side are " + r1(box(e).height) + "px and " + r1(box(n).height) + "px tall: " + name(e).slice(0, 60));
		});
		if (g.matches(".plans") && !small) {
			var l = all("ul", g);
			if (l.length === 2 && off(box(l[0]).top, box(l[1]).top, 1)) say("the lists of the two plans start " + r1(Math.abs(box(l[0]).top - box(l[1]).top)) + "px apart");
		}
	});

	/* 7. Nothing square lies over a card's round corner: a table's heading
	   has a background, and so has a row under the mouse. */
	all(".pane").forEach(function (p) {
		var b = box(p), r = px(css(p).borderTopLeftRadius);
		if (r < 4) return;
		all("th, tbody tr:last-child td, .rr, .pane-f, summary", p).forEach(function (e) {
			var c = box(e), s = css(e);
			[["Top", "Left"], ["Top", "Right"], ["Bottom", "Left"], ["Bottom", "Right"]].forEach(function (k) {
				var y = k[0] === "Top" ? Math.abs(c.top - b.top) < 3 : Math.abs(c.bottom - b.bottom) < 3;
				var x = k[1] === "Left" ? Math.abs(c.left - b.left) < 3 : Math.abs(c.right - b.right) < 3;
				if (!x || !y) return;
				if (/^(rgba\(0, 0, 0, 0\)|transparent)$/.test(s.backgroundColor) && !e.matches("tbody td")) return;
				for (var a = e; a && a !== p; a = a.parentElement) {
					if (px(css(a)["border" + k[0] + k[1] + "Radius"]) >= r - 2 && (a === e || css(a).overflowX !== "visible")) return;
				}
				if (css(p).overflowX !== "visible") return;
				say("a square corner covers the round " + (k[0] + " " + k[1]).toLowerCase() + " corner of " + name(p).slice(0, 60) + ": " + name(e));
			});
		});
	});

	/* 8. A control's box, and its ring when it has the focus, are whole. */
	var had = document.activeElement;
	all("a[href], button, input, summary, textarea").forEach(function (e) {
		if (e.disabled || e.tabIndex < 0 || e.closest(".menu-scrim, .scrim")) return;
		try { e.focus({ focusVisible: true }); } catch (x) { e.focus(); }
		if (document.activeElement !== e) return;
		var s = css(e), ring = 0, m = /([\d.]+)px(?: inset)?$/.exec(s.boxShadow);
		if (s.outlineStyle !== "none") ring = Math.max(0, px(s.outlineWidth) + px(s.outlineOffset));
		else if (m && !/inset/.test(s.boxShadow)) ring = Number(m[1]);
		for (var a = e.parentElement; a && a !== document.body; a = a.parentElement) {
			var o = css(a);
			if (o.overflowX === "visible" || o.overflowX === "clip") continue;
			var c = box(e), b = box(a), l = b.left + px(o.borderLeftWidth), t = b.top + px(o.borderTopWidth);
			var cut = "", can = o.overflowX !== "hidden";
			if (c.left - ring < l - 0.5 && !(can && a.scrollLeft > 0)) cut = "left";
			else if (c.right + ring > l + a.clientWidth + 0.5 && !(can && a.scrollLeft + a.clientWidth < a.scrollWidth - 1)) cut = "right";
			else if (c.top - ring < t - 0.5 && !(can && a.scrollTop > 0)) cut = "top";
			else if (c.bottom + ring > t + a.clientHeight + 0.5 && !(can && a.scrollTop + a.clientHeight < a.scrollHeight - 1)) cut = "bottom";
			if (cut) say("the box or the focus ring of " + name(e) + " is clipped at the " + cut + " by " + name(a).slice(0, 60));
			break;
		}
	});
	if (had && had.focus) had.focus({ preventScroll: true }); else if (document.activeElement) document.activeElement.blur();
	window.scrollTo(0, 0);
	all(".db, .side, .tw, .plist").forEach(function (e) { e.scrollTop = 0; e.scrollLeft = 0; });

	/* 9. Nothing is said twice. The rows of a log are data, as a table's are:
	   one person can do two things in a minute with somebody else's between.
	   So are the people of a waitlist: two can join on the same day. */
	var people = location.pathname === "/admin/waitlist" ? ".ops > .op, " : "";
	var said = {};
	all("p, li, small, .help, .sub").forEach(function (e) {
		if (e.closest(people + "table, #rows, .names, .dd, .topbar") || e.querySelector("p, li, small, .help, .sub")) return;
		(e.innerText || "").split(/[.\n]\s+|\.$/).forEach(function (x) {
			x = x.replace(/\s+/g, " ").trim();
			if (x.length < 24) return;
			if (said[x]) say("said twice on the page: “" + x + "”");
			said[x] = true;
		});
	});
	var h1 = document.querySelector("h1"), bar = document.querySelector(".topbar");
	if (!panel && h1 && bar && shown(bar) && (bar.innerText || "").split(/\n+/).some(function (x) { return x.trim() === h1.innerText.trim(); })) say("the bar at the top repeats the heading “" + h1.innerText.trim() + "”");

	/* 10. Icons are there; on a phone a control is a thumb tall. */
	all("svg.i").forEach(function (e) { if (!e.children.length) say("an icon is missing in " + name(e.parentElement)); });
	if (small) all(".bt, .ib, .nav, input.in, .dd-b, .tabs a, .popt, .tgl").forEach(function (e) {
		if (box(e).height < 43.5) say("only " + r1(box(e).height) + "px tall on a phone: " + name(e));
	});

	return out;
})()`
