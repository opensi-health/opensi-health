package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The list of a month's days says nothing of them that one of its rows does
// not bear out: a day can be listed for its status while every check of it
// was answered, so the heading is not "below 100%".
func TestTheDaysListedAreDaysWithAProblem(t *testing.T) {
	t.Parallel()

	at := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	days := []engine.Day{
		{Date: at(1), Uptime: 1, Status: status.Operational},
		{Date: at(2), Uptime: 1, Status: status.Degraded},
		{Date: at(3), Uptime: 0.99996, Status: status.Operational, Failed: 1},
	}

	// One failure in 25,000 checks is a problem, and prints as 99.99%.
	for d := 4; d <= 16; d++ {
		days = append(days, engine.Day{Date: at(d), Uptime: 0.5, Status: status.Partial, Failed: 9})
	}

	got := problemDays(days)
	listed := map[int]bool{}

	for _, d := range got {
		listed[d.Date.Day()] = true
	}

	if len(got) != 15 || listed[1] || !listed[2] || !listed[3] {
		t.Errorf("listed %d days: %v", len(got), listed)
	}

	if engine.Pct(0.99996) != "99.99%" {
		t.Errorf("a day with a failure prints %s", engine.Pct(0.99996))
	}

	w, _ := seoSiteFrom(t, fixture{})
	body := do(t, w.uptimeMonth, in{path: map[string]string{"slug": "anthropic", "month": "2026-10"}}).body

	if !strings.Contains(body, "Days with a failed check or an incident</h2>") || strings.Contains(body, "Days below 100%") {
		t.Errorf("the month page's list of days is headed wrongly")
	}
}
