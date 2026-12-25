package account

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"
)

var (
	codeIn = regexp.MustCompile(`\b[A-Z0-9]{3}-[A-Z0-9]{3}\b`)
	linkIn = regexp.MustCompile(`https://\S+`)
)

func mailCode(text string) string { return codeIn.FindString(text) }

func mailLink(text string) *url.URL {
	u, _ := url.Parse(linkIn.FindString(text))

	return u
}

const goodOne = "correct-horse-battery" // of no account anywhere

// pwRig is an open site with mail.
func pwRig(t *testing.T) *handlerRig {
	t.Helper()

	r := newHandlerRig(t, "https://health.example")
	r.h.caps = Capabilities{Mail: true, SignIn: true}

	return r
}

// browser keeps cookies between requests, as one does.
type browser struct {
	t   *testing.T
	r   *handlerRig
	jar map[string]string
	ip  string
}

var browsers atomic.Int32

func (r *handlerRig) browser(t *testing.T) *browser {
	return &browser{t, r, map[string]string{}, fmt.Sprintf("10.9.%d.7", browsers.Add(1))}
}

func (b *browser) do(h gofr.Handler, form, query url.Values) (page, to string, err error) {
	b.t.Helper()

	ex := exchange("", form)
	ex.IP = b.ip

	if query != nil {
		ex.Query = query
	}

	var jar []string
	for k, v := range b.jar {
		jar = append(jar, k+"="+v)
	}

	ex.Header.Set("Cookie", strings.Join(jar, "; "))

	out, err := b.r.req(h, ex, "")

	for _, c := range ex.ResponseCookies() {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
		} else {
			b.jar[c.Name] = c.Value
		}
	}

	switch out := out.(type) {
	case response.Redirect:
		to = out.URL
	case response.File:
		page = string(out.Content)
	}

	return page, to, err
}

func (b *browser) session() *Session {
	s, err := b.r.h.Auth.Lookup(context.Background(), b.jar[SessionCookie])
	if err != nil {
		return nil
	}

	return s
}

// signUp opens an account with a password and the code of the email.
func (b *browser) signUp(email, password string) {
	b.t.Helper()

	if _, _, err := b.do(b.r.h.SignupPost, url.Values{"email": {email}, "password": {password}}, nil); err != nil {
		b.t.Fatalf("sign up: %v", err)
	}

	if _, to, err := b.do(b.r.h.SigninCode, url.Values{"email": {email}, "code": {mailCode(b.r.mail.last().Text)}}, nil); err != nil || to != home {
		b.t.Fatalf("the code of the email leads to %q, %v", to, err)
	}
}

func (b *browser) enter(email, password string) error {
	b.t.Helper()

	_, to, err := b.do(b.r.h.PasswordSignin, url.Values{"email": {email}, "password": {password}}, nil)
	if err == nil && to != home {
		b.t.Fatalf("a password sign-in leads to %q", to)
	}

	return err
}

func TestAnAccountWithAPassword(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)

	b.signUp("ada@example.com", goodOne)

	if s := b.session(); s == nil || s.Email != "ada@example.com" {
		t.Fatal("the code did not sign in")
	}

	if n := r.mail.count(); n != 1 {
		t.Errorf("opening an account sent %d emails, want the one with the code", n)
	}

	for k, v := range r.repo.pw().hash {
		if strings.Contains(v, goodOne) || !strings.HasPrefix(v, "$argon2id$v=19$m=19456,t=2,p=1$") {
			t.Errorf("user %d has the password stored as %q", k, v)
		}
	}

	// Another browser, with the password alone; the address in any case.
	other := r.browser(t)
	if err := other.enter(" Ada@Example.com ", goodOne); err != nil || other.session() == nil {
		t.Fatalf("the password does not sign in: %v", err)
	}

	if other.jar[SessionCookie] == b.jar[SessionCookie] {
		t.Error("two sign-ins share a session")
	}

	if other.jar[provedCookie] != "" {
		t.Error("a password sign-in counts as proof of the address")
	}
}

