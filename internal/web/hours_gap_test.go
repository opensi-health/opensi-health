package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// After a time in which we read nothing, the page of a service must not say
// that it had no problem then: nobody looked.
func TestAGapInOurReadingsIsNotAnHourWithoutAProblem(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 12, 20, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 24, h, m, 0, 0, time.UTC) }

	chart := func(incs []*incident.Incident, gaps ...incident.Period) HourChart {
		hours := problemHours(incs, 7, now)
		unread(hours, gaps, now)

		c := hourChart(hours, time.Time{})
		c.since(now.Add(-72*time.Hour), now)

		return c
	}

	// bar 23 is the hour of 12:00.
	c := chart(nil, incident.Period{From: at(7, 4), To: at(8, 19)})

	if c.Any || c.Quiet != "No problem recorded" || c.NoData != "We have no reading for 1 h 15 min of these 24 hours." {
		t.Errorf("headline %q, note %q", c.Quiet, c.NoData)
	}

	for i, want := range map[int]HourBar{
		17: {Status: status.Operational, Tip: "06:00 UTC · No problem"},
		18: {Status: status.NoData, Tip: "07:00 UTC · No data"},
		19: {Status: status.Operational, Tip: "08:00 UTC · No problem recorded, no reading for 19 min"},
	} {
		if c.Bars[i] != want {
			t.Errorf("bar %d is %+v, want %+v", i, c.Bars[i], want)
		}
	}

	// Without a gap the headline still says what was seen.
	if c = chart(nil); c.Quiet != "No problem in the last 24 hours" || c.NoData != "" {
		t.Errorf("no gap: headline %q, note %q", c.Quiet, c.NoData)
	}

	// An hour with an incident keeps it, and the note still says what we
	// have no reading for.
	inc := &incident.Incident{ServiceID: 7, Severity: status.Major, StartedAt: at(7, 0), ResolvedAt: at(7, 30)}

	c = chart([]*incident.Incident{inc}, incident.Period{From: at(7, 10), To: at(7, 50)})
	if !c.Any || c.Bars[18].Tip != "07:00 UTC · 30 min with an incident open" || c.NoData != "We have no reading for 40 min of these 24 hours. An incident open before and after that gap is counted through it." {
		t.Errorf("an incident beside a gap: bar %+v, note %q", c.Bars[18], c.NoData)
	}

	// A service watched for less than a day, with a gap.
	hours := problemHours(nil, 7, now)
	unwatched(hours, at(3, 30))
	unread(hours, []incident.Period{{From: at(9, 0), To: at(10, 0)}}, now)

	c = hourChart(hours, at(3, 30))
	c.since(at(3, 30), now)

	if c.Quiet != "No problem recorded since we started watching at 03:30 UTC" ||
		!strings.HasPrefix(c.NoData, "No data before 24 Dec 03:30 UTC. We have no reading for 1 h") {
		t.Errorf("a new service: headline %q, note %q", c.Quiet, c.NoData)
	}
}
