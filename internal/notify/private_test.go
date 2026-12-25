package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
)

func checkAlert(failing bool) account.PrivateAlert {
	a := account.PrivateAlert{
		TeamID: 1, Plan: account.Pro, TargetID: 9007199254740993, Name: "prod chat", Kind: "llm.openai", Model: "gpt-x",
		Failing: failing, Class: probe.AuthError, Since: t0.Add(-3 * time.Minute), At: t0,
	}
	if !failing {
		a.Class, a.At = probe.OK, t0.Add(42*time.Minute)
	}

	return a
}

// A team hears about its own check on every channel it has, once per
// streak, and again for a later streak.
func TestOwnCheckAlertReachesEachChannelOncePerStreak(t *testing.T) {
	r := newRig(t)
	hook, slack := newReceiver(t), newReceiver(t)

	r.team(1, "pro")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.channel(t, 1, account.ChannelSlack, slack.URL, "")
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")

	// Another team's channels hear nothing.
	r.team(2, "pro")
	r.channel(t, 2, account.ChannelEmail, "other@example.com", "")

	ctx := context.Background()

	for i := 0; i < 3; i++ {
		r.d.HandlePrivate(ctx, checkAlert(true))
	}

	if r.mail.count() != 1 || slack.hits() != 1 || hook.hits() != 1 {
		t.Fatalf("failing: %d emails, %d slack, %d webhooks; want 1 each", r.mail.count(), slack.hits(), hook.hits())
	}

	if r.mail.sent[0].To != "ada@example.com" {
		t.Fatalf("the email went to %q", r.mail.sent[0].To)
	}

	r.d.HandlePrivate(ctx, checkAlert(false))

	later := checkAlert(true)
	later.Since, later.At = t0.Add(time.Hour), t0.Add(time.Hour+3*time.Minute)
	r.d.HandlePrivate(ctx, later)

	if r.mail.count() != 3 || slack.hits() != 3 || hook.hits() != 3 {
		t.Fatalf("recovered and a later streak: %d emails, %d slack, %d webhooks; want 3 each",
			r.mail.count(), slack.hits(), hook.hits())
	}
}

// A free team's own-check alert follows its plan, as for incidents: the
// webhook at once, the email kept for the daily digest.
func TestOwnCheckAlertFollowsThePlansChannels(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	r.team(1, "free")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")

	a := checkAlert(true)
	a.Plan = account.Free

	r.d.HandlePrivate(context.Background(), a)

	if r.mail.count() != 0 || hook.hits() != 1 || r.repo.outcomes()[store.DeliveryDigest] != 1 {
		t.Fatalf("%d emails, %d webhooks, deliveries %v; want the webhook, and the email kept for the digest",
			r.mail.count(), hook.hits(), r.repo.outcomes())
	}
}

func TestOwnCheckMessages(t *testing.T) {
	msg, err := privateMessage(checkAlert(true), "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	if msg.Subject != `Your check "prod chat" is failing` {
		t.Errorf("subject = %q", msg.Subject)
	}

	for _, want := range []string{
		`Your own check "prod chat" on gpt-x failed 3 times in a row.`,
		"Last result: the provider refused your key: it may be revoked, out of credit, or not allowed this model",
		"First failed check: " + t0.Add(-3*time.Minute).UTC().Format(stamp),
		"every service we track: https://health.example/tools",
		"You get this because you added this check. Your checks and alert channels: https://health.example/app/checks",
	} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("the email lacks %q:\n%s", want, msg.Text)
		}
	}

	if strings.Contains(msg.Text, "alert rule") {
		t.Errorf("the email names an alert rule, and no rule sent it:\n%s", msg.Text)
	}

	var p Payload
	if err := json.Unmarshal(msg.Payload, &p); err != nil {
		t.Fatal(err)
	}

	if p.Event != CheckFailing || p.Check == nil || p.Check.ID != "9007199254740993" || p.Check.Result != "auth_error" ||
		p.Check.Model != "gpt-x" || !p.Check.FailingSince.Equal(t0.Add(-3*time.Minute)) || p.Check.RecoveredAt != nil ||
		p.Incident != nil || p.Drift != nil {
		t.Fatalf("webhook payload = %s", msg.Payload)
	}

	back, err := privateMessage(checkAlert(false), "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	if back.Subject != `Recovered: your check "prod chat"` ||
		!strings.Contains(back.Text, `Your own check "prod chat" on gpt-x passes again.`) ||
		!strings.Contains(back.Text, "It was failing for 45 minutes, from ") {
		t.Fatalf("recovered email:\n%s\n%s", back.Subject, back.Text)
	}

	if err := json.Unmarshal(back.Payload, &p); err != nil || p.Event != CheckRecovered || p.Check.RecoveredAt == nil {
		t.Fatalf("recovered payload = %s", back.Payload)
	}
}

// A check's name is the customer's text: it cannot break the subject line or
// Slack's markup.
func TestOwnCheckNameIsText(t *testing.T) {
	a := checkAlert(true)
	a.Name = "prod\r\nBcc: x@example.com <!channel>"

	msg, err := privateMessage(a, "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	if strings.ContainsAny(msg.Subject, "\r\n") || strings.Contains(msg.Slack, "<!channel>") {
		t.Fatalf("subject %q, slack %q", msg.Subject, msg.Slack)
	}
}

// An alert about a paying team's own check carries no line about Pro: the
// team has it.
func TestOwnCheckAlertCarriesNoProLine(t *testing.T) {
	r := newRig(t)
	r.d.o.Upgrade = func() string { return UpgradeLine("https://health.example/", "$19") }

	r.team(1, "pro")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	r.d.HandlePrivate(context.Background(), checkAlert(true))

	if r.mail.count() != 1 || strings.Contains(r.mail.sent[0].Text, "OpenSI Pro") {
		t.Fatalf("%d emails; text:\n%s", r.mail.count(), r.mail.sent[0].Text)
	}
}

func TestTheUpgradeLineCanNameNoPrice(t *testing.T) {
	if line := UpgradeLine("https://health.example/", ""); strings.Contains(line, "from") || !strings.HasSuffix(line, ": https://health.example/pricing") {
		t.Errorf("%q", line)
	}
}
