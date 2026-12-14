package web

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I20 in docs/INVARIANTS.md: another product's incident is in the incident
// lists, under that name, and in no count, report total or feed of the
// service.
func TestI20AnotherProductsIncidentIsListedUnderItsOwnName(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)

	v := svc("anthropic", "Anthropic", "Claude API", catalog.CatLLM, status.Operational)
	v.Def.ID = 1
	v.Days = []engine.Day{{Date: time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), Status: status.Operational, Uptime: 1, Measured: true}}

	own := &incident.Incident{ID: 1, ServiceID: 1, Service: "anthropic", ServiceName: "Anthropic", Severity: status.Degraded,
		StartedAt: now.Add(-5 * time.Hour), ResolvedAt: now.Add(-4 * time.Hour)}
	other := &incident.Incident{ID: 2, ServiceID: 1, Service: "anthropic", ServiceName: "Anthropic", Severity: status.Degraded,
		StartedAt: now.Add(-2 * time.Hour), ResolvedAt: now.Add(-time.Hour),
		Detail: incident.Detail{Source: incident.SourceOfficial, Other: "Anthropic", OfficialTitle: "Claude for Microsoft 365 add-in missing for some users"}}

	v.Recent = []*incident.Incident{own}
	s := &engine.Snapshot{Services: []*engine.Service{v}, Incidents: []*incident.Incident{own}, Others: []*incident.Incident{other}}

	rows := incidentRows(s)
	if len(rows) != 2 || rows[0].I != other || rows[0].Name != "Other Anthropic product" || rows[1].I != own {
		t.Fatalf("rows = %+v, want the other product's incident first, under its own name", rows)
	}

	if recent := recentOf(s, v); len(recent) != 2 || recent[0] != other {
		t.Errorf("the service page lists %d incidents, want both", len(recent))
	}

	rep := Build(s, "2026-10", now)
	if rep == nil || rep.Incidents != 1 || rep.Rows[0].Incidents != 1 {
		t.Fatalf("report = %+v, want the service's own incident counted alone", rep)
	}

	if notes := boardNotes(s.Incidents, now); notes["anthropic"] != "Incident "+Ago(own.ResolvedAt, now) {
		t.Errorf("tile note = %q, want the service's own incident", notes["anthropic"])
	}
}
