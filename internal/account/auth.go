package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Lifetimes.
const (
	MagicLinkTTL = 15 * time.Minute
	SessionTTL   = 30 * 24 * time.Hour
	oauthTTL     = 10 * time.Minute
)

// Errors a visitor can cause.
var (
	ErrNoSession   = errors.New("not signed in")
	ErrBadEmail    = httpx.BadRequest("That does not look like an email address.")
	ErrTooMany     = httpx.TooMany("Too many attempts. Please wait a few minutes and try again.")
	ErrLinkInvalid = httpx.BadRequest("This sign-in link has expired or was already used. Request a new one.")
	// ErrLinkOpenAgain answers "Sign in" on the confirm page when the browser
	// did not keep the link: cookies are off, or the page sat open too long.
	ErrLinkOpenAgain = httpx.BadRequest("Open the sign-in link from your email again, in this browser. If it still does not work, request a new one.")
	// ErrLinkClosed answers a sign-in link while accounts are not open: the
	// page offers the waitlist, since there is no new link to request.
	ErrLinkClosed = httpx.BadRequest("This sign-in link does not work while accounts are closed.")
	ErrGoogle     = httpx.BadRequest("Google sign-in did not complete. Please try again.")
	// ErrNotMember answers a switch into a team the visitor has no seat row
	// in. A team that does not exist gets the same answer, so the switcher
	// cannot be used to find out which team IDs exist.
	ErrNotMember = httpx.Forbidden("You are not a member of that team.")
)

// Session is a signed-in visitor on one team.
type Session struct {
	UserID    uint64
	TeamID    uint64
	Email     string
	Name      string
	TeamName  string
	Plan      Plan
	Role      string
	CSRF      string
	ExpiresAt time.Time
	// Seat is the visitor's position in the team's seat order.
	Seat int
	// LostSeat is set on the one request whose lookup found the session in a
	// team whose plan no longer includes the visitor's seat, and moved it. It
	// names that team, and LostPlan is the plan it is on. A POST of that
	// request was written for that team's page, so it is refused rather than
	// carried out somewhere else.
	LostSeat string
	LostPlan Plan
	// TimeZone is the zone the visitor reads times in, "" for UTC, and
	// AlertEmail the address they confirmed for alerts, "" for Email. Use
	// When, Day and AlertAddress rather than these.
	TimeZone   string
	AlertEmail string

	// Scope is what the person allowed an app that acts for them; it is empty
	// in a session of their own.
	Scope string
	// App is what such an app calls itself, for the activity log.
	App string
	// Unclaimed: an agent opened this account and nobody has taken it over.
	// Its session is one of the agent's key, and claim the link that does.
	Unclaimed bool
	claim     string

	id string // SHA-256 of the cookie value
}

// Owner reports whether the visitor owns the team.
func (s *Session) Owner() bool { return s != nil && s.Role == store.RoleOwner }

// TeamChoice is one team the visitor belongs to, as the team switcher lists it.
type TeamChoice struct {
	ID      uint64
	Name    string
	Role    string
	Plan    Plan
	Current bool
	// Unavailable is empty when the visitor can act in the team. Otherwise
	// it is the reason they cannot, written for them.
	Unavailable string
}

// PlanName is the plan as the page shows it.
func (c TeamChoice) PlanName() string { return Name(c.Plan) }

