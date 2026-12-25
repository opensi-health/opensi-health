package web

import (
	"io/fs"
	"strings"
	"testing"

	opensi "github.com/opensi-health/opensi-health"
)

// Every template that marks an open incident as "Ongoing" marks a recovering
// one as "Recovering". The incident lists share one row (I22), so the places
// that mark an open incident are that row and the incident page; they agree.
func TestEveryOngoingPillKnowsRecovering(t *testing.T) {
	t.Parallel()

	files, err := fs.Glob(opensi.WebFS, "web/templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("no templates: %v", err)
	}

	seen := 0

	for _, f := range files {
		b, err := fs.ReadFile(opensi.WebFS, f)
		if err != nil {
			t.Fatal(err)
		}

		for _, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, ">Ongoing<") && !strings.Contains(line, "}}Ongoing<") {
				continue
			}

			seen++

			if !strings.Contains(line, "Recovering") {
				t.Errorf("%s marks an open incident as Ongoing and never as Recovering", f)
			}
		}
	}

	if seen < 2 {
		t.Fatalf("%d templates mark an open incident; the test expects the 2 it was written for", seen)
	}
}
