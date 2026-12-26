package account

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The weekly email. This program builds it and decides who gets it; Mailer
// delivers it. One text per week, the same for every subscriber, plus that
// subscriber's own unsubscribe link.

// DigestFacts is what one week's email says. The program fills it from what
// the engine already holds in memory; nothing here reads the database.
type DigestFacts struct {
	From, To  time.Time // the seven days the email covers; To is the slot
	Services  int       // services with a measured uptime in those days
	Days      int       // UTC days in the week an uptime figure can cover
	Incidents []DigestIncident
	Lowest    *DigestUptime // nil with fewer than two measured services
	Highest   *DigestUptime
	Only      *DigestUptime // the one measured service, when there is one
	Fastest   []DigestFast
	Drift     []DigestDrift
	// Sample is set when generated data was let in (an operator's preview on
	// a simulated instance), or when leaving it out left no incident to tell
	// of. Such a text is never mailed.
	Sample bool
	// Unread is how long in these seven days we had no reading of any service.
	// UnreadSince is where the record of this starts, when that is inside
	// them.
	Unread      time.Duration
	UnreadSince time.Time
}

// nothing is what an email without an incident or a measurement says.
func (f *DigestFacts) nothing() string {
	if f.Unread >= time.Minute {
		return "We recorded no incident that counts against a service in these seven days, and have no measurement to compare."
	}

	return "Nothing to report this week: we recorded no incident that counts against a service in these seven days and have no measurement to compare."
}

// unreadLine is the email's line on the time we read nothing, or "".
func (f *DigestFacts) unreadLine() string {
	if f.Unread < time.Minute {
		return ""
	}

	line := "We had no readings of any service for " + incident.Human(f.Unread) + " in these seven days."
	if f.UnreadSince.After(f.From) {
		line += " Our record of missed readings starts on " + f.UnreadSince.UTC().Format("2 Jan") + "."
	}

	return line
}

// DigestIncident is one incident that was open in the week.
type DigestIncident struct {
	Service  string
	Severity string // "Major outage", the list's word for one we measured
	// Shown is the sentence that says what we show one read from the
	// provider's page as, the one its page on the site has.
	Shown   string
	Started time.Time
	Lasted  string // "42 min"; empty while Open
	Open    bool
	// Recovering is set on an open one with no problem at its last reading.
	Recovering bool
	// Earlier is set on one that did not start in the week: it began before
	// it, or was already open when we started watching and has no start.
	Earlier     bool
	LeadMinutes int  // minutes before the provider's page; 0 when there was no lead
	Official    bool // known from the provider's page alone, not measured by us
	// Title is what the provider's page called an incident known from it
	// alone, the provider's own words; empty for one we measured.
	Title string
	// Model is the one model such an incident is about, when the page files
	// an incident per model or per route.
	Model string
	// ByPage is set for one read from a page shared by several products
	// before the page was split by product: the product is not known.
	ByPage bool
	// AlreadyOpen is set on one the provider's page already reported when we
	// started watching, on FirstSeen. Started is then the provider's start,
	// zero when it gives none, and Lasted is counted from it.
	AlreadyOpen bool
	FirstSeen   time.Time
	// StartRead is set when Started is our own first reading: the provider's
	// page gave no start we could take, or a later one.
	StartRead bool
	// EndRead is set when the end that Lasted runs to is our own reading:
	// the provider's page gave none, or one we could not take.
	EndRead bool

	// ID is the incident's number, for the link to its page on the site.
	ID uint64
	// Also names the other services the same incident of one shared status
	// page is on: it is one incident, and told once.
	Also []string
	// apart is set once Shown says how each of them is shown.
	apart bool
	// Level is how bad it was at its worst, and InWeek how much of the week
	// it was open. They order the incidents of a week with many.
	Level  status.Status
	InWeek time.Duration
	// Minor is set on one the provider itself marks as minor.
	Minor bool
}

