package account

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

type authRig struct {
	repo *fakeRepo
	mail *fakeMailer
	clk  *clock
	auth *Auth
}

func newAuthRig() *authRig {
	r := &authRig{repo: newFakeRepo(), mail: &fakeMailer{}, clk: newClock()}
	r.auth = NewAuth(r.repo, r.mail, "https://health.example/", "", "", r.clk.now, nil)

	return r
}

// link asks for a magic link and returns the token from the email.
func (r *authRig) link(t *testing.T, email string) string {
	t.Helper()

	if err := r.auth.RequestMagicLink(context.Background(), email, "203.0.113.9"); err != nil {
		t.Fatalf("RequestMagicLink: %v", err)
	}

	_, token, ok := strings.Cut(r.mail.last().Text, "/auth/magic?token=")
	if !ok {
		t.Fatalf("no link in the email: %q", r.mail.last().Text)
	}

	token, _, _ = strings.Cut(token, "\n")

	return token
}

func TestMagicLinkStoresOnlyTheHash(t *testing.T) {
	r := newAuthRig()
	token := r.link(t, "  Ada@Example.com ")

	if len(token) != 64 {
		t.Fatalf("token is %d characters, want 64 hex (32 bytes)", len(token))
	}

	if _, raw := r.repo.links[token]; raw {
		t.Fatal("the raw token is stored")
	}

	l, ok := r.repo.links[HashToken(token)]
	if !ok {
		t.Fatal("the token's SHA-256 is not stored")
	}

	if l.email != "ada@example.com" {
		t.Errorf("email stored as %q, want it normalised", l.email)
	}

	if got := l.expires.Sub(r.clk.now()); got != 15*time.Minute {
		t.Errorf("link expires in %v, want 15m", got)
	}

	if !strings.HasPrefix(r.mail.last().Text[strings.Index(r.mail.last().Text, "https://"):], "https://health.example/auth/magic?token=") {
		t.Errorf("link is not on the base URL: %q", r.mail.last().Text)
	}
}

func TestMagicLinkIsSingleUse(t *testing.T) {
	r := newAuthRig()
	token := r.link(t, "ada@example.com")

	cookie, err := r.auth.FinishMagicLink(context.Background(), token)
	if err != nil || cookie == "" {
		t.Fatalf("first use: %v", err)
	}

	if _, err := r.auth.FinishMagicLink(context.Background(), token); !errors.Is(err, ErrLinkInvalid) {
		t.Fatalf("second use: got %v, want ErrLinkInvalid", err)
	}

	if len(r.repo.sessions) != 1 {
		t.Fatalf("%d sessions after a replay, want 1", len(r.repo.sessions))
	}
}

func TestMagicLinkExpires(t *testing.T) {
	r := newAuthRig()
	token := r.link(t, "ada@example.com")

	r.clk.add(15*time.Minute + time.Second)

	if _, err := r.auth.FinishMagicLink(context.Background(), token); !errors.Is(err, ErrLinkInvalid) {
		t.Fatalf("expired link: got %v, want ErrLinkInvalid", err)
	}

	// Just inside the window it still works.
	r2 := newAuthRig()
	token = r2.link(t, "ada@example.com")
	r2.clk.add(15*time.Minute - time.Second)

	if _, err := r2.auth.FinishMagicLink(context.Background(), token); err != nil {
		t.Fatalf("link at 14:59: %v", err)
	}
}

func TestMagicLinkRejectsUnknownAndEmptyTokens(t *testing.T) {
	r := newAuthRig()

	for _, token := range []string{"", "nope", strings.Repeat("a", 64)} {
		if _, err := r.auth.FinishMagicLink(context.Background(), token); !errors.Is(err, ErrLinkInvalid) {
			t.Errorf("token %q: got %v", token, err)
		}
	}

	if len(r.repo.sessions) != 0 || len(r.repo.users) != 0 {
		t.Fatal("a bad token created something")
	}
}

