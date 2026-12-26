package account

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The emails of "Is this your service?". Each one answers something the
// person did on their own page: they asked for the badge code, they ticked
// the one reminder, or they sent a correction. Nobody else is ever written
// to, and there is no list to add an address to.

const (
	// ownerMailCap is how many of these go out in a UTC day, those to the
	// operators included, so that they can never use up what alerts and
	// sign-in links need.
	ownerMailCap = 20
	ownerBatch   = 10
	// An email that failed is tried again after ownerRetry, then after twice
	// as long each time: ownerTries tries in about ten hours, within the day in
	// which the mail service knows its key.
	ownerTries   = 7
	ownerRetry   = 10 * time.Minute
	ownerTellGap = time.Hour
)

// ownerMail is what the job remembers between runs: the emails that failed,
// and how often. A restart forgets it, and tries them at once.
type ownerMail struct {
	running sync.Mutex
	failed  map[string]failedMail
}

type failedMail struct {
	tries int
	next  time.Time
}

func (m *ownerMail) waits(key string, now time.Time) bool { return now.Before(m.failed[key].next) }

// fail notes a try that failed, and reports whether it was the last.
func (m *ownerMail) fail(key string, now time.Time) (last bool) {
	if m.failed == nil {
		m.failed = map[string]failedMail{}
	}

	f := m.failed[key]
	f.next = now.Add(ownerRetry << f.tries)
	f.tries++
	m.failed[key] = f

	if last = f.tries >= ownerTries; last {
		delete(m.failed, key)
	}

	return last
}

// BadgeMark is the query a badge's link carries. It says that a visit came
// from a badge, and nothing about the visitor.
const BadgeMark = "?utm_source=badge"

// BadgeSnippet is the Markdown of a service's badge.
func BadgeSnippet(base, slug, name string) string {
	return "[![" + name + " status](" + base + "/badge/" + slug + ".svg)](" + base + "/status/" + slug + BadgeMark + ")"
}

func (o *Owners) pageURL(slug string) string { return o.h.d.BaseURL + ownerPath(slug) }

func (o *Owners) stopURL(stop string) string { return o.h.d.BaseURL + ownerStopPath + "?token=" + stop }

// Send sends the emails that are owed, and stops at the first that fails or
// when the day's share is used.
func (o *Owners) Send(ctx context.Context, stop <-chan struct{}) (sent int, err error) {
	if !o.h.caps.Delivers() || !o.mail.running.TryLock() {
		return 0, nil
	}
	defer o.mail.running.Unlock()

	now := o.now().UTC()

	due, err := o.due(ctx, now)
	if err != nil {
		return 0, err
	}

	for _, d := range due {
		if stopped(ctx, stop) {
			break
		}

		if o.mail.waits(d.msg.Key, now) {
			continue
		}

		ok, err := o.sendOne(ctx, d)
		if err != nil {
			return sent, err
		}

		if ok {
			sent++
		}
	}

	return sent, o.tell(ctx, now)
}

// owed is one email that is due.
type owed struct {
	kind string
	id   uint64
	msg  Message
}

// due lists what is owed: codes and answers first, reminders last. An email
// about a service that is no longer listed is left where it is.
func (o *Owners) due(ctx context.Context, now time.Time) ([]owed, error) {
	var out []owed

	add := func(kind string, id uint64, m Message) {
		m.Key = "owner-" + kind + "-" + idText(id)
		out = append(out, owed{kind, id, m})
	}

	codes, err := o.repo.OwnerCodesDue(ctx, ownerBatch)
	if err != nil {
		return nil, err
	}

	for _, c := range codes {
		if svc, ok := o.byID(c.ServiceID); ok {
			add(store.OwnerCode, c.ID, o.codeMail(c, svc))
		}
	}

	answers, err := o.repo.OwnerAnswersDue(ctx, ownerBatch)
	if err != nil {
		return nil, err
	}

	for _, r := range answers {
		if svc, ok := o.byID(r.ServiceID); ok {
			add(store.OwnerAnswer, r.ID, o.answerMail(r, svc))
		}
	}

	reminders, err := o.repo.OwnerRemindersDue(ctx, now, ownerBatch)
	if err != nil {
		return nil, err
	}

	for _, c := range reminders {
		if svc, ok := o.byID(c.ServiceID); ok {
			add(store.OwnerReminder, c.ID, o.reminderMail(c, svc))
		}
	}

	return out, nil
}

