package smoke

import (
	"fmt"
	"testing"
)

// TestASourceIsSaidOnceInWords: a Source tag of the monthly report, and one of
// a row in the tools list, reads in words on the page, on a desk and on a
// phone. No box over it says the same words again, and the page does not
// scroll sideways for one.
func TestASourceIsSaidOnceInWords(t *testing.T) {
	s := discover(t)
	report := "/reports/" + s.month

	// The short clauses of the Source column: the official status page,
	// the two kinds of measurement, and the endpoint check shown beside an
	// official page. A website check is not a
	// source. The longer explanation is the legend under the table.
	short := map[string]bool{
		"Official status page":                   true,
		"Measured by us with real calls":         true,
		"Measured by us: its endpoint answers":   true,
		"API endpoint answered: no model is run": true,
	}

	for _, at := range []struct {
		where string
		opts  []tabOption
	}{{"1280", nil}, {"390", []tabOption{phone()}}} {
		p := open(t, at.opts...)

		for _, c := range []struct{ path, sel string }{
			{report, `main .scroll-x tbody tr:first-child .tag[data-tip]`},
			{"/tools", `#live .tag[data-tip]`},
		} {
			where := c.path + " at " + at.where
			p.goTo(c.path)

			if !p.has(c.sel) {
				fatalf(t, "%s: no source tag", where)
			}

			// What the eye reads: the tag's words without the letter, which
			// is not drawn.
			words := p.str(`document.querySelector(` + q(c.sel) + `).innerText.trim()`)
			if c.path == report && !short[words] {
				failf(t, "%s: the source reads %q, want one of the short clauses", where, words)
			}

			if words == "" {
				failf(t, "%s: the source is not said in words", where)
			}

			x, y := p.point(where, c.sel, 0.5, 0.5)
			p.mouseTo(where, x, y)
			p.shot(where + " pointer on a source")

			if shown := p.str(`getComputedStyle(document.querySelector(` + q(c.sel) + `), "::after").display`); shown != "none" {
				failf(t, "%s: a box over the source repeats its words (display %q)", where, shown)
			}

			if over := p.overflow(); over > 0 {
				failf(t, "%s: the page scrolls sideways by %vpx", where, over)
			}
		}

		// On a phone the table is a list: each row stacks, so the card
		// never scrolls sideways and every column stays on screen.
		if at.where == "390" {
			p.goTo(report)

			wider, err := eval[float64](p, `(function () { var c = document.querySelector("main .scroll-x"); return c.scrollWidth - c.clientWidth; })()`)
			if err != nil || wider > 0 {
				failf(t, "%s at %s: the table is %.0fpx wider than its card (%v); want its rows stacked", report, at.where, wider, err)
			}

			if !p.is(`(function () {
				var cell = document.querySelector('main .scroll-x tbody tr td[data-l="Worst day"]');
				var r = cell && cell.getBoundingClientRect();
				return !!r && r.right <= document.documentElement.clientWidth && getComputedStyle(cell, "::before").content.indexOf("Worst day") >= 0;
			})()`) {
				failf(t, "%s at %s: the Worst day cell is off screen or does not name its column", report, at.where)
			}
		}

		p.clean(report + " and /tools at " + at.where)
	}
}