// AuthRepo is the storage sign-in needs. *store.Store implements it.
type AuthRepo interface {
	UserByEmail(ctx context.Context, email string) (store.User, bool, error)
	UserByGoogleSub(ctx context.Context, sub string) (store.User, bool, error)
	CreateUser(ctx context.Context, email, name, googleSub string, now time.Time) (uint64, error)
	LinkGoogle(ctx context.Context, userID uint64, sub, name string) error
	TouchLogin(ctx context.Context, userID uint64, now time.Time) error
	CreateTeam(ctx context.Context, name string, ownerID uint64, now time.Time) (uint64, error)
	Memberships(ctx context.Context, userID uint64) ([]store.Membership, error)
	SwitchSessionTeam(ctx context.Context, id string, teamID uint64, csrf string, now time.Time) (bool, error)
	CreateSession(ctx context.Context, id string, userID, teamID uint64, csrf string, now, expires time.Time) error
	SessionByID(ctx context.Context, id string, now time.Time) (store.SessionRow, bool, error)
	DeleteSession(ctx context.Context, id string) error
	SweepAuth(ctx context.Context, now time.Time) error
	CreateMagicLink(ctx context.Context, tokenHash, email string, now, expires time.Time) error
	MagicLinkUsable(ctx context.Context, tokenHash string, now time.Time) (bool, error)
	ConsumeMagicLink(ctx context.Context, tokenHash string, now time.Time) (string, bool, error)

	PasswordOf(ctx context.Context, userID uint64) (hash string, setAt time.Time, ok bool, err error)
	PasswordIs(ctx context.Context, userID uint64, hash string) (bool, error)
	SetPassword(ctx context.Context, userID uint64, was, hash, keep, fresh string, now time.Time) (bool, error)
	RehashPassword(ctx context.Context, userID uint64, was, hash string) (bool, error)
	SavePendingPassword(ctx context.Context, id, email, hash string, expires time.Time) error
	TakePendingPassword(ctx context.Context, id, email string, now time.Time) (string, bool, error)

	Passkeys(ctx context.Context, userID uint64) ([]store.Passkey, error)
	PasskeyByID(ctx context.Context, id string) (store.Passkey, bool, error)
	AddPasskey(ctx context.Context, k store.Passkey, session string, most int) (bool, error)
	UsePasskey(ctx context.Context, id, was, record string, now time.Time) (bool, error)
	DeletePasskey(ctx context.Context, userID uint64, id string) (bool, error)

	EmailByGitHub(ctx context.Context, githubID uint64) (email string, ok bool, err error)
	LinkGitHub(ctx context.Context, githubID uint64, email string, now time.Time) error
	GitHubLinks(ctx context.Context, userID uint64) ([]store.GitHubLink, error)
	UnlinkGitHub(ctx context.Context, userID, githubID uint64, now time.Time) (bool, error)
	GitHubRemoved(ctx context.Context, githubID uint64, email string) (bool, error)

	DeleteOtherSessions(ctx context.Context, userID uint64, keep string) error
}

// Auth is sign-in by password, by email and with Google, and the sessions
// they create.
type Auth struct {
	repo    AuthRepo
	mail    Mailer
	baseURL string
	now     func() time.Time
	log     Logger
	// audit is set by NewHandlers; nil records nothing.
	audit *Audit
	// signedUp is told when a sign-in creates the account, with how the
	// person signed in. It is set by NewHandlers; nil tells no one.
	signedUp func(ctx context.Context, userID uint64, method string)
	// arrived is told the address of each sign-in that proved it, before the
	// session opens. It is set by NewHandlers; nil tells no one.
	arrived func(ctx context.Context, email string)

	// homeMu makes the creation of a personal team one at a time, so two
	// requests of one person cannot both find no team and both create one.
	// It is per instance, like the rate limits.
	homeMu sync.Mutex

	codeLimit  *httpx.Limiter
	ipLimit    *httpx.Limiter
	emailLimit *httpx.Limiter
	// dayLimit is how many sign-in emails one address gets in a day,
	// pairLimit how many of them one network may ask for, networkDay how many
	// a network may ask for in all, and codeFrom how many codes one visitor
	// may type.
	dayLimit, pairLimit, networkDay, codeFrom *httpx.Limiter
	// takeMail spends one of the site's emails of the day on a sign-in; nil
	// knows no limit.
	takeMail TakeMail
	// takeNotice does so for the email that a way to sign in was changed,
	// which has more of the day; nil uses takeMail.
	takeNotice TakeMail

	// pw is what a password sign-in needs beside the storage (passwords.go).
	pw passwordAuth
	// pk is what a passkey needs (passkeys.go).
	pk passkeyAuth
	// gh is signing in with GitHub (github.go); empty while it is off.
	gh githubAuth

	googleID     string
	googleSecret string
	http         *http.Client
	// Google's endpoints; tests replace them.
	googleAuthURL  string
	googleTokenURL string
}

const (
	googleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenURL = "https://oauth2.googleapis.com/token"
)

