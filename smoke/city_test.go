package smoke

import (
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
// back when it is over. A sponsor's sign stays.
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
			window.__say = function (bad, sponsor) {
				var l = window.__was.map(function (v) { var w = v.slice(), i = bad.indexOf(w[0]); w[4] = i < 0 ? "ok" : "maj"; w[7] = i + 1; return w; });
				document.getElementById("city-data").textContent = JSON.stringify(l);
				var s = document.getElementById("city-sponsor"); if (s) s.remove();
				if (sponsor) {
					s = document.createElement("script"); s.type = "application/json"; s.id = "city-sponsor";
					s.textContent = JSON.stringify({n: "Acme", u: "https://acme.example", i: "/static/logos/vscode.webp", t: Date.now() / 1000 + 999});
					document.body.appendChild(s);
				}
				document.dispatchEvent(new Event("htmx:afterSwap"));
			};
			window.__names = function () { return document.querySelector("[data-signed]").textContent.replace(/^.*? over |\.$/g, "").split(/, | and /).filter(Boolean); };
			window.__of = function (slug) { return window.__was.find(function (v) { return v[0] === slug; })[1]; };`))

		seats := 10
		if p.num(`document.getElementById("city").getBoundingClientRect().width`) < 900 {
			seats = 5
		}

		says := func(what, bad, sponsor string, logos int, want ...string) {
			p.run(what, waitFor, script(`window.__say(`+bad+`, `+sponsor+`)`))
			p.until("/ at "+vp+", "+what+": the number of logos", `window.__names().length === `+strconv.Itoa(logos))

			for _, slug := range want {
				if !p.is(`window.__names().includes(window.__of("` + slug + `"))`) {
					failf(t, "/ at %s, %s: %s has no logo in the picture", vp, what, slug)
				}
			}

			if got := p.is(`[...document.querySelectorAll(".city-tags *")].some(e => e.textContent === "Sponsor" && e.style.visibility !== "hidden")`); got != (sponsor == "true") {
				failf(t, "/ at %s, %s: a sponsor's sign is there: %v", vp, what, got)
			}
		}

		says("all is well", `[]`, "false", seats, "openai", "anthropic")
		says("one that isn't well known is down", `["groq"]`, "false", seats, "groq", "openai", "anthropic")
		says("more are down than there are places", `["groq", "elevenlabs", "replicate", "cohere", "together", "runway", "pinecone", "fireworks", "stability", "deepseek", "cursor", "openai"]`, "true", seats-1, "groq", "elevenlabs", "replicate", "cohere")
		// One gives its place back to a service that has another by then.
		says("three are down", `["groq", "elevenlabs", "replicate"]`, "false", seats, "groq", "elevenlabs", "replicate")
		says("another takes the first one's place", `["elevenlabs", "replicate", "gemini-api"]`, "false", seats, "elevenlabs", "replicate", "gemini-api")
		says("the last is over", `["elevenlabs", "gemini-api"]`, "false", seats, "elevenlabs", "gemini-api")

		if !p.is(`new Set(window.__names()).size === window.__names().length`) {
			failf(t, "/ at %s: a service is in the picture twice: %v", vp, p.text("[data-signed]"))
		}

		says("it is over", `[]`, "true", seats-1, "openai", "anthropic")
		says("the sponsor's time is over", `[]`, "false", seats, "openai", "anthropic")
		p.clean("/ with other states at " + vp)
	})
}
