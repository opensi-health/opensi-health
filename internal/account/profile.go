package account

import (
	"context"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// AlertEmailTTL is how long a link that confirms an alert address works.
const AlertEmailTTL = 24 * time.Hour

// The link that confirms an alert address, and the page where pressing
// "Confirm" uses it. As with sign-in, opening the link uses nothing.
const (
	alertEmailPath        = "/alert-email"
	alertEmailConfirmPath = "/alert-email/confirm"
)

// Errors a visitor can cause.
var (
	ErrAlertLink = httpx.BadRequest("This link has expired, was already used, or was replaced by a newer one. " +
		"Ask for a new one under Settings, then Profile.")
	ErrAlertLinkOpenAgain = httpx.BadRequest("Open the link from the email again, in this browser.")
	ErrAlertEmailSame     = httpx.BadRequest("Your alerts already go to that address.")
	ErrNoPending          = httpx.BadRequest("No address is waiting to be confirmed.")
	ErrTypeYourEmail      = httpx.BadRequest("Type the email address you sign in with, exactly as it is shown. Nothing was deleted.")
)

// ProfileRepo is the storage of a person's own settings. *store.Store
// implements it.
type ProfileRepo interface {
	Profile(ctx context.Context, userID uint64, now time.Time) (store.Profile, bool, error)
	SetTimeZone(ctx context.Context, userID uint64, zone string) error
	CreateAlertEmailLink(ctx context.Context, tokenHash string, userID uint64, email string, now, expires time.Time) error
	CancelAlertEmailLink(ctx context.Context, userID uint64) error
	AlertEmailLink(ctx context.Context, tokenHash string, now time.Time) (store.AlertEmailLink, bool, error)
	ConfirmAlertEmail(ctx context.Context, tokenHash string, now time.Time) (store.AlertEmailChange, bool, error)
	ResetAlertEmail(ctx context.Context, userID uint64, now time.Time) (store.AlertEmailChange, error)
	Holdings(ctx context.Context, userID uint64) (store.Holdings, bool, error)
	DeleteAccount(ctx context.Context, userID uint64, may func(store.Holdings) error) (store.Holdings, bool, error)
}

// Profiles is what a person sets about their own account: the time zone they
// read, the address their alerts go to, and deleting the account. Every
// method takes the user's ID, which the caller has from the session.
type Profiles struct {
	repo    ProfileRepo
	mail    Mailer
	baseURL string
	now     func() time.Time
	log     Logger
	// audit is set by NewHandlers; nil records nothing.
	audit *Audit
	// forget is told which teams are gone, so that nothing counted for them
	// in memory is written afterwards. Nil: nothing to tell.
	forget func(teamIDs []uint64)
	// unclaimed is told that a person who claimed a service is gone, so that
	// its page stops saying so.
	unclaimed func(ctx context.Context) error

	// A confirmation goes to an address that may be a stranger's, so asking
	// is limited by who asks, by the address and by where it comes from.
	userLimit, emailLimit, ipLimit *httpx.Limiter
}

// NewProfiles builds the service.
func NewProfiles(repo ProfileRepo, mail Mailer, baseURL string, now func() time.Time, log Logger) *Profiles {
	p := &Profiles{
		repo: repo, mail: mail, baseURL: strings.TrimRight(baseURL, "/"), now: now, log: orNop(log),
		userLimit: httpx.NewLimiter(5, time.Hour), emailLimit: httpx.NewLimiter(3, time.Hour),
		ipLimit: httpx.NewLimiter(10, time.Hour),
	}

	for _, l := range []*httpx.Limiter{p.userLimit, p.emailLimit, p.ipLimit} {
		l.SetClock(now)
	}

	return p
}

// AlertAddress is where this person's email alerts go: the address they
// confirmed for alerts, otherwise the one they sign in with. One that is not
// confirmed yet is never here.
func (s *Session) AlertAddress() string {
	if s.AlertEmail != "" {
		return s.AlertEmail
	}

	return s.Email
}

// alertEmailName is what a page calls that address.
func (s *Session) alertEmailName() string {
	if s.AlertEmail != "" {
		return "alert email"
	}

	return "sign-in email"
}

// Get reads a person's settings, with an alert address that still waits to
// be confirmed.
func (p *Profiles) Get(ctx context.Context, userID uint64) (store.Profile, error) {
	v, ok, err := p.repo.Profile(ctx, userID, p.now())
	if err == nil && !ok {
		err = ErrNoSession
	}

	return v, err
}

// SetTimeZone sets the zone a person's pages are written in: "" or "UTC", or
// a name of the IANA list.
func (p *Profiles) SetTimeZone(ctx context.Context, userID uint64, zone string) error {
	zone, err := CleanZone(zone)
	if err != nil {
		return err
	}

	return p.repo.SetTimeZone(ctx, userID, zone)
}

// AskAlertEmail emails a link to a new alert address and changes nothing
// until it is confirmed. The sign-in address needs no link: it is proven at
// every sign-in, so asking for it sends alerts there at once, and sent is
// false.
func (p *Profiles) AskAlertEmail(ctx context.Context, userID uint64, rawEmail, ip string) (sent bool, err error) {
	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return false, ErrBadEmail
	}

	cur, err := p.Get(ctx, userID)
	if err != nil {
		return false, err
	}

	switch email {
	case cur.AlertEmail:
		return false, ErrAlertEmailSame
	case cur.Email:
		if cur.AlertEmail == "" {
			return false, ErrAlertEmailSame
		}

		return false, p.UseSigninEmail(ctx, userID)
	}

	return true, p.sendAlertLink(ctx, cur, email, ip)
}