// Services names every service the incident is on: "Cursor and xAI".
func (i *DigestIncident) Services() string {
	names := append([]string{i.Service}, i.Also...)
	if len(names) == 1 {
		return names[0]
	}

	sort.Strings(names)

	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// DigestUptime is one service's measured uptime over the week.
type DigestUptime struct {
	Service string
	Uptime  float64 // 0..1
	Text    string  // "99.21%"
	// Days is how many UTC days with data the figure is the mean of.
	Days int
}

// covers says how many days of data an uptime figure is the mean of: "7 days
// of data", or "3 of 7 days with data" for a week we did not measure whole.
func (u *DigestUptime) covers(week int) string {
	if week > 0 && u.Days < week {
		return strconv.Itoa(u.Days) + " of " + plural(week, "day", "days") + " with data"
	}

	return plural(u.Days, "day", "days") + " of data"
}

// line is the whole of what is said when it is the only measured service.
func (u *DigestUptime) line(week int) string {
	return u.Service + ", " + u.Text + " (" + u.covers(week) + "), measured by our own model calls."
}

// DigestFast is one line of the speed ranking.
type DigestFast struct {
	Service string
	Model   string
	P95     time.Duration
	Text    string // "410 ms"
}

// DigestDrift is one model whose quality score moved.
type DigestDrift struct {
	Service string
	Model   string
	Score   float64
	Delta   float64
}

// DigestRepo is the storage the weekly email needs. *store.Store implements
// it.
type DigestRepo interface {
	DigestRecipients(ctx context.Context, week string, after uint64, limit int) ([]store.DigestRecipient, error)
	ClaimDigest(ctx context.Context, subscriberID uint64, week string, now time.Time) (bool, error)
	ReleaseDigest(ctx context.Context, subscriberID uint64, week string) error
	MarkDigestSent(ctx context.Context, subscriberID uint64, week string, now time.Time) error
	DigestStatus(ctx context.Context, week string) (store.DigestProgress, error)
	CountDigestFailure(ctx context.Context, week string, now time.Time) error
	NoteDigest(ctx context.Context, week, note string, now time.Time) (bool, error)
}

// Bounds of one run of the weekly email.
const (
	digestBatch  = 50             // recipients read per statement
	digestCap    = 200            // mails per run
	digestWindow = 24 * time.Hour // how long after its slot a week is still sent
	digestDays   = 7

	// After a failed send the next try waits, twice as long each time.
	digestFirstWait = 5 * time.Minute
	digestMaxWait   = time.Hour
)

// Schedule is when the weekly email goes out: a weekday and a UTC time.
type Schedule struct {
	Day    time.Weekday
	Hour   int
	Minute int
}

// DefaultSchedule is Monday 09:00 UTC.
var DefaultSchedule = Schedule{Day: time.Monday, Hour: 9}

var weekdays = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// ParseSchedule reads WEEKLY_EMAIL_AT: a weekday (three letters or the full
// English name) and a 24-hour UTC time, "Mon 09:00".
func ParseSchedule(v string) (Schedule, bool) {
	parts := strings.Fields(v)
	if len(parts) != 2 {
		return DefaultSchedule, false
	}

	name := strings.ToLower(parts[0])

	day, ok := weekdays[name]
	if !ok {
		for d := time.Sunday; d <= time.Saturday; d++ {
			if strings.ToLower(d.String()) == name {
				day, ok = d, true
			}
		}
	}

	hh, mm, cut := strings.Cut(parts[1], ":")
	hour, herr := strconv.Atoi(hh)
	minute, merr := strconv.Atoi(mm)

	if !ok || !cut || herr != nil || merr != nil || len(mm) != 2 || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return DefaultSchedule, false
	}

	return Schedule{Day: day, Hour: hour, Minute: minute}, true
}

