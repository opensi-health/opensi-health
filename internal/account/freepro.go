package account

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Pro given for free: an operator gives it to an address, with a last day. It
// starts when the owner of the address signs in, there is no card in it, and
// it can't turn into a charge: when it ends the account is on Free, as after
// any other downgrade. A subscription and a free Pro never touch each other:
// whichever of the two is left keeps the plan.

const (
	// DefaultFreeProLimit is FREE_PRO_LIMIT when it is not set: how many can
	// be open at a time. What one costs is alert email. In the week from 18
	// December 2026 the services people watch most had between one and eight
	// incidents each, about 1.2 a day over ten of them, and an incident is
	// two emails: 2 or 3 a day for one account, 25 for ten. Alerts always
	// keep 40 of the site's 100 a day, and 15 of those are for plans that
	// are paid for, which leaves 25.
	DefaultFreeProLimit = 10
	// FreeProMails is those 25. The page says it, and a test in notify holds
	// it to the numbers there.
	FreeProMails = 25

	freeProDays    = 90  // how far ahead the form's last day starts
	freeProMaxDays = 366 // and the furthest it can be
	freeProNoteMax = 300 // characters, as the column holds
	freeProList    = 50  // ended ones that the page shows

	// freeProNotice is how long before the end the dashboard says so, and
	// how long after it. It is the length of the trial, so that somebody who
	// subscribes in that time pays nothing for days they had for free.
	freeProNotice = TrialDays * 24 * time.Hour

	// freeProKeep is how long a row is kept after its end.
	freeProKeep = 365 * 24 * time.Hour

	// Why a plan changed, as the audit log keeps it.
	freeProStarted = "free_pro"
	freeProOver    = "free_pro_over"
)

// FreeProRepo is the storage of free Pros. *store.Store implements it.
type FreeProRepo interface {
	GiveFreePro(ctx context.Context, email, note string, ends, now time.Time, limit int) (id uint64, ok bool, err error)
	FreeProByID(ctx context.Context, id uint64) (store.FreePro, bool, error)
	FreeProOpen(ctx context.Context) ([]store.FreePro, error)
	FreeProEnded(ctx context.Context, limit int) ([]store.FreePro, error)
	FreeProOfTeam(ctx context.Context, teamID uint64) (store.FreePro, bool, error)
	ChangeFreePro(ctx context.Context, id uint64, note string, ends, now time.Time) (bool, error)
	FreeProToStart(ctx context.Context, email string, now time.Time) ([]store.FreeProDue, error)
	FreeProOver(ctx context.Context, now time.Time) ([]uint64, error)
	FreeProDropped(ctx context.Context, now time.Time) ([]uint64, error)
	StartFreePro(ctx context.Context, id, teamID uint64, now time.Time) (started, raised bool, err error)
	EndFreePro(ctx context.Context, id uint64, by string, now time.Time, paying []string) (f store.FreePro, ended, lowered bool, err error)
	ClaimFreeProMail(ctx context.Context, id uint64, ends, now time.Time) (bool, error)
	ReleaseFreeProMail(ctx context.Context, f store.FreePro, claimed time.Time) error
	SettleWaitlist(ctx context.Context, email, feature string, now time.Time) error
	FreeProEmails(ctx context.Context, since time.Time) (int, error)
	FreeProRaised(ctx context.Context, paying []string) (int, error)
	PruneFreePro(ctx context.Context, before time.Time) (int64, error)
}

// freeProStore is what FreePros reads and writes.
type freeProStore interface {
	FreeProRepo
	UserByEmail(ctx context.Context, email string) (store.User, bool, error)
	Memberships(ctx context.Context, userID uint64) ([]store.Membership, error)
	SubscriptionByTeam(ctx context.Context, teamID uint64) (store.Subscription, bool, error)
	KeepFreePro(ctx context.Context, teamID uint64, now time.Time) (bool, error)
}

// FreePros gives Pro for free, and starts and ends it.
type FreePros struct {
	repo  freeProStore
	audit *Audit
	limit int
	now   func() time.Time
	log   Logger
}

