package notify

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An alert gains one line when the provider's page names a cause, in every
// channel's form, and none otherwise.
func TestAnAlertCarriesANamedCauseInItsOwnSentence(t *testing.T) {
	inc := incident.Incident{ID: 7, Service: "acme", ServiceName: "Acme", Severity: status.Partial, Current: status.Partial, StartedAt: t0}
	cause := &incident.Cause{Upstream: "aws", Name: "AWS", Sentence: "Errors due to an ongoing AWS <outage> & more.", URL: "https://status.example.test/i/1", At: t0}
	line := `Acme says AWS caused this: "Errors due to an ongoing AWS <outage> & more." (source: https://status.example.test/i/1)`

	message := func(kind incident.EventKind, c *incident.Cause) Message {
		x := inc
		x.Detail.Cause = c

		if kind == incident.Resolved {
			x.ResolvedAt = t0
		}

		m, err := incidentMessage(incident.Event{Kind: kind, At: t0, Incident: x}, incLink, "https://health.example", t0)
		if err != nil {
			t.Fatal(err)
		}

		return m
	}

	for _, kind := range []incident.EventKind{incident.Opened, incident.Updated, Ongoing} {
		m := message(kind, cause)

		for name, got := range map[string]string{"text": m.Text, "discord": m.Discord, "chat": m.Chat} {
			if strings.Count(got, line) != 1 {
				t.Errorf("%s %s lacks the line:\n%s", kind, name, got)
			}
		}

		if !strings.Contains(m.Slack, "ongoing AWS &lt;outage&gt; &amp; more.") || strings.Contains(m.Slack, "<outage>") {
			t.Errorf("%s slack:\n%s", kind, m.Slack)
		}

		if !strings.Contains(m.HTML, "Acme says AWS caused this") || strings.Contains(m.HTML, "<outage>") {
			t.Errorf("%s html lacks the line, or holds it unescaped", kind)
		}

		var p Payload
		if err := json.Unmarshal(m.Payload, &p); err != nil {
			t.Fatal(err)
		}

		if s := p.Incident.VendorStatement; s == nil || s.Text != cause.Sentence || s.URL != cause.URL || !s.NamesCause {
			t.Errorf("%s payload: %s", kind, m.Payload)
		}
	}

	hidden := *cause
	hidden.Hidden = true

	for name, m := range map[string]Message{
		"none": message(incident.Opened, nil), "hidden": message(incident.Opened, &hidden), "resolved": message(incident.Resolved, cause),
	} {
		if strings.Contains(m.Text+m.HTML+m.Slack+m.Discord+m.Chat, "caused") || strings.Contains(string(m.Payload), "vendor_statement") {
			t.Errorf("%s: a cause is said:\n%s\n%s", name, m.Text, m.Payload)
		}
	}
}
