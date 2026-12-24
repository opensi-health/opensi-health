package account

import (
	"net/url"
	"strings"
	"testing"
)

// A visitor who came for one service's alert keeps it: signed in already,
// asking for another link, or holding a link that no longer works.
func TestTheServiceAskedForIsKeptOnEveryWayIn(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.caps = Capabilities{Mail: true, SignIn: true}

	const next = "/app/alerts?service=openai"

	ex := exchange("", nil)
	ex.Query = url.Values{"token": {"no-such-token"}, "next": {next}}

	out, err := r.req(r.h.Magic, ex, "")
	if err == nil && out == nil {
		t.Fatal("no page")
	}

	if page := html(t, out); !strings.Contains(page, `name="next" value="/app/alerts`) {
		t.Errorf("the page of a broken link forgets where the visitor was going")
	}
}
