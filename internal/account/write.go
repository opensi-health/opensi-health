package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What an operator writes to people from /admin/write: to those on a waitlist,
// or an answer to a message that somebody sent us. Each person gets an email
// of their own, from the site's own sender, and answers it to CONTACT_EMAIL.
//
// A text and its emails are stored first and sent after, so a restart loses
// none. Each email is taken by one sender and carries a key by which the mail
// service sends it once, so none goes twice.

const (
	writeSubjectMax = 150  // characters
	writeBodyMax    = 5000 // characters
	// writeMost is how many people one text can go to.
	writeMost = 200

	writeBatch   = 50 // emails read per statement
	writeRun     = 200
	writeTries   = 7
	writeBackoff = 10 * time.Minute // doubles with each try
	writeGap     = 150 * time.Millisecond
	writeTimeout = 15 * time.Second
	// writeStuck is how long an email can be taken before its sender is known
	// to have stopped.
	writeStuck = 5 * time.Minute
	// writtenKept is how long a text and whom it went to are kept.
	writtenKept = 365 * 24 * time.Hour
)

// waitsFor completes "asked OpenSI Health to tell you about".
var waitsFor = map[string]string{
	FeatureSignin: "signing in", FeatureAlerts: "alerts", FeatureWeeklyEmail: "the weekly email", FeaturePlanPro: "the Pro plan",
	FeaturePlanTeam: "the Team plan", FeatureAPI: "API keys", FeatureProbes: "checks of your own calls",
}

// WriteRepo is the storage it needs. *store.Store implements it.
type WriteRepo interface {
	AddWritten(ctx context.Context, w store.Written, to []string, now time.Time) (id uint64, added bool, err error)
	WrittenDue(ctx context.Context, message uint64, now time.Time, limit int) ([]store.WrittenMail, error)
	WrittenMails(ctx context.Context, message uint64) ([]store.WrittenMail, error)
	TakeWritten(ctx context.Context, id uint64, now time.Time) (bool, error)
	WrittenWent(ctx context.Context, id uint64, now time.Time) (answered bool, err error)
	WrittenWaits(ctx context.Context, id uint64, tries int, next time.Time, unsure bool) error
	WrittenFails(ctx context.Context, id uint64, why string, unsure bool) error
	HaltWritten(ctx context.Context, message uint64) (int, error)
	WrittenStopped(ctx context.Context, before time.Time) error
	SendWrittenAgain(ctx context.Context, message, mail uint64, now time.Time) (int, error)
	WrittenList(ctx context.Context, before uint64, limit int) (list []store.Written, more bool, err error)
	WrittenByID(ctx context.Context, id uint64) (store.Written, bool, error)
	WrittenAs(ctx context.Context, form string) (uint64, bool, error)
	WrittenToList(ctx context.Context, feature string) (map[string]store.WrittenTo, error)
	PruneWritten(ctx context.Context, before time.Time) (int64, error)

	WaitlistUntold(ctx context.Context) (map[string]int, error)
	WaitlistPromised(ctx context.Context) (map[string]int, error)
	WaitlistPeople(ctx context.Context, feature string, untold bool, limit int) ([]store.WaitlistRow, error)
	WaitlistPicked(ctx context.Context, feature string, ids []uint64) ([]store.WaitlistRow, error)
	WaitlistByID(ctx context.Context, id uint64) (store.WaitlistRow, bool, error)
	LeaveWaitlist(ctx context.Context, email string) (bool, error)

	Issues(ctx context.Context, f store.IssueFilter, limit, offset int) ([]store.Issue, store.IssueCount, error)
}

// Outbox stores and sends them.
type Outbox struct {
	repo    WriteRepo
	mail    Mailer
	caps    Capabilities
	contact string // where answers go, or ""
	baseURL string
	secret  string
	audit   *Audit
	now     func() time.Time
	log     Logger
	sleep   func(time.Duration)

	// ToList and Answer take one of the site's emails of the day for an email
	// to a waitlist and for an answer. Nil takes none. Left says how many each
	// has left today, or -1 where nothing limits them.
	ToList, Answer func(ctx context.Context) (giveBack func(), ok bool)
	Left           func(ctx context.Context, list bool) int
	// ADay is how many emails to a waitlist go out in a day at most, or -1.
	ADay func(ctx context.Context) int
	// Gift sends an email about Pro that was given for free to several people.
	Gift func(ctx context.Context, m store.WrittenMail) (outcome, error)

	// running lets one Send of this process work at a time.
	running sync.Mutex

	mu sync.Mutex
	// until is when the mail service, which said that its own limit is
	// reached, is asked again. mu guards it.
	until time.Time
}