// Slot is the latest scheduled instant at or before now, in UTC.
func (s Schedule) Slot(now time.Time) time.Time {
	now = now.UTC()
	t := time.Date(now.Year(), now.Month(), now.Day(), s.Hour, s.Minute, 0, 0, time.UTC)

	for t.After(now) || t.Weekday() != s.Day {
		t = t.AddDate(0, 0, -1)
	}

	return t
}

// String is the schedule as WEEKLY_EMAIL_AT takes it.
func (s Schedule) String() string {
	return fmt.Sprintf("%s %02d:%02d", s.Day.String()[:3], s.Hour, s.Minute)
}

// Week names the ISO week of a slot: "2026-W41". It is the key of a send.
func Week(slot time.Time) string {
	y, w := slot.UTC().ISOWeek()

	return fmt.Sprintf("%04d-W%02d", y, w)
}

// Digest sends the weekly email.
type Digest struct {
	repo    DigestRepo
	mail    Mailer
	news    *Newsletter
	caps    Capabilities
	baseURL string
	at      Schedule
	facts   func(from, to time.Time, preview bool) DigestFacts
	now     func() time.Time
	log     Logger
	sleep   func(time.Duration)

	// running lets one Run of this process work at a time; after is the last
	// subscriber the previous run tried, and of which week.
	running   sync.Mutex
	after     uint64
	afterWeek string
	noted     string // the last note this process kept, with its week

	// wait is how long the last failed send put the next try off, until
	// retryAt. A send that goes out clears both.
	wait    time.Duration
	retryAt time.Time

	// Budget, when set, spends one of the day's emails the weekly email may
	// use and reports false when none is left: it shares the site's daily
	// cap with alert emails, which keep their part of it. giveBack returns
	// the unit of a mail that did not go out.
	Budget func(context.Context) (giveBack func(), ok bool)
}

// NewDigest builds the job. facts may be nil: then there is nothing to send.
func NewDigest(repo DigestRepo, mail Mailer, news *Newsletter, caps Capabilities, baseURL string, at Schedule,
	facts func(from, to time.Time, preview bool) DigestFacts, now func() time.Time, log Logger) *Digest {
	return &Digest{
		repo: repo, mail: mail, news: news, caps: caps, baseURL: strings.TrimRight(baseURL, "/"), at: at,
		facts: facts, now: now, log: orNop(log), sleep: time.Sleep,
	}
}

const digestStamp = "2 Jan, 15:04"

// digestSpan is the week as the email's first line says it.
func digestSpan(f DigestFacts) string {
	return f.From.UTC().Format("2 January") + " to " + f.To.UTC().Format("2 January")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return strconv.Itoa(n) + " " + many
}

