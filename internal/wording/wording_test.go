package wording

import "testing"

// The checker itself: what it must catch and what it must leave alone. Every
// other wording test in the module depends on these answers.
func TestSlips(t *testing.T) {
	for _, tc := range []struct {
		text  string
		names []string
		want  int
	}{
		{"Live status for every Super Intelligence service", nil, 0},
		{"Every Super\u00a0Intelligence service, measured live", nil, 0},
		{"Live status for every superintelligence service", nil, 1},
		{"Superintelligence status", nil, 1},
		{"Super intelligence status", nil, 1},
		{"super Intelligence status", nil, 1},
		{"SUPER INTELLIGENCE", nil, 1},
		{"OpenSI Health measures OpenAI, xAI and Azure OpenAI.", nil, 0},
		{"Mistral AI and Vercel AI Gateway are operational.", nil, 0},
		{"Acme AI is down.", []string{"Acme AI"}, 0},
		{"LLM API latency", nil, 0},
		{"Open Super Intelligence", nil, 0},
		{"Acme AI is down.", nil, 1},
		{"An AI service", nil, 1},
		{"AI (SI) status", nil, 1},
		{"All SI services", nil, 0},
		{"what most people call artificial intelligence", nil, 1},
		{"Artificial\nIntelligence", nil, 1},
		{"AI-powered", nil, 1},
		{"Mistral AI is an AI provider.", nil, 1},
		{"Super-Intelligence in full", nil, 1},
		{"Super Intelligences", nil, 1},
		{"a super intelligence service", nil, 1},
	} {
		if got := Slips(tc.text, tc.names...); len(got) != tc.want {
			t.Errorf("Slips(%q) = %q, want %d", tc.text, got, tc.want)
		}
	}
}

// A vendor's own words, marked as a quote, are not read; anything else is.
func TestOnlyAVendorQuoteIsSkipped(t *testing.T) {
	page := `<p>Our AI<q class="vendor-quote">Claude AI model</q> and <q>an AI</q> and <q class="vendor-quote">more AI</q></p>`

	if got := Slips(WithoutQuotes(page)); len(got) != 2 {
		t.Errorf("slips = %q, want our own two", got)
	}

	if len(Slips("One part uses it: Notion AI.")) != 0 {
		t.Error("Notion AI is a third party's name")
	}
}

// The owner's exceptions are whole texts: the word stays a slip in any other.
func TestOnlyTheAllowedTextsMaySayAI(t *testing.T) {
	for _, text := range Allowed {
		if got := Slips(text); len(got) != 0 {
			t.Errorf("Slips(%q) = %q, want none", text, got)
		}
	}

	for _, text := range []string{"See which AI services are down", "Ask your AI app", "Use it with your AI"} {
		if got := Slips(text); len(got) != 1 {
			t.Errorf("Slips(%q) = %q, want one", text, got)
		}
	}
}