// paused is until when nothing goes because the mail service said so, or zero.
func (o *Outbox) paused() time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.now().Before(o.until) {
		return o.until
	}

	return time.Time{}
}

// NewOutbox wires it. contact is CONTACT_EMAIL.
func NewOutbox(d Deps, caps Capabilities) *Outbox {
	to, _ := NormalizeEmail(d.ContactEmail)

	return &Outbox{
		repo: d.Store, mail: d.Mailer, caps: caps, contact: to, baseURL: d.BaseURL, secret: d.SessionSecret,
		audit: d.Audit, now: d.Now, log: orNop(d.Logger), sleep: time.Sleep,
	}
}

// Problem is why nothing can be written from here, or "". list is about the
// people on a waitlist.
func (o *Outbox) Problem(list bool) string {
	switch {
	case !o.caps.Mail:
		return "This server cannot send email, so nothing can be sent from here."
	case o.contact == "":
		return "CONTACT_EMAIL is not set, so an answer to these emails would reach nobody. Nothing is sent until it is."
	case list && !o.caps.Unsubscribe:
		return "SESSION_SECRET is not set, so these emails would have no link to leave the list. Nothing is sent until it is."
	}

	return ""
}

// resumes is when the next email of a kind can go, where none goes now, or zero.
func (o *Outbox) resumes(ctx context.Context, list bool) time.Time {
	if t := o.paused(); !t.IsZero() {
		return t
	}

	if o.left(ctx, list) == 0 {
		return nextDay(o.now())
	}

	return time.Time{}
}

// left is how many emails can go today, or -1.
func (o *Outbox) left(ctx context.Context, list bool) int {
	if o.Left == nil {
		return -1
	}

	return o.Left(ctx, list)
}

// mailPace is when n emails go: Now of them now and Later after After at
// least. ADay is how many go in a day at most, where not all of them do.
type mailPace struct {
	Now, Later, ADay int
	After            string
}

// pace is when n emails would go that are stored now.
func (o *Outbox) pace(ctx context.Context, n int, list bool) mailPace {
	p := mailPace{Now: n}
	left, until := o.left(ctx, list), o.resumes(ctx, list)

	if !until.IsZero() {
		left = 0
	}

	if left < 0 || left >= n {
		return p
	}

	if until.IsZero() {
		until = nextDay(o.now())
	}

	p.Now, p.Later, p.After = left, n-left, until.UTC().Format(writeStamp)

	if list && o.ADay != nil {
		if a := o.ADay(ctx); a >= 0 && a < p.Later {
			p.ADay = a
		}
	}

	return p
}

// ---- the text ----

// writeText cleans what was typed: one kind of line end, no control character,
// and nothing that turns the direction of the text around it.
func writeText(raw string, lines bool) string {
	raw = strings.ToValidUTF8(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(raw), "")

	raw = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && lines:
			return r
		case r == '\n', r == '\t':
			return ' '
		case unicode.IsControl(r), r >= '\u202A' && r <= '\u202E', r >= '\u2066' && r <= '\u2069', r == '\u2028', r == '\u2029':
			return -1
		}

		return r
	}, raw)

	if !lines {
		return strings.Join(strings.Fields(raw), " ")
	}

	out := strings.Split(raw, "\n")
	for i := range out {
		out[i] = strings.TrimRight(out[i], " ")
	}

	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// checkText cleans a subject and a body, and refuses what can't be sent.
func checkText(subject, body string) (string, string, error) {
	subject, body = writeText(subject, false), writeText(body, true)

	switch {
	case subject == "":
		return subject, body, httpx.BadRequest("Write a subject.")
	case utf8.RuneCountInString(subject) > writeSubjectMax:
		return subject, body, httpx.BadRequest("The subject is too long: " + strconv.Itoa(writeSubjectMax) + " characters at most.")
	case strings.TrimSpace(body) == "":
		return subject, body, httpx.BadRequest("Write a message.")
	case utf8.RuneCountInString(body) > writeBodyMax:
		return subject, body, httpx.BadRequest("The message is too long: " + strconv.Itoa(writeBodyMax) + " characters at most.")
	}

	return subject, body, nil
}

