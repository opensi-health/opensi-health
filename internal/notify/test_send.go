package notify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// EventTest is the event of a test delivery, in alert_deliveries and in the
// webhook body.
const EventTest = "test"

const testSubject = "Your test alert arrived"

// Refusals SendTest returns before anything is sent, worded for the page.
var (
	ErrNoChannel   = httpx.NotFound("That channel was not found. It may have been removed.")
	ErrLeft        = httpx.BadRequest("Nothing is sent to that address: this person left the team. You can remove the channel.")
	ErrTestsUsedUp = httpx.TooMany("That is all the tests by email for today. Alerts still go out.")
	ErrTestTooSoon = httpx.TooMany("A test was sent to this channel in the last minute. Wait a minute and try again.")
)

// SendTest sends one test alert to a team's channel now and records the
// outcome like any alert, so the channel list shows it. One test per channel
// a minute: the dedupe key holds the minute. plan is the team's: an email
// says when that plan's real alerts come. A nil error means the endpoint
// accepted it; any other error is the reason, safe to show.
func (d *Dispatcher) SendTest(ctx context.Context, teamID, channelID uint64, plan account.Plan) error {
	return d.sendTest(ctx, teamID, channelID, plan, d.attempt)
}

func (d *Dispatcher) sendTest(ctx context.Context, teamID, channelID uint64, plan account.Plan,
	attempt func(context.Context, store.AlertChannel, Message) error) error {
	list, err := d.repo.EnabledChannels(ctx, teamID)
	if err != nil {
		return err
	}

	var c store.AlertChannel

	for _, x := range list {
		if x.ID == channelID {
			c = x
		}
	}

	if c.ID == 0 {
		return ErrNoChannel
	}

	if c.Left {
		return ErrLeft
	}

	return d.testChannel(ctx, c, plan, attempt)
}

// testChannel sends a test to a channel, whether or not it is on.
func (d *Dispatcher) testChannel(ctx context.Context, c store.AlertChannel, plan account.Plan,
	attempt func(context.Context, store.AlertChannel, Message) error) error {
	teamID := c.TeamID
	now := d.o.Now()

	id, fresh, err := d.repo.InsertDelivery(ctx, store.Delivery{
		TeamID: teamID, ChannelID: c.ID, Event: EventTest,
		DedupeKey: DedupeKey(0, c.ID, teamID, EventTest, now.UTC().Format("2006-01-02T15:04")),
		Subject:   testSubject, Channel: account.ChannelName(c),
	}, now)
	if err != nil {
		return err
	}

	if !fresh {
		return ErrTestTooSoon
	}

	rec, cancel := recording(ctx)
	defer cancel()

	if c.Kind == account.ChannelEmail && !d.takeTest(teamID, now) {
		_ = d.repo.FinishDelivery(rec, id, store.DeliveryCapped, "the day's tests by email are used up", d.o.Now())

		return ErrTestsUsedUp
	}

	if c.Kind == account.ChannelEmail && !d.takeEmail(ctx, c.TeamID, forTest) {
		_ = d.repo.FinishDelivery(rec, id, store.DeliveryCapped, capReached, d.o.Now())

		return errors.New(capReached)
	}

	msg, err := testMessage(d.o.BaseURL, now, c.Kind == account.ChannelEmail && !account.InstantEmail(plan), d.o.Uses != nil)
	if err == nil {
		err = attempt(ctx, c, msg)
	}

	outcome, text := store.DeliverySent, ""
	if err != nil {
		outcome, text = store.DeliveryFailed, safeError(err)
		d.o.Logger.Errorf("notify: test to %s channel %d of team %d failed: %s", c.Kind, c.ID, teamID, text)
	}

	if ferr := d.repo.FinishDelivery(rec, id, outcome, text, d.o.Now()); ferr != nil {
		d.o.Logger.Errorf("notify: recording delivery %d: %v", id, ferr)
	}

	if err != nil {
		return errors.New(text)
	}

	return nil
}

// testMessage is the test alert: plainly a test, in each channel's form. daily
// is set for a channel whose real alerts wait for the daily email; own, where
// teams have projects of their own, whose alerts do not.
func testMessage(baseURL string, now time.Time, daily, own bool) (Message, error) {
	manage := strings.TrimRight(baseURL, "/") + "/app/channels"
	subject := testSubject
	body := "This was only a test, and it worked. Real alerts from OpenSI Health will arrive here the same way."
	if daily {
		body = "This was only a test, and it worked. On your plan, alerts from OpenSI Health come here once a day, in one email."
		if own {
			body = "This was only a test, and it worked. Alerts about your own services come here at once. " +
				"On your plan, those about the services we track come once a day, in one email."
		}
	}

	raw, err := json.Marshal(Payload{Event: EventTest, SentAt: now.UTC()})
	if err != nil {
		return Message{}, err
	}

	return Message{
		Subject: subject,
		Text:    body + "\n\nYour alert channels: " + manage + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "Nothing is wrong. This address is ready for real alerts.",
			Heading:   "This address is ready",
			Lead:      []string{body},
			Button:    mailtpl.Link{Label: "See your alert channels", URL: manage},
			Why:       "You get this because you asked for a test, on OpenSI Health or in an app you connected to it.",
		}),
		Slack:   "*" + slackEscape(subject) + "*\n" + slackEscape(body),
		Discord: discordText(subject, body),
		Chat:    chatText(subject, body),
		Payload: raw,
		Link:    manage,
	}, nil
}

// TestEmails is how many tests a team gets by email in a day (UTC). They come
// out of the same day's mail as everybody's alerts.
const TestEmails = 5

// takeTest counts one test by email of a team. The count is this process's
// own: after a restart it starts anew, and the site's cap still holds.
func (d *Dispatcher) takeTest(teamID uint64, now time.Time) bool {
	d.testMu.Lock()
	defer d.testMu.Unlock()

	if day := now.UTC().Format(time.DateOnly); day != d.testDay {
		d.testDay, d.tests = day, map[uint64]int{}
	}

	if d.tests[teamID] >= TestEmails {
		return false
	}

	d.tests[teamID]++

	return true
}
