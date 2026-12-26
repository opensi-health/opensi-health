package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An alert on what only our checks of an API server found says whose checks
// they are and what they check.
func TestAnAlertFromAServerCheckSaysSo(t *testing.T) {
	now := time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)

	for _, c := range []struct {
		kind    incident.EventKind
		current status.Status
		want    string
	}{
		{incident.Opened, status.Major, "Our checks of Acme show a major outage: its API server does not answer them."},
		{Ongoing, status.Major, "Our checks of Acme show a major outage: its API server does not answer them. It began before this alert was set up or changed"},
		{incident.Updated, status.Partial, "The incident on Acme changed: our checks now show a partial outage."},
		{incident.Resolved, status.Operational, "Acme’s API server answers our checks again."},
	} {
		inc := incident.Incident{ID: 1, Service: "acme", ServiceName: "Acme", Severity: status.Major, Current: c.current, StartedAt: now, Detail: incident.Detail{Reach: true}}
		if c.kind == incident.Resolved {
			inc.ResolvedAt = now
		}

		m, err := incidentMessage(incident.Event{Kind: c.kind, At: now, Incident: inc}, "https://x.test/1", "https://x.test", now)
		if err != nil || !strings.HasPrefix(m.Text, c.want) || strings.Contains(m.Text, "Acme has") {
			t.Errorf("%s: %v\n%s", c.kind, err, m.Text)
		}
	}
}