// paragraphs splits a text at its empty lines.
func paragraphs(body string) []string {
	var out []string

	for _, p := range strings.Split(body, "\n\n") {
		if p = strings.Trim(p, "\n"); strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}

	return out
}

// opening is what an inbox shows after the subject.
func opening(body string) string {
	line := []rune(strings.Join(strings.Fields(body), " "))
	if len(line) > 100 {
		return strings.TrimSpace(string(line[:100])) + "…"
	}

	return string(line)
}

// leaveLabel is the link every email of the waitlist ends with.
const leaveLabel = "Take me off the waitlist"

// writtenKey names one email for the mail service. It is the same at each try
// of a round, whatever the email says by then.
func writtenKey(m store.WrittenMail) string {
	return "written-" + idText(m.Message) + "-" + idText(m.ID) + "-" + strconv.Itoa(m.Round)
}

// compose writes one email. The page that shows it before it goes calls this
// too. issue is the message it answers, or nil.
func (o *Outbox) compose(m store.WrittenMail, issue *store.Issue) Message {
	var (
		// A letter: the subject stands above it already.
		e = mailtpl.Email{Preheader: opening(m.Body), Heading: m.Subject, Letter: true, Lead: paragraphs(m.Body)}
		b strings.Builder
	)

	b.WriteString(m.Body + "\n\n")

	out := Message{To: m.Email, Subject: m.Subject, Preheader: e.Preheader, ReplyTo: o.contact}
	if m.ID != 0 {
		out.Key = writtenKey(m)
	}

	switch {
	case issue != nil:
		e.Why = "You got this email because you wrote to OpenSI Health and left this address for the answer."
		title, lines := "You wrote on "+longDay(issue.At), quoted(*issue)

		if len(lines) > 0 {
			b.WriteString(title + ":\n")

			for _, l := range lines {
				b.WriteString(strings.TrimRight("> "+l, " ") + "\n")
			}

			b.WriteString("\n")

			e.Sections = []mailtpl.Section{{Title: title, Lines: lines, Quote: true}}
		}

		b.WriteString(e.Why + "\n")
	default:
		link := leaveURL(o.baseURL, o.secret, m.ListID, m.Email)
		e.Why = "You got this email because you asked OpenSI Health to tell you about " + waitsFor[m.Feature] + "."
		e.Manage = mailtpl.Link{Label: leaveLabel, URL: link}
		out.Unsubscribe = link

		b.WriteString(e.Why + "\n" + leaveLabel + ": " + link + "\n")
	}

	out.Text, out.HTML = b.String(), mailtpl.Part(e)

	return out
}

// quoted is what a visitor wrote, for the email that answers it. What they
// wrote about security stays off every email.
func quoted(i store.Issue) []string {
	if i.About == letterSecurity || strings.TrimSpace(i.Text) == "" {
		return nil
	}

	return strings.Split(noLinks(writeText(i.Text, true)), "\n")
}

// ---- leaving the waitlist ----

const leavePath = waitlistPath + "/leave"

// leaveToken proves that a link was made by us for one row of the waitlist.
func leaveToken(secret string, id uint64, email string) string {
	return idText(id) + "." + hmacHex(secret, "waitlist-off|"+idText(id)+"|"+email)
}

// leaveURL is the link that takes an address off the waitlist, or "" where none
// can be made.
func leaveURL(baseURL, secret string, id uint64, email string) string {
	if secret == "" || id == 0 {
		return ""
	}

	return baseURL + leavePath + "?token=" + url.QueryEscape(leaveToken(secret, id, email))
}