// The whole point: a password typed for an address by somebody who cannot
// read its mail is never the password of whoever can.
func TestAPasswordTypedByAStrangerIsNeverTheOwners(t *testing.T) {
	r := pwRig(t)
	stranger, owner := r.browser(t), r.browser(t)

	if _, _, err := stranger.do(r.h.SignupPost, url.Values{"email": {"ada@example.com"}, "password": {goodOne}}, nil); err != nil {
		t.Fatal(err)
	}

	if err := stranger.enter("ada@example.com", goodOne); !errors.Is(err, ErrBadPassword) {
		t.Fatalf("a password works before the address is proved: %v", err)
	}

	// The owner opens the link of that email, in their own browser.
	link := mailLink(r.mail.last().Text)
	if _, to, err := owner.do(r.h.Magic, nil, link.Query()); err != nil || !strings.HasPrefix(to, confirmPath) {
		t.Fatalf("the link leads to %q, %v", to, err)
	}

	if _, to, err := owner.do(r.h.MagicConfirm, url.Values{}, nil); err != nil || to != home {
		t.Fatalf("confirming leads to %q, %v", to, err)
	}

	if owner.session() == nil || len(r.repo.pw().hash) != 0 {
		t.Fatal("the owner is not signed in, or has the stranger's password")
	}

	if err := stranger.enter("ada@example.com", goodOne); !errors.Is(err, ErrBadPassword) {
		t.Fatalf("the stranger's password works now: %v", err)
	}

	// The owner asks for an email of their own while the stranger's waits.
	owner2 := r.browser(t)
	if _, _, err := owner2.do(r.h.SigninPost, url.Values{"email": {"ada@example.com"}}, nil); err != nil {
		t.Fatal(err)
	}

	if _, _, err := owner2.do(r.h.SigninCode, url.Values{"code": {mailCode(r.mail.last().Text)}}, nil); err != nil {
		t.Fatal(err)
	}

	if len(r.repo.pw().hash) != 0 {
		t.Error("a code of the owner's own took the stranger's password")
	}
}

// A password waits for one address: proving another one in the same browser
// does not take it, and neither does proving it too late.
func TestAPasswordWaitsForItsOwnAddress(t *testing.T) {
	r := pwRig(t)
	b, ctx := r.browser(t), context.Background()

	if _, _, err := b.do(r.h.SignupPost, url.Values{"email": {"ada@example.com"}, "password": {goodOne}}, nil); err != nil {
		t.Fatal(err)
	}

	half := b.jar[halfCookie]

	for _, email := range []string{"eve@example.com", "bob@example.com"} {
		if _, err := r.h.Auth.signInProved(ctx, email, half); err != nil {
			t.Fatal(err)
		}
	}

	if len(r.repo.pw().hash) != 0 {
		t.Fatal("another address took the password")
	}

	r.clk.add(MagicLinkTTL + time.Second)

	if _, err := r.h.Auth.signInProved(ctx, "ada@example.com", half); err != nil || len(r.repo.pw().hash) != 0 {
		t.Errorf("a password older than its link was taken (%v)", err)
	}
}

// One answer for an address with no account, one with no password and one
// with another password, at the sign-in; and one at sign-up and reset.
func TestTheAnswersDoNotSayWhoHasAnAccount(t *testing.T) {
	r := pwRig(t)
	r.browser(t).signUp("ada@example.com", goodOne)
	r.signIn("bob@example.com") // by email, with no password

	at := func(email string) (page, body string) {
		b := r.browser(t)

		page, _, err := b.do(r.h.PasswordSignin, url.Values{"email": {email}, "password": {"something-else-9"}}, nil)
		if statusOf(err) != http.StatusBadRequest || b.jar[SessionCookie] != "" {
			t.Fatalf("%s: %v", email, err)
		}

		sent, _, err := b.do(r.h.SignupPost, url.Values{"email": {email}, "password": {goodOne}}, nil)
		if err != nil {
			t.Fatal(err)
		}

		return strings.ReplaceAll(page, email, "X"), strings.ReplaceAll(sent, email, "X")
	}

	p1, s1 := at("ada@example.com")

	for _, email := range []string{"bob@example.com", "nobody@example.com"} {
		if p, s := at(email); p != p1 || s != s1 {
			t.Errorf("%s is answered otherwise than an address with a password", email)
		}
	}
}

