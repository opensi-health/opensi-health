package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
)

func serviceAlert(event myservices.Event, id uint64, since time.Time) myservices.Alert {
	return myservices.Alert{
		Event: event, TeamID: 1, Plan: "pro", ServiceID: id, Name: "Checkout <API>", Why: "It did not answer within 10 seconds.",
		Count: 3, Since: since, At: since.Add(42 * time.Minute),
	}
}

// A team hears about its own service on every channel once per failure, and
// again for a later one; the other team hears nothing.
func TestOwnServiceAlertReachesEachChannelOncePerFailure(t *testing.T) {
	r := newRig(t)
	hook, slack := newReceiver(t), newReceiver(t)

	r.team(1, "pro")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.channel(t, 1, account.ChannelSlack, slack.URL, "")
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")
	r.team(2, "pro")
	r.channel(t, 2, account.ChannelEmail, "other@example.com", "")

	ctx := context.Background()

	for range 3 {
		r.d.HandleService(ctx, serviceAlert(myservices.Failing, 5, t0))
	}

	if r.mail.count() != 1 || slack.hits() != 1 || hook.hits() != 1 || r.mail.sent[0].To != "ada@example.com" {
		t.Fatalf("failing: %d emails, %d slack, %d webhooks; want 1 each", r.mail.count(), slack.hits(), hook.hits())
	}

	r.d.HandleService(ctx, serviceAlert(myservices.Recovered, 5, t0))
	r.d.TellEnds(ctx)
	r.d.HandleService(ctx, serviceAlert(myservices.Failing, 5, t0.Add(time.Hour)))

	if r.mail.count() != 3 || hook.hits() != 3 {
		t.Fatalf("after a recovery and a later failure: %d emails, %d webhooks; want 3 each", r.mail.count(), hook.hits())
	}
}

// Only the channels picked for a service hear of it, also when the picked
// one is turned off.
func TestOwnServiceAlertGoesWhereItsTeamPicked(t *testing.T) {
	r := newRig(t)
	slack := newReceiver(t)

	r.team(1, "pro")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	id := r.channel(t, 1, account.ChannelSlack, slack.URL, "")
	r.repo.picks = map[uint64][]uint64{5: {id}, 6: {999}}

	r.d.HandleService(context.Background(), serviceAlert(myservices.Failing, 5, t0))
	r.d.HandleService(context.Background(), serviceAlert(myservices.Failing, 6, t0))

	if r.mail.count() != 0 || slack.hits() != 1 {
		t.Fatalf("%d emails, %d slack; want 0 and 1", r.mail.count(), slack.hits())
	}
}

// A service that comes and goes is told about by email once, and its end
// once; the other channels hear each time.
func TestAFlappingServiceTakesTwoEmails(t *testing.T) {
	r := newRig(t)
	slack := newReceiver(t)
	r.team(1, "free")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.channel(t, 1, account.ChannelSlack, slack.URL, "")

	ctx := context.Background()
	at := func(event myservices.Event, minute int) {
		a := serviceAlert(event, 5, t0.Add(time.Duration(minute)*time.Minute))
		a.Plan, a.At = "free", a.Since.Add(3*time.Minute)
		r.d.HandleService(ctx, a)
	}

	for _, minute := range []int{0, 10, 20} {
		at(myservices.Failing, minute)
		at(myservices.Recovered, minute)
	}

	if r.mail.count() != 1 || slack.hits() != 6 {
		t.Fatalf("while it comes and goes: %d emails, %d slack; want 1 and 6", r.mail.count(), slack.hits())
	}

	r.d.TellEnds(ctx)
	r.d.TellEnds(ctx)

	if r.mail.count() != 2 {
		t.Fatalf("%d emails, want the end once", r.mail.count())
	}

	for _, want := range []string{"is answering again", "It stopped answering 3 times in 23 minutes, from 4 Oct 2026 12:00 UTC"} {
		if m := r.mail.sent[1]; !strings.Contains(m.Text, want) {
			t.Errorf("the end lacks %q:\n%s", want, m.Text)
		}
	}

	// An end that nothing follows goes by itself.
	r.d.o.JoinWithin = 20 * time.Millisecond

	at(myservices.Failing, 300)
	at(myservices.Recovered, 300)

	for range 200 {
		if r.mail.count() == 4 {
			break
		}

		time.Sleep(10 * time.Millisecond)
	}

	if r.mail.count() != 4 || !strings.Contains(r.mail.sent[3].Text, "It did not answer for 3 min") {
		t.Fatalf("%d emails, want the end of the later outage", r.mail.count())
	}
}

