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
	"unicode"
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
	// be open at a time, until an operator sets a number on the page. What one costs is alert email. In the week from 18
	// December 2026 the services people watch most had between one and eight
	// incidents each, about 1.2 a day over ten of them, and an incident is
	// two emails: 2 or 3 a day for one account, 25 for ten. Alerts always
	// keep 40 of the site's 100 a day, and 15 of those are for plans that
	// are paid for, which leaves 25.
	DefaultFreeProLimit = 10
	// SiteMails is how many alert emails the site sends a day, to everybody,
	// and PaidMails how many of them, the last, only teams that pay can get. A
	// team with free Pro draws on the others as one that pays does, so more
	// places use more of them. The page says both, and a test in notify holds
	// them to the numbers there.
	SiteMails = 70
	PaidMails = 15

	freeProMonths  = 3   // how far ahead the form's last day starts
	freeProMaxDays = 366 // and the furthest it can be
	freeProNoteMax = 300 // characters, as the column holds
	freeProWordMax = 600 // the same for the words in the email
	freeProList    = 50  // ended ones that the page shows

	// freeProPlacesMax is the most places the page takes. It is there to
	// catch a slip of the finger.
	freeProPlacesMax = 1000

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
	GiveFreePro(ctx context.Context, email, note, words string, ends, now time.Time, limit int) (id uint64, ok bool, err error)
	GiveFreePros(ctx context.Context, g store.FreeProGift, now time.Time, limit int) (given []store.FreePro, letter uint64, err error)
	FreeProHopes(ctx context.Context, feature string, ids []uint64, paying []string) ([]store.FreeProHope, error)
	KeepFreeProMail(ctx context.Context, id uint64, claimed, now time.Time) (bool, error)
	FreeProByID(ctx context.Context, id uint64) (store.FreePro, bool, error)
	FreeProOpen(ctx context.Context) ([]store.FreePro, error)
	FreeProEnded(ctx context.Context, limit int) ([]store.FreePro, error)
	FreeProOfTeam(ctx context.Context, teamID uint64) (store.FreePro, bool, error)
	ChangeFreePro(ctx context.Context, id uint64, note, words string, ends, now time.Time) (bool, error)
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
	FreeProPlaces(ctx context.Context) (places int, set bool, err error)
	SetFreeProPlaces(ctx context.Context, places int, now time.Time) error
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
	limit int // FREE_PRO_LIMIT, until an operator sets a number (see places)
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

// freeProFull says that no place is left, and what makes one.
func freeProFull(open, places int) string {
	switch over := open - places; {
	case places == 0:
		return "The number of places is 0, so none can be given."
	case over > 0:
		return fmt.Sprintf("%d have it, and there is room for %d. Another can be given once %d have ended.", open, places, over+1)
	case places == 1:
		return "The one place is taken. End it, or allow more."
	}

	return fmt.Sprintf("All %d places are taken. End one, or allow more.", places)
}