// TestTipsStayWhole hovers over the hover boxes of every kind of page, on
// desktop and phone, at the edges of whatever holds them: none may leave the
// window, go under the header, be cut by a box around it or cover its own
// element.
func TestTipsStayWhole(t *testing.T) {
	s := discover(t)

	const pick = `(() => {
		const out = [], groups = new Map(), top = document.querySelector("header").offsetHeight;
		for (const e of document.querySelectorAll("[data-tip]")) {
			if (!e.getClientRects().length) continue;
			const key = e.parentElement.closest("[role=img], .cells, .hours, .wall, tr, ul, table") || e.parentElement;
			(groups.get(key) || groups.set(key, []).get(key)).push(e);
		}
		const lists = [...groups.values()], some = lists.length > 12 ? [...lists.slice(0, 6), ...lists.slice(-6)] : lists;
		let n = 0;
		for (const l of some) for (const e of new Set([l[0], l[1], l[l.length >> 1], l[l.length - 1]])) if (e) e.setAttribute("data-tried", n++);
		return n;
	})()`

	// At the top of the window an element has no room above it, at the
	// foot none below.
	const measure = `(e => {
		const cs = getComputedStyle(e, "::after"), r = e.getBoundingClientRect(), w = parseFloat(cs.width), h = parseFloat(cs.height);
		if (cs.content === "none" || cs.display === "none") return "no box";
		const m = new DOMMatrixReadOnly(cs.transform).m41, l = r.left + e.clientLeft + parseFloat(cs.left) + m, t = r.top + e.clientTop + parseFloat(cs.top);
		const bad = [], de = document.documentElement, head = document.querySelector("header").getBoundingClientRect().bottom;
		if (!(w > 0 && h > 0)) bad.push("has no size");
		if (l < -.5 || l + w > de.clientWidth + .5 || t < -.5 || t + h > innerHeight + .5) bad.push("leaves the window");
		if (t < head - .5) bad.push("goes under the header");
		if (t + h > r.top + .5 && t < r.bottom - .5) bad.push("covers its element");
		for (let b = e.parentElement; b && b !== document.body; b = b.parentElement) {
			const c = b.getBoundingClientRect();
			if (getComputedStyle(b).overflow !== "visible" && (l < c.left - .5 || l + w > c.right + .5 || t < c.top - .5 || t + h > c.bottom + .5)) bad.push("is cut by " + (b.id || b.className));
		}
		if (de.scrollWidth > de.clientWidth) bad.push("makes the page scroll sideways");
		return bad.length ? bad.join(", ") + " (" + [l, t, w, h].map(Math.round) + ") " + e.dataset.tip : "";
	})(document.querySelector(%q))`

	for _, at := range []struct {
		where string
		opts  []tabOption
	}{{"1280", nil}, {"390", []tabOption{phone()}}} {
		p := open(t, at.opts...)
		tried, byPage := 0, map[string]int{}

		for _, path := range []string{"/", "/tools", "/status/" + s.slug, "/is-" + s.slug + "-down", "/uptime/" + s.slug, "/fastest-llm-api"} {
			p.goTo(path)

			for i := range int(p.num(pick)) {
				sel := fmt.Sprintf(`[data-tried="%d"]`, i)

				for _, block := range []string{"center", "start"} {
					where := fmt.Sprintf("%s at %s, hover box %d, scrolled to %s", path, at.where, i, block)

					// A refresh of the live part may have replaced it.
					if !p.has(sel) {
						continue
					}

					p.str(fmt.Sprintf(`(e => { e.style.scrollMarginTop = document.querySelector("header").offsetHeight + 2 + "px"; e.scrollIntoView({block: %q, behavior: "instant"}); return ""; })(document.querySelector(%q))`, block, sel))

					x, y := p.num(fmt.Sprintf(`(r => r.left + r.width / 2)(document.querySelector(%q).getBoundingClientRect())`, sel)), p.num(fmt.Sprintf(`(r => r.top + r.height / 2)(document.querySelector(%q).getBoundingClientRect())`, sel))
					p.mouseTo(where, x, y)

					if got := p.str(fmt.Sprintf(measure, sel)); got == "no box" {
						continue // the pointer is on a child with a box of its own
					} else if got != "" {
						failf(t, "%s: the box %s", where, got)
					}

					tried++
					byPage[path]++
				}
			}
		}

		// A finger does not hover, and a bar is narrower than one: on a phone
		// the bars open no box, and the days are a list under them.
		if at.where == "390" {
			p.goTo("/status/" + s.slug)

			if !p.has(`.days-list summary`) || !p.is(`(b => b.length > 0 && b.every(e => getComputedStyle(e, "::after").display === "none"))([...document.querySelectorAll(".strip i[data-tip], .hours i[data-tip]")])`) {
				failf(t, "/status/%s at 390: a bar opens a box, or its days are not in a list", s.slug)
			}
		}

		if at.where != "390" && tried < 20 {
			failf(t, "at %s only %d hover boxes were tried: the test proves nothing", at.where, tried)
		}

		// The pages whose boxes are always there: a page that lost them all
		// must not pass unseen.
		for _, path := range []string{"/status/" + s.slug, "/is-" + s.slug + "-down"} {
			if at.where != "390" && byPage[path] == 0 {
				failf(t, "%s at %s: no hover box was tried", path, at.where)
			}
		}

		t.Logf("%d hover boxes at %s: %v", tried, at.where, byPage)

		// The cards of "Most watched" are all alike.
		p.goTo("/")

		if got := p.str(`(() => { const h = new Set([...document.querySelectorAll("#watched .tile")].filter(e => e.offsetParent).map(e => Math.round(e.getBoundingClientRect().height))); return h.size === 1 ? "" : h.size === 0 ? "no" : [...h].join(" "); })()`); got != "" {
			failf(t, "/ at %s: the cards of Most watched are %s px high, want one height", at.where, got)
		}

		// The heading of the questions, the lines and the arrows share their edges.
		for _, path := range []string{"/methodology", "/about", "/is-" + s.slug + "-down", "/status/" + s.slug, "/pricing"} {
			p.goTo(path)

			if got := p.str(`(f => { if (!f) return "no questions"; const a = f.parentElement.getBoundingClientRect(), b = f.getBoundingClientRect(); return Math.abs(a.left - b.left) < 1 && Math.abs(a.right - b.right) < 1 ? "" : [a.left, a.right, b.left, b.right].join(" "); })(document.querySelector(".faq"))`); got != "" {
				failf(t, "%s at %s: the questions do not fill their section: %s", path, at.where, got)
			}
		}

		// A page at the top of the site has no trail of one entry.
		for _, path := range []string{"/map", "/guides", "/use-cases", "/contribute"} {
			p.goTo(path)

			if p.has(`nav[aria-label="Breadcrumb"]`) {
				failf(t, "%s at %s: a breadcrumb with nothing above it", path, at.where)
			}
		}
	}
}
