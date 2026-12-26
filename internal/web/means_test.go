package web

import (
	"regexp"
	"testing"
)

// The link to the meaning of a status quotes the words the page answers with,
// and the page it leads to explains them.
func TestTheMeaningLinkQuotesTheAnswer(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	page, _, _ := call(t, w.status, map[string]string{"slug": "openai"}, "")

	answer := regexp.MustCompile(`<p class="svc-answer">([^<]+)</p>`).FindStringSubmatch(page)
	quoted := regexp.MustCompile(`What “([^”]+)” means`).FindStringSubmatch(page)

	if answer == nil || quoted == nil || answer[1] != quoted[1] {
		t.Fatalf("the page answers %q and its link asks about %q", answer, quoted)
	}

	method, _, _ := call(t, w.static_("methodology"), nil, "")
	if !regexp.MustCompile(`“No problem found”`).MatchString(method) {
		t.Error("/methodology does not explain “No problem found”")
	}
}
