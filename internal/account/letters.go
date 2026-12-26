package account

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// A copy of each message for a person ("Talk to us", and reports about
// billing, an account or security) goes to the site's own mailbox, so that
// somebody notices it and can answer from there. The messages themselves stay
// on the operators' list: an email that is late or lost loses nothing.

const (
	// LettersDay is how many of these emails go out in a UTC day. Where more
	// messages wait than the day has emails left, one email stands for all of
	// them, so a flood costs one, today and tomorrow. One read holds at most
	// letterBatch messages, so more than that take an email for each such part.
	LettersDay = 10
	// The day's emails that each kind of sender can bring it to, so that one
	// visitor can't use it up: somebody who was signed in all LettersDay, an
	// anonymous report about billing or security lettersPrivate, and any
	// other anonymous message lettersOthers.
	lettersPrivate = 9
	lettersOthers  = 7
	// letterAge is how old a message may be and still be mailed: a site that
	// gets its mail service late does not send its past.
	letterAge   = 7 * 24 * time.Hour
	letterBatch = 500
	// lettersPath is where the operators read them.
	lettersPath = "/admin/issues"
	// letterSecurity is the subject whose text stays off the mail.
	letterSecurity = "security"
	letterBilling  = "billing"
)

// LetterRepo is the storage they need. *store.Store implements it.
type LetterRepo interface {
	IssuesToMail(ctx context.Context, since time.Time, limit int) ([]store.Issue, error)
	TakeIssueMail(ctx context.Context, ids []uint64, at time.Time) (int, error)
	ReleaseIssueMail(ctx context.Context, ids []uint64, at time.Time) error
	LogIssueMail(ctx context.Context, at time.Time) (uint64, error)
	UnlogIssueMail(ctx context.Context, id uint64) error
	IssueMailsSince(ctx context.Context, since time.Time) (int, error)
}

// Letters sends them.
type Letters struct {
	h    *Handlers
	repo LetterRepo
	to   string
	name func(about string) string
	mail ownerMail
	// held are the emails that failed and will be tried again, oldest first.
	// An email is tried again as it was, so that its key never stands for two
	// texts, and one that did go out is known to the mail service.
	held []*heldMail

	// Budget takes one of the day's emails from the cap all mail shares; nil
	// takes none.
	Budget func(ctx context.Context) (giveBack func(), ok bool)
}

type heldMail struct {
	m     Message
	plain *Message // without the address to answer at, where m has one
	name  string   // what its tries are noted under
	ids   []uint64
	// limit is how far into the day's emails its senders reach.
	limit int
	// counted is the day in whose emails it is counted, after a try that may
	// have gone out; zero when it is in none.
	counted time.Time
}

// NewLetters sends them to one address, CONTACT_EMAIL. name is what the
// operators' list calls a subject.
func NewLetters(h *Handlers, repo LetterRepo, contact string, name func(about string) string) *Letters {
	return &Letters{h: h, repo: repo, to: LettersTo(h.caps, contact), name: name}
}

// LettersTo is the address they go to, or "" where none go out: where no mail
// leaves, or CONTACT_EMAIL is not one plain address.
func LettersTo(caps Capabilities, contact string) string {
	to, ok := NormalizeEmail(contact)
	if !ok || !caps.Delivers() {
		return ""
	}

	return to
}

// Send sends the copies that are owed, and stops at the first that fails.
func (l *Letters) Send(ctx context.Context, stop <-chan struct{}) (sent int, err error) {
	if l.to == "" || !l.mail.running.TryLock() {
		return 0, nil
	}
	defer l.mail.running.Unlock()

	now := l.h.d.Now().UTC()

	due, err := l.repo.IssuesToMail(ctx, now.Add(-letterAge), letterBatch)
	if err != nil {
		return 0, err
	}

	l.settle(&due)

	if len(due) == 0 && len(l.held) == 0 {
		return 0, nil
	}

	today := now.Truncate(24 * time.Hour)

	used, err := l.repo.IssueMailsSince(ctx, today)
	if err != nil {
		return 0, err
	}

	for _, h := range slices.Clone(l.held) {
		// One that is counted in today's emails takes no other.
		free := h.counted.Equal(today)
		if stopped(ctx, stop) || l.mail.waits(h.name, now) || !free && used >= h.limit {
			continue
		}

		ok, err := l.try(ctx, h)
		if err != nil || !ok {
			return sent, err
		}

		sent++

		if !free {
			used++
		}
	}

	var signed, private, others []store.Issue

	for _, m := range due {
		switch {
		case m.Known:
			signed = append(signed, m)
		case m.About == letterBilling || m.About == letterSecurity:
			private = append(private, m)
		default:
			others = append(others, m)
		}
	}

	// Those who reach furthest into the day go first.
	for _, q := range []struct {
		due   []store.Issue
		limit int
	}{{signed, LettersDay}, {private, lettersPrivate}, {others, lettersOthers}} {
		for ; len(q.due) > 0 && used < q.limit && !stopped(ctx, stop); used++ {
			batch := q.due[:1]
			if len(q.due) > q.limit-used {
				batch = q.due
			}

			ok, err := l.try(ctx, l.compose(batch, q.limit, lastNote(used+1, today)))
			if err != nil || !ok {
				return sent, err
			}

			q.due = q.due[len(batch):]
			sent++
		}
	}

	return sent, nil
}

