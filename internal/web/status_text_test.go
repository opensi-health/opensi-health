package web

import (
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/incident"
)

// A status page has a text for programs that gives the same answer, and only
// where the page itself is offered to a search engine.
func TestAStatusPageHasATextThatSaysTheSame(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	page, md := fetch(t, w, "/status/openai").body, fetch(t, w, "/status/openai.md")

	if md.code != 200 || md.ex.ResponseHeader("Link") != `<https://opensi.health/status/openai>; rel="canonical"` {
		t.Fatalf("/status/openai.md: %d, %q", md.code, md.ex.ResponseHeader("Link"))
	}

	v := s.Service("openai")
	answer := Answer(v, s.MonitoringDegraded)

	mustHave(t, "/status/openai.md", md.body, "# OpenAI status\n", "**Right now:** "+answer+". ", "This text was written on ", " UTC. Checked by "+checkedBy(v),
		"## Newest incidents", "](https://opensi.health/incidents/", "https://opensi.health/errors/openai", "This page: https://opensi.health/status/openai\n")
	mustHave(t, "/status/openai", page, `<link rel="alternate" type="text/markdown" href="https://opensi.health/status/openai.md">`)

	// An incident reads as its row on the incidents page does.
	for _, inc := range s.Incidents {
		if inc.ServiceID == v.Def.ID {
			mustHave(t, "/status/openai.md", md.body, mdPlain(RowLine(inc, w.Now().UTC()).Facts))

			break
		}
	}

	if n := strings.Count(md.body, "](https://opensi.health/incidents/"); n > textIncidents {
		t.Errorf("the text lists %d incidents, want at most %d", n, textIncidents)
	}

	// With no incident to list, the text says what the page says.
	quiet, none := 0, 0

	for _, v := range s.Services {
		path := "/status/" + v.Def.Slug

		if !hasText(s, v) {
			if res := fetch(t, w, path+".md"); res.code != 404 {
				t.Errorf("%s.md answers %d, and the page is not offered to a search engine", path, res.code)
			}

			if none++; present(v) && !noSource(v) && strings.Contains(fetch(t, w, path).body, "text/markdown") {
				t.Errorf("%s names a text that is not there", path)
			}

			continue
		}

		if quiet == 5 || slices.ContainsFunc(s.Incidents, func(inc *incident.Incident) bool { return inc.ServiceID == v.Def.ID }) {
			continue
		}

		quiet++

		says := otherIncidents(noIncidents(sinceFor(s, v), w.Now().UTC()), len(longOf(s, v)) > 0)
		if md := fetch(t, w, path+".md").body; !strings.Contains(md, says) || !strings.Contains(squeeze(fetch(t, w, path).body), says) {
			t.Errorf("%s: the page and its text do not both say %q", path, says)
		}
	}

	if quiet == 0 || none == 0 {
		t.Errorf("the fixture has %d quiet services and %d with no text: the test proves nothing", quiet, none)
	}

	// Another spelling of the name leads to the one address.
	if res := fetch(t, w, "/status/chat-gpt.md"); res.ex.ResponseHeader("Location") != "/status/openai.md" {
		t.Errorf("an alias moves to %q, want /status/openai.md", res.ex.ResponseHeader("Location"))
	}
}

// A provider's words cannot add a link, a tag or a line to the text.
func TestAStatusTextHoldsNoLinkOfAProviders(t *testing.T) {
	t.Parallel()

	if got := mdPlain("Down, see [this](https://elsewhere.test)\n# <b>Now</b>"); strings.ContainsAny(got, "[]<>\n") {
		t.Errorf("the text keeps a provider's marks: %q", got)
	}
}
