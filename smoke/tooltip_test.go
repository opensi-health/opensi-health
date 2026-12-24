package smoke

import (
	"fmt"
	"strings"
	"testing"
)

// tipBox is the box of a tooltip under the pointer and what may clip it: the
// viewport and the table card it sits in, which scrolls sideways and so cuts
// whatever leaves it. All in viewport pixels.
type tipBox struct {
	Text, Space              string
	L, T, W, H               float64 // the tooltip
	VW, VH                   float64 // the viewport
	CL, CT, CR, CB           float64 // the visible part of the table card
	TagL, TagT, TagR, TagB   float64
	PageWider, CardScrollsBy float64
}

// TestReportSourceTipIsNotClipped: the tooltip of a Source tag in the monthly
// report is shown whole, on a desk and on a phone. A table card scrolls
// sideways, so it clips what leaves it: the tooltip has to lie inside the
// visible part of the card, and inside the viewport.
func TestReportSourceTipIsNotClipped(t *testing.T) {
	s := discover(t)
	path := "/reports/" + s.month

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
		p.see(path+" at "+at.where, p.goTo(path), 200, "Super Intelligence reliability")

		// One row for each tooltip the table has, and the first and the last
		// row: the edges of the card are where a tooltip gets cut.
		rows, err := eval[[]int](p, `(function () {
			var seen = {}, out = [], last = 0, trs = document.querySelectorAll("main .scroll-x tbody tr");
			// On a phone the rows with no incident are not in the table.
			trs.forEach(function (tr, i) { if (tr.getClientRects().length) last = i; });
			trs.forEach(function (tr, i) {
				if (!tr.getClientRects().length) return;
				var tag = tr.querySelector(".tag[data-tip]");
				if (!tag) return;
				var tip = tag.getAttribute("data-tip");
				if (!seen[tip] || i === last) { seen[tip] = true; out.push(i + 1); }
			});
			return out;
		})()`)
		if err != nil || len(rows) == 0 {
			fatalf(t, "%s at %s: the report table has no Source tag with a tooltip (%v)", path, at.where, err)
		}

		tips := map[string]bool{}

		for _, row := range rows {
			sel := fmt.Sprintf("main .scroll-x tbody tr:nth-child(%d) .tag[data-tip]", row)
			where := fmt.Sprintf("%s at %s, row %d", path, at.where, row)
			after := `getComputedStyle(document.querySelector(` + q(sel) + `), "::after").content`

			x, y := p.point(where, sel, 0.5, 0.5)
			p.mouseTo(where, x, y)
			p.until(where+": the tooltip shows", after+` !== "none"`)

			box, err := eval[tipBox](p, `(function () {
				var el = document.querySelector(`+q(sel)+`), cs = getComputedStyle(el, "::after");
				var r = el.getBoundingClientRect(), card = el.closest(".scroll-x"), c = card.getBoundingClientRect();
				return {
					Text: el.getAttribute("data-tip"), Space: cs.whiteSpace,
					// The tooltip is centred on its tag by a transform.
					L: r.left + el.clientLeft + parseFloat(cs.left) + new DOMMatrixReadOnly(cs.transform).m41, T: r.top + el.clientTop + parseFloat(cs.top),
					W: parseFloat(cs.width), H: parseFloat(cs.height),
					VW: document.documentElement.clientWidth, VH: window.innerHeight,
					CL: c.left + card.clientLeft, CT: c.top + card.clientTop,
					CR: c.left + card.clientLeft + card.clientWidth, CB: c.top + card.clientTop + card.clientHeight,
					TagL: r.left, TagT: r.top, TagR: r.right, TagB: r.bottom,
					PageWider: document.documentElement.scrollWidth - document.documentElement.clientWidth,
					CardScrollsBy: card.scrollWidth - card.clientWidth
				};
			})()`)
			if err != nil || !(box.W > 0) || !(box.H > 0) || box.L != box.L || box.T != box.T {
				fatalf(t, "%s: the tooltip's box could not be measured: %+v (%v)", where, box, err)
			}

			tips[box.Text] = true
			p.shot("report source tip " + at.where + " row " + fmt.Sprint(row))

			t.Logf("%s: %q is %.0fx%.0f at (%.0f, %.0f); viewport %.0fx%.0f; card x %.0f to %.0f, y %.0f to %.0f; tag x %.0f to %.0f",
				where, box.Text, box.W, box.H, box.L, box.T, box.VW, box.VH, box.CL, box.CR, box.CT, box.CB, box.TagL, box.TagR)

			if !short[box.Text] {
				failf(t, "%s: the tooltip says %q, want one of the short clauses", where, box.Text)
			}

			if box.L < 0 || box.T < 0 || box.L+box.W > box.VW || box.T+box.H > box.VH {
				failf(t, "%s: the tooltip (%.0f, %.0f, %.0fx%.0f) leaves the %.0fx%.0f viewport", where, box.L, box.T, box.W, box.H, box.VW, box.VH)
			}

			if box.L < box.CL || box.L+box.W > box.CR || box.T < box.CT || box.T+box.H > box.CB {
				failf(t, "%s: the tooltip (x %.0f to %.0f, y %.0f to %.0f) is cut by its table card (x %.0f to %.0f, y %.0f to %.0f)",
					where, box.L, box.L+box.W, box.T, box.T+box.H, box.CL, box.CR, box.CT, box.CB)
			}

			// It wraps instead of running on, and stays a small box.
			if box.Space == "nowrap" || box.W > 261 {
				failf(t, "%s: the tooltip is %.0fpx wide with white-space %s; want it to wrap at 260px", where, box.W, box.Space)
			}

			if box.PageWider > 0 {
				failf(t, "%s: the tooltip makes the page scroll sideways by %.0fpx", where, box.PageWider)
			}

			hx, hy := p.point(where, "h1", 0.5, 0.5)
			p.mouseTo(where, hx, hy)
			p.until(where+": the tooltip hides when the pointer leaves", after+` === "none"`)
		}

		// On a phone the table is a list: each row stacks, so the card
		// never scrolls sideways and every column stays on screen.
		if at.where == "390" {
			wider, err := eval[float64](p, `(function () { var c = document.querySelector("main .scroll-x"); return c.scrollWidth - c.clientWidth; })()`)
			if err != nil || wider > 0 {
				failf(t, "%s at %s: the table is %.0fpx wider than its card (%v); want its rows stacked", path, at.where, wider, err)
			}

			if !p.is(`(function () {
				var cell = document.querySelector('main .scroll-x tbody tr td[data-l="Worst day"]');
				var r = cell && cell.getBoundingClientRect();
				return !!r && r.right <= document.documentElement.clientWidth && getComputedStyle(cell, "::before").content.indexOf("Worst day") >= 0;
			})()`) {
				failf(t, "%s at %s: the Worst day cell is off screen or does not name its column", path, at.where)
			}
		}

		if len(tips) == 0 {
			fatalf(t, "%s at %s: no tooltip was measured", path, at.where)
		}

		names := make([]string, 0, len(tips))
		for tip := range tips {
			names = append(names, tip)
		}

		t.Logf("%s at %s: measured the tooltips %s", path, at.where, strings.Join(names, " | "))
		p.clean(path + " at " + at.where)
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

		if tried < 20 {
			failf(t, "at %s only %d hover boxes were tried: the test proves nothing", at.where, tried)
		}

		// The pages whose boxes are always there: a page that lost them all
		// must not pass unseen.
		for _, path := range []string{"/status/" + s.slug, "/is-" + s.slug + "-down"} {
			if byPage[path] == 0 {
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