// NewAuth builds the sign-in service. Google sign-in is on only when both
// the client ID and secret are given.
func NewAuth(repo AuthRepo, mail Mailer, baseURL, googleID, googleSecret string, now func() time.Time, log Logger) *Auth {
	a := &Auth{
		repo: repo, mail: mail, baseURL: strings.TrimRight(baseURL, "/"), now: now, log: orNop(log),
		ipLimit: httpx.NewLimiter(10, MagicLinkTTL), emailLimit: httpx.NewLimiter(3, MagicLinkTTL),
		codeLimit: httpx.NewLimiter(signinTries, MagicLinkTTL), codeFrom: httpx.NewLimiter(30, MagicLinkTTL),
		dayLimit: httpx.NewLimiter(mailsADay, mailWindow), pairLimit: httpx.NewLimiter(mailsAPair, mailWindow),
		networkDay: httpx.NewLimiter(mailsANetwork, mailWindow),
		googleID:   googleID, googleSecret: googleSecret,
		http:          &http.Client{Timeout: 10 * time.Second},
		googleAuthURL: googleAuthURL, googleTokenURL: googleTokenURL,
	}

	a.ipLimit.SetClock(now)
	a.emailLimit.SetClock(now)
	a.codeLimit.SetClock(now)
	a.codeFrom.SetClock(now)
	a.dayLimit.SetClock(now)
	a.pairLimit.SetClock(now)
	a.networkDay.SetClock(now)
	a.pw = newPasswordAuth(now)
	a.pk = newPasskeyAuth(a.baseURL, now)

	return a
}

// RequestMagicLink emails a sign-in link. It answers the same way whether or
// not the address has an account, so it cannot be used to list accounts.
func (a *Auth) RequestMagicLink(ctx context.Context, rawEmail, ip string) error {
	return a.RequestMagicLinkTo(ctx, rawEmail, ip, "")
}

// RequestMagicLinkTo is RequestMagicLink with where to land once signed in,
// carried in the link so it works from another device too. Only a path that
// SafeNext accepts is carried.
func (a *Auth) RequestMagicLinkTo(ctx context.Context, rawEmail, ip, next string) error {
	_, err := a.RequestSignIn(ctx, rawEmail, ip, next)

	return err
}

// The code in the sign-in email, for a person who reads their mail on
// another device, or whose mail app opens links in another browser: six
// characters that are not mistaken for each other. It works only in the
// browser that asked, which holds the other half.
const (
	codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	codeLen      = 6
	// signinTries is how many codes one request takes. With three requests
	// for an address in fifteen minutes, that is 15 of 887 million.
	signinTries = 5
)

// Sign-in emails in a day. An address gets mailsADay: whoever it belongs to
// may not have asked. One network can ask for mailsAPair of them, so that the
// rest stay for its owner elsewhere. For mailsANetwork in all it can ask, with
// alert links and the weekly email's confirm mail, so that the site's emails of
// a day are shared.
const (
	mailsADay     = 20
	mailsAPair    = 6
	mailsANetwork = 15
)

// ErrManyMails is an address or a network that had its emails of the day.
var ErrManyMails = httpx.TooMany("Too many sign-in emails were asked for today. Please try again tomorrow.")

// ErrMailFull is a sign-in email that the day has no room for: the rest of
// the day's emails are for alerts.
var ErrMailFull = httpx.TooMany("We can’t send more emails today. Please try again after 00:00 UTC.")

// SetTakeMail sets what counts the site's emails of a day.
func (a *Auth) SetTakeMail(f TakeMail) { a.takeMail = f }

// TakeMail spends one of the site's emails of the day, and reports false when
// there is none left. giveBack returns it when the send failed.
type TakeMail func(ctx context.Context) (giveBack func(), ok bool)

// take spends one email; a nil TakeMail knows no limit.
func take(ctx context.Context, f TakeMail) (giveBack func(), ok bool) {
	if f == nil {
		return func() {}, true
	}

	return f(ctx)
}

// counted is one day counter and whom it counts.
type counted struct {
	limit *httpx.Limiter
	key   string
}

// countAll counts one email on each counter, in order. When one refuses, what
// those before it counted is taken back, as refund does for all of them when
// the email is not sent after all.
func countAll(counters ...counted) (refund func(), ok bool) {
	back := func(n int) {
		for _, c := range counters[:n] {
			c.limit.Refund(c.key)
		}
	}

	for i, c := range counters {
		if !c.limit.Allow(c.key) {
			back(i)

			return nil, false
		}
	}

	return func() { back(len(counters)) }, true
}

// SetTakeNotice sets what counts the email that a way to sign in was changed.
func (a *Auth) SetTakeNotice(f TakeMail) { a.takeNotice = f }

