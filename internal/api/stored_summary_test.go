package api

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The API, and so MCP, says a stored summary as the pages do.
func TestL1TheAPIDoesNotGiveTheWorstLevelTheWholeTime(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	inc := &incident.Incident{
		ServiceName: "Acme", Severity: status.Major, StartedAt: now.Add(-5 * time.Hour), ResolvedAt: now.Add(-3 * time.Hour),
		Summary: "Acme had a major outage; the incident lasted 2 h.",
		Detail:  incident.Detail{LevelGap: true, OpenedLevel: status.Major.Slug(), MinSuccess: 1},
	}

	a := &API{Deps{Now: func() time.Time { return now }}}
	if got, want := a.summary(inc), "Acme had a problem, a major outage at its worst; the incident lasted 2 h."; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