// Whoever forgot it signs in by email and chooses a new one without the old:
// everybody else is signed out, the old one is dead, and the address hears.
func TestAForgottenPassword(t *testing.T) {
	r := pwRig(t)
	thief, b := r.browser(t), r.browser(t)

	b.signUp("ada@example.com", goodOne)

	if err := thief.enter("ada@example.com", goodOne); err != nil {
		t.Fatal(err)
	}

	forgetful := r.browser(t)

	page, _, err := forgetful.do(r.h.ForgotPage, nil, url.Values{"next": {"/app/alerts"}})
	if err != nil || !strings.Contains(page, `name="next" value="/app/password?next=%2Fapp%2Falerts"`) {
		t.Fatalf("the page of a forgotten password: %v\n%s", err, page)
	}

	next := passwordNext("/app/alerts")

	if _, _, err = forgetful.do(r.h.SigninPost, url.Values{"email": {"ada@example.com"}, "next": {next}, "forgot": {"1"}}, nil); err != nil {
		t.Fatal(err)
	}

	_, to, err := forgetful.do(r.h.SigninCode, url.Values{"code": {mailCode(r.mail.last().Text)}, "next": {next}}, nil)
	if err != nil || to != next {
		t.Fatalf("the code leads to %q, %v", to, err)
	}

	page, _, err = forgetful.do(r.h.PasswordPage, nil, url.Values{"next": {"/app/alerts"}})
	if err != nil || strings.Contains(page, `name="current"`) || !strings.Contains(page, `name="password"`) {
		t.Fatalf("a proved address is asked for the old password: %v", err)
	}

	mails := r.mail.count()

	_, to, err = forgetful.do(r.h.PasswordPost, url.Values{"csrf": {forgetful.session().CSRF}, "password": {"seven-green-otters"}, "next": {"/app/alerts"}}, nil)
	if err != nil || to != "/app/alerts" {
		t.Fatalf("setting it leads to %q, %v", to, err)
	}

	if thief.session() != nil || b.session() != nil || forgetful.session() == nil {
		t.Error("a new password did not sign out exactly the others")
	}

	if m := r.mail.last(); r.mail.count() != mails+1 || m.To != "ada@example.com" || !strings.Contains(m.Subject, "password was set") || strings.Contains(m.Text+m.HTML, "otters") {
		t.Errorf("the address did not hear of it as it should: %+v", m)
	}

	if err := thief.enter("ada@example.com", goodOne); !errors.Is(err, ErrBadPassword) {
		t.Errorf("the old password still works: %v", err)
	}

	if err := b.enter("ada@example.com", "seven-green-otters"); err != nil {
		t.Errorf("the new password does not work: %v", err)
	}

	// The proof is spent: a second change wants the password.
	if _, _, err = forgetful.do(r.h.PasswordPost, url.Values{"csrf": {forgetful.session().CSRF}, "password": {"another-good-one-1"}}, nil); err == nil {
		t.Error("the proof of the address worked twice")
	}
}

// A session alone, taken from somebody's browser, sets no password.
func TestASessionAloneSetsNoPassword(t *testing.T) {
	r := pwRig(t)
	cookie, s := r.signIn("bob@example.com")

	b := r.browser(t)
	b.jar[SessionCookie] = cookie

	page, _, err := b.do(r.h.PasswordPage, nil, nil)
	if err != nil || strings.Contains(page, `name="password"`) || !strings.Contains(page, `action="/app/password/mail"`) {
		t.Errorf("a session with no proof is offered a password: %v", err)
	}

	if _, _, err = b.do(r.h.PasswordPost, url.Values{"csrf": {s.CSRF}, "password": {goodOne}}, nil); statusOf(err) != http.StatusForbidden || len(r.repo.pw().hash) != 0 {
		t.Errorf("a session with no proof set a password: %v", err)
	}

	// The proof belongs to one session, and ends.
	other, s2 := r.signIn("bob@example.com")
	mark := r.h.Auth.Proved(other)

	if r.h.Auth.IsProved(s, mark) || !r.h.Auth.IsProved(s2, mark) || r.h.Auth.IsProved(s2, mark+"0") || r.h.Auth.IsProved(s2, "") {
		t.Error("the proof is not that session's own")
	}

	r.clk.add(provedTTL + time.Second)

	if r.h.Auth.IsProved(s2, mark) {
		t.Error("the proof does not end")
	}

	// With the wrong CSRF token nothing happens either.
	if _, _, err = b.do(r.h.PasswordPost, url.Values{"csrf": {"x"}, "password": {goodOne}}, nil); err == nil {
		t.Error("a password was set without the form's token")
	}
}

