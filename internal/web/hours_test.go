package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The hourly graph of a status page: for each of the last 24 hours, how many
// minutes of it had an incident. It is made of the incidents alone, so it is
// the same for a provider we call and for one we know from its status page.
func TestHourlyGraphCountsProblemMinutesPerHour(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 8, 12, 20, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return time.Date(2026, 10, 8, h, m, 0, 0, time.UTC) }

	incs := []*incident.Incident{
		// 09:40 to 11:10: 20 minutes of the 09 hour, all of 10, 10 of 11.
		{ServiceID: 7, StartedAt: at(9, 40), ResolvedAt: at(11, 10), Severity: status.Degraded},
		// Open since 12:05: 15 minutes of the hour that is not over yet.
		{ServiceID: 7, StartedAt: at(12, 5), Severity: status.Major},
		// Another service: not counted.
		{ServiceID: 8, StartedAt: at(6, 0), ResolvedAt: at(7, 0), Severity: status.Major},
		// Before the window: not counted.
		{ServiceID: 7, StartedAt: at(9, 0).Add(-48 * time.Hour), ResolvedAt: at(10, 0).Add(-48 * time.Hour), Severity: status.Partial},
	}

	got := problemHours(incs, 7, now)

	if len(got) != 24 || !got[23].At.Equal(at(12, 0)) || !got[0].At.Equal(at(12, 0).Add(-23*time.Hour)) {
		t.Fatalf("%d hours from %v to %v, want 24 ending with the hour of now", len(got), got[0].At, got[len(got)-1].At)
	}

	want := map[int]int{9: 20, 10: 60, 11: 10, 12: 15}

	for _, h := range got {
		if h.At.Day() != 8 {
			if h.Minutes != 0 {
				t.Errorf("%v: %d minutes, want 0", h.At, h.Minutes)
			}

			continue
		}

		if h.Minutes != want[h.At.Hour()] {
			t.Errorf("%02d:00: %d minutes with a problem, want %d", h.At.Hour(), h.Minutes, want[h.At.Hour()])
		}
	}

	if got[23].Worst != status.Major || got[22].Worst != status.Degraded || got[5].Worst != status.NoData {
		t.Errorf("worst status per hour: 12h %v, 11h %v, an empty hour %v", got[23].Worst, got[22].Worst, got[5].Worst)
	}

	c := hourChart(got, time.Time{})

	if !c.Any || c.Total != "1 h 45 min" {
		t.Errorf("chart: any %v, total %q; want true and 1 h 45 min", c.Any, c.Total)
	}

	if len(c.Bars) != 24 {
		t.Fatalf("the graph has %d bars, want 24", len(c.Bars))
	}

	for i, want := range map[int]HourBar{
		22: {Height: 17, Status: status.Degraded, Tip: "11:00 UTC · 10 min with an incident open"},
		21: {Height: 100, Status: got[21].Worst, Tip: "10:00 UTC · 60 min with an incident open"},
		5:  {Height: 0, Status: status.Operational, Tip: got[5].At.Format("15:04 UTC") + " · No problem"},
	} {
		if c.Bars[i] != want {
			t.Errorf("bar %d is %+v, want %+v", i, c.Bars[i], want)
		}
	}

	// A day with no incident has 24 bars of no height, and says so.
	quiet := hourChart(problemHours(nil, 7, now), time.Time{})
	if quiet.Any || quiet.Total != "" || len(quiet.Bars) != 24 {
		t.Errorf("a day with no problem: %+v", quiet)
	}

	for _, b := range quiet.Bars {
		if b.Height != 0 || b.Status != status.Operational || !strings.HasSuffix(b.Tip, " · No problem") {
			t.Errorf("an hour with no problem is %+v", b)
		}
	}
}
