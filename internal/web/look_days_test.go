package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
)

func TestTheIncidentListIsGroupedByTheDayEachBegan(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC) }
	row := func(name string, inc incident.Incident) incidentRow { return incidentRow{I: &inc, Name: name} }

	groups := byDay([]incidentRow{
		row("late", incident.Incident{StartedAt: at(21, 22)}),
		row("given", incident.Incident{StartedAt: at(21, 9), Detail: incident.Detail{AlreadyOpen: true, VendorStarted: time.Date(2025, 3, 1, 5, 0, 0, 0, time.UTC)}}),
		row("unknown", incident.Incident{StartedAt: at(21, 9), Detail: incident.Detail{AlreadyOpen: true}}),
		row("early", incident.Incident{StartedAt: at(21, 0)}),
		row("older", incident.Incident{StartedAt: at(20, 23)}),
	}, now)

	var got []string

	for _, g := range groups {
		names := g.Label + ":"
		for _, r := range g.Rows {
			names += " " + r.Name
		}

		got = append(got, names)
	}

	want := []string{
		"Monday, 21 Dec: late early", "Sunday, 20 Dec: older", "Saturday, 1 Mar 2025: given",
		"Already open when we started watching: unknown",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