func TestChangingAPasswordTakesTheOneNow(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)
	b.signUp("ada@example.com", goodOne)
	delete(b.jar, provedCookie)

	set := func(now, to string) error {
		_, _, err := b.do(r.h.PasswordPost, url.Values{"csrf": {b.session().CSRF}, "current": {now}, "password": {to}}, nil)

		return err
	}

	if err := set("not-the-one-it-is", "seven-green-otters"); statusOf(err) != http.StatusBadRequest {
		t.Errorf("a wrong password changed it: %v", err)
	}

	if err := set(goodOne, "short"); statusOf(err) != http.StatusBadRequest {
		t.Errorf("a short one was taken: %v", err)
	}

	if err := set(goodOne, "seven-green-otters"); err != nil {
		t.Errorf("the right one did not change it: %v", err)
	}
}

// Guessing ends; and guesses from everywhere at one address keep neither the
// owner's own browser out, nor anybody who comes in by email.
func TestGuessesEndAndKeepNobodyOut(t *testing.T) {
	r := pwRig(t)
	owner := r.browser(t)
	owner.signUp("ada@example.com", goodOne)

	ctx := context.Background()
	guess := func(ip string) error {
		_, err := r.h.Auth.PasswordSignIn(ctx, "ada@example.com", "a-wrong-guess-1", ip, "")

		return err
	}

	n := 0
	for ; n < 2*pwTries && !errors.Is(guess("10.1.0.1"), errManyTries); n++ {
	}

	if n != pwTries {
		t.Errorf("one connection got %d guesses at one address, want %d", n, pwTries)
	}

	for i := range 10 {
		for range pwTries {
			_ = guess(fmt.Sprintf("10.2.0.%d", i))
		}
	}

	if err := guess("10.3.0.1"); !errors.Is(err, errManyTries) {
		t.Errorf("a new connection still guesses at the address: %v", err)
	}

	if _, err := r.h.Auth.PasswordSignIn(ctx, "ada@example.com", goodOne, "10.4.0.1", owner.jar[knownCookie]); err != nil {
		t.Errorf("the owner's own browser is kept out: %v", err)
	}

	stolen := owner.jar[knownCookie]
	if _, err := r.h.Auth.PasswordSignIn(ctx, "bob@example.com", goodOne, "10.4.0.2", stolen); errors.Is(err, errManyTries) || r.h.Auth.knows(stolen, "bob@example.com", r.clk.now()) {
		t.Errorf("the mark of one address counts for another: %v", err)
	}

	if _, _, err := r.browser(t).do(r.h.SigninPost, url.Values{"email": {"ada@example.com"}}, nil); err != nil {
		t.Errorf("the way in by email is shut: %v", err)
	}

	r.clk.add(pwWindow)

	if err := guess("10.1.0.1"); !errors.Is(err, ErrBadPassword) {
		t.Errorf("the limit does not end: %v", err)
	}
}

func TestAFormOfAnotherSiteSignsNobodyInOrUp(t *testing.T) {
	r := pwRig(t)
	r.browser(t).signUp("ada@example.com", goodOne)

	for name, h := range map[string]gofr.Handler{"sign in": r.h.PasswordSignin, "sign up": r.h.SignupPost} {
		ex := exchange("", url.Values{"email": {"ada@example.com"}, "password": {goodOne}})
		ex.Header.Set("Origin", "https://evil.example")
		ex.Header.Set("Sec-Fetch-Site", "cross-site")

		if _, err := r.req(h, ex, ""); statusOf(err) != http.StatusForbidden {
			t.Errorf("%s from another site: %v", name, err)
		}
	}
}