// spend counts an email against the day's share and the cap that all mail has
// in common. It is false when either is used up.
func (o *Owners) spend(ctx context.Context) (giveBack func(), ok bool, err error) {
	now := o.now().UTC()

	used, err := o.repo.OwnerMailsSince(ctx, now.Truncate(24*time.Hour))
	if err != nil || used >= ownerMailCap {
		return nil, false, err
	}

	back := func() {}

	if o.Budget != nil {
		if back, ok = o.Budget(ctx); !ok {
			return nil, false, nil
		}
	}

	id, err := o.repo.LogOwnerMail(ctx, now)
	if err != nil {
		back()

		return nil, false, err
	}

	return func() {
		back()

		if err := o.repo.UnlogOwnerMail(context.WithoutCancel(ctx), id); err != nil {
			o.h.d.Logger.Errorf("owners: an email that was not sent stays counted: %v", err)
		}
	}, true, nil
}

// deliver hands an email over, and gives its cost back when the mail service
// refused it. After any other error it may have gone out.
func (o *Owners) deliver(ctx context.Context, m Message, giveBack func()) error {
	err := o.h.Mailer.Send(ctx, m)

	var refused *Refused
	if errors.As(err, &refused) {
		giveBack()
	}

	return err
}

// sendOne claims an email, then sends it. One that failed waits for a later
// run; its key keeps it from arriving twice. After the last try a code can be
// asked for again. An answer is on the owner's page either way.
func (o *Owners) sendOne(ctx context.Context, d owed) (bool, error) {
	giveBack, ok, err := o.spend(ctx)
	if err != nil || !ok {
		return false, err
	}

	won, err := o.repo.TakeOwnerMail(ctx, d.kind, d.id, o.now())
	if err != nil || !won {
		giveBack()

		return false, err
	}

	err = o.deliver(ctx, d.msg, giveBack)
	if err == nil {
		return true, nil
	}

	after := context.WithoutCancel(ctx)

	switch last := o.mail.fail(d.msg.Key, o.now()); {
	case !last:
		err = errors.Join(err, o.repo.ReleaseOwnerMail(after, d.kind, d.id))
	case d.kind == store.OwnerCode:
		err = errors.Join(err, o.repo.ForgetOwnerCode(after, d.id))
	}

	return false, err
}

// tell writes to the operators about corrections they have not heard of, at
// most once an hour however many there are.
func (o *Owners) tell(ctx context.Context, now time.Time) error {
	if len(o.h.d.AdminEmails) == 0 || o.mail.waits(ownersAdminPath, now) {
		return nil
	}

	open, err := o.repo.OwnerRequestsOpen(ctx, ownerQueue)
	if err != nil {
		return err
	}

	var (
		newest uint64
		names  []string
		seen   = map[uint32]bool{}
	)

	for _, r := range open {
		if !r.Told.IsZero() {
			continue
		}

		newest = max(newest, r.ID)

		if svc, ok := o.byID(r.ServiceID); ok && !seen[r.ServiceID] {
			seen[r.ServiceID], names = true, append(names, svc.Name)
		}
	}

	if len(names) == 0 {
		return nil
	}

	last, err := o.repo.OwnersToldAt(ctx)
	if err != nil || now.Sub(last) < ownerTellGap {
		return err
	}

	var (
		told  bool
		fails error
	)

	for _, to := range o.h.d.AdminEmails {
		giveBack, ok, err := o.spend(ctx)
		if err != nil {
			return err
		}

		if !ok {
			break
		}

		m := operatorMail(to, names, len(open), o.h.d.BaseURL+ownersAdminPath)
		if err := o.deliver(ctx, m, giveBack); err != nil {
			fails = errors.Join(fails, err)

			continue
		}

		told = true
	}

	switch {
	case told:
		delete(o.mail.failed, ownersAdminPath)

		return errors.Join(fails, o.repo.TellOwnerRequests(context.WithoutCancel(ctx), newest, now))
	case fails != nil:
		o.mail.fail(ownersAdminPath, now)
	}

	return fails
}

