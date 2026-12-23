package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I46 and I47 over MCP: an incident already open is dated from the provider,
// and a long-running event is said apart from the status.
func TestI46AndI47TheMCPServerGivesTheProvidersStart(t *testing.T) {
	f := newFixture(t)
	acme := f.cat.Service("acme")
	vendor := time.Date(2026, 3, 1, 12, 51, 0, 0, time.UTC)
	long := incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: vendor,
		LongRunning: true, LongRegions: "Bahrain", OfficialTitle: "EC2 in Bahrain"}

	f.eng.LoadIncidents([]incident.Incident{
		{ID: 1, ServiceID: acme.ID, Service: "acme", ServiceName: "Acme", Severity: status.Degraded, Current: status.Degraded,
			StartedAt: now.Add(-10 * time.Minute), Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true}},
		{ID: 2, ServiceID: acme.ID, Service: "acme", ServiceName: "Acme", Severity: status.Degraded, Current: status.Degraded,
			StartedAt: now.Add(-10 * time.Minute), Detail: long},
	})
	f.eng.Build(now)

	c := f.call(t, "get_status", map[string]any{"service": "acme"})
	if !strings.Contains(c.text(), "Long-running regional event, not counted as down: EC2 in Bahrain, open since 2026-03-01.") {
		t.Errorf("get_status:\n%s", c.text())
	}

	if s := string(c.Structured); !strings.Contains(s, `"long_running_event"`) || !strings.Contains(s, `"started_at":"2026-03-01T12:51:00Z"`) {
		t.Errorf("structured: %s", s)
	}

	c = f.call(t, "get_incidents", map[string]any{"service": "acme"})
	if !strings.Contains(c.text(), "already open when we started watching on 2026-12-12") || strings.Contains(c.text(), "started 2026-12-12 14:50") {
		t.Errorf("get_incidents:\n%s", c.text())
	}

	if s := string(c.Structured); !strings.Contains(s, `"already_open":true`) || !strings.Contains(s, `"first_seen_at":"2026-12-12T14:50:00Z"`) {
		t.Errorf("structured: %s", s)
	}
}

// With a long-running event open, what is said of every service is that none
// has a wide problem.
func TestARegionalEventLeavesNoWideProblemOverMCP(t *testing.T) {
	f := newFixture(t)
	pages, acme := f.cat.Service("pages"), f.cat.Service("acme")

	f.eng.LoadIncidents([]incident.Incident{{ID: 2, ServiceID: acme.ID, Service: "acme", ServiceName: "Acme",
		Severity: status.Degraded, Current: status.Degraded, StartedAt: now.Add(-10 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, LongRunning: true, LongRegions: "Bahrain", OfficialTitle: "EC2 in Bahrain"}}})
	// The one service of the fixture with a problem reads fine again.
	for _, m := range f.cat.Monitors {
		if m.Service == pages.Slug {
			f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now, Region: "bom", Class: probe.OK, HTTP: 200,
				Official: &probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}})
		}
	}

	f.eng.Build(now)

	for name, args := range map[string]map[string]any{"all": {}, "problems": {"problems_only": true}} {
		if got := f.call(t, "list_services", args).text(); !strings.Contains(got, "a wide problem right now.") {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}
