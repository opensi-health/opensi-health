package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
)

// capReached is the error recorded on an email alert the daily cap stopped.
const capReached = "the site's alert emails for today are used up"

// TakeEmail spends one of the day's emails for the weekly email, which
// shares the site's daily cap with alert emails, and reports false when none
// is left.
func (d *Dispatcher) TakeEmail(ctx context.Context) bool { return d.takeEmail(ctx) }

// takeEmail spends one of the day's emails, and reports false when none is
// left. The cap is logged once a day, when it is reached.
func (d *Dispatcher) takeEmail(ctx context.Context) bool {
	limit := d.o.EmailCap
	if limit == 0 {
		limit = DailyEmailCap
	}

	if limit < 0 {
		return true
	}

	now := d.o.Now().UTC()
	day := now.Format(time.DateOnly)

	b := &d.budget

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.day != day {
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

		used, err := d.repo.AlertEmailsSince(ctx, midnight)
		if err != nil {
			// Counted from zero: an alert is worth more than the cap's
			// precision for one day.
			d.o.Logger.Errorf("notify: counting today's alert emails: %v", err)
		}

		b.day, b.used, b.logged = day, used, false
	}

	if b.used >= limit {
		if !b.logged {
			b.logged = true
			d.o.Logger.Errorf("notify: the daily cap of %d emails is reached; email alerts and the weekly email stop until 00:00 UTC, "+
				"Slack, Discord and webhook alerts still go out", limit)
		}

		return false
	}

	b.used++

	return true
}

// digestLine is one alert as the daily digest lists it: when, what, and
// where to read more.
func digestLine(msg Message, at time.Time) string {
	line := at.UTC().Format("2 Jan 15:04 UTC") + "  " + msg.Subject
	if msg.Link != "" {
		line += "\n  " + msg.Link
	}

	return line
}

// SendDigests sends each email channel the alerts kept for it since the
// last digest, in one email, and returns how many emails went out. A
// channel the day's cap leaves out keeps its alerts for the next run.
func (d *Dispatcher) SendDigests(ctx context.Context) (int, error) {
	now := d.o.Now()

	items, err := d.repo.DigestDue(ctx, now)
	if err != nil {
		return 0, err
	}

	sent := 0

	for start := 0; start < len(items); {
		end := start
		for end < len(items) && items[end].ChannelID == items[start].ChannelID {
			end++
		}

		group := items[start:end]
		start = end

		if !d.takeEmail(ctx) {
			break
		}

		if err := d.mail.Send(ctx, digestMessage(group, d.o.BaseURL, d.o.Upgrade)); err != nil {
			d.o.Logger.Errorf("notify: digest to channel %d: %v", group[0].ChannelID, err)

			continue
		}

		ids := make([]uint64, len(group))
		for i, it := range group {
			ids[i] = it.ID
		}

		rec, cancel := recording(ctx)
		err := d.repo.FinishDigest(rec, ids, d.o.Now())

		cancel()

		if err != nil {
			return sent, err
		}

		sent++
	}

	return sent, nil
}

// digestMessage is one channel's daily digest.
func digestMessage(items []store.DigestItem, baseURL, upgrade string) account.Message {
	noun := "alerts"
	if len(items) == 1 {
		noun = "alert"
	}

	var b strings.Builder

	fmt.Fprintf(&b, "Your OpenSI Health %s since the last digest, oldest first.\n\n", noun)

	for _, it := range items {
		b.WriteString(it.Line)
		b.WriteString("\n\n")
	}

	if upgrade != "" {
		b.WriteString(oneLine(upgrade))
		b.WriteString("\n\n")
	}

	fmt.Fprintf(&b, "Your plan sends email alerts once a day. Slack, Discord and webhook alerts go out at once. Manage alerts: %s/app#alerts\n",
		strings.TrimRight(baseURL, "/"))

	return account.Message{
		To:      items[0].To,
		Subject: oneLine(fmt.Sprintf("OpenSI Health: %d %s today", len(items), noun)),
		Text:    b.String(),
	}
}
