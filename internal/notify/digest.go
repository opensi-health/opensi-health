package notify

import (
	"context"
	"fmt"
	"slices"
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
		left = min(left, limit/2-b.weekly-b.appointments, limit/4-b.written)
	}

	return max(left, 0)
}

// takeEmail spends one of the day's emails on an alert to a team, and reports
// false when none is left for it.
func (d *Dispatcher) takeEmail(ctx context.Context, teamID uint64, use mailUse) bool {
	_, ok := d.spendFor(ctx, teamID, use)

	return ok
}

// spendFor is spend for an alert to a team. The last emails of the day are
// for teams that pay, and one whose Pro was given for free doesn't. Which it
// is gets read only once no others are left.
func (d *Dispatcher) spendFor(ctx context.Context, teamID uint64, use mailUse) (func(), bool) {
	if use != forPaid {
		return d.spend(ctx, use)
	}

	if back, ok := d.spend(ctx, forGiven); ok {
		return back, true
	}

	if d.proIsFree(ctx, teamID) {
		return d.spend(ctx, forFree)
	}

	return d.spend(ctx, forPaid)
}

// proIsFree reports whether a team has Pro without paying for it. When that
// can't be read it pays: an alert is worth more than the rule.
func (d *Dispatcher) proIsFree(ctx context.Context, teamID uint64) bool {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()

	free, err := d.repo.ProIsFree(ctx, teamID, account.PayingStatuses())
	if err != nil {
		d.o.Logger.Errorf("notify: reading whether team %d pays: %v", teamID, err)
	}

	return free && err == nil
}

// capWhy is why an email alert of a use found none: the day's are used up,
// or those left are kept for incidents that open or end, or for teams that
// pay.
func (d *Dispatcher) capWhy(ctx context.Context, use mailUse) string {
	switch {
	case d.emailsOut(ctx, forPaid):
		return capReached
	case use == forPaid:
		return store.CappedPaid
	}

	return store.CappedKept
}

// alertsOut reports whether the day has no email left for an alert to a team
// on a plan.
func (d *Dispatcher) alertsOut(ctx context.Context, teamID uint64, plan account.Plan) bool {
	back, ok := d.spendFor(ctx, teamID, useOf(plan))
	if ok {
		back()
	}

	return !ok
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
	forWorse  // an update to a level worse than the channel last heard
	forMilder // an update to a milder one
	forAppointment
	forGiven // an opening or an end, to a team that may have Pro for free
)

// leaves is how many of the day's last emails each use leaves to the others,
// and the most that may be of a cap: one part in so many. Openings and ends
// may use them all; updates stop earlier, an easing before a worsening.
var leaves = [...]struct{ emails, part int }{
	forPaid:    {0, 1},
	forFree:    {PaidReserve, 4},
	forTest:    {PaidReserve, 4},
	forWeekly:  {PaidReserve, 4},
	forLetter:  {PaidReserve, 4},
	forNotice:  {PaidReserve, 4},
	forWritten: {PaidReserve, 4},
	forCode:    {PaidReserve, 4},
	forWorse:   {20, 2},
	forMilder:  {35, 2},
	// Alerts about outages are what the site is for: appointments leave them
	// the last emails of the day, and have a quarter of it, out of the weekly email's
	// half (see room).
	forAppointment: {PaidReserve, 4},
	forGiven:       {PaidReserve, 4},
}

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
	left := limit - min(leaves[use].emails, limit/leaves[use].part)

	switch {
	case (use == forWeekly || use == forWritten || use == forAppointment) && b.weekly+b.appointments >= limit/2, use == forWritten && b.written >= limit/4, use == forTest && b.tests >= DayTests, use == forNotice && b.notices >= DayNotices:
		return false
	case use == forAppointment && b.appointments >= limit/4:
		return false
	case use == forCode:
		return b.used < left/2
	}

	return b.used < left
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

	appointments, err := d.repo.HumanEmailsSince(ctx, midnight)
	if err != nil {
		d.o.Logger.Errorf("notify: counting today's appointment emails: %v", err)
	}

	d.budget.emailDay = emailDay{day: day, used: used, weekly: sent, written: written, appointments: appointments}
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
				"Slack, Discord, Google Chat and webhook alerts still go out", limit, map[mailUse]string{forPaid: "every alert", forFree: "alerts on Free, on a Pro given for free and the weekly email"}[use])
		}

		return nil, false
	}

	b.used++

	switch use {
	case forAppointment:
		b.appointments++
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
		case forAppointment:
			b.appointments--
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
	line := at.UTC().Format("2 January, 15:04 UTC") + "  " + msg.Subject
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

	// A process told to stop, which cancels ctx, starts nobody's digest, and
	// finishes the one it has started.
	one := context.WithoutCancel(ctx)

	for start := 0; start < len(items) && ctx.Err() == nil; {
		end := start
		for end < len(items) && items[end].ChannelID == items[start].ChannelID {
			end++
		}

		group := items[start:end]
		start = end

		if group[0].Left {
			rec, cancel := recording(one)

			for _, it := range group {
				d.skipLeft(rec, it.ID)
			}

			cancel()

			continue
		}

		// No room for this plan says nothing of the others: the last emails
		// of the day are for paying teams.
		if !d.takeEmail(one, group[0].TeamID, useOf(account.ParsePlan(group[0].Plan))) {
			continue
		}

		if err := d.mail.Send(one, digestMessage(group, d.o.BaseURL, d.upgradeFor(group))); err != nil {
			d.o.Logger.Errorf("notify: digest to channel %d: %v", group[0].ChannelID, err)

			continue
		}

		ids := make([]uint64, len(group))
		for i, it := range group {
			ids[i] = it.ID
		}

		rec, cancel := recording(one)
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
	count, since := newAlerts(len(items)), "Since your last daily email, oldest first."
	if len(items) == 1 {
		since = "The only one since your last daily email."
	}

	var b strings.Builder

	b.WriteString(since + "\n\n")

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
		Subject: oneLine(count + aboutWhom(items)),
		Text:    b.String(),
		HTML:    mailtpl.Part(digestEmail(items, baseURL, upgrade, count, since)),
	}
}