func TestMagicLinkRateLimits(t *testing.T) {
	ctx := context.Background()

	// Per email: 3 per window, from any address.
	r := newAuthRig()
	for i := 0; i < 3; i++ {
		if err := r.auth.RequestMagicLink(ctx, "ada@example.com", "198.51.100."+string(rune('1'+i))); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}

	if err := r.auth.RequestMagicLink(ctx, "ada@example.com", "198.51.100.77"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("4th request for one email: got %v, want ErrTooMany", err)
	}

	if r.mail.count() != 3 {
		t.Fatalf("%d emails sent, want 3", r.mail.count())
	}

	// Per IP: 10 per window, across emails.
	r = newAuthRig()
	for i := 0; i < 10; i++ {
		if err := r.auth.RequestMagicLink(ctx, string(rune('a'+i))+"@example.com", "203.0.113.5"); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}

	if err := r.auth.RequestMagicLink(ctx, "z@example.com", "203.0.113.5"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("11th request from one IP: got %v, want ErrTooMany", err)
	}

	// The window passes and the limit lifts.
	r.clk.add(16 * time.Minute)

	if err := r.auth.RequestMagicLink(ctx, "z@example.com", "203.0.113.5"); err != nil {
		t.Fatalf("after the window: %v", err)
	}
}

func TestBadEmailIsRefused(t *testing.T) {
	r := newAuthRig()

	for _, e := range []string{"", "nope", "a@b", "Ada <ada@example.com>", "a@example.com\nBcc: x@y.z", "a b@example.com", "a@example.com,b@example.com"} {
		if err := r.auth.RequestMagicLink(context.Background(), e, "203.0.113.9"); !errors.Is(err, ErrBadEmail) {
			t.Errorf("%q: got %v, want ErrBadEmail", e, err)
		}
	}

	if r.mail.count() != 0 {
		t.Fatal("mail was sent to a bad address")
	}
}

func TestFirstSignInCreatesUserAndPersonalTeam(t *testing.T) {
	r := newAuthRig()
	ctx := context.Background()

	cookie, err := r.auth.FinishMagicLink(ctx, r.link(t, "ada@example.com"))
	if err != nil {
		t.Fatal(err)
	}

	s, err := r.auth.Lookup(ctx, cookie)
	if err != nil {
		t.Fatal(err)
	}

	if s.Email != "ada@example.com" || s.Role != store.RoleOwner || s.Plan != Free || !s.Owner() {
		t.Fatalf("session = %+v", s)
	}

	if len(r.repo.users) != 1 || len(r.repo.teams) != 1 {
		t.Fatalf("%d users, %d teams; want 1 and 1", len(r.repo.users), len(r.repo.teams))
	}

	// A second sign-in reuses both.
	cookie2, err := r.auth.FinishMagicLink(ctx, r.link(t, "ada@example.com"))
	if err != nil {
		t.Fatal(err)
	}

	s2, _ := r.auth.Lookup(ctx, cookie2)
	if len(r.repo.users) != 1 || len(r.repo.teams) != 1 || s2.TeamID != s.TeamID {
		t.Fatalf("second sign-in created rows: %d users, %d teams", len(r.repo.users), len(r.repo.teams))
	}
}

func TestSessionStoresHashAndExpires(t *testing.T) {
	r := newAuthRig()
	ctx := context.Background()

	cookie, _ := r.auth.FinishMagicLink(ctx, r.link(t, "ada@example.com"))
	if len(cookie) != 64 {
		t.Fatalf("session token is %d characters, want 64 hex (32 bytes)", len(cookie))
	}

	if _, raw := r.repo.sessions[cookie]; raw {
		t.Fatal("the raw session token is stored")
	}

	row, ok := r.repo.sessions[HashToken(cookie)]
	if !ok {
		t.Fatal("the session is not stored under SHA-256(token)")
	}

	if got := row.ExpiresAt.Sub(r.clk.now()); got != 30*24*time.Hour {
		t.Errorf("session lasts %v, want 30 days", got)
	}

	if len(row.CSRF) != 64 || row.CSRF == cookie {
		t.Errorf("CSRF token %q should be its own 32 random bytes", row.CSRF)
	}

	r.clk.add(30*24*time.Hour - time.Minute)

	if _, err := r.auth.Lookup(ctx, cookie); err != nil {
		t.Fatalf("session on day 30 minus a minute: %v", err)
	}

	r.clk.add(2 * time.Minute)

	if _, err := r.auth.Lookup(ctx, cookie); !errors.Is(err, ErrNoSession) {
		t.Fatalf("expired session: got %v, want ErrNoSession", err)
	}
}