// ErrBadCode is a code that signs nobody in.
var ErrBadCode = httpx.BadRequest("That code is not right, or it has expired. Check it, or ask for another email.")

func newCode() string {
	b := make([]byte, codeLen)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(codeAlphabet))))
		if err != nil {
			panic(err) // the OS has no entropy; nothing sensible can continue
		}

		b[i] = codeAlphabet[n.Int64()]
	}

	return string(b)
}

// typedCode is a code as a person typed it: "k7m 2qx".
func typedCode(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(codeAlphabet, r) {
			return r
		}

		return -1
	}, strings.ToUpper(s))
}

func codeHash(half, code string) string { return HashToken("code|" + half + "|" + code) }

// RequestSignIn emails a sign-in link and a code. half is for a cookie of the
// browser that asked: the code signs in only together with it.
func (a *Auth) RequestSignIn(ctx context.Context, rawEmail, ip, next string) (half string, err error) {
	return a.request(ctx, rawEmail, ip, next, "")
}

// request is RequestSignIn. A password that is given waits, hashed, for the
// address to be proved in this browser. The work, the time and the answer are
// the same whether or not the address has an account.
func (a *Auth) request(ctx context.Context, rawEmail, ip, next, password string) (half string, err error) {
	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return "", ErrBadEmail
	}

	// The network's share of the hashes, asked first: a try it refuses is not
	// counted for the connection.
	if password != "" && !a.ipLimit.Full(httpx.Network(ip)) {
		if err := a.pw.hasher.fromSite(ip); err != nil {
			return "", err
		}
	}

	if !a.ipLimit.Allow(httpx.Network(ip)) {
		return "", ErrTooMany
	}

	// Before the emails of the address are counted: a busy server sends none.
	hash := ""
	if password != "" {
		out, err := a.pw.hasher.admit()
		if err != nil {
			return "", err
		}

		hash, err = a.pw.hasher.hash(ctx, password)
		out()

		if err != nil {
			return "", err
		}
	}

	if !a.emailLimit.Allow(email) {
		return "", ErrTooMany
	}

	site := httpx.Site(ip)

	refund, ok := countAll(counted{a.pairLimit, site + " " + email}, counted{a.networkDay, site}, counted{a.dayLimit, email})
	if !ok {
		return "", ErrManyMails
	}

	giveBack, ok := take(ctx, a.takeMail)
	if !ok {
		refund()

		return "", ErrMailFull
	}

	// An email that does not go out is not counted.
	defer func() {
		if err != nil {
			giveBack()
			refund()
		}
	}()

	token, half, code := httpx.Token(32), httpx.Token(32), newCode()
	now := a.now()

	if hash != "" {
		if err := a.repo.SavePendingPassword(ctx, pendingID(half), email, hash, now.Add(MagicLinkTTL)); err != nil {
			return "", err
		}
	}

	for _, hash := range []string{HashToken(token), codeHash(half, code)} {
		if err := a.repo.CreateMagicLink(ctx, hash, email, now, now.Add(MagicLinkTTL)); err != nil {
			return "", err
		}
	}

	link := a.baseURL + "/auth/magic?token=" + token
	if next = SafeNext(next); next != "" {
		link += "&next=" + url.QueryEscape(next)
	}

	// Opened in another browser, the page can say where the password waits.
	if hash != "" {
		link += "&pw=1"
	}

	return half, a.mail.Send(ctx, signInMail(email, link, code[:3]+"-"+code[3:]))
}

// FinishCode exchanges the code of the email, typed in the browser that
// asked, for a session cookie value.
func (a *Auth) FinishCode(ctx context.Context, half, typed, ip string) (string, error) {
	// The half is ours: 64 hex characters. A made-up one costs no more than
	// this look.
	if !a.codeFrom.Allow(httpx.Network(ip)) {
		return "", ErrTooMany
	}

	code := typedCode(typed)
	if _, err := hex.DecodeString(half); err != nil || len(half) != 64 || len(code) != codeLen {
		return "", ErrBadCode
	}

	if !a.codeLimit.Allow(HashToken(half)) {
		return "", ErrTooMany
	}

	email, ok, err := a.repo.ConsumeMagicLink(ctx, codeHash(half, code), a.now())
	if err != nil {
		return "", err
	}

	if !ok {
		return "", ErrBadCode
	}

	return a.signInProved(ctx, email, half)
}

