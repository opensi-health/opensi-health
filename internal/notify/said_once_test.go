package notify

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An alert about an incident read from a page says once what we show it as:
// in its summary, or in its first line where the summary leaves it out.
func TestAnAlertSaysOnceWhatWeShowItAs(t *testing.T) {
	const line = "We show it as a partial outage."

	for _, kind := range []incident.EventKind{incident.Opened, incident.Updated, Ongoing} {
		for _, summary := range []string{
			"The official OpenAI status page says: “Partial System Outage”. " + line,
			"The official OpenAI status page says: “Partial System Outage”.",
		} {
			ev := event(kind, status.Partial)
			ev.Incident.Detail.Source, ev.Incident.Summary = incident.SourceOfficial, summary

			m, err := incidentMessage(ev, "https://health.example/incidents/1", "https://health.example", t0)
			if err != nil {
				t.Fatal(err)
			}

			for name, body := range map[string]string{"email": m.Text, "Slack": m.Slack, "Discord": m.Discord, "Chat": m.Chat} {
				if n := strings.Count(body, line); n != 1 || !strings.Contains(body, "OpenAI’s status page reports a problem.") {
					t.Errorf("%s, %s: said %d times:\n%s", kind, name, n, body)
				}
			}
		}
	}

	// A post has no summary: its one sentence holds it.
	ev := event(incident.Opened, status.Major)
	ev.Incident.Detail.Source, ev.Incident.Summary = incident.SourceOfficial, "We show it as a major outage."

	if text, _, ok := SocialText(ev, "https://health.example/incidents/1", t0); !ok || !strings.Contains(text, "We show it as a major outage") {
		t.Errorf("post: %q", text)
	}
}
