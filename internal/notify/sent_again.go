package notify

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/store"
)

// RetryFor is how long after it was first tried an alert that did not arrive
// can be sent again. Its text is kept as long, and no longer.
const RetryFor = 72 * time.Hour

// ErrNoRetry answers a retry of an alert that arrived, is being sent, is too
// old, or is not the team's.
var ErrNoRetry = httpx.NotFound("That alert cannot be sent again. It may have arrived, its channel may have been removed, or it is more than three days old.")

// Sweep forgets what can no longer be used: removals too old to take back
// and the text of failed alerts too old to send again. Call it every minute.
func (d *Dispatcher) Sweep(ctx context.Context) error {
	now := d.o.Now()

	return d.repo.SweepAlerts(ctx, now.Add(-account.UndoFor), now.Add(-RetryFor))
}

// keepText keeps the text of an alert that did not arrive.
func (d *Dispatcher) keepText(ctx context.Context, teamID, id uint64, msg Message) {
	raw, err := json.Marshal(msg)
	if err == nil {
		err = d.repo.SaveMessage(ctx, teamID, id, string(raw), d.o.Now())
	}

	if err != nil {
		d.o.Logger.Errorf("notify: keeping the text of delivery %d: %v", id, err)
	}
}

// Retry sends one of a team's alerts that did not arrive again, now, to the
// same channel, and records how it went. The alert says that it is sent
// again and when it was first tried; a webhook gets the body it would have
// had. digest is true when the plan's email waits for the daily email, and
// the alert was put there. An error that is not worded for a page is why the
// endpoint did not take it, safe to show.
func (d *Dispatcher) Retry(ctx context.Context, teamID, id uint64) (digest bool, err error) {
	// Resume does not send it beside this.
	d.mine.Store(id, true)
	defer d.mine.Delete(id)

	f, ok, err := d.repo.TakeFailed(ctx, teamID, id)
	if err != nil {
		return false, err
	}

	if !ok {
		return false, ErrNoRetry
	}

	rec, cancel := recording(ctx)
	defer cancel()

	// The retries of an alert about a team's own service wait meanwhile.
	d.tries.hold(f.Key, d.o.Now())

	// back puts the delivery as it was when nothing was tried.
	back := func(why error) (bool, error) {
		if err := d.repo.FinishDelivery(rec, id, f.Status, f.Error, d.o.Now()); err != nil {
			d.o.Logger.Errorf("notify: recording delivery %d: %v", id, err)
		}

		return false, why
	}

	if d.o.Now().Sub(f.CreatedAt) > RetryFor {
		return back(ErrNoRetry)
	}

	var msg Message
	if err := json.Unmarshal([]byte(f.Body), &msg); err != nil {
		return back(err)
	}

	list, err := d.repo.EnabledChannels(ctx, teamID)
	if err != nil {
		return back(err)
	}

	var c store.AlertChannel

	for _, x := range list {
		if x.ID == f.ChannelID {
			c = x
		}
	}

	plan := account.ParsePlan(f.Plan)

	switch {
	case c.ID == 0:
		return back(ErrNoRetry)
	case c.Left:
		return back(ErrLeft)
	case account.CanUseChannel(plan, c.Kind) != nil:
		return back(account.CanUseChannel(plan, c.Kind))
	case c.Kind == account.ChannelEmail && !account.InstantEmail(plan):
		if err := d.repo.HoldForDigest(rec, id, digestLine(msg, f.CreatedAt)); err != nil {
			return back(err)
		}

		return true, d.repo.DropMessage(rec, id)
	}

	// What it counts as goes by what the channel had heard before it.
	use := forPaid
	switch f.Event {
	case string(incident.Opened), string(incident.Updated), string(Ongoing):
		use = useFor(d.lastHeard(ctx, teamID, f.ChannelID, f.IncidentID, id), levelHeard(msg.Subject))
	}

	if c.Kind == account.ChannelEmail && !d.takeEmail(ctx, teamID, use) {
		return back(errors.New(d.capWhy(ctx, use)))
	}

	err = d.attempt(ctx, c, late(msg, f.CreatedAt))

	outcome, text := store.DeliverySent, ""
	if err != nil {
		outcome, text = store.DeliveryFailed, safeError(err)
		d.o.Logger.Errorf("notify: sending delivery %d of team %d again failed: %s", id, teamID, text)
	}

	if ferr := d.repo.FinishDelivery(rec, id, outcome, text, d.o.Now()); ferr != nil {
		d.o.Logger.Errorf("notify: recording delivery %d: %v", id, ferr)
	}

	if err != nil {
		return false, errors.New(text)
	}

	if err := d.repo.DropMessage(rec, id); err != nil {
		d.o.Logger.Errorf("notify: forgetting the text of delivery %d: %v", id, err)
	}

	return false, nil
}

// late is an alert as it is sent again: it says so first, since what it
// tells may be over.
func late(m Message, first time.Time) Message {
	note := "Sent again. We first tried to send this alert on " + clock(first, first) + "."

	m.Subject = "Sent again: " + m.Subject
	m.Key = "" // another text is another email to the mail service
	m.Text = note + "\n\n" + m.Text
	m.HTML = noteInHTML(m.HTML, note)
	m.Slack = slackEscape(note) + "\n" + m.Slack
	m.Discord = shorten(note+"\n"+m.Discord, discordMax)
	m.Chat = shorten(note+"\n"+m.Chat, chatMax)

	return m
}

// noteInHTML puts the note under the heading of an email's HTML part, which
// is the part most people see.
func noteInHTML(page, note string) string {
	const heading = "</h1>"

	return strings.Replace(page, heading, heading+
		"\n<p class=\"sub\" style=\"margin:0 0 14px;color:#2C3D3A;font-size:15px;line-height:1.6;\">"+html.EscapeString(note)+"</p>", 1)
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}

	return s
}
