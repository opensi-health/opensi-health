package smoke

import (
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
