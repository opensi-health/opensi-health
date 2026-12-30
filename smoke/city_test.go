package smoke

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	cdppage "github.com/chromedp/cdproto/page"
)

// TestTheCityWaitsUntilItIsBuilt: the city on the home page is built when the
// browser has a moment. A tab that comes back into view before that must not
// draw it, and the city must stand once it is built.
func TestTheCityWaitsUntilItIsBuilt(t *testing.T) {
	p := open(t)

	// The browser's free moment comes when the test says so.
	p.run("hold the building back", waitFor, command(cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{
		Source: `window.__idle = []; window.requestIdleCallback = function (f) { return window.__idle.push(f); };`,
	}))
	p.goTo("/")

	if !p.has("#city") {
		t.Skip("NOT COVERED: this home page has no city")
	}

	p.run("the tab comes back", waitFor, script(`document.dispatchEvent(new Event("visibilitychange"));`))
	time.Sleep(400 * time.Millisecond) // many frames: it would have drawn by now

	if p.has("#city[data-on], #city[data-off]") {
		failf(t, "/: the city was drawn before it was built")
	}

	p.run("the free moment", waitFor, script(`window.__idle.forEach(function (f) { f(); });`))
	p.until("/: the city stands once it is built", `document.querySelector("#city[data-on], #city[data-off]")`)
	p.clean("/ with a city built late")
}

// TestTheCityHasAFixedNumberOfLogos: the picture shows ten logos on a wide
// screen and five on a narrow one, whatever happens. A service with a problem
// has its logo among them, also one that is not well known, and gives the place
// back when it is over. The host of the site keeps its place. Up to three sponsors' signs stay, one of them on a narrow
// screen.
func TestTheCityHasAFixedNumberOfLogos(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.see("/", p.goTo("/"), 200, "")
		p.until("/: the city is drawn", `document.querySelector("#city[data-on], #city[data-off]")`)

		if !p.has("#city[data-on]") {
			t.Skip("NOT COVERED: this browser can't draw the city")
		}

		// The page's own data with other states, as the live refresh brings it.
		p.run("a way to change what the page says", waitFor, script(`
			window.__was = JSON.parse(document.getElementById("city-data").textContent);
			window.__say = function (bad, sponsors) {
				var l = window.__was.map(function (v) { var w = v.slice(), i = bad.indexOf(w[0]); w[4] = i < 0 ? "ok" : "maj"; w[7] = i + 1; return w; });
				document.getElementById("city-data").textContent = JSON.stringify(l);
				var s = document.getElementById("city-sponsor"); if (s) s.remove();
				if (sponsors) {
					s = document.createElement("script"); s.type = "application/json"; s.id = "city-sponsor";
					s.textContent = JSON.stringify([0, 1, 2].slice(3 - sponsors).map(function (k) { return {n: "Acme " + k, u: "https://acme" + k + ".example", i: "/static/logos/vscode.webp", t: Date.now() / 1000 + 999, k: k}; }));
					document.body.appendChild(s);
				}
				document.dispatchEvent(new Event("htmx:afterSwap"));
			};
			window.__names = function () { return document.querySelector("[data-signed]").textContent.replace(/^.*? over |\.$/g, "").split(/, | and /).filter(Boolean); };
			window.__of = function (slug) { return window.__was.find(function (v) { return v[0] === slug; })[1]; };`))

		seats, places := 10, 3
		if p.num(`document.getElementById("city").getBoundingClientRect().width`) < 900 {
			seats, places = 5, 1
		}

		says := func(what, bad string, sponsors int, want ...string) {
			lit := min(sponsors, places)
			logos := seats - lit

			p.run(what, waitFor, script(`window.__say(`+bad+`, `+strconv.Itoa(sponsors)+`)`))
			p.until("/ at "+vp+", "+what+": the number of logos", `window.__names().length === `+strconv.Itoa(logos))

			// Who hosts the site keeps its place (HOSTED_BY in run.sh).
			for _, slug := range append(want, "zopdev") {
				if !p.is(`window.__names().includes(window.__of("` + slug + `"))`) {
					failf(t, "/ at %s, %s: %s has no logo in the picture", vp, what, slug)
				}
			}

			if got := p.num(`[...document.querySelectorAll(".city-tags *")].filter(e => e.textContent === "Sponsor" && e.style.visibility !== "hidden").length`); int(got) != lit {
				failf(t, "/ at %s, %s: %v sponsors' signs, want %d", vp, what, got, lit)
			}
		}

		if !p.is(`(function(){ var n = document.querySelector("#city .city-note"), b = n.getBoundingClientRect(), f = document.querySelector(".first").getBoundingClientRect(), c = document.querySelector("#city canvas").getBoundingClientRect(); return n.textContent.includes("ZopDev hosts this site") && b.height > 0 && b.left >= 16 && b.right <= innerWidth - 16 && b.bottom <= f.bottom && (innerWidth >= 760 || b.top >= c.bottom); })()`) {
			failf(t, "/ at %s: the host has a building and the page doesn't say why", vp)
		}

		says("all is well", `[]`, 0, "openai", "anthropic")
		says("one that isn't well known is down", `["groq"]`, 0, "groq", "openai", "anthropic")
		says("more are down than there are places", `["groq", "elevenlabs", "replicate", "cohere", "together", "runway", "pinecone", "fireworks", "stability", "deepseek", "cursor", "openai"]`, 1, []string{"groq", "elevenlabs", "replicate", "cohere"}[:min(4, seats-2)]...)
		// The worst has a place though the others have one of their own.
		says("all is well again", `[]`, 0, "openai", "anthropic")
		says("the well-known ones are down and another is worse", `["groq", "openai", "anthropic", "gemini-api"]`, 1, "groq", "openai", "anthropic")
		// One gives its place back to a service that has another by then.
		says("three are down", `["groq", "elevenlabs", "replicate"]`, 0, "groq", "elevenlabs", "replicate")
		says("another takes the first one's place", `["elevenlabs", "replicate", "gemini-api"]`, 0, "elevenlabs", "replicate", "gemini-api")
		says("the last is over", `["elevenlabs", "gemini-api"]`, 0, "elevenlabs", "gemini-api")

		if !p.is(`new Set(window.__names()).size === window.__names().length`) {
			failf(t, "/ at %s: a service is in the picture twice: %v", vp, p.text("[data-signed]"))
		}

		says("three sponsors and a problem", `["groq"]`, 3, "groq", "openai", "anthropic")
		says("it is over", `[]`, 2, "openai", "anthropic")
		says("the sponsors' time is over", `[]`, 0, "openai", "anthropic")
		p.clean("/ with other states at " + vp)
	})
}

