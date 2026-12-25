package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
)

// fakeGitHub answers as GitHub does.
type fakeGitHub struct {
	id     uint64
	emails []githubEmail
	// status of the last answer, and what the exchange was given.
	status int
	form   url.Values
	asked  []string
}

func githubRig(t *testing.T) (*handlerRig, *fakeGitHub) {
	t.Helper()

	r, g := pwRig(t), &fakeGitHub{id: 42, status: http.StatusOK}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		g.asked = append(g.asked, req.Method+" "+req.URL.Path)
		if req.URL.Path != "/login/access_token" && req.Header.Get("Authorization") != "Bearer gho_key" || req.Header.Get("Accept") != "application/json" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		var out any

		switch req.URL.Path {
		case "/login/access_token":
			_ = req.ParseForm()
			g.form = req.PostForm

			// GitHub says 200 to a wrong code too.
			out = map[string]string{"error": "bad_verification_code"}
			if req.PostForm.Get("code") == "good" {
				out = map[string]string{"access_token": "gho_key", "token_type": "bearer", "scope": "user:email"}
			}
		case "/user":
			out = map[string]any{"id": g.id, "login": "ada", "name": "Ada L", "email": "public@example.com"}
		case "/user/emails":
			out = g.emails
		}

		w.WriteHeader(g.status)
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)

	r.h.Auth.SetGitHub("id", "secret")
	r.h.Auth.gh.web, r.h.Auth.gh.api = srv.URL+"/login", srv.URL
	r.h.caps.GitHub = true

	return r, g
}

// github presses the button and comes back with code.
func (b *browser) github(code, next string) (page, to string, err error) {
	b.t.Helper()

	_, away, err := b.do(b.r.h.GitHubStart, nil, url.Values{"next": {next}})
	if err != nil {
		b.t.Fatal(err)
	}

	u, _ := url.Parse(away)
	q := u.Query()

	if u.Path != "/login/authorize" || q.Get("scope") != "user:email" || q.Get("redirect_uri") != "https://health.example/auth/github/callback" || q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 {
		b.t.Errorf("the button leads to %s", away)
	}

	return b.do(b.r.h.GitHubCallback, nil, url.Values{"code": {code}, "state": {q.Get("state")}})
}

func TestGitHubOpensAnAccountAndFindsItAgain(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"second@example.com", false, true}, {"Ada@Example.com", true, true}}

	var opened []string

	was := r.h.Auth.signedUp
	r.h.Auth.signedUp = func(ctx context.Context, id uint64, method string) {
		opened = append(opened, method)
		was(ctx, id, method)
	}

	b := r.browser(t)
	if _, to, err := b.github("good", "/app/alerts"); err != nil || to != "/app/alerts" {
		t.Fatalf("GitHub leads to %q, %v", to, err)
	}

	s := b.session()
	if s == nil || s.Email != "ada@example.com" || s.Name != "Ada L" || len(opened) != 1 || opened[0] != "github" {
		t.Fatalf("signed in as %+v, opened %v", s, opened)
	}

	if g.form.Get("client_secret") != "secret" || len(g.form.Get("code_verifier")) != 64 || !r.h.Auth.IsProved(s, b.jar[provedCookie]) {
		t.Errorf("the exchange was %v", g.form)
	}

	// Another address there, later: the same account here.
	g.emails, g.asked = []githubEmail{{"new@example.com", true, true}}, nil

	again := r.browser(t)
	if _, _, err := again.github("good", ""); err != nil || again.session().UserID != s.UserID || len(r.repo.users) != 1 {
		t.Errorf("the second time: %v, %d accounts", err, len(r.repo.users))
	}

	if len(g.asked) != 2 {
		t.Errorf("GitHub was asked %v", g.asked)
	}
}