// CheckMagicLink answers ErrLinkInvalid for a link that is unknown, used or
// expired, and nil for one that can still sign in. It uses nothing up: mail
// scanners open links before the person does.
func (a *Auth) CheckMagicLink(ctx context.Context, token string) error {
	if token == "" {
		return ErrLinkInvalid
	}

	ok, err := a.repo.MagicLinkUsable(ctx, HashToken(token), a.now())
	if err != nil {
		return err
	}

	if !ok {
		return ErrLinkInvalid
	}

	return nil
}

// FinishMagicLink exchanges a link token for a session cookie value.
func (a *Auth) FinishMagicLink(ctx context.Context, token string) (string, error) {
	return a.FinishMagicLinkIn(ctx, token, "")
}

// FinishMagicLinkIn is FinishMagicLink in a browser that holds half: a
// password typed there to open the account becomes the account's.
func (a *Auth) FinishMagicLinkIn(ctx context.Context, token, half string) (string, error) {
	if token == "" {
		return "", ErrLinkInvalid
	}

	email, ok, err := a.repo.ConsumeMagicLink(ctx, HashToken(token), a.now())
	if err != nil {
		return "", err
	}

	if !ok {
		return "", ErrLinkInvalid
	}

	return a.signInProved(ctx, email, half)
}

// signIn finds or creates the user, makes sure they have a team, and opens a
// session. It returns the cookie value; only its hash is stored.
func (a *Auth) signIn(ctx context.Context, email, name, googleSub string) (string, error) {
	now := a.now()

	u, err := a.findOrCreate(ctx, email, name, googleSub, now)
	if err != nil {
		return "", err
	}

	return a.open(ctx, u, now)
}

// open makes a new session for a person who has shown who they are.
func (a *Auth) open(ctx context.Context, u store.User, now time.Time) (string, error) {
	teamID, err := a.home(ctx, u, now)
	if err != nil {
		return "", err
	}

	if err := a.repo.TouchLogin(ctx, u.ID, now); err != nil {
		return "", err
	}

	// The sign-in proves the address, and what waits for it can start.
	if a.arrived != nil {
		a.arrived(ctx, u.Email)
	}

	token := httpx.Token(32)

	if err := a.repo.CreateSession(ctx, HashToken(token), u.ID, teamID, httpx.Token(32), now, now.Add(SessionTTL)); err != nil {
		return "", err
	}

	return token, nil
}

// onlyHere marks a sign-in to an account that was found already: deleted in
// the same moment, it is not made again.
type onlyHere struct{}

// onlyNew marks a sign-in that must open the account: one that is there
// already is errThere.
type onlyNew struct{}

var errThere = errors.New("there is an account with this address already")

var errGone = httpx.BadRequest("That account was deleted.")

func (a *Auth) signInHere(ctx context.Context, email string) (string, error) {
	return a.signIn(context.WithValue(ctx, onlyHere{}, true), email, "", "")
}

func (a *Auth) findOrCreate(ctx context.Context, email, name, googleSub string, now time.Time) (store.User, error) {
	if googleSub != "" {
		if u, ok, err := a.repo.UserByGoogleSub(ctx, googleSub); err != nil || ok {
			return u, err
		}
	}

	u, ok, err := a.repo.UserByEmail(ctx, email)
	if err != nil {
		return u, err
	}

	if ok {
		if ctx.Value(onlyNew{}) != nil {
			return u, errThere
		}

		if googleSub != "" && u.GoogleSub == "" {
			err = a.repo.LinkGoogle(ctx, u.ID, googleSub, name)
		}

		return u, err
	}

	if ctx.Value(onlyHere{}) != nil {
		return u, errGone
	}

	id, err := a.repo.CreateUser(ctx, email, name, googleSub, now)
	if err != nil {
		// Two first sign-ins raced; the other one created the row.
		if u, ok, lookupErr := a.repo.UserByEmail(ctx, email); lookupErr == nil && ok {
			if ctx.Value(onlyNew{}) != nil {
				return u, errThere
			}

			return u, nil
		}

		return u, err
	}

	if a.signedUp != nil {
		method := "magic_link"
		if googleSub != "" {
			method = "google"
		} else if way, ok := ctx.Value(wayIn{}).(string); ok {
			method = way
		}

		a.signedUp(ctx, id, method)
	}

	return store.User{ID: id, Email: email, Name: name, GoogleSub: googleSub}, nil
}