// On every plan the email goes at once. The last one of the day says so, and
// what comes after waits for the daily email while the other channels hear.
func TestTheLastEmailOfTheDaySaysSo(t *testing.T) {
	for _, plan := range []string{"free", "pro"} {
		r := newRig(t)
		slack := newReceiver(t)
		r.d.o.Upgrade = func() string { return "Pro sends at once: https://health.example/pricing" }
		r.team(1, plan)
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
		r.channel(t, 1, account.ChannelSlack, slack.URL, "")

		ctx, limit := context.Background(), account.LimitsFor(account.ParsePlan(plan)).OwnEmails

		for i := range limit + 3 {
			if m := r.d.OwnMail(ctx, 1, account.ParsePlan(plan)); m.Out != (i >= limit) || m.Used != min(i, limit) || m.Limit != limit {
				t.Errorf("%s, before number %d: %+v", plan, i+1, m)
			}

			a := serviceAlert(myservices.Failing, uint64(10+i), t0)
			a.Plan = plan
			r.d.HandleService(ctx, a)
		}

		if r.mail.count() != limit || slack.hits() != limit+3 {
			t.Fatalf("%s: %d emails, %d slack; want %d and %d", plan, r.mail.count(), slack.hits(), limit, limit+3)
		}

		for i, m := range r.mail.sent {
			said := strings.Contains(m.Text, "Until 00:00 UTC, the next alerts about your projects go out at once only on Slack")
			if said != (i == limit-1) || said != strings.Contains(m.HTML, "Until 00:00 UTC") {
				t.Errorf("%s, email %d says that it is the last: %v", plan, i+1, said)
			}
		}

		if n, err := r.d.SendDigests(ctx); n != 1 || err != nil {
			t.Fatalf("%s: digest: %d, %v", plan, n, err)
		}

		d := r.mail.sent[len(r.mail.sent)-1]
		if strings.Count(d.Text, "is not answering") != 3 {
			t.Errorf("%s: the daily email lacks what waited:\n%s", plan, d.Text)
		}

		if plan == "pro" && (strings.Contains(d.Text, "once a day") || strings.Contains(d.HTML, "Pro sends at once")) {
			t.Errorf("the digest of a Pro team speaks of the Free plan:\n%s", d.Text)
		}

		// A new day, a new allowance, and a restart that remembers it.
		r.d.own = ownMail{}

		if m := r.d.OwnMail(ctx, 1, account.ParsePlan(plan)); !m.Out || m.Used != limit {
			t.Errorf("%s, after a restart: %+v", plan, m)
		}

		r.d.o.Now = func() time.Time { return t0.Add(24 * time.Hour) }

		if m := r.d.OwnMail(ctx, 1, account.ParsePlan(plan)); m.Out || m.Used != 0 {
			t.Errorf("%s, the next day: %+v", plan, m)
		}
	}
}

// With no other channel the last email says where to add one.
func TestTheLastEmailOffersAnotherChannel(t *testing.T) {
	if s := lastEmail(4, "", "https://health.example"); !strings.Contains(s, "email 4 of 4") || !strings.Contains(s, "https://health.example/app/channels#add-channel") {
		t.Error(s)
	}
}

