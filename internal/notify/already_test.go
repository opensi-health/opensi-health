package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An alert about an incident that was open before we watched does not date it,
// or time it, from our own first reading.
func TestAnAlertForAnIncidentAlreadyOpenUsesTheProvidersStart(t *testing.T) {
	for name, vendor := range map[string]time.Time{"given": t0.Add(-200 * 24 * time.Hour), "not given": {}} {
		for _, kind := range []incident.EventKind{incident.Opened, incident.Resolved} {
			ev := event(kind, status.Major)
			ev.Incident.Detail = incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: vendor}
			ev.Incident.OfficialStartedAt = time.Time{}

			m, err := incidentMessage(ev, incLink, "https://health.example", t0)
			if err != nil {
				t.Fatal(err)
			}

			all := m.Text + m.HTML
			if strings.Contains(all, ev.Incident.StartedAt.UTC().Format(stamp)) || strings.Contains(all, "20 minutes") {
				t.Errorf("%s %s: dated from our reading:\n%s", name, kind, m.Text)
			}

			if vendor.IsZero() {
				if !strings.Contains(m.Text, "Started: before we started watching") || strings.Contains(m.Text, "Lasted") ||
					strings.Contains(m.HTML, "It lasted") {
					t.Errorf("%s: %s", kind, m.Text)
				}
			} else if !strings.Contains(m.Text, "Started: "+vendor.Format(stamp)) {
				t.Errorf("%s: %s", kind, m.Text)
			}

			post, _, ok := SocialText(ev, incLink, t0)
			if !ok || strings.Contains(post, "Detected") || strings.Contains(post, "20 minutes") || (vendor.IsZero() && strings.Contains(post, "lasted")) {
				t.Errorf("%s %s post: %q", name, kind, post)
			}
		}
	}
}

// I46: a webhook gives the provider's start as started_at, and says that our
// own reading is only when we first saw it.
func TestI46TheWebhookGivesTheProvidersStart(t *testing.T) {
	ev := event(incident.Opened, status.Major)
	vendor := t0.Add(-200 * 24 * time.Hour)
	ev.Incident.Detail = incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: vendor}

	m, err := incidentMessage(ev, incLink, "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`"started_at":"` + vendor.UTC().Format(time.RFC3339Nano) + `"`,
		`"first_seen_at":"` + ev.Incident.StartedAt.UTC().Format(time.RFC3339Nano) + `"`,
		`"already_open":true`,
	} {
		if !strings.Contains(string(m.Payload), want) {
			t.Errorf("payload lacks %s: %s", want, m.Payload)
		}
	}
}