// ResendAlertEmail sends a new link to the address that waits to be
// confirmed. The earlier link stops working.
func (p *Profiles) ResendAlertEmail(ctx context.Context, userID uint64, ip string) error {
	cur, err := p.Get(ctx, userID)
	if err != nil {
		return err
	}

	if cur.Pending == "" {
		return ErrNoPending
	}

	return p.sendAlertLink(ctx, cur, cur.Pending, ip)
}

func (p *Profiles) sendAlertLink(ctx context.Context, who store.Profile, email, ip string) error {
	if !p.ipLimit.Allow(ip) || !p.userLimit.Allow(idText(who.UserID)) || !p.emailLimit.Allow(email) {
		return ErrTooMany
	}

	token := httpx.Token(32)
	now := p.now()

	if err := p.repo.CreateAlertEmailLink(ctx, HashToken(token), who.UserID, email, now, now.Add(AlertEmailTTL)); err != nil {
		return err
	}

	return p.mail.Send(ctx, alertEmailMail(email, MaskEmail(who.Email), p.baseURL+alertEmailPath+"?token="+token))
}

// CancelAlertEmail forgets the address that waits to be confirmed; its link
// stops working.
func (p *Profiles) CancelAlertEmail(ctx context.Context, userID uint64) error {
	return p.repo.CancelAlertEmailLink(ctx, userID)
}

// UseSigninEmail sends a person's alerts to their sign-in address again, in
// every team they are in.
func (p *Profiles) UseSigninEmail(ctx context.Context, userID uint64) error {
	c, err := p.repo.ResetAlertEmail(ctx, userID, p.now())
	if err != nil {
		return err
	}

	p.auditMoved(ctx, c)

	return nil
}

// OpenAlertEmail reads what a confirmation link is about and uses nothing
// up: mail scanners open links before the person does.
func (p *Profiles) OpenAlertEmail(ctx context.Context, token string) (store.AlertEmailLink, error) {
	if token == "" {
		return store.AlertEmailLink{}, ErrAlertLink
	}

	l, ok, err := p.repo.AlertEmailLink(ctx, HashToken(token), p.now())
	if err == nil && !ok {
		err = ErrAlertLink
	}

	return l, err
}

// ConfirmAlertEmail uses a confirmation link once: its address becomes the
// person's alert address, and their email channels go there from now on.
func (p *Profiles) ConfirmAlertEmail(ctx context.Context, token string) (store.AlertEmailChange, error) {
	if token == "" {
		return store.AlertEmailChange{}, ErrAlertLink
	}

	c, ok, err := p.repo.ConfirmAlertEmail(ctx, HashToken(token), p.now())
	if err != nil {
		return c, err
	}

	if !ok {
		return c, ErrAlertLink
	}

	p.auditMoved(ctx, c)

	return c, nil
}

// auditMoved records the change in each team a channel moved in: its owner
// sees where the team's alerts go now.
func (p *Profiles) auditMoved(ctx context.Context, c store.AlertEmailChange) {
	for _, team := range c.Teams {
		p.audit.Record(ctx, Entry{
			TeamID: team, Actor: c.UserID, Action: ActAlertEmail, TargetType: targetUser, TargetID: idText(c.UserID),
			Detail: Detail{Name: MaskEmail(c.To)},
		})
	}
}
