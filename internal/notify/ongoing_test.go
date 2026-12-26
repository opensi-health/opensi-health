package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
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
		!strings.Contains(mail.Text, "It began before this alert was set up or changed, so you hear of it now.") {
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
	_, _ = r.repo.DeleteAlertRules(ctx, 1, []uint64{rules[0].ID})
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

// An alert that is put back or changed during an incident tells only the
// channels that have not heard of the incident: one told when it opened is
// not told again, one whose alert failed or that is new to the alert is.
func TestOngoingIncidentIsNotToldTwice(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	old, down, added := newReceiver(t), newReceiver(t), newReceiver(t)
	answers := func(code int) {
		down.mu.Lock()
		defer down.mu.Unlock()

		down.status = code
	}

	answers(http.StatusInternalServerError)

	r.team(1, "pro", 7)

	oldID := r.channel(t, 1, account.ChannelWebhook, old.URL, "webhook-signing-secret")
	downID := r.channel(t, 1, account.ChannelWebhook, down.URL, "webhook-signing-secret")

	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))

	if old.hits() != 1 || r.repo.lastOf(downID).status != store.DeliveryFailed {
		t.Fatalf("the incident opened: %d webhooks, the other channel is %s", old.hits(), r.repo.lastOf(downID).status)
	}

	// The alert goes to one more channel, and the broken one works again.
	addedID := r.channel(t, 1, account.ChannelWebhook, added.URL, "webhook-signing-secret")
	answers(http.StatusOK)
	tried := down.hits()

	for range 3 {
		r.d.HandleOngoing(ctx, 1, openIncident(status.Major))
	}

	if old.hits() != 1 || added.hits() != 1 || down.hits() != tried+1 {
		t.Errorf("webhooks = %d, %d and %d, want 1, 1 and %d", old.hits(), added.hits(), down.hits(), tried+1)
	}

	if d := r.repo.lastOf(oldID); d.Event != string(incident.Opened) {
		t.Errorf("the channel that knew was told again: %+v", d)
	}

	if d := r.repo.lastOf(addedID); d.Event != string(Ongoing) || d.status != store.DeliverySent {
		t.Errorf("the new channel got %+v", d)
	}

	// Told that it is over, and then its provider opens it again: that is
	// news, once.
	r.d.HandleIncident(ctx, event(incident.Resolved, status.Major))

	again := openIncident(status.Major)
	again.Detail.Periods = append(again.Detail.Periods, incident.Period{})
	had := added.hits()

	r.d.HandleOngoing(ctx, 1, again)
	r.d.HandleOngoing(ctx, 1, again)

	if added.hits() != had+1 {
		t.Errorf("an incident opened again was told %d times, want 1", added.hits()-had)
	}
}

// When it cannot be read who was told, nobody is told a second time.
func TestOngoingIncidentWhenStorageFails(t *testing.T) {
	r, log := newRig(t), &logSpy{}
	r.d.repo, r.d.o.Logger = failingRepo{fakeRepo: r.repo, told: errors.New("database is down")}, log

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.d.HandleOngoing(context.Background(), 1, openIncident(status.Major))

	if r.mail.count() != 0 || !strings.Contains(log.text(), "who was told of incident") {
		t.Errorf("%d emails, log %q", r.mail.count(), log.text())
	}
}