func newAlerts(n int) string {
	if n == 1 {
		return "1 new alert"
	}

	return fmt.Sprintf("%d new alerts", n)
}

// digestNames is how many services a digest's subject names.
const digestNames = 2

// aboutWhom names the services of a digest for its subject: ": OpenAI, Acme
// checkout and 3 more".
func aboutWhom(items []store.DigestItem) string {
	var names []string

	for _, it := range items {
		if n := digestItem(it.Line).Title; !slices.Contains(names, n) {
			names = append(names, n)
		}
	}

	if more := len(names) - digestNames; more > 0 {
		return ": " + strings.Join(names[:digestNames], ", ") + fmt.Sprintf(" and %d more", more)
	}

	return ": " + joinAnd(names)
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

	limit := account.LimitsFor(account.ParsePlan(items[0].Plan)).OwnEmails

	why := fmt.Sprintf("Alerts about your own services come at once, up to %d emails a day. ", limit)

	switch own {
	case 0:
		why = "On your plan, email alerts come once a day."
	case len(items):
		why += "The rest wait for this one."
	default:
		why += "Everything else comes once a day, in this email."
	}

	return why + " Slack, Discord and webhook alerts come as they happen."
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

// digestItem reads back one line that digestLine wrote: whom it is about, and
// what happened as a chip. A subject it does not know stands as it is. Lines
// can wait for a day, so it also knows those of the version before.
func digestItem(line string) mailtpl.Item {
	head, link, _ := strings.Cut(line, "\n")
	when, title, ok := strings.Cut(head, "  ")

	if !ok {
		when, title = "", head
	}

	it := mailtpl.Item{When: when, Title: title, URL: strings.TrimSpace(link)}

	for _, x := range []struct{ start, end, label, slug string }{
		{"Resolved: ", "", "Resolved", status.Operational.Slug()},
		{"Recovered: ", "", "Recovered", status.Operational.Slug()},
		{"We stopped checking ", "", "Paused", status.Degraded.Slug()},
		{"We stopped watching ", "", "Paused", status.Degraded.Slug()},
		{"No ping from ", " when one was due", "No ping", status.Major.Slug()},
		{"", ": its last ping said that something failed", "Failing", status.Major.Slug()},
		{"We paused the checks of ", "", "Paused", status.Degraded.Slug()},
		{"", " is failing our checks", "Failing", status.Major.Slug()},
		{"", " is not answering", "Not answering", status.Major.Slug()},
		{"Your check ", " is failing", "Failing", status.Major.Slug()},
		{"", ": answer quality changed", "Quality change", status.Degraded.Slug()},
		{"", ": now " + status.Major.Label(), "Now a major outage", status.Major.Slug()},
		{"", ": now " + status.Major.Shown(), "Now a major outage", status.Major.Slug()},
		{"", ": now " + status.Partial.Label(), "Now a partial outage", status.Partial.Slug()},
		{"", ": now " + status.Partial.Shown(), "Now a partial outage", status.Partial.Slug()},
		{"", ": now " + status.Degraded.Label(), "Now degraded", status.Degraded.Slug()},
		{"", ": now " + status.Degraded.Shown(), "Now degraded", status.Degraded.Slug()},
		{"", ": " + status.Major.Label() + ", already in progress", status.Major.Label() + ", already in progress", status.Major.Slug()},
		{"", ": " + status.Partial.Label() + ", already in progress", status.Partial.Label() + ", already in progress", status.Partial.Slug()},
		{"", ": " + status.Degraded.Label() + ", already in progress", status.Degraded.Label() + ", already in progress", status.Degraded.Slug()},
		{"", ": one incident resolved, a problem remains", "One incident resolved, a problem remains", status.Degraded.Slug()},
		{"", ": " + status.Major.Label(), status.Major.Label(), status.Major.Slug()},
		{"", ": " + status.Partial.Label(), status.Partial.Label(), status.Partial.Slug()},
		{"", ": " + status.Degraded.Label(), status.Degraded.Label(), status.Degraded.Slug()},
	} {
		rest, starts := strings.CutPrefix(title, x.start)
		rest, ends := strings.CutSuffix(rest, x.end)

		if !starts || !ends || rest == "" {
			continue
		}

		// Before anything else is cut off: a subject of the version before
		// has no length and has its name in quotes.
		old := x.end == " is not answering" || x.start == "We paused the checks of " ||
			x.start == "Recovered: " && !strings.Contains(rest, ", after ")

		// "OpenAI, after 20 minutes": how long goes beside the chip.
		if x.end == "" {
			if who, long, ok := cutLast(rest, ", after "); ok {
				rest, x.label = who, x.label+" after "+long
			}
		}

		it.Title, it.Chip = named(rest, old || x.start == "Your check "), mailtpl.Chip{Label: x.label, Slug: x.slug}

		break
	}

	return it
}

// named is the name in a subject. Quotes at its ends are its own, unless the
// subject put it in them: that of a check does, and so did all of the version
// before.
func named(s string, quoted bool) string {
	if check, ok := strings.CutPrefix(s, "your check "); ok {
		s, quoted = check, true
	}

	if quoted {
		for _, q := range [][2]string{{"“", "”"}, {`"`, `"`}} {
			if in, ok := strings.CutPrefix(s, q[0]); ok {
				if in, ok = strings.CutSuffix(in, q[1]); ok {
					return strings.TrimSpace(in)
				}
			}
		}
	}

	return strings.TrimSpace(s)
}

func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}

	return s, "", false
}