// Only the primary address counts, once confirmed; and an account that is
// there already is not opened by it.
func TestGitHubJoinsOnlyByAConfirmedAddress(t *testing.T) {
	for name, c := range map[string]struct {
		emails []githubEmail
		is     string // who is signed in, or ""
		mail   string // where a sign-in email goes, or ""
	}{
		"the main one":              {[]githubEmail{{"ada@example.com", true, true}}, "", "ada@example.com"},
		"an old one of somebody's":  {[]githubEmail{{"main@example.com", true, true}, {"ada@example.com", false, true}}, "main@example.com", ""},
		"an old one, admin's":       {[]githubEmail{{"main@example.com", true, true}, {"root@example.com", false, true}}, "main@example.com", ""},
		"the admin's, as main":      {[]githubEmail{{"root@example.com", true, true}}, "", "root@example.com"},
		"typed, not confirmed":      {[]githubEmail{{"ada@example.com", true, false}}, "", ""},
		"not confirmed, and one":    {[]githubEmail{{"ada@example.com", true, false}, {"eve@example.com", false, true}}, "", ""},
		"only GitHub's own":         {[]githubEmail{{"42+ada@users.noreply.github.com", true, true}}, "", ""},
		"GitHub's own, and another": {[]githubEmail{{"42+ada@users.noreply.github.com", true, true}, {"ada@example.com", false, true}}, "", ""},
		"none":                      {nil, "", ""},
	} {
		r, g := githubRig(t)
		r.browser(t).signUp("ada@example.com", goodOne)
		r.browser(t).signUp("root@example.com", goodOne)

		g.emails = c.emails
		users, mails := len(r.repo.users), r.mail.count()

		v := r.browser(t)
		page, _, err := v.github("good", "/app/alerts")

		switch {
		case c.mail != "":
			if err != nil || v.session() != nil || len(r.repo.github) != 0 || r.mail.count() != mails+1 || r.mail.last().To != c.mail ||
				!strings.Contains(page, `id="github-first"`) || v.jar[halfCookie] == "" {
				t.Errorf("%s: %v, signed in as %+v, %d links", name, err, v.session(), len(r.repo.github))
			}
		case c.is == "":
			if !errors.Is(err, errGitHubMail) || v.session() != nil || len(r.repo.users) != users || r.mail.count() != mails || !strings.Contains(page, `value="/app/alerts"`) {
				t.Errorf("%s: %v", name, err)
			}
		default:
			if s := v.session(); err != nil || s == nil || s.Email != c.is || len(r.repo.users) != users+1 {
				t.Errorf("%s: signed in as %+v, %v", name, s, err)
			}
		}
	}
}

// openMail presses the link of the newest sign-in email in this browser.
func (b *browser) openMail() {
	b.t.Helper()

	text := b.r.mail.last().Text
	link := text[strings.Index(text, "https://health.example/auth/magic?"):]
	u, err := url.Parse(strings.Fields(link)[0])
	if err != nil {
		b.t.Fatal(err)
	}

	if _, _, err := b.do(b.r.h.Magic, nil, u.Query()); err != nil {
		b.t.Fatal(err)
	}

	if _, _, err := b.do(b.r.h.MagicConfirm, url.Values{}, nil); err != nil {
		b.t.Fatal(err)
	}
}

// The link is made once the address is proved, in the browser that came from
// GitHub and no other.
func TestGitHubIsLinkedOnceTheAddressIsProved(t *testing.T) {
	r, g := githubRig(t)
	ada := r.browser(t)
	ada.signUp("ada@example.com", goodOne)
	g.emails = []githubEmail{{"ada@example.com", true, true}}

	// Opened elsewhere, the email signs in there and links nothing.
	v := r.browser(t)
	if _, _, err := v.github("good", ""); err != nil {
		t.Fatal(err)
	}

	other := r.browser(t)
	other.openMail()

	if other.session() == nil || len(r.repo.github) != 0 {
		t.Fatalf("opened elsewhere: %d links", len(r.repo.github))
	}

	// A later email asked for in the same browser is not GitHub's.
	r.clk.add(25 * time.Hour)

	if _, _, err := v.github("good", ""); err != nil {
		t.Fatal(err)
	}

	if _, _, err := v.do(r.h.SigninPost, url.Values{"email": {"ada@example.com"}}, nil); err != nil {
		t.Fatal(err)
	}

	v.openMail()

	if v.session() == nil || len(r.repo.github) != 0 {
		t.Fatalf("another email links it: %d links", len(r.repo.github))
	}

	// A day on, more emails may be sent.
	r.clk.add(25 * time.Hour)

	w := r.browser(t)
	if _, _, err := w.github("good", ""); err != nil {
		t.Fatal(err)
	}

	mails := r.mail.count()
	w.openMail()

	if len(r.repo.github) != 1 || w.session() == nil || r.mail.count() != mails+1 || !strings.Contains(r.mail.last().Text, githubManage) {
		t.Fatalf("proved in the same browser: %d links, %+v", len(r.repo.github), r.mail.last())
	}

	again := r.browser(t)
	if _, _, err := again.github("good", ""); err != nil || again.session() == nil || again.session().Email != "ada@example.com" {
		t.Errorf("linked, it signs in as %+v, %v", again.session(), err)
	}

	// An address that changed at GitHub changes nothing for a linked one.
	g.emails = []githubEmail{{"root@example.com", true, true}}

	later := r.browser(t)
	if _, _, err := later.github("good", ""); err != nil || later.session().Email != "ada@example.com" {
		t.Errorf("after a change at GitHub: %+v, %v", later.session(), err)
	}
}

