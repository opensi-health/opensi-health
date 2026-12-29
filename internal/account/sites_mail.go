package account

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
)

// The email that tells the operators that an app page, or the name of one,
// waits for a person. Most of what comes in settles by itself; this is the rest.

const (
	sitesAdminPath = "/admin/sites"
	sitesMailKind  = "sites"
	// SitesMailGap is the least time between two of these emails.
	SitesMailGap = 24 * time.Hour
	// sitesRemind is when one goes although nothing new came in. A page
	// reported as harmful is brought up each day.
	sitesRemind = 7 * 24 * time.Hour
)

// SitesWaiting is what waits for a person, in numbers. Newest is when the last
// of it began to.
type SitesWaiting struct {
	Harmful, Other, Names, Unsure int
	Newest                        time.Time
}

// OperatorMailRepo keeps when the operators were last written to.
type OperatorMailRepo interface {
	OperatorMailAt(ctx context.Context, kind string) (time.Time, int, error)
	TakeOperatorMail(ctx context.Context, kind string, last, now time.Time) (bool, error)
	SentOperatorMail(ctx context.Context, kind string, now time.Time, n int) error
	ReleaseOperatorMail(ctx context.Context, kind string, last, now time.Time, lastN int) error
}

// SitesMail sends it.
type SitesMail struct {
	h       *Handlers
	repo    OperatorMailRepo
	waiting func() SitesWaiting
	mail    ownerMail
	// Budget takes one of the day's emails from the cap all mail shares; nil
	// takes none.
	Budget func(ctx context.Context) (giveBack func(), ok bool)
}

// NewSitesMail builds the job. waiting says what waits now.
func NewSitesMail(h *Handlers, repo OperatorMailRepo, waiting func() SitesWaiting) *SitesMail {
	return &SitesMail{h: h, repo: repo, waiting: waiting}
}

// Send sends the email where one is due: something waits, the last one is a
// day old, and there is something new, harmful or a week old to say. A send
// that didn't end is made again a day later.
func (s *SitesMail) Send(ctx context.Context) (sent int, err error) {
	if len(s.h.d.AdminEmails) == 0 || !s.h.caps.Delivers() || !s.mail.running.TryLock() {
		return 0, nil
	}
	defer s.mail.running.Unlock()

	now := s.h.d.Now().UTC().Truncate(time.Millisecond)

	w := s.waiting()
	if w.Harmful+w.Other+w.Names+w.Unsure == 0 || s.mail.waits(sitesMailKind, now) {
		return 0, nil
	}

	last, lastN, err := s.repo.OperatorMailAt(ctx, sitesMailKind)
	if err != nil {
		return 0, err
	}

	ended := last.IsZero() || lastN > 0

	if since := now.Sub(last); since < SitesMailGap || ended && !w.Newest.After(last) && w.Harmful == 0 && since < sitesRemind {
		return 0, nil
	}

	won, err := s.repo.TakeOperatorMail(ctx, sitesMailKind, last, now)
	if err != nil || !won {
		return 0, err
	}

	var fails error

	for i, to := range s.h.d.AdminEmails {
		back := func() {}

		if s.Budget != nil {
			b, ok := s.Budget(ctx)
			if !ok {
				break
			}

			back = b
		}

		m := sitesMail(to, w, s.h.d.BaseURL+sitesAdminPath)
		// The same words for the same day: a second try of one that did go
		// out is known to the mail service.
		m.Key = "sites-" + strconv.FormatInt(last.Unix(), 10) + "-" + strconv.Itoa(i)

		if err := s.h.Mailer.Send(ctx, m); err != nil {
			var refused *Refused
			if errors.As(err, &refused) {
				back()
			}

			fails = errors.Join(fails, err)

			continue
		}

		sent++
	}

	if sent > 0 {
		delete(s.mail.failed, sitesMailKind)

		return sent, errors.Join(fails, s.repo.SentOperatorMail(context.WithoutCancel(ctx), sitesMailKind, now, sent))
	}

	s.mail.fail(sitesMailKind, now)

	return 0, errors.Join(fails, s.repo.ReleaseOperatorMail(context.WithoutCancel(ctx), sitesMailKind, last, now, lastN))
}

