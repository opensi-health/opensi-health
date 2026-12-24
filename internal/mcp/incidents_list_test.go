package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The first line of get_incidents counts what there is, not what the limit
// let through, and the list goes by the starts it prints.
func TestGetIncidentsCountsAndOrders(t *testing.T) {
	f := newFixture(t)
	acme := f.cat.Service("acme")

	inc := func(id uint64, seen, vendor time.Duration) incident.Incident {
		return incident.Incident{ID: id, ServiceID: acme.ID, Service: "acme", ServiceName: "Acme", Severity: status.Degraded, Current: status.Degraded,
			StartedAt: now.Add(-seen), Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: now.Add(-vendor)}}
	}

	// Read in the order 1, 2, 3; begun in the order 3, 1, 2.
	f.eng.LoadIncidents([]incident.Incident{inc(1, 30*time.Minute, 48*time.Hour), inc(2, 20*time.Minute, 2*time.Hour), inc(3, 10*time.Minute, 200*time.Hour)})
	f.eng.Build(now)

	got := f.call(t, "get_incidents", map[string]any{"service": "acme"}).text()
	if !strings.HasPrefix(got, "3 incidents of Acme, open now or first seen since ") {
		t.Errorf("all: %s", got)
	}

	if a, b, c := strings.Index(got, "/incidents/2"), strings.Index(got, "/incidents/1"), strings.Index(got, "/incidents/3"); a < 0 || a > b || b > c {
		t.Errorf("not in the order of the starts it prints:\n%s", got)
	}

	for limit, want := range map[int]string{1: "The newest of 3 incidents of Acme", 2: "The 2 newest of 3 incidents of Acme"} {
		if got := f.call(t, "get_incidents", map[string]any{"service": "acme", "limit": limit}).text(); !strings.HasPrefix(got, want) {
			t.Errorf("limit %d: %s", limit, got)
		}
	}
}

// "No incidents" is said only of the time we have watched, and not at all of
// a service with no source.
func TestGetIncidentsClaimsNoTimeWeDidNotWatch(t *testing.T) {
	f := newFixture(t)

	if got := f.call(t, "get_incidents", map[string]any{"service": "acme"}).text(); !strings.HasPrefix(got, "No incidents of Acme since we started watching on 2026-12-12.") {
		t.Errorf("acme: %s", got)
	}

	if got := f.call(t, "get_incidents", map[string]any{"service": "acme", "since": now.Format(time.RFC3339)}).text(); !strings.HasPrefix(got, "No incidents of Acme since "+now.Format("2006-01-02 15:04 UTC")) {
		t.Errorf("acme since now: %s", got)
	}

	if got := f.call(t, "get_incidents", map[string]any{"service": "ghost"}).text(); !strings.HasPrefix(got, "We can’t tell.") || strings.Contains(got, "No incidents") {
		t.Errorf("ghost: %s", got)
	}
}