func operatorMail(to string, names []string, open int, link string) Message {
	about := joined(names)
	wait := plural(open, "correction waits", "corrections wait") + " for an answer"
	line := "New ones came in about " + about + "."

	return Message{
		To: to, Subject: "Corrections to check: " + about,
		Text: line + " " + wait + ".\n\nAnswer them:\n" + link + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: line, Heading: wait, Lead: []string{line},
			Button: mailtpl.Link{Label: "Answer them", URL: link},
			Why:    "You got this email because you run this site. It comes at most once an hour.",
		}),
	}
}

// joined joins names in a sentence: "Beam, Groq and Vapi".
func joined(names []string) string {
	if n := len(names); n > 1 {
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}

	return strings.Join(names, "")
}

// ownerLetter is what one of these emails says besides its reader. code is the
// badge to copy, and wrote what they sent us, each under its title.
type ownerLetter struct {
	subject, preheader, heading string
	lead                        []string
	title, code, wrote          string
	label, link, why, stop      string
}

// mail builds both parts of an email from the same lines.
func (l ownerLetter) mail(to string) Message {
	text := strings.Join(l.lead, "\n\n")
	sections := []mailtpl.Section(nil)

	if part := l.code + l.wrote; part != "" {
		text += "\n\n" + l.title + ":\n\n" + part
		sections = []mailtpl.Section{{Title: l.title, Lines: strings.Split(part, "\n"), Code: l.code != "", Quote: l.wrote != ""}}
	}

	return Message{
		To: to, Subject: l.subject,
		Text: text + "\n\n" + l.label + ": " + l.link + "\n\n" + l.why + "\nStop these emails: " + l.stop + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: l.preheader, Heading: l.heading, Lead: l.lead, Sections: sections,
			Button: mailtpl.Link{Label: l.label, URL: l.link}, Why: l.why,
			Manage: mailtpl.Link{Label: "Stop these emails", URL: l.stop},
		}),
	}
}

const badgeTitle = "The badge in Markdown"

func (o *Owners) codeMail(c store.OwnerClaim, svc OwnedService) Message {
	why := "You got this email because you asked for the badge code on OpenSI Health."
	if !c.RemindAt.IsZero() {
		why += " You also asked for one reminder in a week."
	}

	return ownerLetter{
		subject: "Your " + svc.Name + " status badge", preheader: "Copy one line into your README or docs.", heading: "One line to copy",
		lead:  []string{"Paste it into your README or docs. The badge shows the status we show for " + svc.Name + ", and changes with it."},
		title: badgeTitle, code: BadgeSnippet(o.h.d.BaseURL, svc.Slug, svc.Name),
		label: "See your page", link: o.pageURL(svc.Slug), why: why, stop: o.stopURL(c.Stop),
	}.mail(c.Email)
}

func (o *Owners) reminderMail(c store.OwnerClaim, svc OwnedService) Message {
	return ownerLetter{
		subject: "Reminder: your " + svc.Name + " status badge", preheader: "The one reminder you asked for.", heading: "Is the badge up yet?",
		lead:  []string{"You asked us to remind you. If it is in place, there is nothing to do. If not, here is the line to paste into your README or docs."},
		title: badgeTitle, code: BadgeSnippet(o.h.d.BaseURL, svc.Slug, svc.Name),
		label: "See your page", link: o.pageURL(svc.Slug),
		why: "You got this email because you asked for one reminder. There is no second one.", stop: o.stopURL(c.Stop),
	}.mail(c.Email)
}

func (o *Owners) answerMail(r store.OwnerRequest, svc OwnedService) Message {
	l := ownerLetter{
		subject: "We changed what you sent for " + svc.Name, heading: "Done, and thank you",
		lead:  []string{"We made the change you sent for " + svc.Name + "."},
		title: "You wrote about “" + correctionLabel(r.Field) + "”", wrote: r.Value,
		label: "See your corrections", link: o.pageURL(svc.Slug),
		why: "You got this email because you sent us a correction.", stop: o.stopURL(r.Stop),
	}

	if r.State == store.RequestNo {
		l.subject, l.heading = "Our answer to your correction for "+svc.Name, "We left it as it is"
		l.lead[0] = "Thank you for writing. We didn’t make the change you sent for " + svc.Name + "."
	}

	l.preheader = l.lead[0]

	if r.Answer != "" {
		l.lead = append(l.lead, r.Answer)
		l.preheader = opening(r.Answer)
	}

	return l.mail(r.Email)
}
