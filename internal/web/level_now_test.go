package web

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The home page's alert says what the incident is now, not its worst.
func TestAlertShownSaysTheLevelNow(t *testing.T) {
	now := time.Date(2026, 12, 26, 4, 25, 0, 0, time.UTC)
	eased := &incident.Incident{ServiceName: "Mistral AI", Severity: status.Major, Current: status.Partial, StartedAt: now.Add(-3 * time.Hour)}
	over := &incident.Incident{ServiceName: "Mistral AI", Severity: status.Major, Current: status.Operational, StartedAt: now.Add(-3 * time.Hour), ResolvedAt: now.Add(-time.Hour)}

	for _, c := range []struct {
		inc  *incident.Incident
		want status.Status
	}{{eased, status.Partial}, {over, status.Major}} {
		got := alertShown(&engine.Snapshot{Incidents: []*incident.Incident{c.inc}}, now)
		if got == nil || got.Status != c.want || got.Has != statusClause(c.want) {
			t.Errorf("shown %+v, want %v", got, c.want)
		}
	}
}