// The free teams share an allowance, and no team's first outage of the day
// is held to it.
func TestFreeTeamsShareAnAllowance(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	send := func(team uint64, n int) {
		for i := range n {
			a := serviceAlert(myservices.Failing, team*100+uint64(i), t0)
			a.TeamID, a.Plan = team, "free"
			r.d.HandleService(ctx, a)
		}
	}

	for team := uint64(1); team <= 13; team++ {
		r.team(team, "free")
		r.channel(t, team, account.ChannelEmail, fmt.Sprintf("a%d@example.com", team), "")
		send(team, 4)
	}

	// Seven teams and a half took 30; the five after them had their first
	// outage.
	if n := r.mail.count(); n != FreeOwnEmails+5*firstOutage {
		t.Errorf("%d emails, want %d", n, FreeOwnEmails+5*firstOutage)
	}

	if m := r.d.OwnMail(ctx, 13, account.Free); !m.Out || m.Used != firstOutage {
		t.Errorf("a team whose next email waits: %+v", m)
	}
}

// Alerts never take the mail that signing in needs.
func TestAlertsLeaveTheSignInMail(t *testing.T) {
	const provider = 100

	if provider-DailyEmailCap < 30 {
		t.Errorf("alerts may take %d of the %d emails a day, which leaves %d to sign in with", DailyEmailCap, provider, provider-DailyEmailCap)
	}
}

// The alert says what the services it uses report, as their word.
func TestOwnServiceAlertSaysWhatItsServicesReport(t *testing.T) {
	r := newRig(t)
	r.d.o.Uses = func(_ context.Context, id uint64) []string {
		if id != 5 {
			return nil
		}

		return []string{"OpenAI’s status page reports a problem, since 4 Oct 11:50 UTC", "Vercel’s status page reports no problem"}
	}

	r.team(1, "free")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	for _, id := range []uint64{5, 6} {
		a := serviceAlert(myservices.Failing, id, t0)
		a.Plan = "free"
		r.d.HandleService(context.Background(), a)
	}

	for _, body := range []string{r.mail.sent[0].Text, r.mail.sent[0].HTML} {
		for _, want := range []string{"What the services it uses report right now", "OpenAI’s status page reports a problem, since 4 Oct 11:50 UTC", "Vercel’s status page reports no problem", "whether that has anything to do with it."} {
			if !strings.Contains(body, want) {
				t.Errorf("the alert lacks %q:\n%s", want, body)
			}
		}
	}

	if strings.Contains(r.mail.sent[1].Text, "services it uses") {
		t.Error("a service with none named speaks of them")
	}
}

// What each alert says, and that every form of it leaves the address out.
func TestOwnServiceAlertWording(t *testing.T) {
	for event, want := range map[myservices.Event][]string{
		myservices.Failing:   {`"Checkout <API>" is not answering`, "failed 3 checks in a row", "It did not answer within 10 seconds.", "from one server", "/app/services\n"},
		myservices.Recovered: {`Recovered: "Checkout <API>"`, "is answering again", "It did not answer for 42 min"},
		myservices.GaveUp:    {`We paused the checks of "Checkout <API>"`, "so we stopped checking it", "https://health.example/app/services/5"},
	} {
		m, err := serviceMessage(serviceAlert(event, 5, t0), serviceExtra{}, "https://health.example", t0)
		if err != nil {
			t.Fatal(err)
		}

		for _, w := range want {
			if !strings.Contains(m.Subject+"\n"+m.Text, w) {
				t.Errorf("event %d lacks %q:\n%s\n%s", event, w, m.Subject, m.Text)
			}
		}

		if strings.Contains(m.HTML, "<API>") || strings.Contains(m.Slack, "<API>") {
			t.Errorf("event %d: the name is not escaped", event)
		}

		var p Payload
		if err := json.Unmarshal(m.Payload, &p); err != nil || p.OwnService == nil || p.OwnService.ID != "5" || p.Event != serviceEvents[event] {
			t.Fatalf("payload %s: %v", m.Payload, err)
		}

		if (p.OwnService.RecoveredAt != nil) != (event == myservices.Recovered) {
			t.Errorf("event %d: recovered_at %v", event, p.OwnService.RecoveredAt)
		}
	}
}
