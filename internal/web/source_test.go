package web

import (
	"strings"
	"testing"
)

// The way to the source is on every page, once in each of the three places,
// quiet: no number of stars and never the words "open source", which the
// licence is not.
func TestTheWayToTheSource(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	home := do(t, w.home, in{}).body

	top, rest, ok := strings.Cut(home, "</header>")
	if !ok {
		t.Fatal("/ has no header")
	}

	_, top, _ = strings.Cut(top, `<header class="top">`)
	mark := `<a class="source" href="` + RepoURL + `" rel="noopener" aria-label="Source on GitHub"`

	if strings.Count(top, mark) != 1 || !strings.Contains(top, mark+`><svg`) {
		t.Errorf("the header has no named GitHub mark:\n%s", top)
	}

	if at, in := strings.Index(top, mark), strings.Index(top, `href="/signin"`); in >= 0 && at > in {
		t.Error("GitHub's mark stands after Sign in, want it before")
	}

	line := `<a class="source-row" href="` + RepoURL + `" rel="noopener">Source on GitHub</a>`
	if strings.Count(top, line) != 1 {
		t.Error(`the header's "More" menu has no line for the source`)
	}

	if bar := rest[strings.Index(rest, `<nav class="bar"`):]; strings.Count(bar, line) != 1 {
		t.Error(`the "More" menu of a phone has no line for the source`)
	}

	if !strings.Contains(rest, `If OpenSI helps you, you can <a href="`+RepoURL+`" rel="noopener">give it a star on GitHub</a>.`) {
		t.Error("the footer has no line about a star")
	}

	if strings.Contains(strings.ToLower(home), "open source") || strings.Contains(strings.ToLower(home), "open-source") {
		t.Error("the licence is source-available: the page says open source")
	}

	// Turned off with the other logos, the mark is a word.
	w, _ = logosOff(t, "github")
	if off := do(t, w.home, in{}).body; !strings.Contains(off, mark+`>GitHub</a>`) {
		t.Error("LOGOS_OFF=github leaves the mark, or no word in its place")
	}
}