// settle takes out of due what a held email stands for, and drops a held email
// none of whose messages is owed any more. That can be told only from a read
// that held all of them.
func (l *Letters) settle(due *[]store.Issue) {
	complete := len(*due) < letterBatch

	l.held = slices.DeleteFunc(l.held, func(h *heldMail) bool {
		gone := complete && !slices.ContainsFunc(*due, func(i store.Issue) bool { return slices.Contains(h.ids, i.ID) })
		if gone {
			delete(l.mail.failed, h.name)
		}

		return gone
	})

	*due = slices.DeleteFunc(*due, func(i store.Issue) bool {
		return slices.ContainsFunc(l.held, func(h *heldMail) bool { return slices.Contains(h.ids, i.ID) })
	})
}

// compose writes the one email for a batch.
func (l *Letters) compose(batch []store.Issue, limit int, note string) *heldMail {
	ids := make([]uint64, len(batch))
	for i, m := range batch {
		ids[i] = m.ID
	}

	m := l.letter(batch[0], true, note)
	if len(batch) > 1 {
		m = l.many(len(batch), note)
		// The count: the same first and last can stand around another number.
		m.Key = letterKey(ids[0]) + "-" + idText(ids[len(ids)-1]) + "-" + strconv.Itoa(len(ids))
	}

	h := &heldMail{m: m, name: m.Key, ids: ids, limit: limit}

	// An address the mail service does not take is no reason to lose the copy:
	// what to send instead is written now, from the same message.
	if m.ReplyTo != "" {
		plain := l.letter(batch[0], false, note)
		plain.Key += "-plain"
		h.plain = &plain
	}

	return h
}

// lastNote is what the email that is the day's nth says about the ones that
// will not follow it. It names the day: an email that is tried again can
// arrive after it.
func lastNote(nth int, day time.Time) string {
	on := day.Format("2 January")

	switch nth {
	case lettersOthers:
		return "Later on " + on + ", only messages from signed-in people, and reports about billing or security, are emailed. Others are only on the list."
	case lettersPrivate:
		return "Later on " + on + ", only messages from signed-in people are emailed. Others are only on the list."
	case LettersDay:
		return "This is the last email about messages on " + on + ". Later messages that day are only on the list."
	}

	return ""
}

func letterKey(id uint64) string { return "letter-" + idText(id) }

// try claims the messages of one email, then sends it. One that failed is held
// for a later run; after its last try its messages stay on the list alone.
func (l *Letters) try(ctx context.Context, h *heldMail) (bool, error) {
	at := l.h.d.Now().UTC().Truncate(time.Millisecond)
	today := at.Truncate(24 * time.Hour)
	after := context.WithoutCancel(ctx)
	drop := func() {
		delete(l.mail.failed, h.name)
		l.held = slices.DeleteFunc(l.held, func(o *heldMail) bool { return o == h })
	}

	var giveBack func()

	if !h.counted.Equal(today) {
		back, ok, err := l.spend(ctx, at)
		if err != nil || !ok {
			return false, err
		}

		giveBack = back
	}

	// Another instance may have taken some of them.
	n, err := l.repo.TakeIssueMail(ctx, h.ids, at)
	if err != nil || n < len(h.ids) {
		if giveBack != nil {
			giveBack()
		}

		drop()

		return false, errors.Join(err, l.repo.ReleaseIssueMail(after, h.ids, at))
	}

	err = l.h.Mailer.Send(ctx, h.m)

	var refused *Refused

	if errors.As(err, &refused) && refused.Status == http.StatusUnprocessableEntity && h.plain != nil {
		h.m, h.plain = *h.plain, nil
		err = l.h.Mailer.Send(ctx, h.m)
	}

	if err == nil {
		drop()

		return true, nil
	}

	// After any other error it may have gone out, and it stays counted.
	if giveBack != nil {
		if errors.As(err, &refused) {
			giveBack()
		} else {
			h.counted = today
		}
	}

	if l.mail.fail(h.name, at) {
		drop()

		return false, err
	}

	if !slices.Contains(l.held, h) {
		l.held = append(l.held, h)
	}

	return false, errors.Join(err, l.repo.ReleaseIssueMail(after, h.ids, at))
}