// digestEmail is the HTML part of a daily digest.
func digestEmail(items []store.DigestItem, baseURL, upgrade, count, since string) mailtpl.Email {
	base := strings.TrimRight(baseURL, "/")

	e := mailtpl.Email{
		Heading: count,
		Lead:    []string{since},
		Button:  mailtpl.Link{Label: "See what is happening now", URL: base + "/app"},
		Why:     digestWhy(items),
		Manage:  mailtpl.Link{Label: "Manage or turn off alerts", URL: base + "/app/alerts"},
	}

	what := make([]string, 0, len(items))

	for _, it := range items {
		x := digestItem(it.Line)
		e.Items = append(e.Items, x)

		if x.Chip.Label != "" {
			what = append(what, x.Title+": "+strings.ToLower(x.Chip.Label[:1])+x.Chip.Label[1:]+".")
		}
	}

	if e.Preheader = strings.Join(what[:min(len(what), 3)], " "); e.Preheader == "" {
		e.Preheader = since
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

// TakeAppointment spends one of the day's emails on open appointments
// (internal/human). A quarter of the day is theirs, for free alerts and passes
// together, out of the half that the weekly email may use, so that however many people follow a
// doctor, alerts about outages still go out.
func (d *Dispatcher) TakeAppointment(ctx context.Context) (giveBack func(), ok bool) {
	if giveBack, ok = d.spend(ctx, forAppointment); ok {
		return giveBack, true
	}

	d.budget.mu.Lock()
	defer d.budget.mu.Unlock()

	if !d.budget.appointmentsLogged {
		d.budget.appointmentsLogged = true
		d.o.Logger.Errorf("notify: the day's emails about appointments are used up; the next go out after 00:00 UTC")
	}

	return nil, false
}
