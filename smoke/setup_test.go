package smoke

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// TestSetUpAlertsWithoutAnAccount presses its way through the setup page as a
// visitor does, up to the address: no webhook is stored in this run, so what
// is pasted is refused. Every step is measured and photographed in both
// themes, on a phone and on a laptop.
func TestSetUpAlertsWithoutAnAccount(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		look := func(step string) {
			t.Helper()

			for _, theme := range []string{"dark", "light"} {
				p.scheme(theme)
				p.page("setup " + vp + " " + theme + ", " + step)
			}

			if over := p.overflow(); over > 0 {
				bug(t, "/alerts at %s, %s: the page scrolls sideways by %vpx", vp, step, over)
			}

			// What a finger presses is at least 44 px high.
			if low := p.str(`[...document.querySelectorAll("main button, main .place, main .pick .tab, main .btn, main .btn2")].filter(e => e.offsetParent && e.getBoundingClientRect().height < 43.5).map(e => e.textContent.trim().slice(0, 30)).join(" | ")`); vp == "390" && low != "" {
				bug(t, "/alerts at %s, %s: too low to press: %s", vp, step, low)
			}
		}

		picked := func() float64 {
			return p.num(`document.querySelectorAll('#picks input[name="service"]:checked').length`)
		}

		p.see("/alerts", p.goTo("/alerts"), 200, "Set up alerts")
		look("nothing picked")
		p.clean("/alerts at " + vp)

		if n := picked(); n != 0 {
			failf(t, "/alerts at %s: %v services are ticked before anyone chose", vp, n)
		}

		// A place pressed with nothing ticked says what is missing.
		const webhook = `.places button[value="webhook"]`

		p.see("/alerts, Webhook with nothing ticked", p.clickThrough("Webhook with nothing ticked", webhook), 400, "Set up alerts")

		if a := p.alert(); !strings.Contains(a, "Pick at least one service first") {
			failf(t, "/alerts at %s with nothing ticked: says %q", vp, a)
		}

		p.clean("nothing ticked", "HTTP 400", "status of 400")

		// Ticking one answers that, and the message goes.
		p.run("tick a service after the complaint", waitFor, script(`document.querySelector('#picks .pick label').click()`))

		if !p.is(`document.querySelector('#connect-error').hidden`) {
			failf(t, "/alerts at %s with one ticked: still asks for one", vp)
		}

		// Three are free; the fourth waits.
		p.goTo("/alerts")

		for n := range 3 {
			p.run("tick a service", waitFor, script(`document.querySelectorAll('#picks .pick label')[`+string(rune('0'+n))+`].click()`))
		}

		if n := picked(); n != 3 {
			fatalf(t, "/alerts at %s: %v services are ticked after three presses", vp, n)
		}

		if !p.is(`[...document.querySelectorAll('#picks input[name="service"]:not(:checked)')].every(i => i.disabled)`) {
			failf(t, "/alerts at %s: a fourth service can be ticked", vp)
		}

		look("three picked")

		// The finder in "More services" narrows the list.
		p.run("open More services", waitFor, script(`document.querySelector("#picks details").open = true`))
		p.run("find a service", waitFor, chromedp.WaitVisible(chromedp.CSS("#pick-find")), chromedp.SendKeys(chromedp.CSS("#pick-find"), "whisper-no-such-name"))
		p.until("/alerts: the finder hides what does not fit", `[...document.querySelectorAll("#pick-rest label")].every(l => l.offsetParent === null || l.querySelector("input").checked)`)

		// On to the address, and back with the picks kept.
		p.see("/alerts, Webhook", p.clickThrough("Webhook", webhook), 200, "Paste the webhook address")
		look("paste")
		p.see("/alerts, Back", p.clickThrough("Back", `main a.btn3[href^="/alerts"]`), 200, "Set up alerts")

		if n := picked(); n != 3 {
			failf(t, "/alerts at %s: %v of the three picks are left after Back", vp, n)
		}

		// A refused address keeps the page and says why.
		p.clickThrough("Webhook", webhook)
		p.fill("paste", "#hook-url", "https://127.0.0.1/hook")
		p.see("/alerts, a refused address", p.clickThrough("Connect and send a test", `main form button[type="submit"]`), 400, "Paste the webhook address")

		if a := p.alert(); !strings.Contains(a, "not on the public internet") {
			failf(t, "/alerts at %s, a refused address: says %q", vp, a)
		}

		look("refused address")
		p.clean("a refused address", "HTTP 400", "status of 400")

		// Email goes on to signing in; a dead link says so.
		p.goTo("/alerts?service=" + discover(t).slug)

		if n := picked(); n != 1 {
			failf(t, "/alerts at %s: the service in the address is not ticked", vp)
		}

		if st := p.clickThrough("Email", `.places button[value="email"]`); st != 200 || !strings.HasPrefix(p.location(), "/signin") {
			failf(t, "/alerts at %s, Email: HTTP %d at %s, want /signin", vp, st, p.location())
		}

		p.clean("Email")
		p.see("a dead link", p.goTo("/alerts/manage?token=none"), 404, "This link no longer works")
		look("dead link")
		p.clean("a dead link", "HTTP 404", "status of 404")
	})
}