func TestGoodPassword(t *testing.T) {
	for _, p := range []string{
		"", "short", "ninechars", "password123", "Password123!", "P@ssw0rd2024", "qwertyuiop", "1234567890", "0987654321", "2024-12-25-10",
		"aaaaaaaaaaaa", "abababababab", "sunshine2024", "passwordpassword", "abcdefghijkl", "asdfghjkl;123", "1q2w3e4r5t6y", "christopher1!",
		"ada.lovelace1", "opensi1234", "+919876543210", "\xff\xfe\xfd\xff\xfe\xfd\xff\xfe\xfd\xff", strings.Repeat("ab3-", 65),
	} {
		if GoodPassword(p, "ada.lovelace@example.com") == nil {
			t.Errorf("%q is taken", p)
		}
	}

	for _, p := range []string{
		goodOne, "seven-green-otters", "kq4nm-kzy4x-nmtsy-379xm", "x7#Lq!92vB", "मेरा पासवर्ड लंबा है", "I like my dog Rex", strings.Repeat("ab3-kz", 40),
	} {
		if err := GoodPassword(p, "ada.lovelace@example.com"); err != nil {
			t.Errorf("%q is refused: %v", p, err)
		}
	}
}

func TestAHash(t *testing.T) {
	h, ctx := newHasher(), context.Background()

	a, err := h.hash(ctx, "caf\u00e9 au lait 12")
	if err != nil {
		t.Fatal(err)
	}

	if b, _ := h.hash(ctx, "caf\u00e9 au lait 12"); a == b {
		t.Error("two hashes of one password are the same: no salt")
	}

	// The same letters from another keyboard; more than anybody types; none.
	for p, want := range map[string]bool{"cafe\u0301 au lait 12": true, "caf\u00e9 au lait 13": false, strings.Repeat("a", 1<<20): false, "": false} {
		if ok, old, err := h.check(ctx, a, p); ok != want || old || err != nil {
			t.Errorf("check of %.20q = %v, %v, %v", p, ok, old, err)
		}
	}

	// Nobody's password, whatever is typed.
	for _, p := range []string{"", goodOne} {
		if ok, _, err := h.check(ctx, "", p); ok || err != nil {
			t.Errorf("no password matched %q (%v)", p, err)
		}
	}

	// A cheaper hash of before still works and asks to be made again.
	cheap := "$argon2id$v=19$m=8,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$"
	if _, _, err := h.check(ctx, cheap, "x"); err == nil {
		t.Error("a hash with no key was read")
	}

	for _, bad := range []string{"plain", "$2a$10$abc", "$argon2id$v=19$m=x$a$b", "$argon2i$v=19$m=19456,t=2,p=1$YQ$YQ"} {
		if ok, _, err := h.check(ctx, bad, "plain"); ok || err == nil {
			t.Errorf("%q was read as a hash", bad)
		}
	}
}

// A burst waits its turn or is sent away; it never hashes side by side.
func TestHashesRunOneAtATime(t *testing.T) {
	h := newHasher()
	h.wait = 30 * time.Millisecond

	done, err := h.take(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		away int
	)

	for range 3 * hashQueue {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, err := h.take(context.Background()); errors.Is(err, ErrBusy) {
				mu.Lock()
				away++
				mu.Unlock()
			}
		}()
	}

	wg.Wait()

	if away != 3*hashQueue {
		t.Errorf("%d of %d were sent away while one runs", away, 3*hashQueue)
	}

	done()

	if done, err = h.take(context.Background()); err != nil {
		t.Fatalf("the turn is not given back: %v", err)
	}

	done()
}

