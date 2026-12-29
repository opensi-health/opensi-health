package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Where the one model we call of several is all that fails, the subject and
// the first sentence of an alert name it, and so does what is left when
// another incident closes.
func TestAnAlertNamesTheOneModelCalled(t *testing.T) {
	now := time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)
	inc := incident.Incident{
		ID: 1, Service: "anthropic", ServiceName: "Anthropic", Severity: status.Partial, Current: status.Partial, StartedAt: now.Add(-time.Hour),
		Detail: incident.Detail{Models: []string{"Claude Haiku 5.5"}, Lone: "Claude Haiku 5.5"},
	}

	m, err := incidentMessage(incident.Event{Kind: incident.Opened, At: now, Incident: inc}, "https://x.test/1", "https://x.test", now)
	if err != nil {
		t.Fatal(err)
	}

	const name = "Anthropic’s Claude Haiku 5.5"
	if !strings.HasPrefix(m.Subject, name+":") || !strings.HasPrefix(m.Text, name+" has a partial outage.") {
		t.Errorf("%q\n%s", m.Subject, m.Text)
	}

	inc.ResolvedAt, inc.Current = now, status.Operational
	inc.Detail = incident.Detail{Source: incident.SourceOfficial, StillBad: true, StillBy: incident.StillCalls, StillModel: "Claude Haiku 5.5"}

	m, err = incidentMessage(incident.Event{Kind: incident.Resolved, At: now, Incident: inc}, "https://x.test/1", "https://x.test", now)
	if err != nil || !strings.Contains(m.Text, "Our calls to Claude Haiku 5.5 still show a problem.") {
		t.Errorf("%v %s", err, m.Text)
	}
}

// A page that never listed the incident is not said to have dropped it from a
// list, while our calls still fail.
func TestAHeadlineThatEndsIsNotSaidToBeUnlisted(t *testing.T) {
	now := time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)

	m, err := incidentMessage(incident.Event{Kind: incident.Resolved, At: now, Incident: incident.Incident{
		ID: 1, Service: "anthropic", ServiceName: "Anthropic", Severity: status.Partial, StartedAt: now.Add(-time.Hour), ResolvedAt: now,
		Detail: incident.Detail{
			Source: incident.SourceOfficial, DurationSource: incident.DurationRead,
			StillBad: true, StillBy: incident.StillCalls, StillModel: "Claude Haiku 5.5",
		},
	}}, "https://x.test/1", "https://x.test", now)
	if err != nil || !strings.HasPrefix(m.Text, "Anthropic’s status page reported no problem. Our calls to Claude Haiku 5.5 still show a problem.") {
		t.Errorf("%v %s", err, m.Text)
	}
}