// defaultTeam is the one rule for where a person lands, at sign-in and when
// the team a session was in is no longer theirs to act in: their own team
// first; with no team of their own, the team they joined first (the lower
// team ID if they joined two at the same moment). Only a team whose plan
// includes their seat counts. An invitation therefore never moves anyone:
// not an owner out of their own team, and not an invited person out of the
// team they were already working in.
func defaultTeam(ms []store.Membership) (uint64, bool) {
	var best *store.Membership

	for i := range ms {
		m := &ms[i]
		if !SeatActive(ParsePlan(m.Plan), m.Role, m.Seat) {
			continue
		}

		if best == nil || landsBefore(m, best) {
			best = m
		}
	}

	if best == nil {
		return 0, false
	}

	return best.TeamID, true
}

// landsBefore puts a person's own team first. An account they took over from
// an agent is no more their home than a team they were invited to: the one
// they have had longer comes first.
func landsBefore(a, b *store.Membership) bool {
	if own, other := a.Role == store.RoleOwner && !a.Taken, b.Role == store.RoleOwner && !b.Taken; own != other {
		return own
	}

	if !a.JoinedAt.Equal(b.JoinedAt) {
		return a.JoinedAt.Before(b.JoinedAt)
	}

	return a.TeamID < b.TeamID
}

// home returns the team defaultTeam picks for a user. A user with no team
// they can act in gets a personal one, owned by them: that is a first
// sign-in, or someone whose only seat is beyond its team's plan.
func (a *Auth) home(ctx context.Context, u store.User, now time.Time) (uint64, error) {
	ms, err := a.repo.Memberships(ctx, u.ID)
	if err != nil {
		return 0, err
	}

	if id, ok := defaultTeam(ms); ok {
		return id, nil
	}

	a.homeMu.Lock()
	defer a.homeMu.Unlock()

	// Read again under the lock: another request may have created it.
	if ms, err = a.repo.Memberships(ctx, u.ID); err != nil {
		return 0, err
	}

	if id, ok := defaultTeam(ms); ok {
		return id, nil
	}

	return a.repo.CreateTeam(ctx, teamName(u), u.ID, now)
}

func teamName(u store.User) string {
	if u.Name != "" {
		return u.Name + "'s team"
	}

	local, _, _ := strings.Cut(u.Email, "@")

	return local + "'s team"
}

// Lookup returns the session for a cookie value.
func (a *Auth) Lookup(ctx context.Context, cookie string) (*Session, error) {
	if cookie == "" {
		return nil, ErrNoSession
	}

	id := HashToken(cookie)
	now := a.now()

	r, ok, err := a.repo.SessionByID(ctx, id, now)
	if err != nil {
		return nil, err
	}

	// The repository filters on expiry too; checking again keeps the rule
	// true even for a repository that forgets.
	if !ok || !r.ExpiresAt.After(now) {
		return nil, ErrNoSession
	}

	// This is where access to a team is decided, for every handler: a
	// session is only ever returned on a team whose plan includes the
	// visitor's seat. The plan and the seat were read by the statement above,
	// so a plan that changed a moment ago already counts.
	lost, lostPlan := "", Plan("")

	if !SeatActive(ParsePlan(r.Plan), r.Role, r.Seat) {
		lost, lostPlan = r.TeamName, ParsePlan(r.Plan)

		if r, err = a.fallBack(ctx, r, now); err != nil {
			return nil, err
		}
	}

	return &Session{
		UserID: r.UserID, TeamID: r.TeamID, Email: r.Email, Name: r.Name, TeamName: r.TeamName,
		Plan: ParsePlan(r.Plan), Role: r.Role, CSRF: r.CSRF, ExpiresAt: r.ExpiresAt, Seat: r.Seat,
		LostSeat: lost, LostPlan: lostPlan, TimeZone: r.TimeZone, AlertEmail: r.AlertEmail, id: id,
	}, nil
}

