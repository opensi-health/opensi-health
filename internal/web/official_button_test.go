package web

import (
	"regexp"
	"testing"
)

// The button to the official page says only that. Where the link has to say
// whose page it is or what it leaves out, it is a line of text instead.
func TestTheOfficialPageButtonHoldsNoSentence(t *testing.T) {
	w, _ := site(t)
	button := regexp.MustCompile(`class="btn[^"]*">Official status page \(`)

	for _, slug := range []string{"cursor", "xai", "gemini-api"} {
		body := do(t, w.status, in{path: map[string]string{"slug": slug}}).body
		v := w.Engine.Snapshot().Service(slug)

		if button.MatchString(body) {
			t.Errorf("/status/%s has a sentence in a button", slug)
		}

		mustHave(t, slug, body, `class="tap no-underline">`+v.Def.OfficialLink()+" →</a>")
	}

	mustHave(t, "its own page", do(t, w.status, in{path: map[string]string{"slug": "openai"}}).body, `class="btn-ghost">Official status page</a>`)
}