func TestAnAnswerThatIsNotGitHubsToThisBrowser(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"ada@example.com", true, true}}

	for name, q := range map[string]url.Values{
		"no cookie":      {"code": {"good"}, "state": {"x"}},
		"another state":  {"code": {"good"}, "state": {"x"}},
		"they said no":   {"error": {"access_denied"}},
		"Google's state": {"code": {"good"}, "state": {"s"}},
	} {
		b := r.browser(t)

		switch name {
		case "another state":
			_, _, _ = b.do(r.h.GitHubStart, nil, nil)
		case "Google's state":
			b.jar[oauthCookie] = "s.v"
		}

		if _, _, err := b.do(r.h.GitHubCallback, nil, q); !errors.Is(err, ErrGitHub) || b.jar[SessionCookie] != "" {
			t.Errorf("%s: %v", name, err)
		}
	}

	if len(g.asked) != 0 {
		t.Errorf("GitHub was asked %v", g.asked)
	}

	if _, _, err := r.browser(t).github("bad", ""); !errors.Is(err, ErrGitHub) {
		t.Errorf("a wrong code: %v", err)
	}

	g.status = http.StatusBadGateway
	if _, _, err := r.browser(t).github("good", ""); !errors.Is(err, ErrGitHub) || len(r.repo.users) != 0 {
		t.Errorf("GitHub is down: %v", err)
	}
}

// Without the two settings there is no button and no way there.
func TestGitHubIsOffUntilItIsSet(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)

	if page, _, _ := b.do(r.h.SigninPage, nil, nil); strings.Contains(page, "GitHub") {
		t.Error("the sign-in page speaks of GitHub")
	}

	for name, h := range map[string]gofr.Handler{"start": r.h.GitHubStart, "callback": r.h.GitHubCallback} {
		if _, _, err := b.do(h, nil, nil); statusOf(err) != http.StatusNotFound {
			t.Errorf("%s: %v", name, err)
		}
	}

	r.h.Auth.SetGitHub("id", "secret")

	page, _, _ := b.do(r.h.SignupPage, nil, url.Values{"next": {"/app/alerts"}})
	if !strings.Contains(page, `href="/auth/github?next=%2fapp%2falerts"`) || strings.Contains(page, "with Google") || strings.Count(page, `class="or"`) != 1 {
		t.Error("the button is not there, alone")
	}

	if d := (Deps{GitHubClientID: "id"}).Capabilities(); d.GitHub || d.SignIn {
		t.Error("half of the settings turn it on")
	}

	if d := (Deps{GitHubClientID: "id", GitHubClientSecret: "s"}).Capabilities(); !d.GitHub || !d.SignIn {
		t.Error("both settings do not")
	}
}

func TestWaysIn(t *testing.T) {
	h := &Handlers{}
	if got := h.waysIn(false); got != "" {
		t.Errorf("none = %q", got)
	}

	h.caps = Capabilities{Mail: true}
	if got := h.waysIn(false); got != "Email link" {
		t.Errorf("mail = %q", got)
	}

	h.caps = Capabilities{Mail: true, Google: true, GitHub: true}
	if got := h.waysIn(true); got != "Password, email link, Google or GitHub" {
		t.Errorf("all = %q", got)
	}

}

// linkFromSettings presses "Link GitHub" on its page and comes back from
// GitHub. to is where it led.
func (b *browser) linkFromSettings() (to string) {
	b.t.Helper()

	page, to, err := b.do(b.r.h.GitHubLink, url.Values{"csrf": {b.session().CSRF}}, nil)
	if err != nil {
		b.t.Fatal(err)
	}

	if !strings.Contains(page, "Go on to GitHub to link it") {
		return to
	}

	state, _, _ := strings.Cut(b.jar[githubCookie], ".")

	_, to, err = b.do(b.r.h.GitHubCallback, nil, url.Values{"code": {"good"}, "state": {state}})
	if err != nil {
		b.t.Fatal(err)
	}

	return to
}

