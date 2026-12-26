package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
)

func many(n int, event myservices.Event) []myservices.Alert {
	var out []myservices.Alert

	for i := range n {
		a := serviceAlert(event, uint64(100+i), t0)
		a.Name = fmt.Sprintf("Shop <%d>", i)
		out = append(out, a)
	}

	return out
}

// Many services that change at once are one message on each channel a person
// reads, one call each on a webhook, and nothing the second time.
func TestSC7ManyServicesAreOneMessage(t *testing.T) {
	r := newRig(t)
	hook, slack, picked := newReceiver(t), newReceiver(t), newReceiver(t)

	r.team(1, "pro")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.channel(t, 1, account.ChannelSlack, slack.URL, "")
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")
	other := r.channel(t, 1, account.ChannelDiscord, picked.URL, "")
	r.team(2, "pro")
	r.channel(t, 2, account.ChannelEmail, "other@example.com", "")

	// Two of the thirty go only to Discord.
	r.repo.picks = map[uint64][]uint64{100: {other}, 101: {other}}

	alerts := append(many(30, myservices.Failing), many(1, myservices.Recovered)...)

	for range 2 {
		_ = r.d.HandleServices(context.Background(), alerts)
	}

	if r.mail.count() != 1 || slack.hits() != 1 || picked.hits() != 1 || hook.hits() != 28 {
		t.Fatalf("%d emails, %d Slack, %d Discord, %d webhook calls; want 1, 1, 1 and 28", r.mail.count(), slack.hits(), picked.hits(), hook.hits())
	}

	m := r.mail.sent[0]
	if m.To != "ada@example.com" || !strings.Contains(m.Subject, "28 of your services are failing our checks") {
		t.Errorf("to %s: %q", m.To, m.Subject)
	}

	for _, want := range []string{"Shop <2>: Failing since", "And 3 more.", "look first at what they share"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("the email lacks %q:\n%s", want, m.Text)
		}
	}

	if strings.Contains(m.Text, "Shop <0>") || strings.Contains(m.HTML, "<2>") {
		t.Error("it names a service of another channel, or a name is not escaped")
	}

	// One that came on its own before is left out of the message, and one
	// message counts as one email of the day, whatever it names.
	back := many(6, myservices.Recovered)
	r.d.HandleService(context.Background(), back[2])
	_ = r.d.HandleServices(context.Background(), back)

	// Its email waits for it to fail again, as it would have by itself.
	if m := r.mail.sent[len(r.mail.sent)-1]; r.mail.count() != 2 || m.Subject != "3 of your services are back" || strings.Contains(m.Text, "Shop <2>") {
		t.Errorf("%d emails; the last is %q:\n%s", r.mail.count(), m.Subject, m.Text)
	}

	r.d.TellEnds(context.Background())

	if m := r.mail.sent[len(r.mail.sent)-1]; r.mail.count() != 3 || !strings.HasPrefix(m.Subject, "Recovered: Shop <2>, after ") {
		t.Errorf("%d emails; the last is %q", r.mail.count(), m.Subject)
	}
}

// Free's allowance of emails is held to: a message counts as one, the last
// one says that it is, and what comes after waits for the daily email.
func TestManyServicesAreOneOfTheDaysEmails(t *testing.T) {
	r := newRig(t)
	r.team(1, "free")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	limit := account.LimitsFor(account.Free).OwnEmails

	for i := range limit + 1 {
		alerts := many(5, myservices.Failing)
		for k := range alerts {
			alerts[k].Plan, alerts[k].Since = "free", t0.Add(time.Duration(i)*time.Hour)
		}

		if err := r.d.HandleServices(context.Background(), alerts); err != nil {
			t.Fatal(err)
		}
	}

	if r.mail.count() != limit || !strings.Contains(r.mail.sent[limit-1].Text, fmt.Sprintf("the last of today’s %d emails", limit)) {
		t.Fatalf("%d emails, want %d; the last:\n%s", r.mail.count(), limit, r.mail.sent[r.mail.count()-1].Text)
	}

	if n, err := r.d.SendDigests(context.Background()); n != 1 || err != nil || strings.Count(r.mail.sent[limit].Text, "is failing our checks") != 5 {
		t.Errorf("%d digests, %v:\n%s", n, err, r.mail.sent[r.mail.count()-1].Text)
	}
}

// Where a delivery cannot be claimed the caller hears of it and comes again;
// who has heard it does not twice.
func TestServicesThatCouldNotBeToldComeAgain(t *testing.T) {
	for n, bad := range map[int]failingRepo{
		1: {channels: errors.New("the database is away")},
		4: {insert: errors.New("the database is away")},
	} {
		r := newRig(t)
		slack := newReceiver(t)

		r.team(1, "pro")
		r.channel(t, 1, account.ChannelSlack, slack.URL, "")

		good := r.d.repo
		bad.fakeRepo = r.repo
		r.d.repo = bad

		if err := r.d.HandleServices(context.Background(), many(n, myservices.Failing)); err == nil || slack.hits() != 0 {
			t.Fatalf("%d: %v, %d messages", n, err, slack.hits())
		}

		r.d.repo = good

		for range 2 {
			if err := r.d.HandleServices(context.Background(), many(n, myservices.Failing)); err != nil || slack.hits() != 1 {
				t.Fatalf("%d, again: %v, %d messages", n, err, slack.hits())
			}
		}
	}
}