func TestLookupRejectsForgedCookies(t *testing.T) {
	r := newAuthRig()
	ctx := context.Background()

	cookie, _ := r.auth.FinishMagicLink(ctx, r.link(t, "ada@example.com"))

	// The stored ID is the hash; presenting the hash itself must not work.
	for _, forged := range []string{"", "x", HashToken(cookie), cookie + "0"} {
		if _, err := r.auth.Lookup(ctx, forged); !errors.Is(err, ErrNoSession) {
			t.Errorf("cookie %q: got %v, want ErrNoSession", forged, err)
		}
	}
}

func TestSignOutDeletesTheSession(t *testing.T) {
	r := newAuthRig()
	ctx := context.Background()

	cookie, _ := r.auth.FinishMagicLink(ctx, r.link(t, "ada@example.com"))
	s, _ := r.auth.Lookup(ctx, cookie)

	if err := r.auth.SignOut(ctx, s); err != nil {
		t.Fatal(err)
	}

	if len(r.repo.sessions) != 0 {
		t.Fatal("the session row survived sign-out")
	}

	if _, err := r.auth.Lookup(ctx, cookie); !errors.Is(err, ErrNoSession) {
		t.Fatalf("cookie still works after sign-out: %v", err)
	}
}

func TestCSRFCheck(t *testing.T) {
	s := &Session{CSRF: strings.Repeat("a", 64)}

	if !s.CheckCSRF(strings.Repeat("a", 64)) {
		t.Error("the right token was refused")
	}

	for _, bad := range []string{"", strings.Repeat("a", 63), strings.Repeat("b", 64), strings.Repeat("a", 65)} {
		if s.CheckCSRF(bad) {
			t.Errorf("token %q was accepted", bad)
		}
	}

	if (&Session{}).CheckCSRF("") {
		t.Error("an empty token matched a session with no token")
	}

	var none *Session
	if none.CheckCSRF("x") {
		t.Error("a nil session passed the check")
	}
}

// A member removed from a team loses the session with the seat.
func TestSessionEndsWithMembership(t *testing.T) {
	r := newAuthRig()
	ctx := context.Background()

	cookie, _ := r.auth.FinishMagicLink(ctx, r.link(t, "ada@example.com"))
	r.repo.members = nil

	if _, err := r.auth.Lookup(ctx, cookie); !errors.Is(err, ErrNoSession) {
		t.Fatalf("got %v, want ErrNoSession", err)
	}
}

// ---- Google ----

func idToken(claims map[string]any) string {
	body, _ := json.Marshal(claims)

	return "e30." + base64.RawURLEncoding.EncodeToString(body) + ".sig"
}

func googleRig(t *testing.T, claims map[string]any) (*authRig, *url.Values) {
	t.Helper()

	r := newAuthRig()
	seen := &url.Values{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_ = req.ParseForm()
		*seen = req.PostForm

		_ = json.NewEncoder(w).Encode(map[string]string{"id_token": idToken(claims)})
	}))
	t.Cleanup(srv.Close)

	r.auth = NewAuth(r.repo, r.mail, "https://health.example", "client-1", "secret-1", r.clk.now, nil)
	r.auth.googleTokenURL = srv.URL

	return r, seen
}

func goodClaims(r *clock) map[string]any {
	return map[string]any{
		"iss": "https://accounts.google.com", "aud": "client-1", "sub": "g-123", "email": "Ada@Example.com",
		"email_verified": true, "name": "Ada", "exp": r.now().Add(time.Hour).Unix(),
	}
}

func TestGoogleDisabledWithoutCredentials(t *testing.T) {
	if newAuthRig().auth.GoogleEnabled() {
		t.Fatal("Google sign-in is on with no client ID")
	}

	half := NewAuth(newFakeRepo(), &fakeMailer{}, "https://x", "id-only", "", time.Now, nil)
	if half.GoogleEnabled() {
		t.Fatal("Google sign-in is on with no client secret")
	}
}