// fallBack moves a session out of a team whose plan no longer includes the
// visitor's seat, to the team defaultTeam picks, and returns the session as
// it now is. Nothing of the team is deleted, and the move is stored, so the
// session does not jump back by itself when the team upgrades.
func (a *Auth) fallBack(ctx context.Context, r store.SessionRow, now time.Time) (store.SessionRow, error) {
	teamID, err := a.home(ctx, store.User{ID: r.UserID, Email: r.Email, Name: r.Name}, now)
	if err != nil {
		return r, err
	}

	if _, err := a.repo.SwitchSessionTeam(ctx, r.ID, teamID, httpx.Token(32), now); err != nil {
		return r, err
	}

	next, ok, err := a.repo.SessionByID(ctx, r.ID, now)
	if err != nil {
		return r, err
	}

	// Whatever happened in between, a session on a seat that is not active
	// is never handed out.
	if !ok || !SeatActive(ParsePlan(next.Plan), next.Role, next.Seat) {
		return r, ErrNoSession
	}

	// A row in the team that was left: its owner sees who can no longer act
	// there. Nobody did this, so the system is the actor.
	a.audit.Record(ctx, Entry{
		TeamID: r.TeamID, Action: ActSeatLost, TargetType: targetUser, TargetID: idText(r.UserID),
		Detail: Detail{Name: MaskEmail(r.Email), Plan: string(ParsePlan(r.Plan))},
	})

	return next, nil
}

// Reseat moves a session out of the team whose seat the visitor has just
// given up, to the team defaultTeam picks for them — their own if they have
// no other. Giving up a seat must not sign anyone out of the site, and
// SessionByID joins team_members, so the row has to move or the session dies
// with the seat.
func (a *Auth) Reseat(ctx context.Context, s *Session) error {
	now := a.now()

	teamID, err := a.home(ctx, store.User{ID: s.UserID, Email: s.Email, Name: s.Name}, now)
	if err != nil {
		return err
	}

	_, err = a.repo.SwitchSessionTeam(ctx, s.id, teamID, httpx.Token(32), now)

	return err
}

// Teams lists every team the visitor belongs to, their own first, for the
// team switcher.
func (a *Auth) Teams(ctx context.Context, s *Session) ([]TeamChoice, error) {
	ms, err := a.repo.Memberships(ctx, s.UserID)
	if err != nil {
		return nil, err
	}

	out := make([]TeamChoice, 0, len(ms))

	for _, m := range ms {
		c := TeamChoice{ID: m.TeamID, Name: m.Name, Role: m.Role, Plan: ParsePlan(m.Plan), Current: m.TeamID == s.TeamID}
		if !SeatActive(c.Plan, m.Role, m.Seat) {
			c.Unavailable = seatReason(m.Name, c.Plan)
		}

		out = append(out, c)
	}

	return out, nil
}

// SwitchTeam moves this session, and only this session, to another team the
// visitor belongs to. The seat is checked here for the reason shown to the
// visitor; the membership is checked again by the statement that moves the
// session, and Lookup checks the seat on every request after it.
func (a *Auth) SwitchTeam(ctx context.Context, s *Session, teamID uint64) error {
	err := a.switchTeam(ctx, s, teamID)

	// A switch is recorded in the team it led into; a refused one in the team
	// the session stays in, without the ID that was asked for.
	e := Entry{TeamID: s.TeamID, Actor: s.UserID, Action: ActTeamSwitch}

	var seat Refusal

	switch {
	case err == nil:
		e.TeamID, e.TargetType, e.TargetID = teamID, targetTeam, idText(teamID)
	case errors.Is(err, ErrNotMember):
		e.Outcome, e.Detail.Reason = OutcomeRefused, ReasonNotMember
	case errors.As(err, &seat):
		e.Outcome, e.Detail.Reason = OutcomeRefused, ReasonSeat
	default:
		e.Outcome = OutcomeError
	}

	a.audit.Record(ctx, e)

	return err
}

func (a *Auth) switchTeam(ctx context.Context, s *Session, teamID uint64) error {
	ms, err := a.repo.Memberships(ctx, s.UserID)
	if err != nil {
		return err
	}

	for _, m := range ms {
		if m.TeamID != teamID {
			continue
		}

		if p := ParsePlan(m.Plan); !SeatActive(p, m.Role, m.Seat) {
			return Refusal{Message: seatReason(m.Name, p)}
		}

		moved, err := a.repo.SwitchSessionTeam(ctx, s.id, teamID, httpx.Token(32), a.now())
		if err != nil {
			return err
		}

		if !moved {
			return ErrNotMember
		}

		return nil
	}

	return ErrNotMember
}

