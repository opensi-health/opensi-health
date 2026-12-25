package smoke

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
)

// problemPages runs f on the calendar of problem days and on "down, a limit,
// or you": a desktop and a phone, each on a light and a dark device.
func problemPages(t *testing.T, f func(t *testing.T, p *tab, at string, phone bool)) {
	t.Helper()

	for _, w := range []int64{1440, 390} {
		for _, theme := range []string{"light", "dark"} {
			at := fmt.Sprintf("%dpx, %s", w, theme)

			t.Run(at, func(t *testing.T) {
				size := tabOption(func(c *tabConfig) { c.width, c.height = 1440, 900 })
				if w == 390 {
					size = phone()
				}

				p := open(t, size)
				p.run("the device's theme", waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
					Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: theme}},
				}))
				p.allowClipboard()
				f(t, p, at, w == 390)
			})
		}
	}
}

// fitsAndPresses checks that nothing sticks out sideways and, on a phone, that
// everything to press in the page's own content is tall enough for a finger.
func fitsAndPresses(t *testing.T, p *tab, where string, phone bool) {
	t.Helper()

	if over := p.overflow(); over > 0 {
		failf(t, "%s: the page scrolls sideways by %vpx", where, over)
	}

	if !phone {
		return
	}

	if small := p.str(`[...document.querySelectorAll("#main button, #main select, #main summary, #main .pd-grid > a, #main .pd-picks label")]
		.filter(e => e.offsetParent && e.getBoundingClientRect().height < 44)
		.slice(0, 5).map(e => e.outerHTML.slice(0, 80) + " is " + Math.round(e.getBoundingClientRect().height) + "px").join("; ")`); small != "" {
		failf(t, "%s: too small for a finger: %s", where, small)
	}
}

func TestProblemDays(t *testing.T) {
	problemPages(t, func(t *testing.T, p *tab, at string, phone bool) {
		const path = "/problem-days"

		where := path + " at " + at
		p.see(where, p.goTo(path), 200, "")
		fitsAndPresses(t, p, where, phone)
		p.page("problem days " + at)

		whole := p.h1()
		if !strings.HasPrefix(whole, "Claude or OpenAI had a problem notice open on ") {
			fatalf(t, "%s: the heading is %q", where, whole)
		}

		// --- a phone shows the year as strips, and one month under them ---
		shown := `[...document.querySelectorAll(".pd-month")].filter(m => m.offsetParent).map(m => m.querySelector("h2").textContent).join()`

		if phone {
			if got := p.str(shown); got != "December" {
				failf(t, "%s: the months shown are %q, want December", where, got)
			}

			p.click("the strip of March", `#pd-months button[aria-label="March"]`)
			p.until(where+": March opens", shown+` === "March"`)
			p.shot("problem days, March " + at)
			fitsAndPresses(t, p, where+", March", phone)
		} else if n := p.num(`[...document.querySelectorAll(".pd-month")].filter(m => m.offsetParent).length`); n != 12 {
			failf(t, "%s: %v months are shown, want 12", where, n)
		}

		// --- a day: opened, closed with its button, and with Escape ---
		p.click("17 March", `.pd-grid > a[href="#d0317"]`)
		p.until(where+": the day opens", `!document.querySelector("#pd-day").hidden && document.querySelector("#pd-day h3").textContent.includes("17 March")`)
		p.shot("problem days, a day " + at)

		if !p.is(`(function () { var d = document.querySelector("#pd-day").getBoundingClientRect(), b = document.querySelector("nav.bar").getBoundingClientRect();
			return d.top >= 0 && d.bottom <= (b.height ? b.top : innerHeight); })()`) {
			failf(t, "%s: the open day is not wholly on the screen, or lies under the bar", where)
		}

		if n := p.num(`document.querySelectorAll('#pd-day a[href^="https://status."]').length`); n < 1 {
			failf(t, "%s: the open day links to no notice", where)
		}

		p.click("Close this day", `[data-pd="close"]`)
		p.until(where+": the day closes", `document.querySelector("#pd-day").hidden && document.activeElement.getAttribute("href") === "#d0317"`)

		// --- one company, then both ---
		p.click("OpenAI off", `.pd-picks label:has(input[value="openai"])`)
		p.until(where+": Claude alone", `document.querySelector("h1").textContent.startsWith("Claude had a problem notice open on ") && !document.querySelector(".pd-grid > .pd-both") && document.querySelector('.pd-picks input[value="claude"]').disabled`)

		// --- the link holds the choice ---
		p.click("Copy a link", `[data-pd="copy"]`)
		p.until(where+": copied", `document.querySelector("#pd-done").textContent === "Copied."`)
		p.goTo(path + "?show=claude")

		if h := p.h1(); !strings.HasPrefix(h, "Claude had ") {
			failf(t, "%s?show=claude: the heading is %q", where, h)
		}

		p.click("OpenAI on", `.pd-picks label:has(input[value="openai"])`)
		p.until(where+": both again", `document.querySelector("h1").textContent === `+q(whole))

		// --- the picture ---
		p.click("Make a picture", `[data-pd="picture"]`)
		p.until(where+": the picture is there", `(function () { var i = document.querySelector("#pd-picture img"); return i && i.complete && i.naturalWidth === 1200 && i.naturalHeight === 630; })()`)

		if got := p.str(`document.querySelector("#pd-picture a").download`); got != "problem-days-2026.png" {
			failf(t, "%s: the picture saves as %q", where, got)
		}

		p.shot("problem days, the picture " + at)
		fitsAndPresses(t, p, where+", with the picture", phone)

		// --- every fold opens ---
		p.run("open every fold", waitFor, script(`document.querySelectorAll("#main details:not([open]) > summary").forEach(s => s.click())`))
		p.until(where+": the folds open", `!document.querySelector("#main details:not([open])")`)
		fitsAndPresses(t, p, where+", all open", phone)
		p.clean(where)
	})
}

