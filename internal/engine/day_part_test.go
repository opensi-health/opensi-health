package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
)

// A day of the strip holds its own part of an incident that runs over
// midnight, never more than 24 hours.
func TestADayHoldsItsOwnPartOfAnIncident(t *testing.T) {
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	spans := []incident.Period{{From: day.Add(-6 * time.Hour), To: day.Add(40 * time.Hour)}}

	for i, want := range []time.Duration{6 * time.Hour, 24 * time.Hour, 16 * time.Hour} {
		d := day.Add(time.Duration(i-1) * 24 * time.Hour)
		if got := incident.Covered(spans, d, d.Add(24*time.Hour)); got != want {
			t.Errorf("%s holds %v, want %v", d.Format("2 Jan"), got, want)
		}
	}
}