// spend counts an email against the day's share and the cap that all mail has
// in common. It is false when either is used up.
func (l *Letters) spend(ctx context.Context, at time.Time) (giveBack func(), ok bool, err error) {
	back := func() {}

	if l.Budget != nil {
		if back, ok = l.Budget(ctx); !ok {
			return nil, false, nil
		}
	}

	id, err := l.repo.LogIssueMail(ctx, at)
	if err != nil {
		back()

		return nil, false, err
	}

	return func() {
		back()

		if err := l.repo.UnlogIssueMail(context.WithoutCancel(ctx), id); err != nil {
			l.h.d.Logger.Errorf("messages to us: an email that was not sent stays counted: %v", err)
		}
	}, true, nil
}

const letterWhy = "You get this because people write to this address through the site."

// letter is the copy of one message. Nothing a visitor typed is in its
// headers but the address to answer at, which has the form of an address and
// nothing more. No link in the text can be pressed. reply is false when the
// mail service did not take that address.
func (l *Letters) letter(i store.Issue, reply bool, last string) Message {
	var (
		list    = l.h.d.BaseURL + lettersPath
		subject = l.name(i.About) + " (#" + idText(i.ID) + ")"
		from    = "They left no address, so nobody can be answered."
		next    = "Close it on the list when it is dealt with."
		to      string
	)

	if i.Email != "" {
		if to, _ = NormalizeEmail(i.Email); !reply {
			to = ""
		}

		// An address can hold a web address in front of its @.
		if from = i.Email; strings.Contains(from, "/") {
			from = noLinks(from)
		}

		if i.Known {
			from += " (signed in with it)"
		}

		list += "?state=waiting"

		if next = "Write to that address, then press Mark answered on the list."; to != "" {
			next = "Answer this email and it goes to them. Then press Mark answered on the list."
		}
	}

	e := mailtpl.Email{
		Preheader: "Somebody wrote to you on OpenSI Health.", Heading: l.name(i.About),
		Facts:  []mailtpl.Fact{{Key: "From", Value: from}, {Key: "Sent", Value: clockOf(i.At)}},
		Button: mailtpl.Link{Label: "Open it on the list", URL: list}, Why: letterWhy,
	}

	if i.Page != "" {
		e.Facts = append(e.Facts, mailtpl.Fact{Key: "Page", Value: noLinks(i.Page)})
	}

	body := "What they wrote is on the list only, because it is about security."

	if i.About == letterSecurity {
		e.Lead, e.Note = []string{body}, next
	} else {
		body = noLinks(i.Text)
		e.Preheader = opening(body)
		e.Sections = []mailtpl.Section{{Title: "What they wrote", Lines: strings.Split(body, "\n"), Quote: true}}

		if e.Note = next; body != i.Text {
			e.Note += " We write [.] in web addresses here, so that nobody opens one by mistake."
		}
	}

	if last != "" {
		e.Note += " " + last
	}

	var b strings.Builder

	for _, f := range e.Facts {
		b.WriteString(f.Key + ": " + f.Value + "\n")
	}

	b.WriteString("\n" + body + "\n\n" + e.Note + "\n" + list + "\n")

	return Message{To: l.to, ReplyTo: to, Subject: subject, Key: letterKey(i.ID), Text: b.String(), HTML: mailtpl.Part(e)}
}

// many stands for the messages there is no email of their own for.
func (l *Letters) many(n int, last string) Message {
	var (
		list    = l.h.d.BaseURL + lettersPath
		subject = strconv.Itoa(n) + " more messages wait for you"
		line    = "More came in than we send emails about in a day, so this one stands for all " + strconv.Itoa(n) + "."
	)

	lead := []string{line}
	if last != "" {
		lead = append(lead, last)
	}

	return Message{
		To: l.to, Subject: subject, Text: strings.Join(lead, "\n\n") + "\n\n" + list + "\n",
		HTML: mailtpl.Part(mailtpl.Email{Preheader: line, Heading: strconv.Itoa(n) + " more messages", Lead: lead, Button: mailtpl.Link{Label: "Read them", URL: list}, Why: letterWhy}),
	}
}

// nameDot is a dot that a mail program may read as part of a web address: one
// between a name and an ending of letters. The joiners can stand in a name.
var nameDot = regexp.MustCompile(`([\p{L}\p{M}\p{N}_\x{200C}\x{200D}-])\.([\p{L}\p{M}\x{200C}\x{200D}]{2,})`)

// otherDots are the marks that a browser reads as that dot.
var otherDots = strings.NewReplacer("\u3002", "[.]", "\uFF0E", "[.]", "\uFF61", "[.]", "://", "[:]//")

// noLinks writes a text so that a mail program finds no address to turn into
// a link.
func noLinks(s string) string {
	s = otherDots.Replace(s)

	// Twice: the end of one match is the beginning of the next.
	for range 2 {
		s = nameDot.ReplaceAllString(s, "$1[.]$2")
	}

	return s
}
