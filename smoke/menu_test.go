package smoke

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// menuRows checks a signed-in page's "More" menu, in the header from 760px and
// in the bottom bar on a phone, in both themes: Sign out is a button and the
// other rows are links, and they must look alike. want names the rows
// that must be there. The tab must be signed in; it is left at desktop width.
func menuRows(t *testing.T, p *tab, who string, want ...string) {
	t.Helper()

	// Every row's text start, height and look, "name|x|height|look" a line.
	// The row of the page itself is bold on purpose; "/" is in no menu.
	const rows = `[...document.querySelectorAll(%q)].filter(e => e.offsetParent).map(e => {
		const r = document.createRange(); r.selectNodeContents(e);
		const b = e.getBoundingClientRect(), s = getComputedStyle(e);
		return [e.innerText.trim(), Math.round(r.getBoundingClientRect().left * 10) / 10, [Math.round(b.left), Math.round(b.width), Math.round(b.height),
			s.color, s.backgroundColor, s.borderTopWidth, s.borderRadius, s.fontFamily, s.fontSize, s.fontWeight, s.cursor].join(" ")].join("|");
	}).join("\n")`

	for _, v := range []struct {
		width int64
		menu  string
	}{{1440, "header .menu"}, {1280, "header .menu"}, {1024, "header .menu"}, {800, "header .menu"}, {390, "nav.bar .menu"}, {320, "nav.bar .menu"}} {
		for _, theme := range []string{"light", "dark"} {
			where := fmt.Sprintf("the More menu of %s at %dpx, %s", who, v.width, theme)

			resize(p, v.width)
			p.run("theme", waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: theme}},
			}))
			p.goTo("/")
			p.click(where, strings.TrimSuffix(v.menu, ".menu")+"details.more summary")

			got := strings.Split(p.str(fmt.Sprintf(rows, v.menu+" :is(a, button)")), "\n")
			first, names := strings.SplitN(got[0], "|", 2), []string{}

			for _, line := range got {
				row := strings.SplitN(line, "|", 2)
				names = append(names, row[0])

				if len(row) != 2 || len(first) != 2 || row[1] != first[1] {
					failf(t, "%s: the rows differ (text start | box left, width, height, look):\n%s", where, strings.Join(got, "\n"))

					break
				}
			}

			for _, name := range want {
				if !strings.Contains("|"+strings.Join(names, "|")+"|", "|"+name+"|") {
					failf(t, "%s: no row %q among %q", where, name, names)
				}
			}

			// In the header the rows start where the word "More" does.
			if v.width >= 760 {
				const start = `(e => { const r = document.createRange(); r.selectNodeContents(e); return r.getBoundingClientRect().left; })(document.querySelector(%q))`

				word, row := p.num(fmt.Sprintf(start, "header .more > summary")), p.num(fmt.Sprintf(start, `header .menu form button`))
				if d := row - word; d > 0.5 || d < -0.5 {
					failf(t, "%s: the rows start %.1fpx from where the word More does", where, d)
				}
			}

			// A row looks the same under the pointer and with the keyboard on it.
			looks := map[string]bool{}

			for _, name := range want {
				sel := v.menu + ` form button`
				if name != "Sign out" {
					sel = v.menu + ` a[href="/admin"]`
				}

				x, y := p.point(where, sel, 0.5, 0.5)
				p.mouseTo(where, x, y)
				p.run("focus", waitFor, chromedp.Focus(chromedp.CSS(sel)))
				looks[p.str(fmt.Sprintf(`(s => [s.color, s.backgroundColor, s.outline, s.outlineOffset, s.borderRadius].join(" "))(getComputedStyle(document.querySelector(%q)))`, sel))] = true
			}

			if len(looks) != 1 {
				failf(t, "%s: hovered and focused, the rows differ: %v", where, looks)
			}

			// The whole menu is on the screen.
			if !p.is(fmt.Sprintf(`(b => b.left >= 0 && b.top >= 0 && b.right <= innerWidth && b.bottom <= innerHeight)(document.querySelector(%q).getBoundingClientRect())`, v.menu)) {
				failf(t, "%s: a part of it is off the screen", where)
			}

			if over := p.overflow(); over > 0 {
				failf(t, "%s: the page scrolls sideways by %vpx", where, over)
			}

			p.shot(where)
		}
	}

	p.run("theme", waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{}))
	resize(p, 1280)
}

// TestTalkToUsIsOnTheScreen: signed out, "Talk to us" can be reached from the
// menu at every width, and the top row that holds the menu stays one line with
// its search box whole.
func TestTalkToUsIsOnTheScreen(t *testing.T) {
	p := open(t)

	const seen = `[...document.querySelectorAll(%q)].some(e => { const b = e.getBoundingClientRect();
		return e.checkVisibility() && b.width > 0 && b.left >= 0 && b.right <= innerWidth && b.top >= 0 && b.bottom <= innerHeight; })`

	for _, width := range []int64{1440, 1366, 1280, 1240, 1024, 390} {
		where := fmt.Sprintf("Talk to us at %dpx", width)
		top := "header.top"

		if width < 760 {
			top = "nav.bar"
		}

		resize(p, width)
		p.goTo("/about")

		link := top + ` a[href="/contact"]`
		if !p.is(fmt.Sprintf(seen, link)) {
			p.click(where, top+" details.more summary")
		}

		if !p.is(fmt.Sprintf(seen, link)) {
			failf(t, "%s: not on the screen, in the row or under More", where)
		}

		p.shot(where)

		if width < 1240 {
			continue
		}

		// The row is at its longest with SITES_PUBLIC on: where it is off, the
		// link it adds is put there as the server would.
		p.str(`(document.querySelector('header.top nav > a[href="/add"]') || document.querySelector("header.top details.more")
			.insertAdjacentHTML("beforebegin", '<a class="opt" href="/add">Add your app</a>'), "")`)

		// One line, nothing pushed out of it, and the words of the search box whole.
		if !p.is(`(row => [...row.children].every(c => c.offsetHeight <= row.offsetHeight && c.getBoundingClientRect().right <= row.getBoundingClientRect().right + .5)
			&& [...row.querySelectorAll("nav > a, nav > details > summary")].filter(e => e.offsetHeight).every((e, _, all) => e.getBoundingClientRect().top === all[0].getBoundingClientRect().top))(document.querySelector("header.top > div"))`) {
			failf(t, "%s: the top row wraps or runs over", where)
		}

		if short := p.num(`(i => { const s = getComputedStyle(i), c = document.createElement("canvas").getContext("2d"); c.font = s.font;
			return i.getBoundingClientRect().width - 2 - parseFloat(s.paddingLeft) - parseFloat(s.paddingRight) - c.measureText(i.placeholder).width; })(document.querySelector("header.top input"))`); short < 0 {
			failf(t, "%s: the words of the search box are cut by %.0fpx", where, -short)
		}
	}
}