func TestGoogleFlow(t *testing.T) {
	clk := newClock()
	r, seen := googleRig(t, goodClaims(clk))

	to, cookie := r.auth.GoogleStart()

	u, err := url.Parse(to)
	if err != nil {
		t.Fatal(err)
	}

	q := u.Query()
	state, verifier, _ := strings.Cut(cookie, ".")

	if q.Get("state") != state || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "client-1" ||
		q.Get("redirect_uri") != "https://health.example/auth/google/callback" || q.Get("response_type") != "code" {
		t.Fatalf("authorization URL: %s", to)
	}

	if strings.Contains(to, verifier) {
		t.Fatal("the PKCE verifier is in the authorization URL")
	}

	session, err := r.auth.GoogleFinish(context.Background(), "code-1", state, cookie)
	if err != nil {
		t.Fatal(err)
	}

	if seen.Get("code_verifier") != verifier || seen.Get("code") != "code-1" || seen.Get("client_secret") != "secret-1" {
		t.Fatalf("token request: %v", *seen)
	}

	s, err := r.auth.Lookup(context.Background(), session)
	if err != nil || s.Email != "ada@example.com" {
		t.Fatalf("session = %+v, %v", s, err)
	}

	if u := r.repo.users[s.UserID]; u.GoogleSub != "g-123" {
		t.Fatalf("google_sub not stored: %+v", u)
	}
}

func TestGoogleLinksExistingAccountByEmail(t *testing.T) {
	clk := newClock()
	r, _ := googleRig(t, goodClaims(clk))
	ctx := context.Background()

	if _, err := r.auth.FinishMagicLink(ctx, r.link(t, "ada@example.com")); err != nil {
		t.Fatal(err)
	}

	_, cookie := r.auth.GoogleStart()
	state, _, _ := strings.Cut(cookie, ".")

	if _, err := r.auth.GoogleFinish(ctx, "c", state, cookie); err != nil {
		t.Fatal(err)
	}

	if len(r.repo.users) != 1 || len(r.repo.teams) != 1 {
		t.Fatalf("Google sign-in made a second account: %d users, %d teams", len(r.repo.users), len(r.repo.teams))
	}
}

func TestGoogleRefusals(t *testing.T) {
	clk := newClock()

	t.Run("state mismatch", func(t *testing.T) {
		r, seen := googleRig(t, goodClaims(clk))
		_, cookie := r.auth.GoogleStart()

		for _, state := range []string{"", "wrong", "0000"} {
			if _, err := r.auth.GoogleFinish(context.Background(), "c", state, cookie); !errors.Is(err, ErrGoogle) {
				t.Errorf("state %q: %v", state, err)
			}
		}

		// No cookie at all: a callback that did not start in this browser.
		if _, err := r.auth.GoogleFinish(context.Background(), "c", "s", ""); !errors.Is(err, ErrGoogle) {
			t.Errorf("no cookie: %v", err)
		}

		if len(*seen) != 0 {
			t.Fatal("the code was sent to Google despite a bad state")
		}
	})

	bad := map[string]func(map[string]any){
		"wrong audience":   func(c map[string]any) { c["aud"] = "someone-else" },
		"wrong issuer":     func(c map[string]any) { c["iss"] = "https://evil.example" },
		"unverified email": func(c map[string]any) { c["email_verified"] = false },
		"expired":          func(c map[string]any) { c["exp"] = clk.now().Add(-time.Minute).Unix() },
		"no subject":       func(c map[string]any) { c["sub"] = "" },
		"no email":         func(c map[string]any) { c["email"] = "" },
	}

	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			claims := goodClaims(clk)
			mutate(claims)

			r, _ := googleRig(t, claims)
			_, cookie := r.auth.GoogleStart()
			state, _, _ := strings.Cut(cookie, ".")

			if _, err := r.auth.GoogleFinish(context.Background(), "c", state, cookie); !errors.Is(err, ErrGoogle) {
				t.Fatalf("got %v, want ErrGoogle", err)
			}

			if len(r.repo.sessions) != 0 || len(r.repo.users) != 0 {
				t.Fatal("a refused token created a session or a user")
			}
		})
	}
}

