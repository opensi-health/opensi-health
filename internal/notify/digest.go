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
	return d.spend(ctx, forWeekly)
}

// TakeWritten spends one of the day's emails on what an operator wrote to a
// waitlist. It comes out of the weekly email's half and gets WrittenDay of it,
// so that a long list can't leave the weekly email without any.
func (d *Dispatcher) TakeWritten(ctx context.Context) (giveBack func(), ok bool) {
	return d.spend(ctx, forWritten)
}

// WrittenDay is how many emails to a waitlist go out in a day at most, or -1.
func (d *Dispatcher) WrittenDay(ctx context.Context) int {
	if d.o.EmailCap < 0 {
		return -1
	}

	d.budget.mu.Lock()
	defer d.budget.mu.Unlock()

	d.today(ctx)

	return d.dayCap() / 4
}

// TakeLetter spends one of the day's emails on a copy of what a visitor wrote
// to us. account.LettersDay holds how many there are in a day; the last of the
// day's emails stay for the alerts of paying teams, as for any other use.
func (d *Dispatcher) TakeLetter(ctx context.Context) (giveBack func(), ok bool) {
	return d.spend(ctx, forLetter)
}

// TakeCode spends one of the day's emails on a code that somebody with no
// account asks for. There is none once half of what alerts on Free share of the
// day is used, so that such asks leave them the other half.
func (d *Dispatcher) TakeCode(ctx context.Context) (giveBack func(), ok bool) {
	return d.spend(ctx, forCode)
}

// EmailsLeft is how many of the day's emails TakeWritten still gives, or, where
// list is false, TakeLetter. It is -1 where there is no cap.
func (d *Dispatcher) EmailsLeft(ctx context.Context, list bool) int {
	if d.o.EmailCap < 0 {
		return -1
	}

	b := &d.budget

	b.mu.Lock()
	defer b.mu.Unlock()

	d.today(ctx)

	limit := d.dayCap()
	left := limit - min(PaidReserve, limit/4) - b.used

	if list {
		left = min(left, limit/2-b.weekly, limit/4-b.written)
	}

	return max(left, 0)
}

// takeEmail spends one of the day's emails on an alert, and reports false
// when none is left.
func (d *Dispatcher) takeEmail(ctx context.Context, use mailUse) bool {
	_, ok := d.spend(ctx, use)

	return ok
}

// emailsOut reports whether none of the day's emails is left.
func (d *Dispatcher) emailsOut(ctx context.Context, use mailUse) bool {
	back, ok := d.spend(ctx, use)
	if ok {
		back()
	}

	return !ok
}

// mailUse is what one of the day's emails is for.
type mailUse int

const (
	forPaid mailUse = iota
	forFree
	forTest
	forWeekly
	forLetter
	forNotice
	forWritten
	forCode
)

// useOf is the use of an alert to a team on a plan.
func useOf(p account.Plan) mailUse {
	if account.InstantEmail(p) {
		return forPaid
	}

	return forFree
}

// room reports whether a day's cap leaves an email for a use. The last ones
// are for the alerts of paying teams, and tests share a few of all teams.
func (b *emailBudget) room(use mailUse, limit int) bool {
	switch {
	case (use == forWeekly || use == forWritten) && b.weekly >= limit/2, use == forWritten && b.written >= limit/4, use == forTest && b.tests >= DayTests, use == forNotice && b.notices >= DayNotices:
		return false
	case use == forCode && b.used >= (limit-min(PaidReserve, limit/4))/2:
		return false
	case use == forPaid:
		return b.used < limit
	}

	return b.used < limit-min(PaidReserve, limit/4)
}

// TakeSignIn spends one of the site's emails of the day on a sign-in. The
// provider sends ProviderDay in all: AlertsKept of them stay for alerts,
// however many people ask to sign in, and what alerts have used is gone too.
func (d *Dispatcher) TakeSignIn(ctx context.Context) bool {
	_, ok := d.TakeSignInMail(ctx)

	return ok
}

// TakeSignInMail is TakeSignIn for a caller that hands the email back,
// with giveBack, when the send fails.
func (d *Dispatcher) TakeSignInMail(ctx context.Context) (giveBack func(), ok bool) {
	if d.o.EmailCap < 0 {
		return func() {}, true
	}

	d.budget.mu.Lock()
	defer d.budget.mu.Unlock()

	d.today(ctx)

	b := &d.budget
	if b.signIns >= ProviderDay-max(AlertsKept, b.used) {
		if !b.signInsLogged {
			b.signInsLogged = true
			d.o.Logger.Errorf("notify: %d sign-in emails went out today and there is no room for more until 00:00 UTC; sign-in with Google still works where it is set up", b.signIns)
		}

		return nil, false
	}

	b.signIns++
	day := b.day

	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()

		// A day that has turned has a count of its own.
		if b.day == day && b.signIns > 0 {
			b.signIns--
		}
	}, true
}

