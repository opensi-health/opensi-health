package web

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// A tile whose status is operational must not say "Incident ongoing" under
// it. While an incident is recovering the tile says so.
func TestBoardNoteOfARecoveringIncident(t *testing.T) {
	now := time.Date(2026, 10, 7, 18, 29, 0, 0, time.UTC)
	started := now.Add(-2 * time.Hour)

	ongoing := &incident.Incident{Service: "anthropic", StartedAt: started}
	recovering := &incident.Incident{Service: "openai", StartedAt: started}
	recovering.Detail.RecoveringSince = now.Add(-4 * time.Minute)

	notes := boardNotes([]*incident.Incident{ongoing, recovering}, now)

	if got := notes["anthropic"]; got != "Incident ongoing" {
		t.Errorf("note of an ongoing incident = %q", got)
	}

	if got := notes["openai"]; got != "Recovering" {
		t.Errorf("note of a recovering incident = %q, want Recovering", got)
	}
}

// Every template that marks an open incident as "Ongoing" marks a recovering
// one as "Recovering". The incident lists share one row (I22), so the places
// that mark an open incident are that row and the incident page; they agree.
func TestEveryOngoingPillKnowsRecovering(t *testing.T) {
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