func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// DigestText renders one week's email without the recipient's footer. Every
// figure in it is a field of f; a section with nothing in it is left out, and
// a week with nothing at all says so in one line.
func DigestText(f DigestFacts, baseURL string) (string, string) {
	var b strings.Builder

	b.WriteString(weeklyHeading + "\n" + digestSpan(f) + "\n\n")

	busy := busyWeek(f)
	if busy != nil {
		b.WriteString(busy.intro + "\n\n")
	}

	if line := f.unreadLine(); line != "" {
		b.WriteString(line + "\n\n")
	}

	measured := f.Services > 0 || len(f.Fastest) > 0 || len(f.Drift) > 0

	incidents, subject := digestIncidents(f)

	switch {
	case busy != nil:
		subject = busy.subject

		b.WriteString(busy.worstTitle + "\n")

		for _, r := range busy.worst {
			b.WriteString("- " + r.Lead + ": " + r.Text + "\n")
		}

		b.WriteString("\n" + busy.restTitle + "\n")

		for _, r := range busy.rest {
			b.WriteString("- " + r.Lead + ": " + r.Text + "\n")
		}

		b.WriteString("\nEvery incident, with its times: " + strings.TrimRight(baseURL, "/") + incidentList + "\n\n")
	case len(f.Incidents) == 0 && !measured:
		b.WriteString(f.nothing() + "\n\n")
	case len(f.Incidents) == 0:
		b.WriteString("Incidents: " + noneOpen + "\n\n")
	default:
		for _, sec := range incidents {
			if len(sec.rows) == 0 {
				b.WriteString(sec.title + ": " + noneStarted + "\n\n")

				continue
			}

			b.WriteString(sec.title + ": " + strconv.Itoa(len(sec.rows)) + "\n")

			for _, r := range sec.rows {
				b.WriteString("- " + r.Lead + ": " + r.Text + "\n")
			}

			b.WriteString("\n")
		}
	}

	switch {
	case f.Only != nil:
		b.WriteString("Uptime over the week: " + f.Only.line(f.Days) + "\n\n")
	case f.Services > 0:
		b.WriteString("Uptime over the week\n" + uptimeNote(f) + "\n")

		if f.Lowest != nil && f.Highest != nil {
			b.WriteString("Lowest: " + f.Lowest.Service + ", " + f.Lowest.Text + " (" + f.Lowest.covers(f.Days) + ")\n")
			b.WriteString("Highest: " + f.Highest.Service + ", " + f.Highest.Text + " (" + f.Highest.covers(f.Days) + ")\n")
		}

		b.WriteString("\n")
	}

	if len(f.Fastest) > 0 {
		b.WriteString(fastestTitle + ". " + fastestNote + "\n")

		for i, x := range f.Fastest {
			b.WriteString(strconv.Itoa(i+1) + ". " + x.Service + ", " + x.Model + ": " + x.Text + "\n")
		}

		b.WriteString("\n")
	}

	if len(f.Drift) > 0 {
		b.WriteString(driftTitle + "\n")

		for _, d := range f.Drift {
			side, by := "above", d.Delta
			if d.Delta < 0 {
				side, by = "below", -d.Delta
			}

			b.WriteString("- " + d.Model + " (" + d.Service + "): score " + number(d.Score) + ", " + number(by) +
				" points " + side + " its 14-day average\n")
		}

		b.WriteString("\n")
	}

	b.WriteString("Live status: " + strings.TrimRight(baseURL, "/") + "/\n")

	return subject, b.String()
}

// The sentences both parts of the email say.
const (
	noneOpen     = "none recorded in these seven days that counts against a service."
	noneStarted  = "none that counts against a service."
	driftTitle   = "Quality drift when this was written"
	fastestTitle = "Fastest APIs when this was written"
	fastestNote  = "In 95 of 100 calls the first token came within this time."
	// weeklyHeading opens both parts.
	weeklyHeading = "Your week in Super Intelligence"
)

// digestSection is one list of incidents under its heading.
type digestSection struct {
	title string
	rows  []mailtpl.Row
}

