package errorwords

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The messages are in a file, so that the page's script is tested on the
// same ones (web/static/down-or-me.js): "want" is a rule's ID, or "" where
// the page must say that it does not know, or "not-covered".
type sample struct {
	Text, Company, Want string
}

func samples(t *testing.T) []sample {
	t.Helper()

	b, err := os.ReadFile("testdata/messages.json")
	if err != nil {
		t.Fatal(err)
	}

	var out []sample
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}

	return out
}

func TestI121EachMessageGetsItsAnswer(t *testing.T) {
	used := map[string]bool{}

	for _, s := range samples(t) {
		got := ""
		if !Covered(s.Text, s.Company) {
			got = "not-covered"
		}

		if r := Judge(s.Text, s.Company); r != nil {
			got = r.ID
		}

		if got != s.Want {
			t.Errorf("%q (%s): got %q, want %q", s.Text, s.Company, got, s.Want)
		}

		used[got] = true
	}

	for _, r := range Rules {
		if !used[r.ID] {
			t.Errorf("no message in the file tries the rule %s", r.ID)
		}
	}
}

func TestI121EveryRuleSaysWhereItComesFrom(t *testing.T) {
	ids := map[string]bool{"": true}
	for _, c := range Companies {
		ids[c.ID] = true
	}

	hosts := map[string]*regexp.Regexp{
		"claude": regexp.MustCompile(`^https://(code|platform|support)\.claude\.com/`),
		"openai": regexp.MustCompile(`^https://(developers|status|help)\.openai\.com/`),
	}

	seen := map[string]bool{}

	for _, r := range Rules {
		if seen[r.ID] || r.ID == "" || !ids[r.Company] {
			t.Errorf("%q: a rule needs an ID of its own and a known company", r.ID)
		}

		seen[r.ID] = true

		if !strings.HasPrefix(r.Who.Says(), "Likely") && r.Who != Unsure {
			t.Errorf("%s: %q does not say likely", r.ID, r.Who.Says())
		}

		if r.Shows == "" || r.Means == "" || r.Next == "" || r.Match+r.Code == "" {
			t.Errorf("%s: a field is empty", r.ID)
		}

		switch {
		case r.Company == "" && (r.Quote != "" || r.Source != "" || r.Sure):
			t.Errorf("%s: our own reading must not look like a company's", r.ID)
		case r.Company != "" && !hosts[r.Company].MatchString(r.Source):
			t.Errorf("%s: %q is not a page of %s", r.ID, r.Source, r.Company)
		}

		// A browser reads the same pattern: none of what Go alone has.
		if regexp.MustCompile(`\(\?[^:]|\\[AzZQE]|\[\[`).MatchString(r.Match + " " + r.Code) {
			t.Errorf("%s: the pattern would not mean the same in a browser: %s", r.ID, r.Match+" "+r.Code)
		}
	}
}

// Another company that serves the same model has its own codes and limits.
func TestAnotherCompanysMessageIsNotExplainedWithTheseWords(t *testing.T) {
	for _, m := range []string{
		"Bedrock: ThrottlingException: Too many tokens for claude-opus",
		"Azure OpenAI 429: Requests have been limited",
		"OpenRouter 502 from anthropic/claude-opus",
	} {
		if r := Judge(m, ""); r != nil && r.Company != "" {
			t.Errorf("%q is explained by %s", m, r.ID)
		}
	}
}

// Gemini waits until its answers are compared with Google's own page: no rule
// of any kind, our general ones included, answers for it.
func TestI121AGeminiMessageGetsNoGuess(t *testing.T) {
	n := 0

	for _, s := range samples(t) {
		if s.Want != "not-covered" {
			continue
		}

		n++

		for _, company := range []string{"", "other"} {
			if r := Judge(s.Text, company); r != nil || Covered(s.Text, company) {
				t.Errorf("%q (%s) gets an answer", s.Text, company)
			}
		}
	}

	if n < 10 {
		t.Errorf("%d messages prove little", n)
	}

	for _, r := range Rules {
		if strings.Contains(strings.ToLower(r.ID+r.Shows+r.Means), "gemini") {
			t.Errorf("%s speaks for Gemini", r.ID)
		}
	}
}
