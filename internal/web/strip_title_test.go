package web

import (
	"regexp"
	"strings"
	"testing"
)

// The day strip is coloured by each day's status, so it is titled as that,
// not as the figure beside it.
func TestTheDayStripIsTitledStatusByDay(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	for _, path := range []string{"/status/openai", "/status/anthropic"} {
		h2 := meta(page(t, w, path), `(?s)<section id="uptime"[^>]*>.*?<h2[^>]*>(.*?)</h2>`)
		if !strings.HasPrefix(strings.TrimSpace(h2), "Status by day") {
			t.Errorf("%s: the strip is titled %q", path, h2)
		}
	}
}

// The day strip's bars fill the width its two dates sit at the ends of.
func TestTheDayStripLinesUpWithItsDates(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	body := do(t, w.status, in{path: map[string]string{"slug": "openai"}}).body

	_, strip, ok := strings.Cut(body, `aria-label="Status by day, day by day`)
	strip, _, _ = strings.Cut(strip, `class="axis"`)

	if !ok || !strings.Contains(strip, `<i class="ok" data-tip="`) {
		t.Fatal("no day strip")
	}

	// The bars share the whole width: no rule of the strip gives them a most.
	for _, rule := range regexp.MustCompile(`[^{}]*\.strip\b[^{}]*\bi\b[^{}]*\{[^}]*\}`).FindAllString(lookCSS(t), -1) {
		if strings.Contains(rule, "max-width") && !strings.Contains(rule, "::after") {
			t.Errorf("the bars stop short of the last date: %s", rule)
		}
	}
}