// brokenAuth fails the call named in fail.
type brokenAuth struct {
	AuthRepo
	fail string
}

func (b brokenAuth) broken(name string) error {
	if b.fail == name {
		return errDown
	}

	return nil
}

func (b brokenAuth) UserByEmail(ctx context.Context, email string) (store.User, bool, error) {
	if err := b.broken("UserByEmail"); err != nil {
		return store.User{}, false, err
	}

	return b.AuthRepo.UserByEmail(ctx, email)
}

func (b brokenAuth) UserByGoogleSub(ctx context.Context, sub string) (store.User, bool, error) {
	if err := b.broken("UserByGoogleSub"); err != nil {
		return store.User{}, false, err
	}

	return b.AuthRepo.UserByGoogleSub(ctx, sub)
}

func (b brokenAuth) CreateUser(ctx context.Context, email, name, sub string, now time.Time) (uint64, error) {
	if err := b.broken("CreateUser"); err != nil {
		return 0, err
	}

	return b.AuthRepo.CreateUser(ctx, email, name, sub, now)
}

func (b brokenAuth) LinkGoogle(ctx context.Context, userID uint64, sub, name string) error {
	if err := b.broken("LinkGoogle"); err != nil {
		return err
	}

	return b.AuthRepo.LinkGoogle(ctx, userID, sub, name)
}

func (b brokenAuth) TouchLogin(ctx context.Context, userID uint64, now time.Time) error {
	if err := b.broken("TouchLogin"); err != nil {
		return err
	}

	return b.AuthRepo.TouchLogin(ctx, userID, now)
}

func (b brokenAuth) CreateTeam(ctx context.Context, name string, ownerID uint64, now time.Time) (uint64, error) {
	if err := b.broken("CreateTeam"); err != nil {
		return 0, err
	}

	return b.AuthRepo.CreateTeam(ctx, name, ownerID, now)
}

func (b brokenAuth) Memberships(ctx context.Context, userID uint64) ([]store.Membership, error) {
	if err := b.broken("Memberships"); err != nil {
		return nil, err
	}

	return b.AuthRepo.Memberships(ctx, userID)
}

func (b brokenAuth) SwitchSessionTeam(ctx context.Context, id string, teamID uint64, csrf string, now time.Time) (bool, error) {
	if err := b.broken("SwitchSessionTeam"); err != nil {
		return false, err
	}

	return b.AuthRepo.SwitchSessionTeam(ctx, id, teamID, csrf, now)
}

func (b brokenAuth) CreateSession(ctx context.Context, id string, userID, teamID uint64, csrf string, now, expires time.Time) error {
	if err := b.broken("CreateSession"); err != nil {
		return err
	}

	return b.AuthRepo.CreateSession(ctx, id, userID, teamID, csrf, now, expires)
}

func (b brokenAuth) SessionByID(ctx context.Context, id string, now time.Time) (store.SessionRow, bool, error) {
	if err := b.broken("SessionByID"); err != nil {
		return store.SessionRow{}, false, err
	}

	return b.AuthRepo.SessionByID(ctx, id, now)
}

func (b brokenAuth) CreateMagicLink(ctx context.Context, hash, email string, now, expires time.Time) error {
	if err := b.broken("CreateMagicLink"); err != nil {
		return err
	}

	return b.AuthRepo.CreateMagicLink(ctx, hash, email, now, expires)
}

func (b brokenAuth) ConsumeMagicLink(ctx context.Context, hash string, now time.Time) (string, bool, error) {
	if err := b.broken("ConsumeMagicLink"); err != nil {
		return "", false, err
	}

	return b.AuthRepo.ConsumeMagicLink(ctx, hash, now)
}

