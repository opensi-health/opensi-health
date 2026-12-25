package smoke

import (
	"strings"
	"testing"
)

// The way of somebody who runs a service: from its page to the code they are
// asked to put on their domain, and a check that finds nothing there yet. The
// services of this run are real ones, so nobody here can prove a domain.
func TestAnOwnerFindsTheWayToAClaim(t *testing.T) {
	need(t)

	p := open(t)

	p.goTo("/status/openai")
	p.clickThrough("the link on the service's page", "#owner a")

	if got := p.location(); got != "/status/openai/owner" || p.h1() != "Is OpenAI your service?" {
		failf(t, "the link leads to %s, %q", got, p.h1())
	}

	if o := p.overflow(); o > 0 {
		failf(t, "the page is %v px too wide", o)
	}

	p.shot("owner page signed out")

	p.signIn(email("owner"))
	p.goTo("/status/openai/owner")

	code := p.text(".snip code")
	if !strings.HasPrefix(code, "opensi-verify=") {
		failf(t, "the code is %q", code)
	}

	p.shot("owner page with the code")
	p.clickThrough("check", `button[value="check"]`)

	if p.text("#saw-record") == "" || p.text("#saw-file") == "" || p.text(".snip code") != code {
		failf(t, "after a check the page says %q and %q, and shows %q", p.text("#saw-record"), p.text("#saw-file"), p.text(".snip code"))
	}

	p.shot("owner page after a check")
	p.clean("/status/openai/owner")
}
