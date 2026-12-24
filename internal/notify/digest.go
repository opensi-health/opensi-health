package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// capReached is the error recorded on an email alert the daily cap stopped.
const capReached = "the site's alert emails for today are used up"

// TakeWeekly spends one of the day's emails for the weekly email. It may
// use at most half of the day's cap, so the other half is always there for
// alerts, and reports false when that half or the whole cap is used. giveBack
// returns the email of a send that did not go out.
func (d *Dispatcher) TakeWeekly(ctx context.Context) (giveBack func(), ok bool) {
	return d.spend(ctx, true)
}

// takeEmail spends one of the day's emails on an alert, and reports false
// when none is left.
func (d *Dispatcher) takeEmail(ctx context.Context) bool {
	_, ok := d.spend(ctx, false)

	return ok
}

// spend takes one of the day's emails. The cap is logged once a day, when it
// is reached.
func (d *Dispatcher) spend(ctx context.Context, weekly bool) (func(), bool) {
	limit := d.o.EmailCap
	if limit == 0 {
		limit = DailyEmailCap
	}

	if limit < 0 {
		return func() {}, true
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

		sent, err := d.repo.WeeklyEmailsSince(ctx, midnight)
		if err != nil {
			d.o.Logger.Errorf("notify: counting today's weekly emails: %v", err)
		}

		b.day, b.used, b.weekly, b.logged = day, used, sent, false
	}

	// The weekly email's half. The weekly job notes and logs why it stopped.
	if weekly && b.weekly >= limit/2 {
		return nil, false
	}

	if b.used >= limit {
		if !b.logged {
			b.logged = true
			d.o.Logger.Errorf("notify: the daily cap of %d emails is reached; email alerts and the weekly email stop until 00:00 UTC, "+
				"Slack, Discord, Google Chat and webhook alerts still go out", limit)
		}

		return nil, false
	}

	b.used++

	if weekly {
		b.weekly++
	}

	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()

		// A day that has turned has a count of its own.
		if b.day != day {
			return
		}

		b.used--

		if weekly {
			b.weekly--
		}
	}, true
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
	noun, order := "alerts", ", oldest first"
	if len(items) == 1 {
		noun, order = "alert", ""
	}

	var b strings.Builder

	fmt.Fprintf(&b, "Your OpenSI Health %s since the last digest%s.\n\n", noun, order)

	for _, it := range items {
		b.WriteString(it.Line)
		b.WriteString("\n\n")
	}

	if upgrade != "" {
		b.WriteString(oneLine(upgrade))
		b.WriteString("\n\n")
	}

	fmt.Fprintf(&b, "Your plan sends email alerts once a day. Slack, Discord, Google Chat and webhook alerts go out as they happen. Manage alerts: %s/app/alerts\n",
		strings.TrimRight(baseURL, "/"))

	return account.Message{
		To:      items[0].To,
		Subject: oneLine(fmt.Sprintf("OpenSI Health: %d new %s", len(items), noun)),
		Text:    b.String(),
		HTML:    mailtpl.Part(digestEmail(items, baseURL, upgrade, noun)),
	}
}

// digestItem reads back one line that digestLine wrote.
func digestItem(line string) mailtpl.Item {
	head, link, _ := strings.Cut(line, "\n")
	when, title, ok := strings.Cut(head, "  ")

	if !ok {
		when, title = "", head
	}

	it := mailtpl.Item{When: when, Title: title, URL: strings.TrimSpace(link)}

	switch {
	case strings.HasPrefix(title, "Resolved: "), strings.HasPrefix(title, "Recovered: "):
		it.Chip = mailtpl.Chip{Label: "Resolved", Slug: "operational"}
	case strings.HasSuffix(title, " is failing"):
		it.Chip = mailtpl.Chip{Label: "Failing", Slug: status.Major.Slug()}
	case strings.HasSuffix(title, status.Major.Label()):
		it.Chip = mailtpl.Chip{Label: status.Major.Label(), Slug: status.Major.Slug()}
	case strings.HasSuffix(title, status.Partial.Label()):
		it.Chip = mailtpl.Chip{Label: status.Partial.Label(), Slug: status.Partial.Slug()}
	case strings.HasSuffix(title, status.Degraded.Label()):
		it.Chip = mailtpl.Chip{Label: status.Degraded.Label(), Slug: status.Degraded.Slug()}
	}

	return it
}

// digestEmail is the HTML part of a daily digest.
func digestEmail(items []store.DigestItem, baseURL, upgrade, noun string) mailtpl.Email {
	base := strings.TrimRight(baseURL, "/")

	every := "Every alert since the last digest, oldest first."
	if len(items) == 1 {
		every = "The one alert since the last digest."
	}

	e := mailtpl.Email{
		Preheader: fmt.Sprintf("%d %s since the last digest.", len(items), noun),
		Heading:   fmt.Sprintf("Your new %s", noun),
		Lead:      []string{every},
		Button:    mailtpl.Link{Label: "Open your dashboard", URL: base + "/app"},
		Why:       "Your plan sends email alerts once a day. Slack, Discord, Google Chat and webhook alerts go out as they happen.",
		Manage:    mailtpl.Link{Label: "Manage or turn off alerts", URL: base + "/app/alerts"},
	}

	for _, it := range items {
		e.Items = append(e.Items, digestItem(it.Line))
	}

	if upgrade = oneLine(upgrade); upgrade != "" {
		if i := strings.LastIndex(upgrade, ": http"); i > 0 {
			e.Note = upgrade[:i] + "."
			e.Secondary = mailtpl.Link{Label: "See the Pro plan", URL: upgrade[i+2:]}
		} else {
			e.Note = upgrade
		}
	}

	return e
}