// A storage failure anywhere in sign-in is an error, never a session.
func TestSignInPassesStorageErrorsOn(t *testing.T) {
	ctx := context.Background()

	for _, fail := range []string{"ConsumeMagicLink", "UserByEmail", "CreateUser", "Memberships", "CreateTeam", "TouchLogin", "CreateSession"} {
		r := newAuthRig()
		token := r.link(t, "ada@example.com")

		broken := NewAuth(brokenAuth{r.repo, fail}, r.mail, "https://health.example", "", "", r.clk.now, nil)

		cookie, err := broken.FinishMagicLink(ctx, token)
		if !errors.Is(err, errDown) || cookie != "" || len(r.repo.sessions) != 0 {
			t.Errorf("%s fails: cookie %q, err %v, %d sessions", fail, cookie, err, len(r.repo.sessions))
		}
	}

	r := newAuthRig()
	broken := NewAuth(brokenAuth{r.repo, "CreateMagicLink"}, r.mail, "https://health.example", "", "", r.clk.now, nil)

	if err := broken.RequestMagicLink(ctx, "ada@example.com", "203.0.113.9"); !errors.Is(err, errDown) || r.mail.count() != 0 {
		t.Fatalf("a link that was not stored: err %v, %d emails", err, r.mail.count())
	}

	// A lookup that fails is an error, not "signed out": the caller must not
	// send a signed-in visitor to the sign-in page because the database blinked.
	cookie, err := r.auth.signIn(ctx, "ada@example.com", "", "")
	if err != nil {
		t.Fatal(err)
	}

	broken = NewAuth(brokenAuth{r.repo, "SessionByID"}, r.mail, "https://health.example", "", "", r.clk.now, nil)
	if s, err := broken.Lookup(ctx, cookie); s != nil || !errors.Is(err, errDown) || errors.Is(err, ErrNoSession) {
		t.Fatalf("Lookup = %+v, %v", s, err)
	}

	if err := r.auth.SignOut(ctx, nil); err != nil {
		t.Fatalf("signing nobody out: %v", err)
	}
}

func TestFindOrCreate(t *testing.T) {
	ctx := context.Background()

	// Two first sign-ins race: the insert loses to the unique key, and the
	// row the other one made is used.
	r := newAuthRig()

	winner, err := r.repo.CreateUser(ctx, "ada@example.com", "", "", r.clk.now())
	if err != nil {
		t.Fatal(err)
	}

	loser := NewAuth(&racedRepo{fakeRepo: r.repo}, r.mail, "https://health.example", "", "", r.clk.now, nil)

	u, err := loser.findOrCreate(ctx, "ada@example.com", "", "", r.clk.now())
	if err != nil || u.ID != winner || len(r.repo.users) != 1 {
		t.Fatalf("the losing sign-in got %+v, %v (%d users)", u, err, len(r.repo.users))
	}

	// Google's subject identifies the account even after the address changed
	// there, and no second account is made.
	g, _ := googleRig(t, goodClaims(newClock()))

	first, err := g.auth.signIn(ctx, "ada@example.com", "Ada", "g-123")
	if err != nil {
		t.Fatal(err)
	}

	second, err := g.auth.signIn(ctx, "ada@new.example", "Ada", "g-123")
	if err != nil {
		t.Fatal(err)
	}

	a, _ := g.auth.Lookup(ctx, first)
	b, _ := g.auth.Lookup(ctx, second)

	if a.UserID != b.UserID || b.Email != "ada@example.com" || len(g.repo.users) != 1 || len(g.repo.teams) != 1 {
		t.Fatalf("same subject, new address: %+v then %+v (%d users)", a, b, len(g.repo.users))
	}

	for _, fail := range []string{"UserByGoogleSub", "LinkGoogle"} {
		g, _ := googleRig(t, goodClaims(newClock()))
		_ = g.link(t, "bob@example.com")

		if _, err := g.auth.signIn(ctx, "bob@example.com", "", ""); err != nil {
			t.Fatal(err)
		}

		broken := NewAuth(brokenAuth{g.repo, fail}, g.mail, "https://health.example", "client-1", "secret-1", g.clk.now, nil)
		if _, err := broken.signIn(ctx, "bob@example.com", "Bob", "g-bob"); !errors.Is(err, errDown) {
			t.Errorf("%s fails: %v", fail, err)
		}
	}

	if got := teamName(store.User{Email: "ada@example.com"}); got != "ada's team" {
		t.Errorf("team name from an address = %q", got)
	}

	if got := teamName(store.User{Email: "ada@example.com", Name: "Ada L"}); got != "Ada L's team" {
		t.Errorf("team name from a name = %q", got)
	}
}

