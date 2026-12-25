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
