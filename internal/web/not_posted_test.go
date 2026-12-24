package web

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
)

// A list says once that start and length are as posted on the official page.
// Every row for which that is not so says what they are.
func TestARowSaysWhereItsTimesAreNotAsPosted(t *testing.T) {
	ours := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	theirs, end := ours.Add(-10*time.Minute), ours.Add(30*time.Minute)

	official := func(vendor, resolved time.Time, source string) *incident.Incident {
		return &incident.Incident{StartedAt: ours, ResolvedAt: resolved,
			Detail: incident.Detail{Source: incident.SourceOfficial, VendorStarted: vendor, DurationSource: source}}
	}

	for name, c := range map[string]struct {
		inc  *incident.Incident
		want string
	}{
		"as posted":                 {official(theirs, end, incident.DurationPosted), ""},
		"open, their start":         {official(theirs, time.Time{}, ""), ""},
		"open, no start of theirs":  {official(time.Time{}, time.Time{}, ""), "start is our first reading"},
		"we saw it before the note": {official(ours.Add(5*time.Minute), end, incident.DurationPosted), "start is our first reading"},
		"the page gave no end":      {official(theirs, end, incident.DurationRead), "end is our own reading"},
		"neither is theirs":         {official(time.Time{}, end, incident.DurationRead), "start and end are our own readings"},
		"measured by us":            {&incident.Incident{StartedAt: ours, ResolvedAt: end}, "times by our checks"},
	} {
		if got := notPosted(c.inc); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