// leaver is the row of the waitlist a link names.
func (o *Outbox) leaver(ctx context.Context, token string) (store.WaitlistRow, bool, error) {
	raw, _, cut := strings.Cut(token, ".")
	id, err := strconv.ParseUint(raw, 10, 64)

	if o.secret == "" || !cut || err != nil || id == 0 {
		return store.WaitlistRow{}, false, nil
	}

	r, ok, err := o.repo.WaitlistByID(ctx, id)
	if err != nil || !ok || !httpx.Equal(token, leaveToken(o.secret, id, r.Email)) {
		return store.WaitlistRow{}, false, err
	}

	return r, true, nil
}

// Leave takes the address of a link off every waitlist.
func (o *Outbox) Leave(ctx context.Context, token string) (bool, error) {
	r, ok, err := o.leaver(ctx, token)
	if err != nil || !ok {
		return false, err
	}

	return o.repo.LeaveWaitlist(ctx, r.Email)
}

// ---- sending ----

// Send sends the emails that wait: those of one text, or with 0 all of them.
// It stops when the day's emails are used up, and at the first that the mail
// service turns away for a reason that is not the email's own.
func (o *Outbox) Send(ctx context.Context, stop <-chan struct{}, message uint64) (sent int, err error) {
	if o.Problem(false) != "" || !o.running.TryLock() {
		return 0, nil
	}
	defer o.running.Unlock()

	if !o.paused().IsZero() {
		return 0, nil
	}

	if err := o.repo.WrittenStopped(ctx, o.now().Add(-writeStuck)); err != nil {
		return 0, err
	}

	// Without a link to leave with, only answers go; out says the same of the
	// day's emails, which each of the two kinds has its own share of.
	out := map[bool]bool{true: o.Problem(true) != ""}

	for tried := 0; tried < writeRun; {
		due, err := o.repo.WrittenDue(ctx, message, o.now(), writeBatch)
		if err != nil {
			return sent, err
		}

		before := tried

		for _, m := range due {
			if stopped(ctx, stop) {
				return sent, nil
			}

			if out[m.IssueID == 0] {
				continue
			}

			tried++

			did, err := o.one(ctx, m)
			if err != nil {
				return sent, err
			}

			switch did {
			case wentOut:
				sent++

				o.sleep(writeGap)
			case noneLeft:
				out[m.IssueID == 0] = true
			case turnedAway:
				return sent, nil
			}
		}

		if tried == before || len(due) < writeBatch {
			return sent, nil
		}
	}

	return sent, nil
}

// outcome is what became of one email.
type outcome int

const (
	passedOver outcome = iota // it does not go now, and says nothing of the others
	wentOut
	noneLeft   // the day's emails for its kind are used up
	turnedAway // the mail service takes nothing now
)

// one sends one email.
func (o *Outbox) one(ctx context.Context, m store.WrittenMail) (outcome, error) {
	var (
		now   = o.now()
		issue *store.Issue
		take  = o.ToList
	)

	if m.Feature == store.WrittenGift {
		return o.Gift(ctx, m)
	}

	// What came between the press and now.
	switch {
	case !m.Unsure.IsZero() && now.Sub(m.Unsure) >= store.WrittenKnown:
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenUnsure, false)
	case m.IssueID != 0:
		take = o.Answer

		i, ok, err := o.issue(ctx, m.IssueID)
		if err != nil || !ok {
			return passedOver, err
		}

		issue = &i
	case m.ListID == 0:
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenLeft, false)
	case !m.News:
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenOne, false)
	case o.caps.Open(m.Feature):
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenOpen, false)
	case m.Feature == FeaturePlanPro && m.Free:
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenFree, false)
	}

	giveBack := func() {}

	if take != nil {
		back, ok := take(ctx)
		if !ok {
			return noneLeft, nil
		}

		giveBack = back
	}

	won, err := o.repo.TakeWritten(ctx, m.ID, now)
	if err != nil || !won {
		giveBack()

		return passedOver, err
	}

	// From here on what happened is recorded, whatever becomes of the request.
	ctx = context.WithoutCancel(ctx)
	sctx, cancel := context.WithTimeout(ctx, writeTimeout)
	err = o.mail.Send(sctx, o.compose(m, issue))

	cancel()

	return o.settle(ctx, m, err, giveBack)
}