// Google signs in to the account of the address, and leaves its password.
func TestGoogleAndAPasswordAreOneAccount(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)
	b.signUp("ada@example.com", goodOne)

	token, err := r.h.Auth.signIn(context.Background(), "ada@example.com", "Ada", "sub-1")
	if err != nil {
		t.Fatal(err)
	}

	s, _ := r.h.Auth.Lookup(context.Background(), token)
	if s == nil || s.UserID != b.session().UserID {
		t.Fatal("Google opened a second account")
	}

	if err := r.browser(t).enter("ada@example.com", goodOne); err != nil {
		t.Errorf("the password is gone: %v", err)
	}
}

// Nothing says a password back: no page, no log of what was done.
func TestAPasswordIsNeverSaidBack(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)

	for name, h := range map[string]gofr.Handler{"sign in": r.h.PasswordSignin, "sign up": r.h.SignupPost} {
		page, _, err := b.do(h, url.Values{"email": {"not an address"}, "password": {"zebra-umbrella-77"}}, nil)
		if statusOf(err) != http.StatusBadRequest || strings.Contains(page, "zebra") || strings.Contains(err.Error(), "zebra") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// While an old password waits to be checked, its owner sets a new one: the
// old one signs nobody in, and changes nothing.
func TestAPasswordThatWasJustReplacedDoesNothing(t *testing.T) {
	r := pwRig(t)
	owner, thief := r.browser(t), r.browser(t)
	owner.signUp("ada@example.com", goodOne)

	if err := thief.enter("ada@example.com", goodOne); err != nil {
		t.Fatal(err)
	}

	var (
		a      = r.h.Auth
		stolen = thief.session()
		late   = make(chan error, 2)
	)

	done, err := a.pw.hasher.take(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		_, err := a.PasswordSignIn(context.Background(), "ada@example.com", goodOne, "10.5.0.1", "")
		late <- err
	}()
	go func() {
		_, err := a.ChangePassword(context.Background(), stolen, goodOne, "thieves-own-password", false)
		late <- err
	}()

	for len(a.pw.hasher.queue) != 3 {
		time.Sleep(time.Millisecond)
	}

	mine := owner.session()
	if ok, err := r.repo.SetPassword(context.Background(), mine.UserID, r.repo.pw().hash[mine.UserID], "the owner's new one", mine.id, "fresh", r.clk.now()); !ok || err != nil {
		t.Fatalf("the owner's change: %v, %v", ok, err)
	}

	done()

	for range 2 {
		if err := <-late; !errors.Is(err, ErrBadPassword) && !errors.Is(err, errChanged) {
			t.Errorf("after the change the old password answers %v", err)
		}
	}

	if got := r.repo.pw().hash[mine.UserID]; got != "the owner's new one" || len(r.repo.sessions) != 1 {
		t.Errorf("the password is %q and %d sessions are open, want the owner's alone", got, len(r.repo.sessions))
	}
}

// Wrong guesses from a session somebody else holds do not keep the owner,
// who comes by email, from setting a new password; and that one ends every
// copy of a session, of its proof and of the mark.
func TestAnOwnerWinsTheirAccountBack(t *testing.T) {
	r := pwRig(t)
	thief := r.browser(t)
	thief.signUp("ada@example.com", goodOne)

	proof := thief.jar[provedCookie]
	delete(thief.jar, provedCookie)

	for range pwTries + 1 {
		_, _, _ = thief.do(r.h.PasswordPost, url.Values{"csrf": {thief.session().CSRF}, "current": {"not-this-one-1"}, "password": {"thieves-own-password"}}, nil)
	}

	thief.jar[provedCookie] = proof
	mark := thief.jar[knownCookie]

	owner := r.browser(t)
	if _, _, err := owner.do(r.h.SigninPost, url.Values{"email": {"ada@example.com"}, "forgot": {"1"}, "next": {passwordPath}}, nil); err != nil {
		t.Fatal(err)
	}

	if _, to, err := owner.do(r.h.SigninCode, url.Values{"email": {"ada@example.com"}, "next": {passwordPath}, "code": {mailCode(r.mail.last().Text)}}, nil); err != nil || to != passwordPath {
		t.Fatalf("the code leads to %q, %v", to, err)
	}

	r.clk.add(time.Minute)

	before := owner.jar[SessionCookie]
	copied := &browser{t, r, maps.Clone(owner.jar), "10.8.0.1"}

	if _, to, err := owner.do(r.h.PasswordPost, url.Values{"csrf": {owner.session().CSRF}, "password": {"the-owners-new-one"}}, nil); err != nil || !strings.HasPrefix(to, "/app/settings") {
		t.Fatalf("the owner is refused: %q, %v", to, err)
	}

	if owner.session() == nil || owner.jar[SessionCookie] == before {
		t.Error("the owner has no new session")
	}

	if thief.session() != nil || copied.session() != nil {
		t.Error("a session from before the change still works")
	}

	copied.jar[SessionCookie] = owner.jar[SessionCookie]
	if r.h.Auth.IsProved(owner.session(), copied.jar[provedCookie]) {
		t.Error("the proof of before counts for the session of after")
	}

	at := r.repo.pw().at[owner.session().UserID]
	if r.h.Auth.knows(mark, "ada@example.com", at) || !r.h.Auth.knows(owner.jar[knownCookie], "ada@example.com", at) {
		t.Error("the marks of known browsers do not end with the password")
	}
}

// A flood from everywhere takes neither the whole queue nor the processor.
func TestAFloodLeavesRoomForKnownBrowsers(t *testing.T) {
	r := pwRig(t)
	owner := r.browser(t)
	owner.signUp("ada@example.com", goodOne)

	a, ctx := r.h.Auth, context.Background()

	var outs []func()

	for {
		out, err := a.pw.hasher.admit()
		if err != nil {
			break
		}

		outs = append(outs, out)
	}

	if len(outs) != hashStrangers || hashStrangers >= hashQueue {
		t.Errorf("%d strangers wait at once, of %d places", len(outs), hashQueue)
	}

	if _, err := a.PasswordSignIn(ctx, "ada@example.com", goodOne, "10.6.0.1", ""); !errors.Is(err, ErrBusy) {
		t.Errorf("one more stranger: %v", err)
	}

	mails := r.mail.count()
	if _, err := a.RequestAccount(ctx, "new@example.com", goodOne, "10.6.0.2", ""); !errors.Is(err, ErrBusy) || r.mail.count() != mails {
		t.Errorf("one more new account: %v", err)
	}

	if _, err := a.PasswordSignIn(ctx, "ada@example.com", goodOne, "10.6.0.3", owner.jar[knownCookie]); err != nil {
		t.Errorf("the owner's own browser: %v", err)
	}

	for _, out := range outs {
		out()
	}

	n := 0
	for ; n <= hashMinute; n++ {
		out, err := a.pw.hasher.admit()
		if err != nil {
			break
		}

		out()
	}

	if n >= hashMinute {
		t.Errorf("strangers get %d hashes in a minute", n)
	}

	r.clk.add(time.Minute)

	// The one who was sent away has all their emails left.
	for range 3 {
		if _, err := a.RequestAccount(ctx, "new@example.com", goodOne, "10.6.0.2", ""); err != nil {
			t.Fatalf("after the flood: %v", err)
		}
	}
}

func TestTheEmailThatAPasswordWasSetIsSentThreeTimesADay(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)
	b.signUp("ada@example.com", goodOne)

	mails := r.mail.count()

	for i := range toldADay + 2 {
		token, err := r.h.Auth.ChangePassword(context.Background(), b.session(), "", fmt.Sprintf("another-fine-one-%d", i), true)
		if err != nil {
			t.Fatal(err)
		}

		b.jar[SessionCookie] = token
	}

	if n := r.mail.count() - mails; n != toldADay {
		t.Errorf("%d emails, want %d", n, toldADay)
	}
}

