package smoke

import (
	"strings"
	"testing"
)

// TestReportAnIssue: from a service's page to the form and back. The page is
// filled in, one box and one button are enough, and the thanks have no
// address that anybody could open.
func TestReportAnIssue(t *testing.T) {
	s := discover(t)
	p := open(t)
	send := `#issue-form button[type="submit"]`

	p.goTo("/status/" + s.slug)
	p.see("footer link Report an issue", p.clickThrough("footer link Report an issue", `nav[aria-label^="Footer"] a[href="/report-an-issue"]`), 200, "Report an issue")

	if got := p.str(`document.querySelector('input[name="page"]:checked')?.value || ""`); got != "/status/"+s.slug {
		failf(t, "/report-an-issue: about %q, want the page they came from", got)
	}

	// Blank: the server gives the form back.
	p.fill("/report-an-issue", "#issue-text", "   ")

	if st := p.clickThrough("/report-an-issue, blank", send); st != 400 || !strings.Contains(p.text("#problem"), "Write a few words") || !p.has(`input[name="page"]:checked`) {
		failf(t, "/report-an-issue, blank: HTTP %d, %q", st, p.text("#problem"))
	}

	p.fill("/report-an-issue", "#issue-text", unique("The status is wrong"))
	p.see("/report-an-issue, sent", p.clickThrough("/report-an-issue, sent", send), 201, "Thank you, we have it")
	p.shot("report an issue: sent")
	p.clickThrough("back to the page", `main a[href="/status/`+s.slug+`"]`)

	if loc := p.location(); loc != "/status/"+s.slug {
		failf(t, "after a report: landed on %s", loc)
	}

	p.goTo("/report-an-issue?sent=other")

	if p.h1() != "Report an issue" {
		failf(t, "/report-an-issue?sent=other says %q to somebody who sent nothing", p.h1())
	}

	p.clean("/report-an-issue", "HTTP 400")
}

// TestTalkToUs: from the pages where somebody may be stuck to a person, with
// the choice and the page filled in.
func TestTalkToUs(t *testing.T) {
	p := open(t)
	send := `#issue-form button[type="submit"]`
	picked := `document.querySelector('input[name="about"]:checked')?.value + " " + (document.querySelector('input[name="page"]:checked')?.value || "")`

	for _, from := range []struct{ page, link, want string }{
		{"/pricing", `main a[href="/contact?about=custom"]`, "custom /pricing"},
		{"/signin", `main a[href="/contact?about=signin"]`, "wrong /signin"},
		{"/no-such-page", `main a[href="/contact?about=wrong"]`, "wrong /no-such-page"},
		{"/about", `nav[aria-label^="Footer"] a[href="/contact"]`, "question /about"},
	} {
		p.goTo(from.page)
		p.see(from.page+": Talk to us", p.clickThrough(from.page+": Talk to us", from.link), 200, "Talk to us")

		if got := p.str(picked); got != from.want {
			failf(t, "from %s the form says %q, want %q", from.page, got, from.want)
		}
	}

	// The hint is that of the choice.
	p.click("A custom setup", `.pick label:has([value="custom"])`)

	if got := p.str(`[...document.querySelectorAll("[data-topic]")].filter(e => e.offsetHeight).map(e => e.dataset.topic).join(" ")`); got != "custom" {
		failf(t, "/contact: the hints that show are %q, want the one for a custom setup", got)
	}

	p.fill("/contact", "#issue-text", unique("Forty people"))
	p.fill("/contact", "#issue-email", "nobody@nowhere")

	if st := p.clickThrough("/contact, a wrong address", send); st != 400 || p.str(picked) != "custom /about" {
		failf(t, "/contact, a wrong address: HTTP %d, %q is picked", st, p.str(picked))
	}

	p.fill("/contact", "#issue-email", "ann@example.test")
	p.see("/contact, sent", p.clickThrough("/contact, sent", send), 201, "Thank you, we have it")

	if got := p.text("#sent"); !strings.Contains(got, "The answer comes by email to ann@example.test.") {
		failf(t, "/contact, sent: %q", got)
	}

	p.shot("talk to us: sent")
	p.clean("/contact", "HTTP 400", "HTTP 404")
}
