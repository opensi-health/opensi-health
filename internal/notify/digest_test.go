package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The site sends at most DailyEmailCap alert emails a day, counting those
// sent before a restart. Past it an email alert is recorded as capped, the
// team's webhook still gets it, and the cap is logged once.
func TestTheDailyEmailCapStopsEmailNotWebhooks(t *testing.T) {
	r, log := newRig(t), &logSpy{}
	r.d.o.Logger = log
	r.repo.emailsToday = DailyEmailCap - 1
	hook := newReceiver(t)

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "one@example.com", "")
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")
	r.team(2, "pro", 7)
	r.channel(t, 2, account.ChannelEmail, "two@example.com", "")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
	r.d.HandleIncident(context.Background(), event(incident.Updated, status.Major))

	if r.mail.count() != 1 {
		t.Fatalf("%d emails sent with one left today", r.mail.count())
	}

	if hook.hits() != 2 {
		t.Fatalf("%d webhooks; the cap stopped a webhook", hook.hits())
	}

	got := r.repo.outcomes()
	if got[store.DeliveryCapped] != 3 || got[store.DeliverySent] != 3 {
		t.Fatalf("deliveries = %v; want 3 capped emails, 1 sent email and 2 webhooks", got)
	}

	if n := strings.Count(log.text(), "daily cap of 90 alert emails is reached"); n != 1 {
		t.Fatalf("the cap was logged %d times: %q", n, log.text())
	}

	// A day later the count starts again.
	r.repo.emailsToday = 0
	r.d.o.Now = func() time.Time { return t0.Add(24 * time.Hour) }

	if !r.d.takeEmail(context.Background()) {
		t.Fatal("the next day's first email was refused")
	}
}

// A digest is one email per channel, carrying every alert kept for it; the
// cap holds a digest back for the next run, and nothing is lost.
func TestDigestsAreOneEmailPerChannelAndWaitForTheCap(t *testing.T) {
	r := newRig(t)
	r.d.o.EmailCap = 1

	r.team(1, "free", 7)
	r.channel(t, 1, account.ChannelEmail, "one@example.com", "")
	r.team(2, "free", 7)
	r.channel(t, 2, account.ChannelEmail, "two@example.com", "")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
	r.d.HandleIncident(context.Background(), event(incident.Resolved, status.Major))

	if n, err := r.d.SendDigests(context.Background()); err != nil || n != 1 {
		t.Fatalf("SendDigests under a cap of 1 = %d, %v", n, err)
	}

	m := r.mail.sent[0]
	if m.To != "one@example.com" || m.Subject != "OpenSI Health: 2 alerts today" ||
		!strings.Contains(m.Text, "Resolved: ") || !strings.Contains(m.Text, "/app#alerts") {
		t.Fatalf("digest = %+v", m)
	}

	if got := r.repo.outcomes(); got[store.DeliveryDigest] != 2 || got[store.DeliveryDigested] != 2 {
		t.Fatalf("deliveries = %v; want two carried and two waiting", got)
	}

	r.d.o.EmailCap = 10

	if n, err := r.d.SendDigests(context.Background()); err != nil || n != 1 || r.mail.sent[1].To != "two@example.com" {
		t.Fatalf("the next run sent %d, %v", n, err)
	}
}

// A Discord channel gets the alert as Discord markdown, and nobody is
// pinged, whatever the summary says.
func TestDiscordAlertsPingNobody(t *testing.T) {
	r := newRig(t)
	discord := newReceiver(t)

	r.team(1, "free", 7)
	r.channel(t, 1, account.ChannelDiscord, discord.URL, "")

	ev := event(incident.Opened, status.Major)
	ev.Incident.Summary = "@everyone the API is down"

	r.d.HandleIncident(context.Background(), ev)

	if discord.hits() != 1 {
		t.Fatalf("%d Discord messages", discord.hits())
	}

	var body struct {
		Content  string              `json:"content"`
		Mentions map[string][]string `json:"allowed_mentions"`
	}

	if err := json.Unmarshal(discord.bodies[0], &body); err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(body.Content, "**") || body.Mentions == nil || len(body.Mentions["parse"]) != 0 {
		t.Fatalf("Discord body = %s", discord.bodies[0])
	}

	long := discordText("s", strings.Repeat("x", 3*discordMax))
	if n := len([]rune(long)); n != discordMax {
		t.Fatalf("a long message is %d characters, want %d", n, discordMax)
	}
}

func TestAddDiscordChannel(t *testing.T) {
	m, _ := newManager(t)
	m.Resolver = resolver{"discord.com": "162.159.128.233", "discord.com.example.com": "93.184.216.34", "hooks.example.com": "93.184.216.34"}
	ctx := context.Background()

	add := func(u string) error {
		_, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Free, Kind: account.ChannelDiscord, URL: u})

		return err
	}

	if err := add("https://discord.com/api/webhooks/123/TOKEN"); err != nil {
		t.Fatalf("a Discord webhook on Free: %v", err)
	}

	for _, u := range []string{"https://discord.com/channels/1/2", "https://discord.com.example.com/api/webhooks/1/x", "https://hooks.example.com/api/webhooks/1/x"} {
		if err := add(u); err == nil {
			t.Errorf("%s was taken as a Discord webhook", u)
		}
	}
}
