package account

import (
	"cmp"
	"context"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// Signing in with a password.
//
//   - An address and a password typed to open an account are nobody's until
//     the address is proved: the hash waits for the browser that typed it, and
//     a link opened, or a code typed, anywhere else signs in without it.
//   - What does not match gets one answer, after the same work, whether or not
//     the address has an account or a password.
//   - A forgotten password is replaced after signing in by email.

var (
	// ErrBadPassword is the one answer to an address and password that do not
	// sign anybody in.
	ErrBadPassword = httpx.BadRequest("That email and password don’t match. Try again, or get a sign-in link by email.")
	errWrongNow    = httpx.BadRequest("That is not your password now. If you forgot it, get a link by email.")
	errProofOld    = httpx.BadRequest("That took more than 15 minutes. Type your password now as well, or get a link by email.")
	// errChanged is a password that was changed, or a session that ended,
	// while this change was under way.
	errChanged = httpx.BadRequest("Your password was changed a moment ago, somewhere else. Sign in again to change it.")
	// ErrProveFirst is a password set without having shown who it is.
	ErrProveFirst = httpx.Forbidden("Show us that it’s you first: we email you a link.")
	errManyTries  = httpx.TooMany("Too many attempts. Wait 15 minutes, or get a sign-in link by email.")
)

// The tries: from one connection, by one connection at one address, at one
// address from everywhere, and by a browser that has been signed in there
// before. The last is counted by itself, so whoever guesses at an address
// from many places does not keep its owner out; such browsers together have a
// number of their own.
const (
	pwTries     = 10
	pwFromTries = 30
	pwAddress   = 60
	pwKnown     = 30
	pwWindow    = 15 * time.Minute

	// provedTTL is how long signing in by email or with Google counts as
	// having shown who it is.
	provedTTL = MagicLinkTTL

	// toldADay is how many emails a day say that a password was set or a
	// passkey added.
	toldADay = 3
)

type passwordAuth struct {
	hasher *hasher
	secret string

	from, pair, address, known, knownAll, setting, told *httpx.Limiter
}

func newPasswordAuth(now func() time.Time) passwordAuth {
	p := passwordAuth{
		hasher: newHasher(),
		from:   httpx.NewLimiter(pwFromTries, pwWindow), pair: httpx.NewLimiter(pwTries, pwWindow),
		address: httpx.NewLimiter(pwAddress, pwWindow), known: httpx.NewLimiter(pwTries, pwWindow),
		knownAll: httpx.NewLimiter(pwKnown, pwWindow),
		setting:  httpx.NewLimiter(pwTries, pwWindow), told: httpx.NewLimiter(toldADay, 24*time.Hour),
	}
	for _, l := range []*httpx.Limiter{p.from, p.pair, p.address, p.known, p.knownAll, p.setting, p.told, p.hasher.minute, p.hasher.site} {
		l.SetClock(now)
	}

	return p
}

// SetSecret gives Auth the server's secret, for the marks a browser keeps.
func (a *Auth) SetSecret(secret string) { a.pw.secret = secret }

func pendingID(half string) string { return HashToken("password|" + half) }

// RequestAccount is RequestSignIn for somebody who typed a password to open an
// account with.
func (a *Auth) RequestAccount(ctx context.Context, rawEmail, password, ip, next string) (half string, err error) {
	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return "", ErrBadEmail
	}

	if err := GoodPassword(password, email); err != nil {
		return "", err
	}

	return a.request(ctx, email, ip, next, password)
}

// signInProved signs in whoever has just proved an address. In the browser
// where a password was typed for it, that password is now theirs.
func (a *Auth) signInProved(ctx context.Context, email, half string) (string, error) {
	_, had, err := a.repo.UserByEmail(ctx, email)
	if err != nil {
		return "", err
	}

	token, err := a.signIn(ctx, email, "", "")
	if err != nil {
		return "", err
	}

	if _, bad := hex.DecodeString(half); bad != nil || len(half) != 64 {
		return token, nil
	}

	hash, ok, err := a.repo.TakePendingPassword(ctx, pendingID(half), email, a.now())
	if err == nil && ok {
		err = a.keepTyped(ctx, token, hash, had)
	}

	// They are signed in either way, and can set one there.
	if err != nil {
		a.log.Errorf("a password typed at sign-up was not kept: %v", err)
	}

	return token, nil
}