// Refusals of the operators' form.
var (
	errFreeProEmail = httpx.BadRequest("Type one email address, such as name@example.com.")
	errFreeProTaken = httpx.Error{Code: http.StatusConflict, Message: "This address has Pro for free already. Change its last day in the list."}
	errFreeProPays  = httpx.Error{Code: http.StatusConflict, Message: "This account pays for Pro. Pro for free would not stop the payments. Its owner can cancel under Billing first."}
	errFreeProGone  = httpx.Error{Code: http.StatusConflict, Message: "That one is over already."}
)

func errFreeProFull(limit int) error {
	if limit == 0 {
		return httpx.Error{Code: http.StatusConflict, Message: "FREE_PRO_LIMIT is 0 on this server, so none can be given."}
	}

	return httpx.Error{Code: http.StatusConflict,
		Message: fmt.Sprintf("All %d places are taken. End one, or raise FREE_PRO_LIMIT.", limit)}
}

// freeProLimit reads FREE_PRO_LIMIT. A value that is no count is logged and
// the default takes its place.
func freeProLimit(raw string, log Logger) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultFreeProLimit
	}

	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		log.Errorf("account: FREE_PRO_LIMIT %q is not a number of 0 or more; using %d", raw, DefaultFreeProLimit)

		return DefaultFreeProLimit
	}

	return n
}

// throughDay is the last whole day before an end, which is a midnight.
func throughDay(ends time.Time) time.Time { return ends.UTC().Add(-time.Second) }

// shortDay writes a day in a table: "31 Jan 2027". Days of a free Pro are UTC
// for everybody, as its last day is.
func shortDay(t time.Time) string { return t.UTC().Format("2 Jan 2006") }

// longDay writes a day in a sentence: "31 January 2027".
func longDay(t time.Time) string { return t.UTC().Format("2 January 2006") }

// lastDay reads the form's last day and gives the midnight that ends it.
func (f *FreePros) lastDay(raw string) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}, httpx.BadRequest("Pick the last day.")
	}

	today := f.now().UTC().Truncate(24 * time.Hour)

	switch {
	case d.Before(today):
		return time.Time{}, httpx.BadRequest("The last day has passed. Pick today or a later day. To stop it now, press End.")
	case d.After(today.AddDate(0, 0, freeProMaxDays)):
		return time.Time{}, httpx.BadRequest("Pick a last day within a year. It can be moved later.")
	}

	return d.AddDate(0, 0, 1), nil
}

func freeProNote(raw string) (string, error) {
	note := strings.Join(strings.Fields(raw), " ")
	if utf8.RuneCountInString(note) > freeProNoteMax {
		return "", httpx.BadRequest(fmt.Sprintf("The note is too long. Use up to %d characters.", freeProNoteMax))
	}

	return note, nil
}

// ownTeam is the account a free Pro is for: the first team of their own.
func (f *FreePros) ownTeam(ctx context.Context, userID uint64) (uint64, bool, error) {
	ms, err := f.repo.Memberships(ctx, userID)
	if err != nil {
		return 0, false, err
	}

	for _, m := range ms {
		if m.Role == store.RoleOwner {
			return m.TeamID, true, nil
		}
	}

	return 0, false, nil
}

// check says why an address can't be given Pro for free, or nil.
func (f *FreePros) check(ctx context.Context, email string) error {
	open, err := f.repo.FreeProOpen(ctx)
	if err != nil {
		return err
	}

	for _, o := range open {
		if o.Email == email {
			return errFreeProTaken
		}
	}

	if len(open) >= f.limit {
		return errFreeProFull(f.limit)
	}

	u, ok, err := f.repo.UserByEmail(ctx, email)
	if err != nil || !ok {
		return err
	}

	team, ok, err := f.ownTeam(ctx, u.ID)
	if err != nil || !ok {
		return err
	}

	sub, ok, err := f.repo.SubscriptionByTeam(ctx, team)
	if err != nil {
		return err
	}

	if ok && paying(sub.Status) {
		return errFreeProPays
	}

	return nil
}

// Give gives Pro for free to an address, and starts it at once where the
// owner of the address has signed in before.
func (f *FreePros) Give(ctx context.Context, email, note string, ends time.Time) (uint64, error) {
	if err := f.check(ctx, email); err != nil {
		return 0, err
	}

	id, ok, err := f.repo.GiveFreePro(ctx, email, note, ends, f.now(), f.limit)

	switch {
	case errors.Is(err, store.ErrFreeProTaken):
		return 0, errFreeProTaken
	case err != nil:
		return 0, err
	case !ok:
		return 0, errFreeProFull(f.limit)
	}

	// It is given whatever happens next: what does not start here is
	// started by the minute's run.
	if err := f.start(ctx, email); err != nil {
		f.log.Errorf("free pro %d: starting it: %v", id, err)
	}

	return id, nil
}