func errFreeProFull(ctx context.Context, f *FreePros, places int) error {
	open := places
	if list, err := f.repo.FreeProOpen(ctx); err == nil {
		open = max(places, len(list))
	}

	return httpx.Error{Code: http.StatusConflict, Message: freeProFull(open, places) + " The number is at the end of the page."}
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

// freeProWords cleans what an operator wrote for the reader.
func freeProWords(raw string) (string, error) {
	words := writeText(raw, true)
	if utf8.RuneCountInString(words) > freeProWordMax {
		return words, httpx.BadRequest(fmt.Sprintf("Your words are too long. Use up to %d characters.", freeProWordMax))
	}

	return words, nil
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

// places is how many can be open at a time: the number an operator set on the
// page, and FREE_PRO_LIMIT while none has.
func (f *FreePros) places(ctx context.Context) (int, error) {
	n, set, err := f.repo.FreeProPlaces(ctx)
	if err != nil || !set {
		return f.limit, err
	}

	return n, nil
}

// setPlaces changes that number. Fewer than are open ends none of them: no
// more are given until enough are over.
func (f *FreePros) setPlaces(ctx context.Context, raw string) (was, to int, err error) {
	if was, err = f.places(ctx); err != nil {
		return was, was, err
	}

	to, err = strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || to < 0 || to > freeProPlacesMax {
		return was, was, httpx.BadRequest(fmt.Sprintf("Type a whole number from 0 to %s.", grouped(freeProPlacesMax)))
	}

	// What it is already is not kept: FREE_PRO_LIMIT goes on counting.
	if to == was {
		return was, to, nil
	}

	return was, to, f.repo.SetFreeProPlaces(ctx, to, f.now())
}

// check says why an address can't be given Pro for free, or nil.
func (f *FreePros) check(ctx context.Context, email string) error {
	open, err := f.repo.FreeProOpen(ctx)
	if err != nil {
		return err
	}

	places, err := f.places(ctx)
	if err != nil {
		return err
	}

	for _, o := range open {
		if o.Email == email {
			return errFreeProTaken
		}
	}

	if len(open) >= places {
		return errFreeProFull(ctx, f, places)
	}

	if pays, err := f.pays(ctx, email); err != nil || !pays {
		return err
	}

	return errFreeProPays
}

// pays reports whether the account of an address has a subscription.
func (f *FreePros) pays(ctx context.Context, email string) (bool, error) {
	u, ok, err := f.repo.UserByEmail(ctx, email)
	if err != nil || !ok {
		return false, err
	}

	team, ok, err := f.ownTeam(ctx, u.ID)
	if err != nil || !ok {
		return false, err
	}

	sub, ok, err := f.repo.SubscriptionByTeam(ctx, team)

	return err == nil && ok && paying(sub.Status), err
}

// Give gives Pro for free to an address, and starts it at once where the
// owner of the address has signed in before.
func (f *FreePros) Give(ctx context.Context, email, note, words string, ends time.Time) (uint64, error) {
	if err := f.check(ctx, email); err != nil {
		return 0, err
	}

	places, err := f.places(ctx)
	if err != nil {
		return 0, err
	}

	id, ok, err := f.repo.GiveFreePro(ctx, email, note, words, ends, f.now(), places)

	switch {
	case errors.Is(err, store.ErrFreeProTaken):
		return 0, errFreeProTaken
	case err != nil:
		return 0, err
	case !ok:
		return 0, errFreeProFull(ctx, f, places)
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
		out = append(out, ownSites(l.Services)+" checked every "+everyWords(l.FastestCheck))
	}

	if l.APICallsPerMonth == 0 {
		out = append(out, "no API keys")
	}

	return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
}

// ---- the email ----

// freeProLetter is what the email about a free Pro says besides its day.
type freeProLetter struct {
	// Name is the reader's first name, or "" where we have none.
	Name string
	// Asked: they are on the waitlist for Pro.
	Asked bool
	// From is the operator who gives it, or "".
	From string
	// Reply is the address that answers go to, or "".
	Reply string
	// First is what to do first with Pro.
	First  []mailtpl.Row
	SignIn string
}

// freeProMail tells somebody that they have Pro for free, or that its last
// day moved. What they wrote for the reader, f.Words, stands as it is typed.
func freeProMail(f store.FreePro, l freeProLetter) Message {
	day := longDay(throughDay(f.EndsAt))

	const money = "There is no card to add, and it never turns into a charge."

	e := mailtpl.Email{
		Heading:     "A gift for you",
		Preheader:   "Nothing to pay and no card to add. Sign in and it’s on.",
		Pass:        mailtpl.Pass{Title: "Pro", Text: "Free through " + day + " (UTC)", Small: "Sign in as " + f.Email},
		Button:      mailtpl.Link{Label: "Start using Pro", URL: l.SignIn},
		PointsTitle: "Good things to do first",
		Points:      l.First,
		Note:        money + " After that day you’re on the Free plan, and everything you set up stays.",
		Sign:        []string{"OpenSI Health"},
	}

	subject := "Pro is yours, free through " + day

	if l.Name != "" {
		e.Lead = append(e.Lead, "Hi "+l.Name+",")
	}

	switch {
	case !f.MailedAt.IsZero() && f.EndsAt.After(f.MailUntil):
		subject = "More time with Pro, free through " + day
		e.Heading = "More time with Pro"
		e.Preheader = "Still nothing to pay, and nothing to do."

		if f.StartedAt.IsZero() {
			e.Preheader = "Still nothing to pay. Sign in and it’s on."
		}

		e.Lead = append(e.Lead, "We moved the last day of your free Pro. It was "+longDay(throughDay(f.MailUntil))+".")
	case !f.MailedAt.IsZero():
		subject = "Your free Pro now runs through " + day
		e.Heading = "A new last day for your free Pro"
		e.Preheader = "Nothing is charged, and everything you set up stays."
		e.Lead = append(e.Lead, "It was going to run through "+longDay(throughDay(f.MailUntil))+". We’re sorry to make it shorter.")
	case l.Asked:
		e.Lead = append(e.Lead, "You asked us to tell you about Pro. We thought you should simply have it.")
	case f.Words == "":
		e.Lead = append(e.Lead, "OpenSI Health tells you when a service you build on has a problem. Pro is our paid plan, and we’d like you to have it.")
	}

	if !f.MailedAt.IsZero() {
		e.PointsTitle, e.Points, e.Button.Label = "", nil, "Open OpenSI Health"
	}

	e.Lead = append(e.Lead, paragraphs(f.Words)...)

	who := "OpenSI Health"
	if l.From != "" {
		who = l.From + " at OpenSI Health"
		e.Sign = []string{l.From, "OpenSI Health"}
	}

	e.Why = "You got this email because " + who + " gave Pro to this address. If it isn’t for you, you can ignore it."
	if l.Asked {
		e.Why = "You got this email because you asked OpenSI Health to tell you about Pro."
	}

	if l.Reply != "" {
		e.Note += " Questions? Reply to this email."
	}

	text := freeProText(e)

	return Message{
		To: f.Email, ReplyTo: l.Reply, Subject: subject, Preheader: e.Preheader, Text: text, HTML: mailtpl.Part(e),
		Key: freeProKey(f, subject, text),
	}
}

// freeProText is the plain-text part, in the order of the HTML part.
func freeProText(e mailtpl.Email) string {
	var b strings.Builder

	for _, p := range e.Lead {
		b.WriteString(p + "\n\n")
	}

	b.WriteString(e.Pass.Title + ": " + strings.ToLower(e.Pass.Text[:1]) + e.Pass.Text[1:] + "\n" + e.Pass.Small + "\n\n")
	b.WriteString(e.Button.Label + ":\n" + e.Button.URL + "\n\n")

	if len(e.Points) > 0 {
		b.WriteString(e.PointsTitle + "\n\n")

		for _, p := range e.Points {
			b.WriteString("- " + p.Lead + "\n  " + p.Text + "\n")
		}

		b.WriteString("\n")
	}

	b.WriteString(e.Note + "\n\n" + strings.Join(e.Sign, "\n") + "\n\n--\n" + e.Why + "\n")

	return b.String()
}

// firstWithPro is what to do first with Pro: what this instance can do, with
// the numbers of the plan.
func (h *Handlers) firstWithPro() []mailtpl.Row {
	var (
		caps = h.caps.Given()
		l    = LimitsFor(Pro)
		out  []mailtpl.Row
	)

	if caps.Live(FeatureAlerts) {
		by := "by email"
		if caps.StoresSecrets() {
			by = "by email, Slack, Discord or webhook"
		}

		out = append(out, mailtpl.Row{Lead: "Pick the services you depend on", Text: "Get an alert when one has a problem, " + by + ". Pick as many as you like."})
	}

	if caps.Services {
		out = append(out, mailtpl.Row{Lead: "Add your own sites and APIs",
			Text: "We check up to " + strconv.Itoa(l.Services) + " of them every " + everyWords(l.FastestCheck) + ". Only you see them."})
	}

	if caps.Live(FeatureAPI) {
		out = append(out, mailtpl.Row{Lead: "Read live status from your own code", Text: "An API key gives you " + grouped(l.APICallsPerMonth) + " calls a month."})
	}

	return out
}

// firstName is the first word of a name that reads as one, or "": a name can
// be a handle, or anything else that somebody typed.
func firstName(name string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(name), " ")
	if !plainName(first) {
		return ""
	}

	return first
}

// fullName is a name whose every word reads as one, or "".
func fullName(name string) string {
	words := strings.Fields(name)
	if len(words) == 0 || len(words) > 4 {
		return ""
	}

	for _, w := range words {
		if !plainName(w) {
			return ""
		}
	}

	return strings.Join(words, " ")
}

// plainName reports whether a word can stand in "Hi Ada,": two letters or
// more, the first a capital where its script has them, and not all capitals.
func plainName(w string) bool {
	n := 0

	for i, r := range w {
		switch {
		case unicode.IsMark(r), i > 0 && (r == '-' || r == '\'' || r == '’'):
			continue
		case !unicode.IsLetter(r), i == 0 && unicode.IsLower(r):
			return false
		}

		n++
	}

	return n >= 2 && n <= 24 && (n == 2 || strings.ToUpper(w) != w || strings.ToLower(w) == w)
}

// freeProKey names one email: its words, and which one came before it. The
// same one handed over again, after a send that failed, has the same name. A
// last day that was moved and moved back has another.
func freeProKey(f store.FreePro, subject, text string) string {
	sum := sha256.Sum256([]byte(subject + "\x00" + text + "\x00" + f.MailedAt.UTC().Format(time.RFC3339Nano)))

	return "free-pro-" + idText(f.ID) + "-" + f.EndsAt.UTC().Format(time.DateOnly) + "-" + hex.EncodeToString(sum[:8])
}
