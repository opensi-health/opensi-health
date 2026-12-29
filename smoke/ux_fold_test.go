package smoke

import (
	"fmt"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// at opens a path in a window of this width.
func (p *tab) atWidth(w int64, path string) {
	p.t.Helper()

	p.run("resize", waitFor, command(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: w, Height: 900, DeviceScaleFactor: 1}))
	p.see(path, p.goTo(path), 200, "")
}

// A list that is cut to its first rows never cuts what has a problem or no
// reading: the list of what is down is whole, and so such a tile is shown.
func TestUXCutListsKeepWhatIsNotWell(t *testing.T) {
	need(t)

	p := open(t)

	for _, w := range []int64{390, 1440} {
		p.atWidth(w, "/tools")

		// The fixtures have nothing like twenty services down: the rows are made.
		if got := p.str(`(function(){ var dir = document.querySelector(".dir #live"), tile = dir.querySelector(".svc-tiles.view > li");
			var old = document.getElementById("down-now"); if (old) old.remove();
			var s = document.createElement("section"); s.id = "down-now"; s.className = "group";
			s.innerHTML = '<h2>With a problem now</h2><ul class="rows lined view"></ul>';
			for (var i = 0; i < 20; i++) s.lastElementChild.appendChild(tile.cloneNode(true));
			dir.prepend(s);
			return String([...s.querySelectorAll("li")].filter(e => e.getClientRects().length).length); })()`); got != "20" {
			failf(t, "/tools at %d: %s of 20 rows with a problem are shown", w, got)
		}

		for _, sign := range []string{"maj", "none"} {
			if !p.is(fmt.Sprintf(`(function(){ var u = [...document.querySelectorAll(".dir .svc-tiles.view")].find(u => u.children.length > 13);
				var li = u.lastElementChild; li.querySelector("svg.g").setAttribute("class", "g %s"); return li.getClientRects().length > 0; })()`, sign)) {
				failf(t, "/tools at %d: a tile marked %s is cut from its list", w, sign)
			}
		}
	}

	p.atWidth(390, "/")

	if !p.is(`(function(){ var li = document.querySelector(".home-services .wall-of > li:nth-child(12)"); li.querySelector("svg.g").setAttribute("class", "g none"); return li.getClientRects().length > 0; })()`) {
		failf(t, "/: a tile with no reading is cut from the list on a phone")
	}
}

// "Show all" is gone once it is pressed. By keyboard, the reader lands on the
// first row it brought.
func TestUXShowAllByKeyboard(t *testing.T) {
	need(t)

	p := open(t)
	p.atWidth(1440, "/tools")

	p.run("focus the button", waitFor, script(`window.__box = [...document.querySelectorAll(".dir .group")].find(g => g.querySelector(".all input") && g.querySelectorAll(".view > li").length > 13); window.__box.querySelector(".all input").focus()`))
	p.run("press space", waitFor, chromedp.KeyEvent(" "))
	p.until("the focus on the first new row", `window.__box.querySelector(".view > li:nth-child(13)").contains(document.activeElement)`)
}

// Small things of the phone's layout.
func TestUXPhonePages(t *testing.T) {
	need(t)

	p := open(t)
	// The words over the app buttons say what a press does, and the buttons
	// keep to one line under them.
	for _, w := range []int64{320, 390} {
		p.atWidth(w, "/")

		if !p.is(`(function(){ var r = document.querySelector(".ai-row"), l = r.querySelector("p"), a = [...r.querySelectorAll(".ai")].filter(e => e.getClientRects().length);
			return l.getClientRects().length && l.textContent.trim() === "Add to" && l.getBoundingClientRect().bottom <= a[0].getBoundingClientRect().top &&
				a.every(e => e.getBoundingClientRect().top === a[0].getBoundingClientRect().top && e.scrollWidth <= e.clientWidth); })()`) {
			failf(t, `/ at %d: "Add to" is not over the app buttons, or they do not fit one line`, w)
		}
	}

	for _, w := range []int64{320, 1440} {
		p.atWidth(w, "/latency/openai")

		if !p.is(`[...document.querySelectorAll(".one-head p span")].some(e => e.textContent.trim() === "From our own real calls." && e.getBoundingClientRect().width > 50)`) {
			failf(t, "/latency/openai at %d: whose calls these are is not seen", w)
		}
	}

	p.atWidth(320, "/incidents")

	if !p.is(`(function(){ var s = document.querySelector("#narrow > summary"), g = document.createRange(); g.selectNodeContents(s.firstChild);
		return s.querySelector("svg").getBoundingClientRect().top < g.getBoundingClientRect().bottom; })()`) {
		failf(t, "/incidents: the arrow of the filter button is on a line of its own")
	}

	p.atWidth(390, "/tools")

	if got := p.num(`(function(){ var a = [...document.querySelectorAll(".foot-cols a")].reduce((m, e) => Math.max(m, e.getBoundingClientRect().bottom), 0);
		return document.querySelector(".foot .asked").getBoundingClientRect().top - a; })()`); got < 12 {
		failf(t, "/tools: the last links of the foot are %vpx over the dividing line", got)
	}

	if got := p.num(`document.querySelector(".dir .group h2").getBoundingClientRect().top - document.querySelector(".dir .count-line").getBoundingClientRect().bottom`); got < 24 {
		failf(t, "/tools: the first heading is %vpx under the line of the count", got)
	}
}