// Arrived starts what waits for an address whose owner just signed in. A
// failure never stops the sign-in: the minute's run tries again.
func (f *FreePros) Arrived(ctx context.Context, email string) {
	if err := f.start(ctx, email); err != nil {
		f.log.Errorf("free pro: starting what waits for a sign-in: %v", err)
	}
}

// start starts the free Pros whose address has signed in; email "" is all.
func (f *FreePros) start(ctx context.Context, email string) error {
	due, err := f.repo.FreeProToStart(ctx, email, f.now())
	if err != nil {
		return err
	}

	var failed error

	for _, d := range due {
		team, ok, err := f.ownTeam(ctx, d.UserID)
		if err != nil || !ok {
			failed = errors.Join(failed, err)

			continue
		}

		_, raised, err := f.repo.StartFreePro(ctx, d.ID, team, f.now())
		if err != nil {
			failed = errors.Join(failed, err)

			continue
		}

		if raised {
			f.planChanged(ctx, team, Free, Pro, freeProStarted)
		}
	}

	return failed
}

// end ends one, whoever asked for it.
func (f *FreePros) end(ctx context.Context, id uint64, by string) (store.FreePro, error) {
	row, ended, lowered, err := f.repo.EndFreePro(ctx, id, by, f.now(), payingStatuses)
	if err != nil {
		return row, err
	}

	if lowered {
		f.planChanged(ctx, row.TeamID, Pro, Free, freeProOver)
	}

	if !ended {
		return row, errFreeProGone
	}

	return row, nil
}

// planChanged leaves the change in the account's own audit log. The system is
// the actor: which operator gave it is in the operators' rows.
func (f *FreePros) planChanged(ctx context.Context, team uint64, from, to Plan, why string) {
	f.audit.Record(ctx, Entry{
		TeamID: team, Action: ActPlanChanged, TargetType: targetTeam, TargetID: idText(team),
		Detail: Detail{From: string(from), To: string(to), Method: why},
	})
}

// Run is the minute's work: end what is over, start what can start, and put
// back a plan that a payment took away in the moment a free Pro started. It
// changes nothing a second time, so any number of servers can run it.
func (f *FreePros) Run(ctx context.Context) error {
	over, failed := f.repo.FreeProOver(ctx, f.now())

	for _, id := range over {
		if _, err := f.end(ctx, id, store.FreeProByDate); err != nil && !errors.Is(err, errFreeProGone) {
			failed = errors.Join(failed, err)
		}
	}

	failed = errors.Join(failed, f.start(ctx, ""))

	dropped, err := f.repo.FreeProDropped(ctx, f.now())
	failed = errors.Join(failed, err)

	for _, team := range dropped {
		kept, err := f.repo.KeepFreePro(ctx, team, f.now())
		failed = errors.Join(failed, err)

		if kept {
			f.planChanged(ctx, team, Free, Pro, freeProStarted)
		}
	}

	return failed
}

// Prune forgets those that were over a year ago.
func (f *FreePros) Prune(ctx context.Context) (int64, error) {
	return f.repo.PruneFreePro(ctx, f.now().Add(-freeProKeep))
}

// Unpaid is how many accounts are on Pro without paying for it.
func (f *FreePros) Unpaid(ctx context.Context) (int, error) {
	return f.repo.FreeProRaised(ctx, payingStatuses)
}

// ---- what the account's owner sees ----

// freeProView is what the signed-in pages say about a free Pro.
type freeProView struct {
	// Through is its last day, Over whether that has passed, and Soon
	// whether it is close enough to say so on every page that shows it.
	Through    string
	Soon, Over bool
	// Free is what the Free plan has, in words.
	Free string
	// BuyFrom is the first day on which subscribing costs no free day.
	BuyFrom string
}

