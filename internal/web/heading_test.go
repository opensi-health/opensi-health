package web

import (
	"strings"
	"testing"
)

// A heading wraps between its parts: never in a date, a number with its unit
// or the name of a service.
func TestAHeadingNeverBreaksInsideANameOrADate(t *testing.T) {
	t.Parallel()

	const nb = "\u00a0"

	for _, tc := range []struct {
		in    string
		names []string
		want  string
	}{
		{"OpenAI status", []string{"OpenAI"}, "OpenAI status"},
		{"Cloudflare AI Gateway outages", []string{"Cloudflare AI Gateway"}, `<span class="nb">Cloudflare AI Gateway</span> outages`},
		{"OpenAI uptime, December 2026", []string{"OpenAI"}, "OpenAI uptime, December" + nb + "2026"},
		{"Slow answers on 18 Dec", nil, "Slow answers on 18" + nb + "Dec"},
		{"Maintenance 3 March 2027, 45 minutes", nil, "Maintenance 3" + nb + "March" + nb + "2027, 45" + nb + "minutes"},
		{"Is Hugging Face down right now?", []string{"Hugging Face"}, `Is <span class="nb">Hugging Face</span> down right` + nb + `now?`},
		// One name inside the other, and one that is a word of the markup.
		{"Cloudflare AI Gateway vs Cloudflare AI", []string{"Cloudflare AI Gateway", "Cloudflare AI"}, `<span class="nb">Cloudflare AI Gateway</span> vs <span class="nb">Cloudflare AI</span>`},
		{"Cloudflare AI vs Cloudflare AI Gateway", []string{"Cloudflare AI", "Cloudflare AI Gateway"}, `<span class="nb">Cloudflare AI</span> vs <span class="nb">Cloudflare AI Gateway</span>`},
		{"Hugging Face vs span class", []string{"Hugging Face", "span class"}, `<span class="nb">Hugging Face</span> vs <span class="nb">span class</span>`},
		{"Super Intelligence services", nil, "Super" + nb + "Intelligence services"},
		{"Errors in <b>chat</b>", []string{"<b> x"}, "Errors in &lt;b&gt;chat&lt;/b&gt;"},
		// "may" is a word before it is a month.
		{"It may take 5 tries", nil, "It may take 5 tries"},
	} {
		if got := string(Title(tc.in, tc.names...)); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A heading says one thing. What else there is to say stands under it.
func TestLongHeadingsAreShort(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	for path, want := range map[string]string{
		"/methodology": "How we check services", "/outages/openai": "OpenAI outages", "/guides/channels": "Alerts in chat and by webhook",
	} {
		h, params := route(w, path)

		if got := h1(with(t, w, capsMail, h, params)); strings.ReplaceAll(got, "\u00a0", " ") != want {
			t.Errorf("%s is headed %q, want %q", path, got, want)
		}
	}
}
