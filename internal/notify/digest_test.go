package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/myservices"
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
	r.d.HandleIncident(context.Background(), event(incident.Updated, status.Partial))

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

	if n := strings.Count(log.text(), "daily cap of 70 emails is reached"); n != 1 {
		t.Fatalf("the cap was logged %d times: %q", n, log.text())
	}

	// A day later the count starts again.
	r.repo.emailsToday = 0
	r.d.o.Now = func() time.Time { return t0.Add(24 * time.Hour) }

	if !r.d.takeEmail(context.Background(), 0, forPaid) {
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
	if m.To != "one@example.com" || m.Subject != "2 new alerts: OpenAI" ||
		!strings.Contains(m.Text, "Resolved: ") || !strings.Contains(m.Text, "/app/alerts") {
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

// The weekly email may use half of the day's cap, whatever the cap is, and
// never more than is left of it. A unit given back is there again, that day.
func TestTheWeeklyEmailsHalfOfTheCap(t *testing.T) {
	r, ctx := newRig(t), context.Background()

	now := t0
	r.d.o.Now = func() time.Time { return now }

	weekly := func() int {
		n := 0
		for ; n < 200; n++ {
			if _, ok := r.d.TakeWeekly(ctx); !ok {
				break
			}
		}

		return n
	}

	r.d.o.EmailCap = 11
	if n := weekly(); n != 5 {
		t.Fatalf("under a cap of 11 the weekly email got %d", n)
	}

	// Alerts have the other six.
	for i := 0; i < 6; i++ {
		if !r.d.takeEmail(ctx, 0, forPaid) {
			t.Fatalf("alert %d was refused", i+1)
		}
	}

	if r.d.takeEmail(ctx, 0, forPaid) {
		t.Fatal("a twelfth email was allowed")
	}

	// Alerts first: the weekly email gets only what is left.
	now = now.Add(24 * time.Hour)

	for i := 0; i < 9; i++ {
		r.d.takeEmail(ctx, 0, forPaid)
	}

	// The last two of eleven are kept for paying teams.
	if n := weekly(); n != 0 {
		t.Fatalf("after 9 alerts of 11 the weekly email got %d", n)
	}

	now = now.Add(24 * time.Hour)
	r.d.o.EmailCap = 2

	back, ok := r.d.TakeWeekly(ctx)
	if !ok {
		t.Fatal("refused the first of the day")
	}

	back()

	again, ok := r.d.TakeWeekly(ctx)
	if !ok {
		t.Fatal("the unit given back is not there")
	}

	// Given back after midnight, it is not added to the new day.
	now = now.Add(24 * time.Hour)

	if n := weekly(); n != 1 {
		t.Fatalf("the new day gave %d", n)
	}

	again()

	if _, ok := r.d.TakeWeekly(ctx); ok {
		t.Fatal("yesterday's unit was given to today")
	}

	r.d.o.EmailCap = -1
	if n := weekly(); n != 200 {
		t.Fatalf("with no cap the weekly email got %d", n)
	}
}

// ownAlerts raises n failures of one team.
func ownAlerts(r *rig, team uint64, plan string, n int) {
	for i := range n {
		a := serviceAlert(myservices.Failing, team*100+uint64(i), t0)
		a.TeamID, a.Plan = team, plan
		r.d.HandleService(context.Background(), a)
	}
}

// The last emails of the day are for paying teams: a free team's digest that
// finds no room does not hold theirs back.
func TestADigestWithoutRoomForFreeStillGoesToPaidTeams(t *testing.T) {
	r := newRig(t)
	r.team(1, "free")
	r.team(2, "pro")
	r.channel(t, 1, account.ChannelEmail, "free@example.com", "")
	r.channel(t, 2, account.ChannelEmail, "pro@example.com", "")

	ownAlerts(r, 1, "free", 6)
	ownAlerts(r, 2, "pro", 22)

	r.d.budget.used = 55

	if n, err := r.d.SendDigests(context.Background()); n != 1 || err != nil || r.mail.sent[r.mail.count()-1].To != "pro@example.com" {
		t.Errorf("%d digests, %v", n, err)
	}
}

// Sign-ins come out of the same mail, and the ceiling for own services gives
// way with the day's cap.
func TestOwnServicesLeaveStatusAlertsAShareOnADayOfSignIns(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	for range 60 {
		r.d.TakeSignIn(ctx)
	}

	for _, team := range []uint64{1, 2} {
		r.team(team, "pro")
		r.channel(t, team, account.ChannelEmail, "a@example.com", "")
		ownAlerts(r, team, "pro", 20)
	}

	if r.mail.count() != ownEmailsLeast || !r.d.takeEmail(ctx, 0, forPaid) || !r.d.takeEmail(ctx, 0, forFree) {
		t.Errorf("%d emails about own services of the %d the day has", r.mail.count(), ProviderDay-60)
	}
}

// Copies of what visitors wrote come out of the same mail as everything else,
// and leave the last emails of the day to the alerts of paying teams.
func TestN5CopiesOfMessagesLeaveTheReserve(t *testing.T) {
	r := newRig(t)
	r.repo.emailsToday = DailyEmailCap - PaidReserve - 1
	ctx := context.Background()

	back, ok := r.d.TakeLetter(ctx)
	if !ok {
		t.Fatal("an email that is left was refused")
	}

	if _, ok := r.d.TakeLetter(ctx); ok {
		t.Error("a copy took an email of the reserve")
	}

	back()

	if _, ok := r.d.TakeLetter(ctx); !ok {
		t.Error("an email given back is not there")
	}

	if !r.d.takeEmail(ctx, 0, forPaid) {
		t.Error("an alert to a paying team was refused")
	}
}

// What the page for operators says is left today is what a press then gets, of
// each of the two shares.
func TestN8WhatThePageSaysIsLeftIsWhatIsTaken(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct{ cap, used int }{{0, 0}, {0, 40}, {0, 69}, {20, 0}, {20, 12}, {2, 0}, {1, 0}} {
		for _, list := range []bool{true, false} {
			r := newRig(t)
			r.d.o.EmailCap = tc.cap

			for range tc.used {
				r.d.takeEmail(ctx, 0, forPaid)
			}

			take := r.d.TakeLetter
			if list {
				take = r.d.TakeWritten
			}

			said, got := r.d.EmailsLeft(ctx, list), 0
			for ; got < 200; got++ {
				if _, ok := take(ctx); !ok {
					break
				}
			}

			if said != got || r.d.EmailsLeft(ctx, list) != 0 {
				t.Errorf("cap %d, %d used, list %v: %d left, but %d were given", tc.cap, tc.used, list, said, got)
			}
		}
	}

	// However much is written to a list, the weekly email keeps its part, and
	// one that is given back can be taken again.
	r := newRig(t)
	r.d.o.EmailCap = 40

	var back func()

	for {
		b, ok := r.d.TakeWritten(ctx)
		if !ok {
			break
		}

		back = b
	}

	if back(); r.d.EmailsLeft(ctx, true) != 1 || r.d.WrittenDay(ctx) != 10 {
		t.Errorf("one given back: %d left of %d", r.d.EmailsLeft(ctx, true), r.d.WrittenDay(ctx))
	}

	for i := range 11 {
		if _, ok := r.d.TakeWeekly(ctx); !ok {
			t.Fatalf("the weekly email got %d", i)
		}
	}

	r.d.o.EmailCap = -1

	if n := r.d.EmailsLeft(ctx, true); n != -1 {
		t.Errorf("without a cap %d are left", n)
	}
}

// Codes that anybody can ask for stop once half of what alerts on Free share of
// the day is used.
func TestCodesLeaveHalfTheDayToFreeAlerts(t *testing.T) {
	r := newRig(t)
	r.repo.emailsToday = (DailyEmailCap-PaidReserve)/2 - 1
	ctx := context.Background()

	back, ok := r.d.TakeCode(ctx)
	if !ok {
		t.Fatal("an email that is left was refused")
	}

	if _, ok := r.d.TakeCode(ctx); ok {
		t.Error("a code took from the other half")
	}

	back()

	if _, ok := r.d.TakeCode(ctx); !ok {
		t.Error("an email given back is not there")
	}

	if !r.d.takeEmail(ctx, 0, forFree) {
		t.Error("an alert on Free was refused")
	}
}
