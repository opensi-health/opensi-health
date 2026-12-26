package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A vendor's own minor incident is listed as "Minor", colours no day, and is
// not counted in a report's ranking. Every number beside it says the same.
func TestI80AVendorsMinorIncidentIsListedNotRanked(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	v := s.Service("notion")
	start := now.Add(-30 * time.Minute)
	inc := &incident.Incident{ID: 7, ServiceID: v.Def.ID, Service: v.Def.Slug, ServiceName: v.Def.Name,
		Severity: status.Degraded, Current: status.Degraded, StartedAt: start, ResolvedAt: start.Add(20 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Slow exports", Impact: probe.ImpactMinor}}

	if line := RowLine(inc, now); !strings.Contains(line.Rest, "Minor") || strings.Contains(line.Rest, "Degraded") {
		t.Errorf("the row says %q", line.Rest)
	}

	days := statusDays(v, []*incident.Incident{inc}, now.Add(-48*time.Hour), now)
	if today := days[len(days)-1]; today.Status != status.Operational || !strings.Contains(today.Tip, engine.MinorTip) {
		t.Errorf("today is %v %q", today.Status, today.Tip)
	}

	only := *s
	only.Incidents = []*incident.Incident{inc}
	rep := Build(&only, "2026-10", now)

	var row, first ReportRow
	for i, r := range rep.Rows {
		if i == 0 {
			first = r
		}

		if r.Slug == v.Def.Slug {
			row = r
		}
	}

	if row.Incidents != 0 || row.Downtime != 0 || row.WorstDay != "" || row.Minor != 1 || rep.Incidents != 0 || rep.MinorTotal() != 1 {
		t.Errorf("row %+v, report counts %d", row, rep.Incidents)
	}

	if first.Slug == v.Def.Slug {
		t.Error("a minor incident ranks the row first")
	}

	if row.MinorNote() != "1 minor incident, not counted" || row.NoWorst() != "Only minor incidents this month" {
		t.Errorf("the row says %q and %q", row.MinorNote(), row.NoWorst())
	}
}