// racedRepo finds nobody on the first lookup, as the loser of a race does.
type racedRepo struct {
	*fakeRepo
	looked bool
}

func (r *racedRepo) UserByEmail(ctx context.Context, email string) (store.User, bool, error) {
	if !r.looked {
		r.looked = true

		return store.User{}, false, nil
	}

	return r.fakeRepo.UserByEmail(ctx, email)
}

func TestGoogleTokenEndpointFailures(t *testing.T) {
	ctx := context.Background()

	answers := map[string]func(w http.ResponseWriter){
		"refused": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
		},
		"not JSON":      func(w http.ResponseWriter) { _, _ = io.WriteString(w, `<html>`) },
		"no id token":   func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"access_token":"ya29"}`) },
		"two parts":     func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"id_token":"a.b"}`) },
		"not base64":    func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"id_token":"a.!!!.c"}`) },
		"claims no obj": func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"id_token":"a.WzFd.c"}`) },
	}

	for name, answer := range answers {
		r := newAuthRig()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w) }))

		r.auth = NewAuth(r.repo, r.mail, "https://health.example", "client-1", "secret-1", r.clk.now, nil)
		r.auth.googleTokenURL = srv.URL

		_, cookie := r.auth.GoogleStart()
		state, _, _ := strings.Cut(cookie, ".")

		if _, err := r.auth.GoogleFinish(ctx, "c", state, cookie); !errors.Is(err, ErrGoogle) || len(r.repo.users) != 0 {
			t.Errorf("%s: %v, %d users", name, err, len(r.repo.users))
		}

		srv.Close()

		// Google unreachable, or the visitor gone: an error, and nobody signed in.
		if _, err := r.auth.GoogleFinish(ctx, "c", state, cookie); err == nil || len(r.repo.sessions) != 0 {
			t.Errorf("%s: an unreachable token endpoint signed someone in: %v", name, err)
		}
	}

	// Older responses send email_verified as the string "true".
	claims := goodClaims(newClock())
	claims["email_verified"] = "true"

	r, _ := googleRig(t, claims)
	_, cookie := r.auth.GoogleStart()
	state, _, _ := strings.Cut(cookie, ".")

	if _, err := r.auth.GoogleFinish(ctx, "c", state, cookie); err != nil {
		t.Fatalf(`email_verified "true": %v`, err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	_, cookie = r.auth.GoogleStart()
	state, _, _ = strings.Cut(cookie, ".")

	if _, err := r.auth.GoogleFinish(cancelled, "c", state, cookie); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled request = %v", err)
	}
}

// A sign-in that creates the account says so once, with how the person signed
// in; linking Google to an account made by email is not a second sign-up.
func TestASignUpIsReportedOnceByMethod(t *testing.T) {
	clk := newClock()
	r, _ := googleRig(t, goodClaims(clk))
	ctx := context.Background()

	var got []string

	r.auth.signedUp = func(_ context.Context, id uint64, method string) { got = append(got, fmt.Sprintf("%d %s", id, method)) }

	_, cookie := r.auth.GoogleStart()
	state, _, _ := strings.Cut(cookie, ".")

	if _, err := r.auth.GoogleFinish(ctx, "c", state, cookie); err != nil {
		t.Fatal(err)
	}

	if _, err := r.auth.FinishMagicLink(ctx, r.link(t, "ada@example.com")); err != nil {
		t.Fatal(err)
	}

	if _, err := r.auth.FinishMagicLink(ctx, r.link(t, "bob@example.com")); err != nil {
		t.Fatal(err)
	}

	if len(got) != 2 || !strings.HasSuffix(got[0], " google") || !strings.HasSuffix(got[1], " magic_link") || got[0][:2] == got[1][:2] {
		t.Fatalf("sign-ups = %v, want one by Google and one by link", got)
	}
}