// Whoever typed a password is told where it is kept, asks for another email
// on the page that keeps it, and hears it in the browser that does not.
func TestAPasswordTypedAtSignupIsNotLostUnsaid(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)

	page, _, err := b.do(r.h.SignupPost, url.Values{"email": {"ada@example.com"}, "password": {goodOne}, "next": {"/app/alerts"}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := func(page string, all ...string) {
		t.Helper()

		for _, w := range all {
			if !strings.Contains(page, w) {
				t.Errorf("no %q on the page", w)
			}
		}
	}

	want(page, "To keep your password, open the link in this browser", `name="typed" value="1"`, `href="/signup?next=%2Fapp%2Falerts"`)

	wrong := url.Values{"email": {"ada@example.com"}, "code": {"AAA-AAA"}, "typed": {"1"}, "next": {"/app/alerts"}}

	page, _, _ = b.do(r.h.SigninCode, wrong, nil)
	want(page, "To keep your password", `href="/signup?next=%2Fapp%2Falerts"`)

	for range signinTries {
		page, _, _ = b.do(r.h.SigninCode, wrong, nil)
	}

	want(page, "too many wrong codes", `action="/signup"`, `value="ada@example.com"`)

	// On the phone.
	phone, link := r.browser(t), mailLink(r.mail.last().Text)

	_, to, err := phone.do(r.h.Magic, nil, link.Query())
	if err != nil {
		t.Fatal(err)
	}

	at, _ := url.Parse(to)
	page, _, _ = phone.do(r.h.MagicConfirmPage, nil, at.Query())
	want(page, "typed-elsewhere", "type the code from the same email in that browser")
}

// Where somebody was going survives every way in.
func TestTheWayInKeepsWhereYouWereGoing(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)
	pro := "/app/billing/checkout?plan=pro"
	asked := url.Values{"next": {pro}}

	page, _, err := b.do(r.h.ForgotPage, nil, asked)
	if back := `href="/signin?next=%2fapp%2fbilling%2fcheckout%3fplan%3dpro">Back to sign in`; err != nil || !strings.Contains(strings.ToLower(page), strings.ToLower(back)) {
		t.Errorf("Back to sign in forgets the plan: %v", err)
	}

	// Again, from a form that already leads to the password.
	page, _, _ = b.do(r.h.SigninPost, url.Values{"email": {"no address"}, "forgot": {"1"}, "next": {passwordNext(pro)}}, nil)
	if !strings.Contains(page, `value="`+strings.ReplaceAll(passwordNext(pro), "&", "&amp;")+`"`) {
		t.Error("the form of a forgotten password forgets the plan")
	}

	r.h.Auth.googleID, r.h.Auth.googleSecret = "id", "secret"
	b.jar[nextCookie], b.jar[oauthCookie] = url.QueryEscape(pro), "x"

	page, _, _ = b.do(r.h.GoogleCallback, nil, url.Values{"error": {"access_denied"}})
	if !strings.Contains(page, `name="next" value="`+pro+`"`) {
		t.Error("cancelling at Google forgets the plan")
	}

	b.signUp("ada@example.com", goodOne)

	if _, to, _ := b.do(r.h.ForgotPage, nil, url.Values{"next": {passwordNext(pro)}}); to != passwordNext(pro) {
		t.Errorf("signed in, another email leads to %q", to)
	}
}

