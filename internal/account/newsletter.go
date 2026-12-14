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
	ConfirmNewsletter(ctx context.Context, tokenHash string, now time.Time) (bool, error)
	UnsubscribeNewsletter(ctx context.Context, tokenHash string, now time.Time) (bool, error)
	NewsletterRecipients(ctx context.Context) ([]string, error)
}

// Newsletter is the weekly digest signup, with double opt-in.
type Newsletter struct {
	repo    NewsletterRepo
	mail    Mailer
	baseURL string
	secret  string
	now     func() time.Time
	limit   *httpx.Limiter
}

// NewNewsletter builds the service. secret is SESSION_SECRET; see token.
func NewNewsletter(repo NewsletterRepo, mail Mailer, baseURL, secret string, now func() time.Time) *Newsletter {
	n := &Newsletter{
		repo: repo, mail: mail, baseURL: strings.TrimRight(baseURL, "/"), secret: secret, now: now,
		limit: httpx.NewLimiter(5, time.Hour),
	}

	n.limit.SetClock(now)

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

	if !n.limit.Allow(ip) {
		return ErrTooMany
	}

	return n.invite(ctx, email)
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

	return n.invite(ctx, email)
}

func (n *Newsletter) invite(ctx context.Context, email string) error {
	sub, exists, err := n.repo.NewsletterByEmail(ctx, email)
	if err != nil {
		return err
	}

	if exists && sub.Confirmed && !sub.Unsubscribed {
		return nil
	}

	token := n.token(email)

	if exists {
		err = n.repo.ResetNewsletter(ctx, email, HashToken(token))
	} else {
		err = n.repo.InsertNewsletter(ctx, email, HashToken(token), n.now())
	}

	if err != nil {
		return err
	}

	return n.mail.Send(ctx, Message{
		To:      email,
		Subject: "Confirm your OpenSI Health weekly digest",
		Text: "Confirm that you want the weekly digest of Super Intelligence service reliability:\n\n" +
			n.baseURL + "/newsletter/confirm?token=" + token +
			"\n\n" + weeklyLive + " Every one has an unsubscribe link." +
			"\n\nIf you did not ask for it, ignore this email and you will hear nothing more.\n",
	})
}

// Confirm completes the double opt-in.
func (n *Newsletter) Confirm(ctx context.Context, token string) (bool, error) {
	if token == "" {
		return false, nil
	}

	return n.repo.ConfirmNewsletter(ctx, HashToken(token), n.now())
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
