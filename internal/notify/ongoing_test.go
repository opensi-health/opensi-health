package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

func openIncident(sev status.Status) incident.Incident {
	return event(incident.Opened, sev).Incident
}

func TestOngoingIncidentAlertsTheTeamOnce(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	r.team(1, "pro", 7)
	r.team(2, "pro", 7) // has an alert too, but did not just add it
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	hookID := r.channel(t, 1, account.ChannelWebhook, hook.URL, "webhook-signing-secret")
	r.channel(t, 2, account.ChannelEmail, "bob@example.com", "")

	ctx := context.Background()
	inc := openIncident(status.Major)

	r.d.HandleOngoing(ctx, 1, inc)

	if r.mail.count() != 1 || hook.hits() != 1 {
		t.Fatalf("%d emails, %d webhooks; want 1 and 1, to team 1 only", r.mail.count(), hook.hits())
	}

	mail := r.mail.sent[0]
	if mail.To != "ada@example.com" || !strings.Contains(mail.Subject, "already in progress") ||
		!strings.Contains(mail.Text, "started before you set up this alert") {
		t.Fatalf("email = %q to %s:\n%s", mail.Subject, mail.To, mail.Text)
	}

	var p Payload
	if err := json.Unmarshal(hook.bodies[0], &p); err != nil || p.Event != "incident.ongoing" || p.Incident == nil ||
		p.Incident.Status != "major-outage" {
		t.Fatalf("payload = %s, %v", hook.bodies[0], err)
	}

	if d := r.repo.lastOf(hookID); d == nil || d.status != store.DeliverySent || d.Event != string(Ongoing) {
		t.Fatalf("recorded = %+v", d)
	}

	// Again, and after the alert is removed and added back: still one.
	r.d.HandleOngoing(ctx, 1, inc)

	rules, _ := r.repo.AlertRules(ctx, 1)
	_, _ = r.repo.DeleteAlertRule(ctx, 1, rules[0].ID)
	r.team(1, "pro", 7)
	r.d.HandleOngoing(ctx, 1, inc)

	if r.mail.count() != 1 || hook.hits() != 1 {
		t.Fatalf("after repeats: %d emails, %d webhooks; a second alert was sent", r.mail.count(), hook.hits())
	}

	// The incident's own changes still alert as before.
	r.d.HandleIncident(ctx, event(incident.Resolved, status.Major))

	if hook.hits() != 2 {
		t.Fatalf("%d webhooks after it resolved, want 2", hook.hits())
	}
}

func TestOngoingIncidentIsSkipped(t *testing.T) {
	recovering := openIncident(status.Major)
	recovering.Current = status.Operational

	resolved := event(incident.Resolved, status.Major).Incident

	other := openIncident(status.Major)
	other.Detail.Other = "Sora"

	sample := openIncident(status.Major)
	sample.Detail.Sample = true

	long := openIncident(status.Major)
	long.Detail.LongRunning = true

	minor := openIncident(status.Degraded)

	tests := []struct {
		name string
		team uint64
		inc  incident.Incident
	}{
		{"recovering", 1, recovering},
		{"resolved", 1, resolved},
		{"another product", 1, other},
		{"sample", 1, sample},
		{"long-running regional event", 1, long},
		{"below the alert's severity", 1, minor},
		{"team without an alert for it", 2, openIncident(status.Major)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			hook := newReceiver(t)

			r.repo.plans[1] = "pro"
			_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{
				TeamID: 1, ServiceID: 7, Kind: store.RuleStatus, MinSeverity: uint8(status.Partial),
			}, t0)
			r.channel(t, 1, account.ChannelWebhook, hook.URL, "webhook-signing-secret")
			r.team(2, "pro", 8)
			r.channel(t, 2, account.ChannelEmail, "bob@example.com", "")

			r.d.HandleOngoing(context.Background(), tc.team, tc.inc)

			if hook.hits() != 0 || r.mail.count() != 0 {
				t.Fatalf("%d webhooks, %d emails; want none", hook.hits(), r.mail.count())
			}
		})
	}
}

func TestOngoingIncidentOnFreeWaitsForTheDigest(t *testing.T) {
	r := newRig(t)

	r.team(1, "free", 7)
	id := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	r.d.HandleOngoing(context.Background(), 1, openIncident(status.Major))

	if r.mail.count() != 0 {
		t.Fatalf("%d emails on Free, want the digest to carry it", r.mail.count())
	}

	if d := r.repo.lastOf(id); d == nil || !strings.Contains(d.line, "already in progress") {
		t.Fatalf("held = %+v", d)
	}
}
