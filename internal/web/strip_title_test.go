package web

import (
	"strings"
	"testing"
)

// The day strip is coloured by each day's status, so it is titled as that,
// not as the figure beside it.
func TestTheDayStripIsTitledStatusByDay(t *testing.T) {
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
	w, _ := site(t)
	body := do(t, w.status, in{path: map[string]string{"slug": "openai"}}).body

	_, strip, ok := strings.Cut(body, `aria-label="Status by day, day by day`)
	strip, _, _ = strings.Cut(strip, "Today</span>")

	if !ok || !strings.Contains(strip, "flex-1 rounded-bar") {
		t.Fatal("no day strip")
	}

	if strings.Contains(strip, "max-w-7") {
		t.Error("the bars stop short of the last date")
	}
}
