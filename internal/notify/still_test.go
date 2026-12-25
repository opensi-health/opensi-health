package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The resolved message of one incident does not say the service recovered
// while another problem of it is still there.
func TestAResolvedMessageSaysWhenTheServiceStillHasAProblem(t *testing.T) {
	now := time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)
	inc := incident.Incident{
		ID: 1, Service: "acme", ServiceName: "Acme", Severity: status.Partial, Current: status.Operational,
		StartedAt: now.Add(-time.Hour), ResolvedAt: now, Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Slow answers"},
	}

	for _, still := range []bool{false, true} {
		inc.Detail.StillBad = still

		m, err := incidentMessage(incident.Event{Kind: incident.Resolved, At: now, Incident: inc}, "https://x.test/1", "https://x.test", now)
		if err != nil {
			t.Fatal(err)
		}

		if strings.Contains(m.Text, "still reports a problem") != still || strings.Contains(m.Text, "has recovered") ||
			!strings.Contains(m.Text, "Acme’s status page says the incident “Slow answers” is resolved.") {
			t.Errorf("still %v: %s", still, m.Text)
		}

		if strings.HasPrefix(m.Subject, "Resolved: Acme") == still {
			t.Errorf("still %v: subject %q", still, m.Subject)
		}
	}
}

// Told that an incident is over, its subscribers are told when the provider
// opens it again, and when it ends again; a replay sends nothing more.
func TestI103AReopenedIncidentIsAlertedAgain(t *testing.T) {
	first := event(incident.Opened, status.Major)
	again := event(incident.Updated, status.Major)
	again.Reopened = true
	again.Incident.Detail.Periods = []incident.Period{{From: first.Incident.StartedAt, To: first.Incident.StartedAt.Add(time.Hour)}}
	end := event(incident.Resolved, status.Major)
	end2 := end
	end2.Incident.Detail.Periods = again.Incident.Detail.Periods

	r := newRig(t)
	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	for _, ev := range []incident.Event{first, end, again, end2, again, end2} {
		r.d.HandleIncident(context.Background(), ev)
	}

	again.Incident.Detail.Source = incident.SourceOfficial

	m, err := incidentMessage(again, "https://x.test/1", "https://x.test", again.At)
	if err != nil || !strings.Contains(m.Text, "lists the incident as open again. We show it as a major outage.") {
		t.Errorf("reopened: %v %s", err, m.Text)
	}

	if n := r.mail.count(); n != 4 {
		t.Errorf("%d emails, want 4", n)
	}
}

// Who still shows a problem is said as it is: the page's list, the page, or
// only our own calls. A page that is another company's is named as theirs, and
// no title breaks the line.
func TestAResolvedMessageSaysWhoStillShowsAProblem(t *testing.T) {
	now := time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)

	for by, want := range map[string]string{
		incident.StillListed: "It still lists another open incident.",
		incident.StillPage:   "It still reports a problem.",
		incident.StillCalls:  "Our own checks of Codex still show a problem.",
	} {
		m, err := incidentMessage(incident.Event{Kind: incident.Resolved, At: now, Incident: incident.Incident{
			ID: 1, Service: "codex", ServiceName: "Codex", Severity: status.Partial, StartedAt: now.Add(-time.Hour), ResolvedAt: now,
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Slow\r\nanswers", PageOwner: "OpenAI", StillBad: true, StillBy: by},
		}}, "https://x.test/1", "https://x.test", now)
		if err != nil {
			t.Fatal(err)
		}

		if !strings.HasPrefix(m.Text, "OpenAI’s status page says the incident “Slow answers” is resolved. "+want) || strings.HasPrefix(m.Subject, "Resolved") {
			t.Errorf("%s: %q\n%s", by, m.Subject, m.Text)
		}
	}
}