// sitesMail says what waits in numbers only: a mail program makes a link of a
// website's name, and nobody has looked at these yet.
func sitesMail(to string, w SitesWaiting, link string) Message {
	total := w.Harmful + w.Other + w.Names + w.Unsure

	m := mailtpl.Email{
		Heading:   "Somebody says a page is harmful",
		Preheader: "Keep it or take it down with one press.",
		Lead:      []string{"It is still up, as a report alone never takes a page down. Please look at it today."},
		Button:    mailtpl.Link{Label: "Look at it", URL: link},
		Why:       "You got this email because you run this site. It comes once a day at most, and only when something waits.",
	}

	subject := "An app page was reported as harmful"

	switch {
	case w.Harmful > 1:
		subject = strconv.Itoa(w.Harmful) + " app pages were reported as harmful"
		m.Heading, m.Preheader = "Somebody says these pages are harmful", "Keep each or take it down with one press."
		m.Lead = []string{"They are still up, as a report alone never takes a page down. Please look at them today."}
	case w.Harmful == 0 && w.Other > 0:
		subject = plural(w.Other, "app page needs a look", "app pages need a look")
		m.Heading, m.Preheader = "Is this page right?", "Somebody says that something on it is wrong."
		m.Lead = []string{"A visitor reported it. It stays as it is until you decide."}

		if w.Other > 1 {
			m.Heading, m.Preheader = "Are these pages right?", "Visitors say that something on them is wrong."
			m.Lead = []string{"They stay as they are until you decide."}
		}
	case w.Harmful == 0 && w.Names == 0:
		subject = plural(w.Unsure, "website waits for your yes or no", "websites wait for your yes or no")
		m.Heading, m.Preheader = "Does it belong here?", "Its home page didn’t settle it."
		m.Lead = []string{"We read its home page and couldn’t tell, so it has no page yet."}

		if w.Unsure > 1 {
			m.Heading, m.Preheader = "Do they belong here?", "Their home pages didn’t settle it."
			m.Lead = []string{"We read their home pages and couldn’t tell, so none has a page yet."}
		}
	case w.Harmful == 0:
		subject = plural(w.Names, "app waits for your yes", "apps wait for your yes")
		m.Heading, m.Preheader = "Can it have a page?", "Its owner is known, and its name is close to a big one."
		m.Lead = []string{"Somebody showed us that the website is theirs. It could still be taken for a company people know, so it has no page yet."}

		if w.Names > 1 {
			m.Heading, m.Preheader = "Can they have a page?", "Their owners are known, and their names are close to big ones."
			m.Lead = []string{"Each owner showed us that the website is theirs. It could still be taken for a company people know, so none has a page yet."}
		}
	}

	if total > 1 {
		m.Button.Label = "Look at them"
	}

	// What the first lines don't speak of.
	var also []string

	if w.Harmful > 0 && w.Other > 0 {
		also = append(also, plural(w.Other, "other report", "other reports"))
	}

	if w.Harmful+w.Other > 0 && w.Names > 0 {
		also = append(also, plural(w.Names, "new app that needs a yes or a no", "new apps that need a yes or a no"))
	}

	if w.Harmful+w.Other+w.Names > 0 && w.Unsure > 0 {
		also = append(also, plural(w.Unsure, "website whose home page didn’t settle it", "websites whose home pages didn’t settle it"))
	}

	if len(also) > 0 {
		m.Lead = append(m.Lead, "Also waiting: "+strings.Join(also, " and ")+".")
	}

	text := strings.Join(m.Lead, "\n\n")

	return Message{To: to, Subject: subject, Text: text + "\n\n" + m.Button.Label + ":\n" + link + "\n\n" + m.Why + "\n", HTML: mailtpl.Part(m)}
}
