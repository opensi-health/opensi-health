package smoke

import (
	"fmt"
	"strings"
	"testing"
)

// TestGiveProToTheWaitlist: tick people on the waitlist for Pro at both widths,
// all of them and not only the rows shown, and read the question. The wide one
// gives it to two of them.
func TestGiveProToTheWaitlist(t *testing.T) {
	if adminEmail == "" {
		t.Skip("SMOKE_ADMIN_EMAIL is not set; run.sh sets it to the server's ADMIN_EMAILS")
	}

	tag := unique("many")
	values := make([]string, 0, 60)

	for i := range 60 {
		values = append(values, fmt.Sprintf(`('%s-%02d@example.test', 'plan_pro', '/pricing', 1, UTC_TIMESTAMP(3))`, tag, i))
	}

	smokeSQL(t, `INSERT INTO waitlist (email, feature, source, news_ok, created_at) VALUES `+strings.Join(values, ", "))

	// The wide one comes last: who has been given Pro has no box to tick.
	for _, name := range []string{"390", "1280"} {
		t.Run(name, func(t *testing.T) {
			var opts []tabOption
			if name == "390" {
				opts = append(opts, phone())
			}

			p := open(t, opts...)
			p.signIn("many" + name + "-" + adminEmail)
			p.goTo("/admin/waitlist?feature=plan_pro")

			total := p.str(`document.querySelector("#bulk-form").getAttribute("data-total")`)
			row := func(n int) string { return fmt.Sprintf(`#wl-plan_pro .op:nth-child(%d) label`, n) }
			said := func(what, want string) {
				t.Helper()

				if got := p.text("#bulk-count"); got != want {
					failf(t, "%s: the bar says %q, want %q", what, got, want)
				}
			}

			if !p.is(`document.querySelector("#bulk-form").offsetParent === null`) {
				failf(t, "the bar shows before anybody is ticked")
			}

			p.click("select all", `#bulk-page`)
			said("select all", "All "+total+" selected")

			// The bar is in sight wherever the list stands, above a phone's menu.
			if !p.is(`(() => { const r = document.querySelector("#bulk-form").getBoundingClientRect(), b = document.querySelector(".bbar"), m = b && b.getBoundingClientRect(); return r.top >= 0 && r.bottom <= (m && m.height ? m.top : innerHeight) + 1; })()`) {
				failf(t, "the bar is not in sight after a tick")
			}

			p.shot("waitlist, all selected")
			p.click("untick one", row(1))
			said("untick one", "49 selected")
			p.click("select none", `#bulk-page`)
			p.click("select none", `#bulk-page`)

			p.click("tick one", row(1))
			p.click("tick another", row(2))
			said("tick two", "2 selected")

			if w := p.overflow(); w > 0 {
				failf(t, "/admin/waitlist is %v px wider than the screen", w)
			}

			p.clickThrough("Give Pro free", `#bulk-form .bulk-acts > button.bt-p`)
			p.shot("give Pro to two, the question")

			if got := p.text("h1"); got != "Give Pro free to 2 people?" {
				fatalf(t, "the question is %q", got)
			}

			if !strings.Contains(p.text("#who"), tag+"-59@example.test") || strings.Contains(p.text("#who"), tag+"-57@") {
				failf(t, "the question is about %q", p.text("#who"))
			}

			if w := p.overflow(); w > 0 {
				failf(t, "the question is %v px wider than the screen", w)
			}

			if p.has("#fp-words") {
				p.fill("words", "#fp-words", "Thank you for waiting.")
				p.clickThrough("Update the email", `#many button[value="many-look"]`)

				if !p.is(`document.querySelector("iframe[data-fit]").contentDocument.body.textContent.includes("Thank you for waiting.")`) {
					failf(t, "the words are not in the email that is shown")
				}
			}

			if name == "1280" {
				p.submit("Give Pro", `#many button[value="many-give"]`, 200)

				if !strings.Contains(p.body(), "Pro is given to 2 people.") || !strings.Contains(p.text("#open"), tag+"-59@example.test") {
					failf(t, "after the press: at %s", p.location())
				}

				p.shot("free Pro, given to two")
			}

			p.clean("give Pro to the waitlist")
		})
	}
}