// keepTyped makes the password typed at sign-up that of the session's person.
func (a *Auth) keepTyped(ctx context.Context, token, hash string, had bool) error {
	s, err := a.Lookup(ctx, token)
	if err != nil {
		return err
	}

	was, _, _, err := a.repo.PasswordOf(ctx, s.UserID)
	if err != nil {
		return err
	}

	return a.savePassword(ctx, s, was, hash, s.id, had)
}

// PasswordSignIn exchanges an address and its password for a session cookie
// value. known is the mark a browser has from an earlier sign-in, or "".
func (a *Auth) PasswordSignIn(ctx context.Context, rawEmail, password, ip, known string) (string, error) {
	network := httpx.Network(ip)

	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return "", ErrBadEmail
	}

	// A connection that has had its tries is told so before anything is read.
	if a.pw.from.Full(network) {
		return "", errManyTries
	}

	// The network's share is asked before a try is counted, so that one it
	// refuses uses up none of the connection's or the address's. Where those
	// are used up already, they give the answer.
	pair := email + "|" + network
	share := func() error {
		if a.pw.pair.Full(pair) || a.pw.address.Full(email) {
			return nil
		}

		return a.pw.hasher.fromSite(ip)
	}

	// A browser with no mark is unknown without looking anything up.
	if known == "" {
		if err := share(); err != nil {
			return "", err
		}
	}

	u, ok, err := a.repo.UserByEmail(ctx, email)
	if err != nil {
		return "", err
	}

	if !ok {
		u.ID = 0
	}

	stored, setAt, _, err := a.repo.PasswordOf(ctx, u.ID)
	if err != nil {
		return "", err
	}

	if a.knows(known, email, setAt) {
		if !a.pw.from.Allow(network) || !a.pw.known.Allow(known) || !a.pw.knownAll.Allow(email) {
			return "", errManyTries
		}
	} else {
		// A mark that did not hold.
		if known != "" {
			if err := share(); err != nil {
				return "", err
			}
		}

		if !a.pw.from.Allow(network) || !a.pw.pair.Allow(pair) || !a.pw.address.Allow(email) {
			return "", errManyTries
		}

		out, err := a.pw.hasher.admit()
		if err != nil {
			return "", err
		}
		defer out()
	}

	match, old, err := a.pw.hasher.check(ctx, stored, password)
	if err != nil {
		return "", err
	}

	if !match || !ok {
		return "", ErrBadPassword
	}

	if old {
		if hash, err := a.pw.hasher.hash(ctx, password); err == nil {
			if done, err := a.repo.RehashPassword(ctx, u.ID, stored, hash); err == nil && done {
				stored = hash
			}
		}
	}

	token, err := a.signInHere(ctx, u.Email)
	if err != nil {
		return "", err
	}

	// The password may have been changed while this one was being checked:
	// that change ended every session but one, and ends this one too.
	if still, err := a.repo.PasswordIs(ctx, u.ID, stored); err != nil || !still {
		return "", cmp.Or(err, a.repo.DeleteSession(ctx, HashToken(token)), error(ErrBadPassword))
	}

	return token, nil
}

// HasPassword reports whether the person has a password, and since when.
func (a *Auth) HasPassword(ctx context.Context, s *Session) (bool, time.Time, error) {
	_, at, ok, err := a.repo.PasswordOf(ctx, s.UserID)

	return ok, at, err
}

// ChangePassword sets the password of whoever is signed in, and returns the
// value of the session cookie that replaces theirs. They show who they are
// with the one they have, or by having just signed in by email or with Google
// (proved). Everybody else signed in as them is signed out.
func (a *Auth) ChangePassword(ctx context.Context, s *Session, current, password string, proved bool) (string, error) {
	stored, _, has, err := a.repo.PasswordOf(ctx, s.UserID)
	if err != nil {
		return "", err
	}

	if !proved && !has {
		return "", ErrProveFirst
	}

	if !proved && current == "" {
		return "", errProofOld
	}

	if err := GoodPassword(password, s.Email); err != nil {
		return "", err
	}

	// Somebody who guesses at the password now does not use up the tries of
	// its owner, who comes in by email.
	tries := "person|" + strconv.FormatUint(s.UserID, 10)
	if proved {
		tries = "session|" + s.id
	}

	if !a.pw.setting.Allow(tries) {
		return "", ErrTooMany
	}

	if !proved {
		match, _, err := a.pw.hasher.check(ctx, stored, current)
		if err != nil {
			return "", err
		}

		if !match {
			return "", errWrongNow
		}
	}

	hash, err := a.pw.hasher.hash(ctx, password)
	if err != nil {
		return "", err
	}

	token := httpx.Token(32)

	return token, a.savePassword(ctx, s, stored, hash, HashToken(token), true)
}