// TakeNotice spends one of the site's emails of the day on telling somebody
// what changed about their account or their alerts: one for sign-ins while
// there is one, else one of the alerts' part. Of those it has DayNotices in a
// day for all accounts together, and none of the last, which are for paying
// teams.
func (d *Dispatcher) TakeNotice(ctx context.Context) (giveBack func(), ok bool) {
	if giveBack, ok = d.TakeSignInMail(ctx); ok {
		return giveBack, true
	}

	return d.spend(ctx, forNotice)
}

// today starts the count of a new day. The caller holds the budget's lock.
func (d *Dispatcher) today(ctx context.Context) {
	now := d.o.Now().UTC()

	day := now.Format(time.DateOnly)
	if d.budget.day == day {
		return
	}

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

	written, err := d.repo.ListEmailsSince(ctx, midnight)
	if err != nil {
		d.o.Logger.Errorf("notify: counting today's emails to a waitlist: %v", err)
	}

	d.budget.emailDay = emailDay{day: day, used: used, weekly: sent, written: written}
}

// dayCap is how many alert emails the day has, where there is a cap. The
// caller holds the budget's lock.
func (d *Dispatcher) dayCap() int {
	if d.o.EmailCap > 0 {
		return d.o.EmailCap
	}

	// Sign-ins came out of the same mail.
	return min(DailyEmailCap, ProviderDay-d.budget.signIns)
}

// spend takes one of the day's emails. The cap is logged once a day, when it
// is reached.
func (d *Dispatcher) spend(ctx context.Context, use mailUse) (func(), bool) {
	if d.o.EmailCap < 0 {
		return func() {}, true
	}

	b := &d.budget

	b.mu.Lock()
	defer b.mu.Unlock()

	d.today(ctx)

	day, limit := b.day, d.dayCap()

	if !b.room(use, limit) {
		if use < forTest && !b.logged {
			b.logged = true
			d.o.Logger.Errorf("notify: the daily cap of %d emails is reached for %s; they stop until 00:00 UTC, "+
				"Slack, Discord, Google Chat and webhook alerts still go out", limit, map[mailUse]string{forPaid: "every alert", forFree: "alerts on Free and the weekly email"}[use])
		}

		return nil, false
	}

	b.used++

	switch use {
	case forWeekly:
		b.weekly++
	case forWritten:
		b.weekly++
		b.written++
	case forTest:
		b.tests++
	case forNotice:
		b.notices++
	}

	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()

		// A day that has turned has a count of its own.
		if b.day != day {
			return
		}

		b.used--

		switch use {
		case forWeekly:
			b.weekly--
		case forWritten:
			b.weekly--
			b.written--
		case forNotice:
			b.notices--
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

		if group[0].Left {
			rec, cancel := recording(ctx)

			for _, it := range group {
				d.skipLeft(rec, it.ID)
			}

			cancel()

			continue
		}

		// No room for this plan says nothing of the others: the last emails
		// of the day are for paying teams.
		if !d.takeEmail(ctx, useOf(account.ParsePlan(group[0].Plan))) {
			continue
		}

		if err := d.mail.Send(ctx, digestMessage(group, d.o.BaseURL, d.upgradeFor(group))); err != nil {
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

	fmt.Fprintf(&b, "%s Manage alerts: %s/app/alerts\n", digestWhy(items), strings.TrimRight(baseURL, "/"))

	return account.Message{
		To:      items[0].To,
		Subject: oneLine(fmt.Sprintf("OpenSI Health: %d new %s", len(items), noun)),
		Text:    b.String(),
		HTML:    mailtpl.Part(digestEmail(items, baseURL, upgrade, noun)),
	}
}

// digestWhy says why these alerts waited for the digest. About a team's own
// services that is because the day's emails were used up; about the ones we
// watch, because its plan sends those once a day.
func digestWhy(items []store.DigestItem) string {
	own := 0

	for _, it := range items {
		if strings.Contains(it.Line, ownPage) {
			own++
		}
	}

	var why []string

	if own > 0 {
		limit := account.LimitsFor(account.ParsePlan(items[0].Plan)).OwnEmails
		why = append(why, fmt.Sprintf("Email about your own services goes out as it happens, up to %d a day; the rest waits for this one.", limit))
	}

	if own < len(items) {
		why = append(why, "Your plan sends email alerts once a day.")
		if own > 0 {
			why[1] = "Email about the services we watch comes once a day on your plan."
		}
	}

	return strings.Join(append(why, "Slack, Discord and webhook alerts go out as they happen."), " ")
}

func instantDigest(items []store.DigestItem) bool {
	return items[0].Plan != "" && account.InstantEmail(account.ParsePlan(items[0].Plan))
}

// upgradeFor is the line about Pro, for a team that is not on such a plan.
func (d *Dispatcher) upgradeFor(items []store.DigestItem) string {
	if instantDigest(items) {
		return ""
	}

	if d.o.Upgrade == nil {
		return ""
	}

	return d.o.Upgrade()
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
	case strings.HasSuffix(title, " is not answering"):
		it.Chip = mailtpl.Chip{Label: "Not answering", Slug: status.Major.Slug()}
	case strings.HasPrefix(title, "We paused the checks of "):
		it.Chip = mailtpl.Chip{Label: "Paused", Slug: status.Degraded.Slug()}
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
		Why:       digestWhy(items),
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
