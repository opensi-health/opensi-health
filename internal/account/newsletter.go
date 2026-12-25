package account

import (
	"context"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// NewsletterRepo is the storage the digest signup needs. *store.Store
// implements it.
type NewsletterRepo interface {
	NewsletterByEmail(ctx context.Context, email string) (store.NewsletterSub, bool, error)
	InsertNewsletter(ctx context.Context, email, tokenHash string, now time.Time) error
	ResetNewsletter(ctx context.Context, email, tokenHash string) error
	NewsletterByToken(ctx context.Context, tokenHash string) (store.NewsletterSub, bool, error)
	ConfirmNewsletter(ctx context.Context, tokenHash string, now time.Time) (bool, error)
	UnsubscribeNewsletter(ctx context.Context, tokenHash string, now time.Time) (bool, error)
	NewsletterRecipients(ctx context.Context) ([]string, error)
	JoinNewsletter(ctx context.Context, email, tokenHash string, now time.Time) error
	LeaveNewsletter(ctx context.Context, email string, now time.Time) error
	WeeklyAsked(ctx context.Context, userID uint64) (bool, error)
	MarkWeeklyAsked(ctx context.Context, userID uint64, now time.Time) error
}

// Newsletter is the weekly digest signup, with double opt-in.
type Newsletter struct {
	repo    NewsletterRepo
	mail    Mailer
	baseURL string
	secret  string
	now     func() time.Time
	limit   *httpx.Limiter
	// siteDay is how many confirm emails one network may ask for in a day,
	// and emailDay how many one address gets. networkDay counts them for the
	// network together with its sign-in emails and alert links.
	siteDay, emailDay, networkDay *httpx.Limiter
	// Budget takes one of the day's emails from the cap all mail shares; nil
	// knows no cap.
	Budget func(ctx context.Context) (giveBack func(), ok bool)
}

var (
	errManyConfirms = httpx.TooMany("Too many confirm emails were asked for today. Please try again tomorrow.")
	errNoConfirms   = httpx.TooMany("We can’t send more confirm emails today. Please try again after 00:00 UTC.")
)

// NewNewsletter builds the service. secret is SESSION_SECRET; see token.
func NewNewsletter(repo NewsletterRepo, mail Mailer, baseURL, secret string, now func() time.Time) *Newsletter {
	n := &Newsletter{
		repo: repo, mail: mail, baseURL: strings.TrimRight(baseURL, "/"), secret: secret, now: now,
		limit:   httpx.NewLimiter(5, time.Hour),
		siteDay: httpx.NewLimiter(10, mailWindow), emailDay: httpx.NewLimiter(3, mailWindow),
	}

	n.limit.SetClock(now)
	n.siteDay.SetClock(now)
	n.networkDay = httpx.NewLimiter(mailsANetwork, mailWindow)
	n.networkDay.SetClock(now)
	n.emailDay.SetClock(now)

	return n
}

// token is the value in the confirm and unsubscribe links. Only its hash is
// stored. With a secret it is derived from the address, so the digest sender
// can rebuild the unsubscribe link later without the table ever holding a
// usable token. Without a secret it is random, and the digest cannot link.
func (n *Newsletter) token(email string) string {
	if n.secret == "" {
		return httpx.Token(32)
	}

	return hmacHex(n.secret, "newsletter|"+email)
}

// Subscribe records an address and emails the confirm link. It answers the
// same way for a new address and for one that is already subscribed.
func (n *Newsletter) Subscribe(ctx context.Context, rawEmail, ip string) error {
	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return ErrBadEmail
	}

	if !n.limit.Allow(httpx.Network(ip)) {
		return ErrTooMany
	}

	site := httpx.Site(ip)

	refund, ok := countAll(counted{n.siteDay, site}, counted{n.networkDay, site}, counted{n.emailDay, email})
	if !ok {
		return errManyConfirms
	}

	if n.Budget == nil {
		_, err := n.invite(ctx, email)
		if err != nil {
			refund()
		}

		return err
	}

	// Asked before the address is looked up, so that the answer is the same
	// for one that is on the list.
	giveBack, ok := n.Budget(ctx)
	if !ok {
		refund()

		return errNoConfirms
	}

	sent, err := n.invite(ctx, email)
	if !sent {
		giveBack()
	}

	// Only a failed send is taken back: an address already on the list counts
	// like any other.
	if err != nil {
		refund()
	}

	return err
}