// settle records what the mail service said about an email.
func (o *Outbox) settle(ctx context.Context, m store.WrittenMail, sendErr error, giveBack func()) (outcome, error) {
	var (
		refused *Refused
		now     = o.now()
		tries   = m.Tries + 1
		next    = now.Add(writeBackoff << (tries - 1))
		id      = "written email " + idText(m.ID)
	)

	if sendErr == nil {
		return wentOut, o.went(ctx, m)
	}

	if !errors.As(sendErr, &refused) || refused.Status >= http.StatusInternalServerError {
		// Nobody said that it did not go out: also a gateway in front of the
		// mail service can give up on one that arrives. So it stays counted,
		// and goes again only under the same key. The error can hold an
		// address.
		what := "gave no answer"
		if refused != nil {
			what = "answered with status " + strconv.Itoa(refused.Status) + " " + refusedName(refused)
		}

		o.log.Errorf("%s: the mail service %s; it is asked again under the same key", id, what)

		if tries >= writeTries {
			return turnedAway, o.repo.WrittenFails(ctx, m.ID, store.WrittenUnsure, true)
		}

		return turnedAway, o.repo.WrittenWaits(ctx, m.ID, tries, next, true)
	}

	name := refusedName(refused)

	// The key is known with other words: that one did go out.
	if name == "invalid_idempotent_request" {
		return wentOut, o.went(ctx, m)
	}

	giveBack()
	o.log.Errorf("%s: the mail service answered with status %d %s", id, refused.Status, name)

	switch {
	case refused.Status == http.StatusConflict:
		// The first of two under this key is still being worked on.
		return passedOver, o.repo.WrittenWaits(ctx, m.ID, m.Tries, now.Add(time.Minute), true)
	case refused.Status == http.StatusTooManyRequests:
		if next = now.Add(time.Minute); strings.HasSuffix(name, "quota_exceeded") {
			next = nextDay(now)
		}

		o.mu.Lock()
		o.until = next
		o.mu.Unlock()

		return turnedAway, o.repo.WrittenWaits(ctx, m.ID, m.Tries, next, false)
	case refused.Status == http.StatusBadRequest || refused.Status == http.StatusUnprocessableEntity:
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenRefused, false)
	case tries < writeTries:
		return turnedAway, o.repo.WrittenWaits(ctx, m.ID, tries, next, false)
	case !m.Unsure.IsZero():
		return turnedAway, o.repo.WrittenFails(ctx, m.ID, store.WrittenUnsure, false)
	}

	return turnedAway, o.repo.WrittenFails(ctx, m.ID, store.WrittenTired, false)
}

// surelyNot reports whether the mail service said that an email did not go out.
func surelyNot(err error) bool {
	var refused *Refused

	return errors.As(err, &refused) && refused.Status < http.StatusInternalServerError && refused.Status != http.StatusConflict &&
		refusedName(refused) != "invalid_idempotent_request"
}

// went records an email that is out, and with an answer that its message is
// answered.
func (o *Outbox) went(ctx context.Context, m store.WrittenMail) error {
	answered, err := o.repo.WrittenWent(ctx, m.ID, o.now())
	if err == nil && answered {
		o.audit.Record(ctx, Entry{Action: ActIssuesAnswer, TargetType: "issues", TargetID: idText(m.IssueID), Detail: Detail{Name: "1 report"}})
	}

	return err
}

// issue reads a message somebody sent us, while it has an address to answer.
func (o *Outbox) issue(ctx context.Context, id uint64) (store.Issue, bool, error) {
	rows, _, err := o.repo.Issues(ctx, store.IssueFilter{IDs: []uint64{id}}, 1, 0)
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Email == "" {
		return store.Issue{}, false, err
	}

	return rows[0], true, nil
}

// nextDay is the next midnight UTC, when the day's emails start again.
func nextDay(t time.Time) time.Time { return t.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1) }

// refusedName is what the mail service calls its reason, one word of its own.
func refusedName(r *Refused) string {
	var body struct {
		Name string `json:"name"`
	}

	if json.Unmarshal([]byte(r.Body), &body) != nil || len(body.Name) > 40 || strings.Trim(body.Name, "abcdefghijklmnopqrstuvwxyz_") != "" {
		return ""
	}

	return body.Name
}

// Prune forgets what was written over a year ago.
func (o *Outbox) Prune(ctx context.Context) (int64, error) {
	return o.repo.PruneWritten(ctx, o.now().Add(-writtenKept))
}