// TestNoLogoInTheCityHidesAnother: whichever services have a problem, however
// many sponsors there are, with the visitor's own building or without it, every
// logo is seen whole at every width: from the middle, and from the ends of what
// the camera and the pointer do. Tenstorrent once stood half behind Claude.
func TestNoLogoInTheCityHidesAnother(t *testing.T) {
	need(t)

	if comingSoon {
		t.Skip("covered in the default mode")
	}

	p := open(t)
	p.see("/", p.goTo("/"), 200, "")
	p.until("/: the city is drawn", `document.querySelector("#city[data-on], #city[data-off]")`)

	if !p.has("#city[data-on]") {
		t.Skip("NOT COVERED: this browser can't draw the city")
	}

	p.run("many sets of failing services", waitFor, script(`
		window.__was = JSON.parse(document.getElementById("city-data").textContent);
		window.__hidden = function (sets) {
			var seed = 7, bad = [], faults = [], city = document.getElementById("city"), box = city.getBoundingClientRect(), words = document.querySelector(".first-text").getBoundingClientRect();
			// Beside the words the signs stand between those and the end of the page; under them the picture is as wide as the screen.
			var under = words.bottom <= box.top + 40, left = under ? 0 : words.right - box.left, right = city.clientWidth - (under ? 0 : words.left - box.left);
			function R() { return (seed = seed * 16807 % 2147483647) / 2147483647; }
			function any() { return window.__was[Math.floor(R() * window.__was.length)][0]; }
			function meet(a, b, m) { return Math.min(a[2], b[2]) - Math.max(a[0], b[0]) > m && Math.min(a[3], b[3]) - Math.max(a[1], b[1]) > m; }
			for (var t = 0; t < sets; t++) {
				bad = t === 0 ? [] : t < 5 ? ["tenstorrent", "mistral", "anthropic"].slice(0, t % 3 + 1) : Array.from({length: Math.floor(R() * 13)}, any);
				var l = window.__was.map(function (v) { var w = v.slice(), i = bad.indexOf(w[0]); w[4] = i < 0 ? "ok" : ["maj", "part", "deg"][i % 3]; w[7] = i + 1; return w; });
				document.getElementById("city-data").textContent = JSON.stringify(l);
				document.querySelectorAll("#city-sponsor, [data-smoke-app]").forEach(function (e) { e.remove(); });
				var s = document.createElement("script"); s.type = "application/json"; s.id = "city-sponsor";
				s.textContent = JSON.stringify([0, 1, 2].slice(0, t % 4).map(function (k) { return {n: "Acme " + k, u: "https://acme" + k + ".example", i: "/static/logos/vscode.webp", t: Date.now() / 1000 + 999, k: k}; }));
				document.body.appendChild(s);
				if (t % 8 > 3 && !document.getElementById("watch-url")) { var app = document.createElement("input"); app.id = "watch-url"; app.hidden = true; app.setAttribute("data-smoke-app", ""); document.body.appendChild(app); }
				document.dispatchEvent(new Event("htmx:afterSwap"));
				city.sights().forEach(function (v, i) {
					v.signs.forEach(function (a, n) {
						v.signs.slice(n + 1).forEach(function (b) { if (meet(a.at, b.at, 0)) faults.push(a.s + " and " + b.s + " overlap, view " + i + ", failing: " + bad.join()); });
						v.towers.forEach(function (b) { if (b.s !== a.s && b.at[4] < a.far && meet(a.at, b.at, 3)) faults.push(b.s + "'s building stands before " + a.s + ", view " + i + ", failing: " + bad.join()); });
						if (a.at[0] < left || a.at[1] < 0 || a.at[2] > right + 1 || a.at[3] > city.clientHeight) faults.push(a.s + " is cut off, view " + i + ", failing: " + bad.join());
					});
				});
			}
			return faults;
		};`))

	for _, w := range []int64{1440, 1425, 1366, 1280, 1190, 1024, 900, 768, 390, 320} {
		p.wide(w)
		// The device has one pixel to a point, so the canvas is as wide as its box.
		p.until(fmt.Sprintf("/ at %d: the city is drawn at the new width", w), `(function () { var c = document.getElementById("city"), v = c.querySelector("canvas"); return v.width === Math.round(c.getBoundingClientRect().width) && c.clientWidth <= innerWidth; })()`)

		if n := p.num(`(window.__faults = window.__hidden(40)).length`); n > 0 {
			failf(t, "/ at %dpx: %v faults, the first: %s", w, n, p.str(`window.__faults.slice(0, 4).join("; ")`))
		}
	}

	p.clean("/ at many widths")
}
