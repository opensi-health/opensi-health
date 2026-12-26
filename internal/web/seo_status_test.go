package web

import (
	"regexp"
	"strings"
	"testing"
)

// Search data read on 2026-10-08 (Google Trends, 12 months, worldwide):
// "claude status" 37, "claude down" 23, "claude error" 16, "claude not
// working" 8, "claude outage" 5. "{name} status" is the largest question, so
// the status page says the word in its heading and answers, on the page and
// in structured data, the questions people type about a service.
func TestStatusPageAnswersWhatPeopleSearchFor(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	h, params := route(w, "/status/openai")
	body := with(t, w, capsNone, h, params)

	h1 := strings.Join(strings.Fields(visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`))), " ")
	if h1 != "OpenAI status" {
		t.Errorf("the heading is %q, want %q", h1, "OpenAI status")
	}

	if n := strings.Count(body, "<h1"); n != 1 {
		t.Errorf("%d main headings, want 1", n)
	}

	for _, q := range []string{"Is OpenAI down right now?", "Why is OpenAI not working?", "How does OpenSI Health check OpenAI?"} {
		if n := strings.Count(body, "<span>"+q+"</span>"); n != 1 {
			t.Errorf("the question %q is on the page %d times, want 1", q, n)
		}

		if !strings.Contains(body, `"name":"`+q+`"`) {
			t.Errorf("the question %q is not in the structured data", q)
		}
	}

	if n := strings.Count(body, `"@type":"FAQPage"`); n != 1 {
		t.Errorf("%d FAQPage blocks, want 1", n)
	}

	// An answer is a live sentence, never empty.
	for _, m := range regexp.MustCompile(`"acceptedAnswer":\{"@type":"Answer","text":"([^"]*)"`).FindAllStringSubmatch(body, -1) {
		if len(strings.TrimSpace(m[1])) < 20 {
			t.Errorf("an answer in the structured data is %q", m[1])
		}
	}
}

// "is {name} down" and "{name} not working" are the same visit: the
// description of the answer page names both. A share on X carries the image.
func TestIsDownDescriptionAndTwitterImage(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	h, params := route(w, "/is-openai-down")
	body := with(t, w, capsNone, h, params)

	desc := meta(body, `<meta name="description" content="([^"]*)"`)
	if !strings.HasPrefix(desc, "Is the OpenAI API") || !strings.Contains(desc, " down or not working? A live ") {
		t.Errorf("the description is %q", desc)
	}

	og, tw := meta(body, `<meta property="og:image" content="([^"]*)"`), meta(body, `<meta name="twitter:image" content="([^"]*)"`)
	if og == "" || og != tw {
		t.Errorf("twitter:image is %q, og:image is %q; want the same image", tw, og)
	}
}

// The description says "independent checks" only of a service we call. A
// service known from its official page alone is described by that source.
func TestStatusDescriptionNamesOnlyTheSourcesItHas(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	called, read := 0, 0

	for _, v := range s.Services {
		if !present(v) || noSource(v) {
			continue
		}

		desc := statusDesc(v, w.Now())

		switch {
		case v.HasUptime:
			called++

			if !strings.Contains(desc, "from independent checks.") {
				t.Errorf("%s is called by us and its description does not say so: %q", v.Def.Slug, desc)
			}
		default:
			read++

			if strings.Contains(desc, "independent checks") || (!strings.Contains(desc, checkedBy(v)) && !strings.Contains(desc, pageName(v)+" status page")) {
				t.Errorf("%s is not called by us; its description must name its real sources: %q", v.Def.Slug, desc)
			}
		}
	}

	if called == 0 || read == 0 {
		t.Fatalf("the fixture has %d called and %d read-only services; the test needs both", called, read)
	}
}

// A title keeps the term while it fits in TitleGuide. When no form of it
// fits, the product is named by its short name and the searched words stay
// whole; a short title never takes the short name.
func TestALongTitleTakesTheShortProductName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		queries []string
		want    string
	}{
		{[]string{"OpenAI status and uptime", "OpenAI status"}, "OpenAI status and uptime · OpenSI Super Intelligence health"},
		{[]string{"Claude Sonnet 5.5 (Anthropic) status and speed", "Claude Sonnet 5.5 (Anthropic) status"}, "Claude Sonnet 5.5 (Anthropic) status · OpenSI Health"},
		{[]string{"Is ChatGPT, Claude or Cursor down?"}, "Is ChatGPT, Claude or Cursor down? · OpenSI Health"},
		{[]string{"Hugging Face Inference degraded, 7 Oct 2026", "Hugging Face Inference degraded, 7 Oct"}, "Hugging Face Inference degraded, 7 Oct 2026 · OpenSI Health"},
	}

	for _, tc := range tests {
		got := titled(tc.queries...)
		if got != tc.want {
			t.Errorf("titled(%q) = %q, want %q", tc.queries, got, tc.want)
		}

		if n := len([]rune(got)); n > TitleGuide {
			t.Errorf("%q has %d characters, want at most %d", got, n, TitleGuide)
		}
	}
}

// titleNamesTheProduct is the rule of a title's tail. A title says "Super
// Intelligence" once. The one exception is a title that is too long for the
// shortest tail that says it: that title ends with the short product name,
// and says the term nowhere. A title that could have carried the term and
// took the short name instead breaks the rule.
func titleNamesTheProduct(title string) bool {
	if strings.Count(title, "Super Intelligence") == 1 {
		return true
	}

	searched, ok := strings.CutSuffix(title, shortTail)

	return ok && strings.Count(title, "Super Intelligence") == 0 && len([]rune(searched))+len([]rune(tails[len(tails)-1])) > TitleGuide
}
