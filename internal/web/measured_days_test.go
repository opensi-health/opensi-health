package web

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An uptime figure is made of the days we measured. A day that has a status
// only because the provider's page reported an incident has no uptime of
// ours: it is not a day at 0%. A provider we began to measure today, after
// two days of incidents read from its page, was shown at 33.33%.
func TestUptimeCountsOnlyTheDaysWeMeasured(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }

	v := svc("anthropic", "Anthropic", "Claude API", catalog.CatLLM, status.Operational)
	v.Def.ID = 1
	v.HasM, v.Measured = true, status.Operational
	v.Days = []engine.Day{
		{Date: day(6), Status: status.Partial},                                // from the provider's page
		{Date: day(7), Status: status.Degraded},                               // from the provider's page
		{Date: day(8), Status: status.Operational, Uptime: 1, Measured: true}, // our calls
	}

	rep := Build(&engine.Snapshot{Services: []*engine.Service{v}}, "2026-10", now)
	if rep == nil || len(rep.Rows) != 1 {
		t.Fatalf("report = %+v", rep)
	}

	row := rep.Rows[0]
	if row.Days != 1 || row.Uptime != 1 {
		t.Errorf("uptime %.4f over %d days, want 1.0000 over the 1 day we measured", row.Uptime, row.Days)
	}

	if row.WorstDay != "" {
		t.Errorf("worst day = %q: a day we did not measure cannot be our worst day", row.WorstDay)
	}

	// A measured day with failed checks still counts and is the worst day.
	v.Days[2].Uptime, v.Days[2].Failed = 0.5, 1

	if row = Build(&engine.Snapshot{Services: []*engine.Service{v}}, "2026-10", now).Rows[0]; row.Days != 1 || row.Uptime != 0.5 || row.WorstDay != "8 Oct" || row.WorstWhat != "1 failed check" {
		t.Errorf("uptime %.2f over %d days, worst %q · %q; want 0.50 over 1 day, worst 8 Oct · 1 failed check", row.Uptime, row.Days, row.WorstDay, row.WorstWhat)
	}
}
