package notify

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An alert for an incident read from a status page says what the page does,
// and keeps our status words as ours.
func TestI108AnAlertFromAPageSaysWhatThePageDoes(t *testing.T) {
	link := "https://health.example/incidents/1"
	say := func(kind incident.EventKind, duration string) string {
		ev := event(kind, status.Major)
		ev.Incident.Detail.Source, ev.Incident.Detail.DurationSource = incident.SourceOfficial, duration

		m, err := incidentMessage(ev, link, "https://health.example", t0)
		if err != nil {
			t.Fatal(err)
		}

		return m.Text
	}

	for _, c := range []struct {
		kind           incident.EventKind
		duration, want string
	}{
		{incident.Opened, "", "OpenAI’s status page reports a problem. We show it as major outage."},
		{incident.Resolved, "posted", "OpenAI’s status page says the incident is resolved."},
		{incident.Resolved, "read", "OpenAI’s status page no longer lists the incident as open."},
	} {
		got := say(c.kind, c.duration)
		if !strings.HasPrefix(got, c.want) || strings.Contains(got, "OpenAI has ") {
			t.Errorf("%v %q: %q", c.kind, c.duration, got)
		}
	}
}