// view is what to show a team, or nil. A team that pays sees its
// subscription instead.
func (f *FreePros) view(ctx context.Context, s *Session, caps Capabilities) (*freeProView, error) {
	row, ok, err := f.repo.FreeProOfTeam(ctx, s.TeamID)
	if err != nil || !ok {
		return nil, err
	}

	sub, ok, err := f.repo.SubscriptionByTeam(ctx, s.TeamID)
	if err != nil || ok && paying(sub.Status) {
		return nil, err
	}

	now := f.now()
	v := &freeProView{Free: freeInWords(caps)}

	switch {
	case row.EndedAt.IsZero() && s.Plan != Free:
		v.Through, v.Soon = longDay(throughDay(row.EndsAt)), row.EndsAt.Sub(now) <= freeProNotice
		v.BuyFrom = longDay(row.EndsAt.Add(-freeProNotice))
	case !row.EndedAt.IsZero() && s.Plan == Free && now.Sub(row.EndedAt) < freeProNotice:
		// One that an operator ended before its day ended when they did.
		last := throughDay(row.EndsAt)
		if row.EndedAt.Before(last) {
			last = row.EndedAt
		}

		v.Through, v.Over = longDay(last), true
	default:
		return nil, nil
	}

	return v, nil
}

// freeInWords is what the Free plan holds of the things Pro has more of,
// from its Limits.
func freeInWords(caps Capabilities) string {
	l := LimitsFor(Free)
	out := []string{"alerts for " + quantity(l.MaxAlertServices, "service", "services")}

	if !l.InstantEmail {
		out = append(out, "email alerts once a day")
	}

	if caps.Services {
		out = append(out, quantity(l.Services, "private service", "private services")+" checked every "+everyWords(l.FastestCheck))
	}

	if l.APICallsPerMonth == 0 {
		out = append(out, "no API keys")
	}

	return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
}

// proAdds is the Pro card's lines for somebody who has it for free.
func (h *Handlers) proAdds() []string {
	for _, c := range h.cards(nil, h.caps.Given()) {
		if c.Plan != Pro {
			continue
		}

		var out []string

		for _, f := range c.Features {
			if f != EverythingInFree {
				out = append(out, f)
			}
		}

		return out
	}

	return nil
}

// ---- the email ----

// freeProMail tells somebody that they have Pro for free. asked says that
// they are on the waitlist for it.
func freeProMail(f store.FreePro, adds []string, asked bool, signin string) Message {
	last := longDay(throughDay(f.EndsAt))
	subject := "You have Pro on OpenSI Health for free, through " + last
	what := "We gave this address, " + f.Email + ", the Pro plan of OpenSI Health for free, through " + last + " (UTC)."

	if !f.MailedAt.IsZero() {
		subject = "Your free Pro on OpenSI Health now runs through " + last
		what = "The last day of your free Pro plan on OpenSI Health has changed. It now runs through " + last + " (UTC)."
	}

	const money = "There is no card to enter, and it never turns into a charge."

	after := "After that day your account is on the Free plan. Nothing you set up is deleted."

	why := "You got this email because a person who runs OpenSI Health gave Pro to this address. If you don’t want it, you don’t have to do anything."
	if asked {
		why = "You got this email because you asked us to tell you about the Pro plan. If you don’t want it, you don’t have to do anything."
	}

	const how = "To use it, sign in with this address."

	text := what + "\n\n" + how + "\n" + signin + "\n\nWhat Pro adds to the Free plan:\n"
	for _, a := range adds {
		text += "- " + a + "\n"
	}

	text += "\n" + money + " " + after + "\n\n" + why + "\n"

	return Message{
		To: f.Email, Subject: subject, Text: text,
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: money,
			Heading:   subject,
			Lead:      []string{what, how},
			Sections:  []mailtpl.Section{{Title: "What Pro adds to the Free plan", Lines: adds}},
			Button:    mailtpl.Link{Label: "Sign in", URL: signin},
			Note:      money + " " + after,
			Why:       why,
		}),
		Key: freeProKey(f, subject, text),
	}
}

// freeProKey names one email: its words, and which one came before it. The
// same one handed over again, after a send that failed, has the same name. A
// last day that was moved and moved back has another.
func freeProKey(f store.FreePro, subject, text string) string {
	sum := sha256.Sum256([]byte(subject + "\x00" + text + "\x00" + f.MailedAt.UTC().Format(time.RFC3339Nano)))

	return "free-pro-" + idText(f.ID) + "-" + f.EndsAt.UTC().Format(time.DateOnly) + "-" + hex.EncodeToString(sum[:8])
}
