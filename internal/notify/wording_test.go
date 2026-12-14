package notify

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// The site's wording rule for what an alert and a public post say: "Super
// Intelligence" in full, never "AI", "artificial intelligence" or "SI".
func TestNoAlertOrPostSaysAIOrSI(t *testing.T) {
	read := func(what, text string) {
		t.Helper()

		if strings.TrimSpace(text) == "" {
			t.Errorf("%s: nothing to read", what)
		}

		for _, s := range wording.Slips(text) {
			t.Errorf("%s: %q", what, s)
		}
	}

	n := 0

	for _, kind := range []incident.EventKind{incident.Opened, incident.Updated, incident.Resolved} {
		for _, sev := range []status.Status{status.Degraded, status.Partial, status.Major} {
			ev := event(kind, sev)
			what := string(kind) + " " + sev.Label()

			msg, err := incidentMessage(ev, "https://health.example/incidents/1", "https://health.example", t0)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}

			read(what+" email subject", msg.Subject)
			read(what+" email body", msg.Text)
			read(what+" Slack", msg.Slack)
			read(what+" webhook", string(msg.Payload))

			n++

			if text, _, ok := SocialText(ev, "https://health.example/incidents/1", t0); ok {
				read(what+" social post", text)

				n++
			}
		}
	}

	msg, err := driftMessage(DriftEvent{Service: "openai", ServiceName: "OpenAI", Model: "gpt-x", At: t0, Score: 81, Baseline: 92, Summary: "Score fell 11 points against its 14-day average."},
		"https://health.example/drift", "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	read("drift email subject", msg.Subject)
	read("drift email body", msg.Text)
	read("drift Slack", msg.Slack)
	read("drift webhook", string(msg.Payload))

	if n < 12 {
		t.Fatalf("only %d messages and posts were read", n)
	}
}