// A GitHub account that joins an account of somebody's is no secret, and no
// way in for ever.
func TestGitHubCanBeSeenAndRemoved(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"ada@example.com", true, true}}

	ada, bob := r.browser(t), r.browser(t)
	ada.signUp("ada@example.com", goodOne)
	bob.signUp("bob@example.com", goodOne)

	mails := r.mail.count()

	if to := ada.linkFromSettings(); to != "/app/settings?msg=github_added" || len(r.repo.github) != 1 {
		t.Fatalf("linked from Settings: %s", to)
	}

	if m := r.mail.last(); r.mail.count() != mails+1 || m.To != "ada@example.com" || !strings.Contains(m.Text, githubManage) {
		t.Errorf("the email about it: %+v", m)
	}

	if to := bob.linkFromSettings(); to != "/app/settings?msg=github_taken" {
		t.Errorf("bob takes ada's: %s", to)
	}

	v := r.browser(t)
	if _, _, err := v.github("good", ""); err != nil || v.session() == nil || r.mail.count() != mails+1 {
		t.Fatalf("GitHub signs in: %v", err)
	}

	if page, _, _ := ada.do(r.h.PasswordPage, nil, nil); !strings.Contains(page, githubManage) {
		t.Error("the password page does not say that GitHub stays")
	}

	remove := func(b *browser) error {
		_, _, err := b.do(r.h.GitHubRemove, url.Values{"csrf": {b.session().CSRF}, "id": {"42"}}, nil)

		return err
	}

	if err := remove(bob); statusOf(err) != http.StatusNotFound || len(r.repo.github) != 1 {
		t.Errorf("bob removes ada's: %v", err)
	}

	if err := remove(ada); err != nil {
		t.Fatal(err)
	}

	if v.session() != nil || ada.session() == nil || bob.session() == nil {
		t.Error("the other sessions of the one who removed it did not end, or more did")
	}

	// Pressed again, with the same address confirmed there: the email, and no
	// link after it is proved.
	x := r.browser(t)
	page, _, err := x.github("good", "")
	if err != nil || x.session() != nil || len(r.repo.github) != 0 || strings.Contains(page, "GitHub is then linked") {
		t.Fatalf("removed and pressed again: %v, %+v", err, x.session())
	}

	x.openMail()

	if x.session() == nil || len(r.repo.github) != 0 {
		t.Errorf("removed, it is linked again by itself: %d links", len(r.repo.github))
	}

	// Asked for in Settings, it is linked again.
	if to := x.linkFromSettings(); to != "/app/settings?msg=github_added" || len(r.repo.github) != 1 {
		t.Errorf("linked again: %s", to)
	}
}

// The way that begins in Settings is this session's alone.
func TestGitHubLinksOnlyForTheSessionThatAsked(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"eve@example.com", true, true}}

	ada, eve := r.browser(t), r.browser(t)
	ada.signUp("ada@example.com", goodOne)
	eve.signUp("eve@example.com", goodOne)

	if _, _, err := eve.do(r.h.GitHubLink, url.Values{"csrf": {eve.session().CSRF}}, nil); err != nil {
		t.Fatal(err)
	}

	// Eve's marks in ada's browser.
	ada.jar[githubCookie], ada.jar[githubLinkCookie] = eve.jar[githubCookie], eve.jar[githubLinkCookie]
	state, _, _ := strings.Cut(ada.jar[githubCookie], ".")

	if _, to, _ := ada.do(r.h.GitHubCallback, nil, url.Values{"code": {"good"}, "state": {state}}); to != "/app/settings?msg=github_failed" || len(r.repo.github) != 0 {
		t.Errorf("another session's mark links: %s", to)
	}
}

// Where a sign-in left halfway was going is not where the next one goes.
func TestAnAbandonedSignInLeavesNoDestination(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"ada@example.com", true, true}}
	b := r.browser(t)

	_, _, _ = b.do(r.h.GitHubStart, nil, url.Values{"next": {"/app/billing/checkout?plan=pro"}})

	if _, to, err := b.github("good", ""); err != nil || to != home {
		t.Errorf("leads to %q, %v", to, err)
	}
}
