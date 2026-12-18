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
	Text, Space, Transform   string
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
			var seen = {}, out = [], trs = document.querySelectorAll("main .table-wrap tbody tr");
			trs.forEach(function (tr, i) {
				var tag = tr.querySelector(".tag.tip[data-tip]");
				if (!tag) return;
				var tip = tag.getAttribute("data-tip");
				if (!seen[tip] || i === trs.length - 1) { seen[tip] = true; out.push(i + 1); }
			});
			return out;
		})()`)
		if err != nil || len(rows) == 0 {
			fatalf(t, "%s at %s: the report table has no Source tag with a tooltip (%v)", path, at.where, err)
		}

		tips := map[string]bool{}

		for _, row := range rows {
			sel := fmt.Sprintf("main .table-wrap tbody tr:nth-child(%d) .tag.tip", row)
			where := fmt.Sprintf("%s at %s, row %d", path, at.where, row)
			after := `getComputedStyle(document.querySelector(` + q(sel) + `), "::after").content`

			x, y := p.point(where, sel, 0.5, 0.5)
			p.mouseTo(where, x, y)
			p.until(where+": the tooltip shows", after+` !== "none"`)

			box, err := eval[tipBox](p, `(function () {
				var el = document.querySelector(`+q(sel)+`), cs = getComputedStyle(el, "::after");
				var r = el.getBoundingClientRect(), card = el.closest(".table-wrap"), c = card.getBoundingClientRect();
				return {
					Text: el.getAttribute("data-tip"), Space: cs.whiteSpace, Transform: cs.transform,
					L: r.left + el.clientLeft + parseFloat(cs.left), T: r.top + el.clientTop + parseFloat(cs.top),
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

			// The measurement adds the tooltip's offsets to the tag's box,
			// which is only right while nothing transforms the tooltip.
			if box.Transform != "none" {
				fatalf(t, "%s: the tooltip is transformed (%s); its box is not where the test computes it", where, box.Transform)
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

		// On a phone the table is wider than its card. The tag is then also
		// hovered with the card scrolled so that it sits at either edge.
		if at.where == "390" {
			sel := fmt.Sprintf("main .table-wrap tbody tr:nth-child(%d) .tag.tip", rows[0])

			for _, edge := range []string{"left", "right"} {
				where := fmt.Sprintf("%s at %s, tag at the %s edge of the card", path, at.where, edge)

				scrolled, err := eval[float64](p, `(function () {
					var el = document.querySelector(`+q(sel)+`), card = el.closest(".table-wrap");
					el.scrollIntoView({block: "center", inline: "nearest"});
					var r = el.getBoundingClientRect(), c = card.getBoundingClientRect();
					card.scrollLeft += `+map[string]string{"left": "r.left - c.left - 2", "right": "r.right - c.right + 2"}[edge]+`;
					return card.scrollWidth - card.clientWidth;
				})()`)
				if err != nil || scrolled <= 0 {
					fatalf(t, "%s: the table does not scroll inside its card (%v, %v); the edges are not exercised", where, scrolled, err)
				}

				after := `getComputedStyle(document.querySelector(` + q(sel) + `), "::after")`

				type pt struct{ X, Y float64 }

				mid, err := eval[pt](p, `(function () { var r = document.querySelector(`+q(sel)+`).getBoundingClientRect(); return {X: r.left + r.width / 2, Y: r.top + r.height / 2}; })()`)
				if err != nil {
					fatalf(t, "%s: %v", where, err)
				}

				p.mouseTo(where, mid.X, mid.Y)
				p.until(where+": the tooltip shows", after+`.content !== "none"`)
				p.shot("report source tip 390 " + edge + " edge")

				if !p.is(`(function () {
					var el = document.querySelector(` + q(sel) + `), cs = ` + after + `, r = el.getBoundingClientRect(), card = el.closest(".table-wrap"), c = card.getBoundingClientRect();
					var l = r.left + el.clientLeft + parseFloat(cs.left), w = parseFloat(cs.width);
					return w > 0 && cs.transform === "none" && l >= Math.max(0, c.left) && l + w <= Math.min(document.documentElement.clientWidth, c.left + card.clientLeft + card.clientWidth);
				})()`) {
					failf(t, "%s: the tooltip is cut at the side of the card or the screen", where)
				}

				hx, hy := p.point(where, "h1", 0.5, 0.5)
				p.mouseTo(where, hx, hy)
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
