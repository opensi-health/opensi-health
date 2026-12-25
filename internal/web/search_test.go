package web

import (
	"strings"
	"testing"
)

// The directory's search goes to a service only when what was typed is its
// name or an alias. Anything else lists what matches, and the words "down"
// and "status" are not part of a name.
func TestTheDirectorySearchRedirectsOnlyOnAWholeName(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for q, want := range map[string]string{
		"chatgpt": "/status/openai", "Chat-GPT": "/status/openai", "is chatgpt down": "/status/openai",
		"ChatGPT status?": "/status/openai", "OpenAI down": "/status/openai",
		"Google Gemini": "/status/gemini-api", "bard": "/status/gemini-api",
	} {
		if res := do(t, w.tools, in{query: map[string]string{"q": q}}); res.location != want {
			t.Errorf("q=%q goes to %q, want %s", q, res.location, want)
		}
	}

	for q, listed := range map[string][]string{
		"cloud":  {"/status/cloudflare", "/status/cloudflare-ai-gateway", "/status/google-cloud"},
		"google": {"/status/google-cloud", "/status/gemini-api"},
		"open":   {"/status/openai", "/status/openrouter"},
	} {
		res := do(t, w.tools, in{query: map[string]string{"q": q}})
		if res.location != "" || res.code != 200 {
			t.Errorf("q=%q redirects to %q (%d)", q, res.location, res.code)

			continue
		}

		_, matches, ok := strings.Cut(res.body, `<section id="matches"`)
		matches, _, _ = strings.Cut(matches, "</section>")

		if !ok {
			t.Errorf("q=%q lists no matches", q)
		}

		for _, href := range listed {
			if !strings.Contains(matches, `href="`+href+`"`) {
				t.Errorf("q=%q does not list %s", q, href)
			}
		}

		if strings.Contains(res.body, "We don’t track") {
			t.Errorf("q=%q says nothing matches", q)
		}
	}

	res := do(t, w.tools, in{query: map[string]string{"q": "zzzz-no-such-thing"}})
	mustHave(t, "no match", res.body, "We don’t track")
	mustLack(t, "no match", res.body, `<section id="matches"`)
}