// Without scripts every month, day and notice is still there.
func TestProblemDaysWithoutScripts(t *testing.T) {
	p := open(t, phone(), noScript())
	p.goTo("/problem-days")
	p.page("problem days without scripts")

	body := get(t, "/problem-days").Body
	for _, want := range []string{`href="#d0317"`, `id="d0317"`, "Every notice, day by day"} {
		if !strings.Contains(body, want) {
			failf(t, "/problem-days without scripts lacks %q", want)
		}
	}
}

func TestDownOrMe(t *testing.T) {
	problemPages(t, func(t *testing.T, p *tab, at string, phone bool) {
		const path = "/down-or-me"

		where := path + " at " + at
		p.see(where, p.goTo(path), 200, "Is it down, a limit, or you?")
		fitsAndPresses(t, p, where, phone)
		p.page("down or me " + at)

		p.requests() // from here on, none

		answer := `document.querySelector("#dm-answer").textContent`

		for _, c := range []struct{ company, text, want string }{
			{"", "API Error: Repeated 529 Overloaded errors", "Likely their side"},
			{"", "You've hit your weekly limit", "Likely a limit on your account"},
			{"claude", "401 invalid x-api-key", "Likely something on your side"},
			{"", "google.api_core.exceptions.ResourceExhausted: 429 RESOURCE_EXHAUSTED", "We don’t cover Gemini yet"},
			{"", "the printer is on fire", "We don’t know this message"},
		} {
			p.pick("the company", "#dm-company", c.company)
			p.fill("the message", "#dm-text", c.text)
			p.click("Read the message", "#dm-go")
			p.until(where+": the answer to "+c.text, answer+`.includes(`+q(c.want)+`)`)
			fitsAndPresses(t, p, where+", answered", phone)
		}

		p.fill("the message", "#dm-text", "API Error: Repeated 529 Overloaded errors")
		p.click("Read the message", "#dm-go")
		p.shot("down or me, answered " + at)

		// --- a key is taken out, and said so ---
		// Set by script: the page takes the key out at once, so the field never
		// holds what fill looks for.
		p.run("a key", waitFor, script(`(function(){ var e = document.querySelector("#dm-text"); e.value = "401 with sk-ant-" + "x".repeat(24); e.dispatchEvent(new Event("input", {bubbles: true})); })()`))
		p.click("Read the message", "#dm-go")
		p.until(where+": the key is out", `!document.querySelector("#dm-text").value.includes("sk-ant") && !document.querySelector("#dm-took").hidden`)

		if made := p.requests(); len(made) > 0 {
			failf(t, "%s: reading messages made %d requests, the first to %s", where, len(made), made[0].URL)
		}

		p.run("open every message", waitFor, script(`document.querySelectorAll("#dm-list details:not([open]) > summary").forEach(s => s.click())`))
		p.until(where+": every message opens", `!document.querySelector("#dm-list details:not([open])")`)
		fitsAndPresses(t, p, where+", all open", phone)
		p.clean(where)
	})
}
