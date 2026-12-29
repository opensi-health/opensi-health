package web

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A summary stored before each level had its own time says "had a major
// outage" of an incident that was not one all along. Our words are said as
// they are now; nobody else's are touched.
func TestL1AStoredSummaryDoesNotGiveTheWorstLevelTheWholeTime(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	from := now.Add(-5 * time.Hour)

	for name, c := range map[string]struct {
		sev    status.Status
		gap    bool
		stored string
		want   string
	}{
		"major": {status.Major, true, "Acme had a major outage; the incident lasted 2 h.",
			"Acme had a problem, a major outage at its worst; the incident lasted 2 h."},
		"partial": {status.Partial, true, "Acme had a partial outage. It was already open when we started watching on 29 December.",
			"Acme had a problem, a partial outage at its worst. It was already open when we started watching on 29 December."},
		"one level": {status.Major, false, "Acme had a major outage; the incident lasted 2 h.",
			"Acme had a major outage; the incident lasted 2 h."},
		"other words": {status.Major, true, "Acme had a major outage of the API; we are sorry.",
			"Acme had a major outage of the API; we are sorry."},
		"not at the start": {status.Major, true, "“Acme had a major outage; all is well now.”",
			"“Acme had a major outage; all is well now.”"},
	} {
		inc := &incident.Incident{
			ServiceName: "Acme", Severity: c.sev, StartedAt: from, ResolvedAt: from.Add(2 * time.Hour), Summary: c.stored,
			Detail: incident.Detail{LevelGap: c.gap, OpenedLevel: c.sev.Slug(), MinSuccess: 1},
		}

		if got := Summary(inc, now); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
