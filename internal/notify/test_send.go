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

// Refusals SendTest returns before anything is sent, worded for the page.
var (
	ErrNoChannel   = httpx.NotFound("That channel was not found. It may have been removed.")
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
	}, now)
	if err != nil {
		return err
	}

	if !fresh {
		return ErrTestTooSoon
	}

	rec, cancel := recording(ctx)
	defer cancel()

	if c.Kind == account.ChannelEmail && !d.takeEmail(ctx) {
		_ = d.repo.FinishDelivery(rec, id, store.DeliveryCapped, capReached, d.o.Now())

		return errors.New(capReached)
	}

	msg, err := testMessage(d.o.BaseURL, now, c.Kind == account.ChannelEmail && !account.InstantEmail(plan))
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
// is set for a channel whose real alerts wait for the daily email.
func testMessage(baseURL string, now time.Time, daily bool) (Message, error) {
	manage := strings.TrimRight(baseURL, "/") + "/app/channels"
	subject := "Test alert from OpenSI Health"
	body := "This is a test. Your alert channel works: real alerts will arrive here the same way."
	if daily {
		body = "This is a test. Your alert channel works. On your plan, alerts by email come once a day, in one mail."
	}

	raw, err := json.Marshal(Payload{Event: EventTest, SentAt: now.UTC()})
	if err != nil {
		return Message{}, err
	}

	return Message{
		Subject: subject,
		Text:    body + "\n\nManage channels: " + manage + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "Your alert channel works.",
			Heading:   subject,
			Lead:      []string{body},
			Button:    mailtpl.Link{Label: "Manage channels", URL: manage},
			Why:       "You get this because you asked for a test on OpenSI Health.",
		}),
		Slack:   "*" + slackEscape(subject) + "*\n" + slackEscape(body),
		Discord: discordText(subject, body),
		Chat:    chatText(subject, body),
		Payload: raw,
		Link:    manage,
	}, nil
}
