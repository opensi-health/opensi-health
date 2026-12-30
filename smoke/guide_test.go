package smoke

import (
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// "Get started" as a new account meets it, on a computer and on a phone: the
// product with a small card beside it. One press turns an alert on in place,
// the card moves on, a test goes out from it, and it can be made small and
// closed. Nothing that can be pressed or read is under it at the start.
func TestGetStarted(t *testing.T) {
	discover(t)

	if comingSoon {
		t.Skip("the guide needs sign-in; covered in the default mode")
	}

	atBoth(t, func(t *testing.T, p *tab, vp string) {
		phone := vp == "390"
		p.signIn(email("guide" + vp))

		if !p.has("#popular") || !p.has("#guide") || p.has("#weekly-offer") {
			fatalf(t, "at %s a new account's overview is not the popular services with the card", vp)
		}

		if open := p.is(`document.querySelector(".gw-card").offsetParent !== null`); open == phone {
			failf(t, "at %s the card is open: %t", vp, open)
		}

		if under := p.str(`(() => { const c = document.querySelector("#guide").getBoundingClientRect(); return [...document.querySelectorAll("#main .gp button, #main .gx p, #main .gx b")].filter(e => { const r = e.getBoundingClientRect(); return r.width && r.right > c.left && r.left < c.right && r.bottom > c.top && r.top < c.bottom }).map(e => e.textContent.trim()).join(" | ") })()`); !phone && under != "" {
			bug(t, "at %s the card stands over: %s", vp, under)
		}

		p.shot("a new account")

		// Two alerts, one after the other, without a new page.
		for i := 0; i < 2; i++ {
			slug := p.str(`document.querySelector("#popular [data-alert]").closest("li").dataset.slug`)
			p.click("Alert me", `#popular li[data-slug=`+q(slug)+`] button`)
			p.until("the alert is on", `document.querySelector('#popular li[data-slug=`+q(slug)+`] .gp-on') !== null`)
		}

		p.until("the card has the next step", `document.querySelector('.gw-step:not([hidden])').dataset.step === "place"`)

		if phone {
			p.click("open the card", ".gw-bar")
			p.until("the card is open", `document.querySelector(".gw-card").offsetParent !== null`)
		}

		p.shot("the next step")

		if low := p.str(`[...document.querySelectorAll("#guide button, #guide a")].filter(e => e.offsetParent && e.getBoundingClientRect().height < 43.5).map(e => e.textContent.trim().slice(0, 30) || e.ariaLabel).join(" | ")`); phone && low != "" {
			bug(t, "the card at %s: too low to press: %s", vp, low)
		}

		p.see("send a test", p.clickThrough("Send a test", `#guide form[action="/app/start/test"] button`), 200, "Overview")
		p.until("the card has moved on", `document.querySelector('.gw-step:not([hidden])').dataset.step !== "place"`)

		// The overview has a list of their own now: under 1440 px the card is
		// one line there, so that it stands over less of it (guide.css).
		if p.is(`document.querySelector(".gw-card").offsetParent !== null`) {
			failf(t, "at %s the card is open over the alerts", vp)
		}

		p.click("open the card", ".gw-bar")

		// Without services of their own (SITES_PRIVATE off) one step is left
		// now, and there is no other to show.
		if p.num(`document.querySelectorAll(".gw-step").length`) > 1 {
			was := p.str(`document.querySelector('.gw-step:not([hidden])').dataset.step`)
			p.click("show another step", ".gw-later")
			p.until("another step", `document.querySelector('.gw-step:not([hidden])').dataset.step !== `+q(was))
		} else if p.has(".gw-later") {
			failf(t, "at %s one step is left and the card offers another", vp)
		}

		p.click("make it small", ".gw-less button")
		p.until("it is small", `document.querySelector(".gw-card").offsetParent === null`)
		p.goTo("/app")

		if p.is(`document.querySelector(".gw-card").offsetParent !== null`) {
			failf(t, "at %s it did not stay small", vp)
		}

		p.click("open it again", ".gw-bar")
		p.click("close it", ".gw-x button")
		p.until("it is gone", `document.querySelector("#guide") === null`)
		p.goTo("/app/alerts")

		if p.has("#guide") {
			failf(t, "at %s the card is back after it was closed", vp)
		}

		p.see("asked for again", p.goTo("/start"), 200, "Overview")

		if !p.has("#guide") {
			failf(t, "at %s /start does not bring the card back", vp)
		}

		// The button that copies never lies over the command.
		p.goTo("/app/keys")

		if p.is(`[...document.querySelectorAll(".codebox.line")].some(b => { const r = document.createRange(); r.selectNodeContents(b.querySelector("pre")); const c = b.querySelector(".bt").getBoundingClientRect(); return [...r.getClientRects()].some(l => l.right > c.left && l.left < c.right && l.bottom > c.top && l.top < c.bottom) })`) {
			bug(t, "/app/keys at %s: the copy button covers the command", vp)
		}

		p.clean("the guide at " + vp)
	})
}

// With the keyboard alone, and with less motion asked for: Enter turns an
// alert on, what was pressed keeps the focus, Escape is for the phone's card,
// and nothing moves.
func TestGetStartedByKeyboard(t *testing.T) {
	discover(t)

	if comingSoon {
		t.Skip("the guide needs sign-in; covered in the default mode")
	}

	p := open(t)
	p.run("less motion", waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}},
	}))
	p.signIn(email("guidekeys"))

	p.run("focus the first button", waitFor, script(`document.querySelector("#popular [data-alert] button").focus()`))
	p.run("Enter", waitFor, chromedp.KeyEvent(kb.Enter))
	p.until("the alert is on and has the focus", `document.activeElement.matches(".gp-do") && document.activeElement.querySelector(".gp-on") !== null`)

	if moving := p.num(`document.querySelector("#guide").getAnimations({subtree: true}).length + document.querySelector(".gp").getAnimations({subtree: true}).length`); moving != 0 {
		failf(t, "%v things move for somebody who asked for less motion", moving)
	}

	p.clean("the guide by keyboard")
}
