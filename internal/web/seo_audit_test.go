package web

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// What a site audit (Ahrefs, 2026-10-08) reported, as rules of the sitemap:
// every page it lists is its own canonical page, answers, has one main
// heading and a description a search result can show whole (at most 160
// characters), and is linked from at least one other listed page.
func TestEverySitemapPagePassesTheAudit(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	// The list and the pages are read on one instance: nothing is connected.
	w.Caps = capsNone
	s := w.Engine.Snapshot().Public()
	paths := w.SitemapPaths(s)

	if len(paths) < 40 {
		t.Fatalf("the fixture lists %d pages; the test proves little", len(paths))
	}

	seen := map[string]bool{}
	linked := map[string]bool{}
	bodies := map[string]string{}

	for _, path := range paths {
		if seen[path] {
			t.Errorf("%s is in the sitemap twice", path)
		}

		seen[path] = true

		h, params := route(w, path)
		if h == nil {
			t.Errorf("%s: no page answers it", path)

			continue
		}

		body := with(t, w, capsNone, h, params)
		bodies[path] = body

		if canon := meta(body, `<link rel="canonical" href="([^"]*)"`); canon != w.BaseURL+path && !(path == "/" && canon == w.BaseURL+"/") {
			t.Errorf("%s: its canonical address is %q, so it must not be in the sitemap", path, canon)
		}

		if strings.Contains(body, `name="robots" content="noindex"`) {
			t.Errorf("%s is in the sitemap and says noindex", path)
		}

		desc := visible(meta(body, `<meta name="description" content="([^"]*)"`))
		if n := utf8.RuneCountInString(desc); n > 160 || n < 70 {
			t.Errorf("%s: the description has %d characters, want 70 to 160: %q", path, n, desc)
		}

		if n := strings.Count(body, "<h1"); n != 1 {
			t.Errorf("%s: %d main headings, want 1", path, n)
		}
	}

	for from, body := range bodies {
		for _, path := range paths {
			if path != from && (strings.Contains(body, `href="`+path+`"`) || strings.Contains(body, `href="`+w.BaseURL+path+`"`)) {
				linked[path] = true
			}
		}
	}

	// Every page links to /reports, which redirects to the newest month, and
	// each month links to the one before it.
	for _, path := range paths {
		if strings.HasPrefix(path, "/reports/") {
			continue
		}

		if path != "/" && !linked[path] {
			t.Errorf("%s: no other page in the sitemap links to it", path)
		}
	}
}

func TestClipDescKeepsWholeSentencesOrWords(t *testing.T) {
	t.Parallel()

	short := "OpenAI is operational. Uptime 99.98% over the last 24 hours."
	if got := clipDesc(short); got != short {
		t.Errorf("a short description changed: %q", got)
	}

	two := strings.Repeat("a", 118) + ". " + strings.Repeat("b", 80) + "."
	if got := clipDesc(two); got != strings.Repeat("a", 118)+"." {
		t.Errorf("want the first sentence only, got %q", got)
	}

	words := strings.TrimSpace(strings.Repeat("word ", 60))

	got := clipDesc(words)
	if n := utf8.RuneCountInString(got); n > 160 || !strings.HasSuffix(got, "word…") {
		t.Errorf("%d characters, ends %q; want at most 160 and a whole last word", n, got[len(got)-8:])
	}
}