// savePassword stores it in place of was, signs out every other session,
// gives this one the ID fresh and tells the address, unless the account was
// opened with it just now. An email that fails takes nothing back: the
// password is set.
func (a *Auth) savePassword(ctx context.Context, s *Session, was, hash, fresh string, tell bool) error {
	ok, err := a.repo.SetPassword(ctx, s.UserID, was, hash, s.id, fresh, a.now())
	if err != nil {
		return err
	}

	if !ok {
		return errChanged
	}

	a.audit.Record(ctx, Entry{TeamID: s.TeamID, Actor: s.UserID, Action: ActPasswordSet, TargetType: targetUser, TargetID: idText(s.UserID)})

	if tell {
		links, err := a.repo.GitHubLinks(ctx, s.UserID)
		if err != nil {
			a.log.Errorf("account: whether GitHub is linked to user %d: %v", s.UserID, err)
		}

		a.tellAccount(ctx, s, passwordMail(s.Email, a.baseURL+forgotPath, a.GitHubEnabled() || len(links) != 0, a.now()))
	}

	return nil
}

// tellAccount emails somebody that a way into their account changed. An email
// that fails takes nothing back.
func (a *Auth) tellAccount(ctx context.Context, s *Session, m Message) {
	if !a.pw.told.Allow(strconv.FormatUint(s.UserID, 10)) {
		a.log.Errorf("no email told user %d that a way to sign in was changed: they had %d such emails today", s.UserID, toldADay)
		a.untold(ctx, s, ActNoticeUnsent)

		return
	}

	// This one may use the part of the day's emails that alerts have.
	from := a.takeNotice
	if from == nil {
		from = a.takeMail
	}

	giveBack, ok := take(ctx, from)
	if !ok {
		a.log.Errorf("no email told user %d that a way to sign in was changed: the day's emails are used up", s.UserID)
		a.untold(ctx, s, ActNoticeUnsent)

		return
	}

	if err := a.mail.Send(ctx, m); err != nil {
		giveBack()
		a.log.Errorf("the email that a way to sign in was changed did not go out: %v", err)
		// The service may have taken it all the same, as when it answers late.
		a.untold(ctx, s, ActNoticeUnsure)
	}
}

// untold puts on the activity page that no email said what changed, or that we
// do not know whether one did.
func (a *Auth) untold(ctx context.Context, s *Session, action string) {
	a.audit.Record(ctx, Entry{TeamID: s.TeamID, Actor: s.UserID, Action: action, TargetType: targetUser, TargetID: idText(s.UserID)})
}

// ---- the two marks a browser keeps ----

// Known is the mark of a browser that was signed in with an address, for as
// long as its password stays the same (setAt). It signs nobody in and says
// nothing of the address: with it the tries of this browser are counted apart
// from everybody else's.
func (a *Auth) Known(email string, setAt time.Time) string {
	if a.pw.secret == "" {
		return ""
	}

	id := httpx.Token(16)

	return id + "." + a.knownMAC(id, email, setAt)
}

func (a *Auth) knownMAC(id, email string, setAt time.Time) string {
	since := "none"
	if !setAt.IsZero() {
		since = strconv.FormatInt(setAt.Unix(), 10)
	}

	return hmacHex(a.pw.secret, "known browser|"+id+"|"+since+"|"+email)
}

func (a *Auth) knows(mark, email string, setAt time.Time) bool {
	id, mac, ok := strings.Cut(mark, ".")

	return ok && a.pw.secret != "" && len(id) == 32 && httpx.Equal(mac, a.knownMAC(id, email, setAt))
}

// Proved is the mark of a session whose person has just signed in by email or
// with Google. It is worth nothing without that session's own cookie.
func (a *Auth) Proved(token string) string {
	if a.pw.secret == "" {
		return ""
	}

	until := strconv.FormatInt(a.now().Add(provedTTL).Unix(), 10)

	return until + "." + a.provedMAC(until, HashToken(token))
}

func (a *Auth) provedMAC(until, session string) string {
	return hmacHex(a.pw.secret, "proved|"+until+"|"+session)
}

// IsProved reports whether mark is Proved of this session, and still counts.
func (a *Auth) IsProved(s *Session, mark string) bool {
	until, mac, ok := strings.Cut(mark, ".")
	if !ok || s == nil || a.pw.secret == "" || !httpx.Equal(mac, a.provedMAC(until, s.id)) {
		return false
	}

	unix, err := strconv.ParseInt(until, 10, 64)

	return err == nil && a.now().Before(time.Unix(unix, 0))
}