// CheckCSRF compares a submitted token with the session's, in constant time.
func (s *Session) CheckCSRF(submitted string) bool {
	return s != nil && s.CSRF != "" && httpx.Equal(s.CSRF, submitted)
}

// SignOut deletes the session row, so the cookie is dead even if a copy of
// it survives somewhere.
func (a *Auth) SignOut(ctx context.Context, s *Session) error {
	if s == nil {
		return nil
	}

	return a.repo.DeleteSession(ctx, s.id)
}

// Sweep drops expired sessions, magic links and links that were to confirm an
// alert address. Call it from a daily cron.
func (a *Auth) Sweep(ctx context.Context) error { return a.repo.SweepAuth(ctx, a.now()) }

// ---- Google ----

// GoogleEnabled reports whether the Google button should be shown.
func (a *Auth) GoogleEnabled() bool { return a.googleID != "" && a.googleSecret != "" }

func (a *Auth) googleRedirect() string { return a.baseURL + "/auth/google/callback" }

// GoogleStart returns the URL to send the visitor to and the value of the
// short-lived cookie that binds the answer to this browser: the state and
// the PKCE verifier.
func (a *Auth) GoogleStart() (redirectURL, cookie string) {
	state, verifier := httpx.Token(16), httpx.Token(32)
	challenge := sha256.Sum256([]byte(verifier))

	q := url.Values{
		"client_id":             {a.googleID},
		"redirect_uri":          {a.googleRedirect()},
		"response_type":         {"code"},
		"scope":                 {"openid email profile"},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"prompt":                {"select_account"},
	}

	return a.googleAuthURL + "?" + q.Encode(), state + "." + verifier
}

type googleClaims struct {
	Iss           string          `json:"iss"`
	Aud           string          `json:"aud"`
	Sub           string          `json:"sub"`
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	Name          string          `json:"name"`
	Exp           int64           `json:"exp"`
}

// GoogleFinish completes the authorization-code flow and returns a session
// cookie value.
func (a *Auth) GoogleFinish(ctx context.Context, code, state, cookie string) (string, error) {
	wantState, verifier, ok := strings.Cut(cookie, ".")
	if !ok || code == "" || state == "" || !httpx.Equal(wantState, state) {
		return "", ErrGoogle
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {a.googleID},
		"client_secret": {a.googleSecret},
		"redirect_uri":  {a.googleRedirect()},
		"code_verifier": {verifier},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.googleTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := a.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}

	if resp.StatusCode != http.StatusOK {
		a.log.Errorf("google token endpoint answered %d", resp.StatusCode)

		return "", ErrGoogle
	}

	var tok struct {
		IDToken string `json:"id_token"`
	}

	if err := json.Unmarshal(body, &tok); err != nil {
		return "", ErrGoogle
	}

	c, err := a.googleClaims(tok.IDToken)
	if err != nil {
		a.log.Errorf("google id token refused: %v", err)

		return "", ErrGoogle
	}

	email, ok := NormalizeEmail(c.Email)
	if !ok {
		return "", ErrGoogle
	}

	return a.signIn(ctx, email, c.Name, c.Sub)
}

// googleClaims reads the ID token's claims without checking its signature.
// That is sound here and only here: the token came in the body of our own
// TLS request to Google's token endpoint, authenticated with the client
// secret, so the channel vouches for it (OpenID Connect Core 3.1.3.7, rule
// 6). An ID token from any other source would need its signature verified.
func (a *Auth) googleClaims(idToken string) (googleClaims, error) {
	var c googleClaims

	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return c, errors.New("not a JWT")
	}

	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return c, err
	}

	if err := json.Unmarshal(raw, &c); err != nil {
		return c, err
	}

	switch {
	case c.Iss != "https://accounts.google.com" && c.Iss != "accounts.google.com":
		return c, fmt.Errorf("issuer %q", c.Iss)
	case c.Aud != a.googleID:
		return c, errors.New("audience is not this client")
	case c.Sub == "":
		return c, errors.New("no subject")
	case !time.Unix(c.Exp, 0).After(a.now()):
		return c, errors.New("expired")
	}

	// Google sends a boolean; some older responses send the string "true".
	if v := strings.Trim(string(c.EmailVerified), `"`); v != "true" {
		return c, errors.New("email is not verified")
	}

	return c, nil
}