// Invite starts the double opt-in for an address that asked for the weekly
// email before it existed (the waitlist). It is Subscribe without the
// per-visitor limit: the caller is the program, not a visitor. Nobody is
// subscribed by it; an address that already confirmed gets no mail.
func (n *Newsletter) Invite(ctx context.Context, rawEmail string) error {
	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return ErrBadEmail
	}

	_, err := n.invite(ctx, email)

	return err
}

// invite reports whether a confirm email went out.
func (n *Newsletter) invite(ctx context.Context, email string) (sent bool, err error) {
	sub, exists, err := n.repo.NewsletterByEmail(ctx, email)
	if err != nil {
		return false, err
	}

	if exists && sub.Confirmed && !sub.Unsubscribed {
		return false, nil
	}

	token := n.token(email)

	if exists {
		err = n.repo.ResetNewsletter(ctx, email, HashToken(token))
	} else {
		err = n.repo.InsertNewsletter(ctx, email, HashToken(token), n.now())
	}

	if err != nil {
		return false, err
	}

	err = n.mail.Send(ctx, newsletterConfirmMail(email, n.baseURL+"/newsletter/confirm?token="+token))

	return err == nil, err
}

// Linked is the subscriber a link's token stands for. It changes nothing.
func (n *Newsletter) Linked(ctx context.Context, token string) (store.NewsletterSub, bool, error) {
	if token == "" {
		return store.NewsletterSub{}, false, nil
	}

	return n.repo.NewsletterByToken(ctx, HashToken(token))
}

// Confirm completes the double opt-in.
func (n *Newsletter) Confirm(ctx context.Context, token string) (bool, error) {
	if token == "" {
		return false, nil
	}

	return n.repo.ConfirmNewsletter(ctx, HashToken(token), n.now())
}

// weeklyView is the weekly email as a signed-in person sees it.
type weeklyView struct {
	On    bool
	Offer bool // they have not been asked, and have never been on the list
}

// For is the weekly email of a signed-in person.
func (n *Newsletter) For(ctx context.Context, s *Session) (weeklyView, error) {
	email, ok := NormalizeEmail(s.Email)
	if !ok {
		return weeklyView{}, nil
	}

	sub, listed, err := n.repo.NewsletterByEmail(ctx, email)
	if err != nil {
		return weeklyView{}, err
	}

	if listed {
		return weeklyView{On: sub.Confirmed && !sub.Unsubscribed}, nil
	}

	asked, err := n.repo.WeeklyAsked(ctx, s.UserID)

	return weeklyView{Offer: err == nil && !asked}, err
}

// Set turns the weekly email on or off for a signed-in person, on their own
// word. No confirmation mail is sent: every way to sign in proves the address
// (a link mailed to it, or Google's word that it is verified). It is the row
// the form on the home page and the unsubscribe link change.
func (n *Newsletter) Set(ctx context.Context, s *Session, on bool) error {
	email, ok := NormalizeEmail(s.Email)
	if !ok {
		return ErrBadEmail
	}

	var err error
	if on {
		err = n.repo.JoinNewsletter(ctx, email, HashToken(n.token(email)), n.now())
	} else {
		err = n.repo.LeaveNewsletter(ctx, email, n.now())
	}

	if err != nil {
		return err
	}

	return n.repo.MarkWeeklyAsked(ctx, s.UserID, n.now())
}

// Unsubscribe stops the digest for the holder of a token.
func (n *Newsletter) Unsubscribe(ctx context.Context, token string) (bool, error) {
	if token == "" {
		return false, nil
	}

	return n.repo.UnsubscribeNewsletter(ctx, HashToken(token), n.now())
}

// Recipients lists the confirmed addresses, for the digest sender.
func (n *Newsletter) Recipients(ctx context.Context) ([]string, error) {
	return n.repo.NewsletterRecipients(ctx)
}

// UnsubscribeURL is the link to put in a digest sent to email. ok is false
// when SESSION_SECRET is unset and the link cannot be rebuilt.
func (n *Newsletter) UnsubscribeURL(email string) (link string, ok bool) {
	if n.secret == "" {
		return "", false
	}

	return n.baseURL + "/newsletter/unsubscribe?token=" + n.token(email), true
}