// Without mail the pages that only send an email lead to the way that works.
func TestWithoutMailNoPageIsADeadEnd(t *testing.T) {
	r := pwRig(t)
	r.h.caps = Capabilities{SignIn: true, Google: true}
	r.h.Auth.googleID, r.h.Auth.googleSecret = "id", "secret"
	b := r.browser(t)

	for name, h := range map[string]gofr.Handler{"forgot": r.h.ForgotPage, "link": r.h.LinkPage} {
		if _, to, err := b.do(h, nil, url.Values{"next": {"/app/alerts"}}); err != nil || to != "/signin?next=%2Fapp%2Falerts" {
			t.Errorf("%s leads to %q, %v", name, to, err)
		}
	}

	if page, _, _ := b.do(r.h.Magic, nil, url.Values{"token": {"used"}}); !strings.Contains(page, "/auth/google") {
		t.Error("a link that no longer works leaves no way in")
	}

	token, err := r.h.Auth.signIn(context.Background(), "ada@example.com", "Ada", "sub-1")
	if err != nil {
		t.Fatal(err)
	}

	b.jar[SessionCookie] = token
	if _, to, err := b.do(r.h.PasswordPage, nil, nil); err != nil || to != "/app/settings" {
		t.Errorf("the password page leads to %q, %v", to, err)
	}
}
