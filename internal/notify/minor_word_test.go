package notify

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An alert says the provider's mark as the provider's, beside our level.
func TestI80AnAlertOfAMinorIncidentNamesTheProvidersMark(t *testing.T) {
	for _, kind := range []incident.EventKind{incident.Opened, incident.Updated} {
		ev := event(kind, status.Degraded)
		ev.Incident.Detail.Source, ev.Incident.Detail.Impact = incident.SourceOfficial, probe.ImpactMinor
		ev.Incident.Summary = ""

		m, err := incidentMessage(ev, "https://health.example/incidents/1", "https://health.example", t0)
		if err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(m.Text, "The provider marks it minor; we show it as degraded.") || strings.Contains(m.Text, "We show it as") {
			t.Errorf("%v: %q", kind, m.Text)
		}
	}
}
