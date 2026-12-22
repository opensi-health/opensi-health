package api

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I46 and I47 in the data API: started_at is the provider's start, our reading
// is first_seen_at, and a long-running event is flagged and set apart.
func TestI46AndI47TheAPIGivesTheProvidersStart(t *testing.T) {
	f := newFixture(t)
	acme := f.cat.Service("acme")
	vendor := now.AddDate(0, -9, 0)
	seen := now.Add(-10 * time.Minute)

	f.eng.LoadIncidents([]incident.Incident{
		{ID: 9101, ServiceID: acme.ID, Service: "acme", ServiceName: "Acme AI", Severity: status.Degraded, Current: status.Degraded,
			StartedAt: seen, Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: vendor}},
		{ID: 9102, ServiceID: acme.ID, Service: "acme", ServiceName: "Acme AI", Severity: status.Degraded, Current: status.Degraded,
			StartedAt: seen, Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: vendor,
				LongRunning: true, LongRegions: "Bahrain", OfficialTitle: "EC2 in Bahrain"}},
	})
	f.eng.Build(now)

	body, code, _ := f.get(t, f.service, "good", map[string]string{"slug": "acme"}, nil)
	if code != 200 {
		t.Fatalf("status %d", code)
	}

	long, _ := body["long_running_event"].(map[string]any)
	if long == nil || long["id"] != float64(9102) || long["long_running"] != true || long["long_regions"] != "Bahrain" {
		t.Errorf("long_running_event = %v", long)
	}

	recent, _ := body["recent_incidents"].([]any)
	if len(recent) != 1 || body["open_incident_id"] != float64(9101) {
		t.Fatalf("recent = %v, open %v", recent, body["open_incident_id"])
	}

	got := recent[0].(map[string]any)
	if got["started_at"] != vendor.Format(time.RFC3339) || got["first_seen_at"] != seen.Format(time.RFC3339) || got["already_open"] != true {
		t.Errorf("incident = %v", got)
	}

	if s, _ := got["summary"].(string); !strings.Contains(s, "already open when we started watching") {
		t.Errorf("summary = %q", s)
	}
}