// digestIncidents splits the week's incidents into those that started in it
// and those that began earlier, and writes the subject that is true of both.
// With no incident there is no section.
func digestIncidents(f DigestFacts) ([]digestSection, string) {
	started := digestSection{title: "Started this week"}
	earlier := digestSection{title: "Began earlier"}
	began := "that began earlier"

	for _, inc := range f.Incidents {
		if !inc.Earlier {
			started.rows = append(started.rows, incidentRow(inc, f.To))

			continue
		}

		earlier.rows = append(earlier.rows, incidentRow(inc, f.To))

		// Nobody gave its start and we first saw it inside the week: it may
		// have begun inside it, before we looked.
		if inc.AlreadyOpen && inc.Started.IsZero() && !inc.FirstSeen.Before(f.From) {
			earlier.title, began = "Began earlier, or before we started watching", "already open"
		}
	}

	n, old := len(started.rows), len(earlier.rows)

	// Who it was, as far as a subject has room.
	var names []string

	// Where one of them is several names joined, a comma between two would not
	// tell which belong together.
	between := ", "

	for _, inc := range f.Incidents {
		if len(inc.Also) > 0 {
			between = "; "
		}

		if name := inc.Services(); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	who := ": " + strings.Join(names, between)

	switch {
	case n > 0 && old > 0:
		return []digestSection{started, earlier}, weekCount(n, old, began)
	case n > 0:
		return []digestSection{started}, weekCount(n, 0, began) + who
	case old > 0:
		return []digestSection{started, earlier}, weekCount(0, old, began) + who
	case f.Unread >= time.Minute:
		// Hours we did not see are not hours without an incident.
		return nil, "No incidents recorded, " + incident.Human(f.Unread) + " without readings"
	case f.Services == 0 && len(f.Fastest) == 0 && len(f.Drift) == 0:
		return nil, "Nothing to report in the last 7 days"
	}

	return nil, "No incidents counted in the last 7 days"
}

// weekCount counts a week's incidents for the subject: n that started in it,
// and old that did not, which began says.
func weekCount(n, old int, began string) string {
	switch {
	case old == 0:
		return plural(n, "incident", "incidents") + " in 7 days"
	case n == 0:
		return plural(old, "incident", "incidents") + " " + began
	}

	return plural(n, "incident", "incidents") + " in 7 days, and " + strconv.Itoa(old) + " " + began
}

// uptimeNote says what the uptime figures are of: whole UTC days, which the
// window in the email's first lines is not.
func uptimeNote(f DigestFacts) string {
	const day = 24 * time.Hour

	first, last := f.From.UTC().Truncate(day), f.To.UTC().Truncate(day).Add(-day)

	return plural(f.Services, "service", "services") + " measured by our own model calls, on the whole UTC days " +
		first.Format("2 Jan") + " to " + last.Format("2 Jan") + ". Each figure is the mean of the days we have data for."
}

// incidentRow is one incident: whom it was on, and what we know of it. to is
// the end of the week, for the year of a start long before it.
func incidentRow(inc DigestIncident, to time.Time) mailtpl.Row {
	row := mailtpl.Row{Lead: inc.Services()}
	if inc.ID != 0 {
		row.URL = incidentList + "/" + strconv.FormatUint(inc.ID, 10)
	}

	if inc.Model != "" {
		// One model of the service, not the service: the severity was capped.
		row.Lead += " (" + inc.Model + " only)"
	}

	line, its := "", "Its"
	if len(inc.Also) > 0 {
		its = "Their"
	}

	switch {
	case inc.ByPage:
		line = "Read from the provider’s shared status page; product not known"
	case inc.Official:
		// Known from the provider's page alone: not something we measured.
		// Its own title says what it was, in its own words.
		line = its + " status page reported it"
	default:
		line = capital(strings.ToLower(inc.Severity)) + ", found by our own checks"
	}

	if inc.Official && inc.Title != "" {
		line += ": “" + inc.Title + "”"
	}

	// The severity is our label for the provider's report, not its word. The
	// line goes on after the sentence, so its full stop is left to what follows.
	if (inc.ByPage || inc.Official) && inc.Shown != "" {
		line += ". " + strings.TrimSuffix(inc.Shown, ".")
	}

	if inc.AlreadyOpen {
		line += ". Already open when we started watching on " + inc.FirstSeen.UTC().Format("2 Jan")
		if !inc.Started.IsZero() {
			line += "; the provider gives " + inc.Started.UTC().Format("2 Jan 2006") + " as the start"
		}
	} else {
		stamp := digestStamp
		if inc.Started.UTC().Year() != to.UTC().Year() {
			stamp = "2 Jan 2006, 15:04"
		}

		line += ". Started " + inc.Started.UTC().Format(stamp) + " UTC"
		if inc.StartRead {
			line += " (our first reading of it)"
		}
	}

	switch {
	case inc.Open && inc.Recovering:
		line += ", recovering when this was written."
	case inc.Open:
		line += ", still open when this was written."
	case inc.Lasted == "":
		line += ", resolved."
	default:
		line += ", lasted " + inc.Lasted + "."
		if inc.EndRead {
			line += " The end is our own reading."
		}
	}

	if inc.LeadMinutes > 0 && !inc.Official {
		line += " We saw it " + strconv.Itoa(inc.LeadMinutes) + " min before the provider’s status page."
	}

	row.Text = line

	return row
}

// digestWhy says why this person gets the mail: they asked for it, on the
// site's form, which confirms the address, or with the switch in their account.
const digestWhy = "You get this email because you asked for it on OpenSI Health."

// footer is the part of the mail that is the recipient's own.
func footer(unsubscribe string) string {
	return "\nUnsubscribe: " + unsubscribe + "\n" + digestWhy + "\n"
}

// DigestPreview is the weekly email as the operators' page shows it.
type DigestPreview struct {
	Mail   Message   // as each reader gets it
	Slot   time.Time // the slot the text belongs to
	Due    bool      // the slot's 24 hours are running: this is what is being sent
	Next   time.Time // the slot after
	Week   string
	Sample bool
	State  string // why nothing is sent; empty when sending is on
}

// Preview builds the text without sending anything. Inside the 24 hours after
// a slot it is that slot's text; otherwise it is what would go out if the
// next slot were now.
func (d *Digest) Preview() DigestPreview {
	now := d.now().UTC()
	slot := d.at.Slot(now)

	p := DigestPreview{Slot: slot, Due: now.Sub(slot) <= digestWindow, Next: slot.AddDate(0, 0, digestDays), State: d.state()}

	to := slot
	if !p.Due {
		to = now
	}

	p.Week = Week(to)
	if !p.Due {
		p.Week = Week(p.Next)
	}

	if d.facts != nil {
		f := d.facts(to.AddDate(0, 0, -digestDays), to, true)
		e := digestMail(f, d.baseURL, d.baseURL+newsUnsubscribePath)
		p.Mail = Message{To: "each reader", Preheader: e.Preheader, HTML: mailtpl.Part(e)}
		p.Mail.Subject, p.Mail.Text = DigestText(f, d.baseURL)
		// As sent, but for the link, which is each reader's own.
		p.Mail.Text += footer("(each reader’s own link)")
		p.Sample = f.Sample
	}

	return p
}

// state says why nothing is sent on schedule, or "" when it is.
func (d *Digest) state() string {
	switch {
	case d.caps.Dev:
		return "MODE=dev: the weekly email is shown here and never sent on schedule. Nothing is sent."
	case !d.caps.Mail:
		return "No mail transport is connected. Nothing is sent."
	case !d.caps.Unsubscribe:
		return "SESSION_SECRET is unset, so no unsubscribe link can be built. Nothing is sent."
	case d.facts == nil:
		return "This instance has no measurements to report. Nothing is sent."
	}

	return ""
}

// Status counts one week's sending.
func (d *Digest) Status(ctx context.Context, week string) (store.DigestProgress, error) {
	return d.repo.DigestStatus(ctx, week)
}

// Run sends this week's email to the subscribers still owed it. It is called
// every minute and works for 24 hours after the slot.
//
// It does nothing, and reads and claims nothing, unless a mail really leaves
// and an unsubscribe link can be built. One subscriber is claimed, mailed,
// then marked. A failed send deletes the claim and ends the run; after a wait
// a later run goes on with the next subscriber and comes back to this one.
// A run attempts at most digestCap subscribers.
func (d *Digest) Run(ctx context.Context, stop <-chan struct{}) (sent int, err error) {
	if !d.caps.Delivers() || d.facts == nil {
		return 0, nil
	}

	now := d.now().UTC()
	slot := d.at.Slot(now)

	if now.Sub(slot) > digestWindow {
		return 0, nil
	}

	if !d.caps.Unsubscribe {
		// The existing rule: the digest is never sent without an unsubscribe
		// link.
		d.log.Errorf("weekly email not sent: SESSION_SECRET is unset, so no unsubscribe link can be built")

		return 0, nil
	}

	if !d.running.TryLock() {
		return 0, nil
	}
	defer d.running.Unlock()

	week := Week(slot)
	if d.afterWeek != week {
		d.after, d.afterWeek = 0, week
		d.wait, d.retryAt = 0, time.Time{}
	}

	if now.Before(d.retryAt) {
		return 0, nil
	}

	// One text for the run, built from memory.
	f := d.facts(slot.AddDate(0, 0, -digestDays), slot, false)
	if f.Sample {
		d.note(ctx, week, "there is sample data, which is never mailed")

		return 0, nil
	}

	subject, body := DigestText(f, d.baseURL)

	for tried := 0; tried < digestCap; {
		batch, err := d.repo.DigestRecipients(ctx, week, d.after, min(digestBatch, digestCap-tried))
		if err != nil {
			return sent, err
		}

		if len(batch) == 0 {
			// The end of the list. From its start it is empty: everybody has
			// theirs, or nobody asked for it.
			if d.after == 0 {
				return sent, d.settle(ctx, week)
			}

			d.after = 0

			// A run that began past the end has tried nobody yet.
			if tried == 0 {
				continue
			}

			return sent, nil
		}

		for _, r := range batch {
			if stopped(ctx, stop) {
				return sent, nil
			}

			tried++
			d.after = r.ID

			link, ok := d.news.UnsubscribeURL(r.Email)
			if !ok {
				d.log.Errorf("weekly email not sent: no unsubscribe link can be built")

				return sent, nil
			}

			won, err := d.repo.ClaimDigest(ctx, r.ID, week, d.now())
			if err != nil {
				return sent, err
			}

			if !won {
				continue
			}

			// Past the day's limit the claim is given back: a later run in
			// the week's window, after 00:00 UTC, sends it.
			var (
				giveBack func()
				fits     = true
			)

			if d.Budget != nil {
				giveBack, fits = d.Budget(ctx)
			}

			if !fits {
				if rerr := d.repo.ReleaseDigest(context.WithoutCancel(ctx), r.ID, week); rerr != nil {
					d.log.Errorf("weekly email: the claim of subscriber %d could not be released: %v", r.ID, rerr)
				}

				d.after = 0
				d.note(ctx, week, "the day's email limit for the weekly email (at most half of all) was reached; the rest is tried again "+
					"after 00:00 UTC, until 24 hours after the slot, and anyone not reached by then gets none this week")

				return sent, nil
			}

			if err := d.mail.Send(ctx, Message{To: r.Email, Subject: subject, Text: body + footer(link),
				HTML: DigestHTML(f, d.baseURL, link), Unsubscribe: link}); err != nil {
				var refused *Refused
				if errors.As(err, &refused) && giveBack != nil {
					giveBack()
				}

				d.wait = min(max(2*d.wait, digestFirstWait), digestMaxWait)
				d.retryAt = d.now().Add(d.wait)

				d.log.Errorf("weekly email to %s was not sent and will be tried again: %v", MaskEmail(r.Email), err)

				if cerr := d.repo.CountDigestFailure(context.WithoutCancel(ctx), week, d.now()); cerr != nil {
					d.log.Errorf("weekly email: a failed send could not be counted: %v", cerr)
				}

				if rerr := d.repo.ReleaseDigest(context.WithoutCancel(ctx), r.ID, week); rerr != nil {
					d.log.Errorf("weekly email: the claim of subscriber %d could not be released: %v", r.ID, rerr)
				}

				return sent, nil
			}

			d.wait, d.retryAt = 0, time.Time{}

			if err := d.repo.MarkDigestSent(context.WithoutCancel(ctx), r.ID, week, d.now()); err != nil {
				return sent, err
			}

			sent++

			// Sending again, so a note of why not is out of date.
			d.note(ctx, week, "")

			d.sleep(mailGap)
		}
	}

	return sent, nil
}

// settle runs when nobody is owed the week's email. With nobody on the list
// it says so, so that a week with no mail is not a silent one.
func (d *Digest) settle(ctx context.Context, week string) error {
	st, err := d.repo.DigestStatus(ctx, week)
	if err != nil {
		return err
	}

	if st.Recipients == 0 && st.Sent == 0 {
		d.note(ctx, week, "nobody has turned it on")

		return nil
	}

	d.note(ctx, week, "")

	return nil
}

// note keeps why nothing, or not all, of a week went out, for the operators'
// page, and logs it once. "" clears it.
func (d *Digest) note(ctx context.Context, week, why string) {
	if key := week + why; d.noted == key {
		return
	} else {
		d.noted = key
	}

	fresh, err := d.repo.NoteDigest(context.WithoutCancel(ctx), week, why, d.now())
	if err != nil {
		d.noted = ""
		d.log.Errorf("weekly email: the note of %s could not be kept: %v", week, err)

		return
	}

	if fresh && why != "" {
		d.log.Infof("weekly email %s: %s", week, why)
	}
}

// lastSlot says what became of the latest slot, for the operators' page.
func lastSlot(st store.DigestProgress, due bool) string {
	switch {
	case st.Note != "":
		return "Sent " + strconv.Itoa(st.Sent) + ": " + st.Note + "."
	case st.Sent > 0:
		return "Sent " + strconv.Itoa(st.Sent) + "."
	case st.Failed > 0 && due:
		return "Nothing sent yet: " + plural(st.Failed, "try", "tries") + " to send failed. The server log has each error."
	case st.Failed > 0:
		return "Nothing was sent: " + plural(st.Failed, "try", "tries") + " to send failed. The server log has each error."
	case due:
		return "Nothing sent yet."
	}

	return "Nothing was sent, and no reason is recorded: this server was not running, or could not send, in the 24 hours after the slot."
}

const pageDigest = "app_digest"

// slotLayout is a time of the weekly email on the operators' page.
const slotLayout = "Monday 2 Jan, 15:04 UTC"

// AdminDigest is GET /admin/digest: the weekly email as it would be sent, how
// many subscribers it would go to and when it last went. It sends nothing.
func (h *Handlers) AdminDigest(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	p := h.Digest.Preview()

	data := map[string]any{
		"Title": "Weekly email", "Preview": p, "From": h.d.EmailFrom, "Schedule": h.d.WeeklyAt.String(),
		"SlotAt": p.Slot.Format(slotLayout), "NextAt": p.Next.Format(slotLayout),
	}

	st, err := h.Digest.Status(ctx, p.Week)
	if err != nil {
		return h.page(ctx, pageDigest, s, data, err)
	}

	data["Recipients"] = st.Recipients
	data["Sent"] = strconv.Itoa(st.Sent) + " of " + strconv.Itoa(st.Recipients)
	data["Stuck"] = st.Claimed - st.Sent
	data["Last"] = "never"

	// The latest slot, which outside its 24 hours is not the week above.
	last := st
	if week := Week(p.Slot); week != p.Week {
		if last, err = h.Digest.Status(ctx, week); err != nil {
			return h.page(ctx, pageDigest, s, data, err)
		}
	}

	data["LastSlot"], data["Failed"] = lastSlot(last, p.Due), last.Failed

	if !st.LastSent.IsZero() {
		data["Last"] = st.LastSent.UTC().Format(auditLayout)
	}

	return h.page(ctx, pageDigest, s, data, nil)
}

// weeklyAt reads WEEKLY_EMAIL_AT. A value that does not parse is logged and
// replaced by the default: a typo must not stop the weekly email.
func weeklyAt(v string, log Logger) Schedule {
	if strings.TrimSpace(v) == "" {
		return DefaultSchedule
	}

	s, ok := ParseSchedule(v)
	if !ok {
		log.Errorf("account: WEEKLY_EMAIL_AT %q is not a weekday and a time like \"Mon 09:00\"; using %s", v, DefaultSchedule)

		return DefaultSchedule
	}

	return s
}
