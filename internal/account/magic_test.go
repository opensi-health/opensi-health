package account

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"gofr.dev/pkg/gofr"
)

// open is GET /auth/magic with a token: what a person, or a mail scanner,
// does when opening the link in the email.
func (r *handlerRig) open(token, next string) (*httpx.Exchange, any, error) {
	ex := exchange("", nil)
	ex.Query.Set("token", token)

	if next != "" {
		ex.Query.Set("next", next)
	}

	out, err := r.req(r.h.Magic, ex, "")

	return ex, out, err
}

// press is "Sign in" on the confirm page, from a browser holding link, the
// cookie that opening the link set.
func (r *handlerRig) press(link, next string) (*httpx.Exchange, any, error) {
	form := url.Values{}
	if next != "" {
		form.Set("next", next)
	}

	ex := exchange("", form)
	if link != "" {
		ex.Header.Set("Cookie", linkCookie+"="+link)
	}

	out, err := r.req(r.h.MagicConfirm, ex, "")

	return ex, out, err
}

// redeem opens a link and presses "Sign in", as a person does, carrying
// where the visitor was going the way the confirm page does. It returns the
// press.
func (r *handlerRig) redeem(token, next string) (*httpx.Exchange, any, error) {
	r.t.Helper()

	ex, out, err := r.open(token, next)
	if err != nil {
		return ex, out, err
	}

	c := cookieNamed(ex, linkCookie)
	if c == nil {
		r.t.Fatal("opening the link kept no cookie for the confirm page")
	}

	to, perr := url.Parse(location(r.t, out))
	if perr != nil || to.Path != confirmPath {
		r.t.Fatalf("opening the link went to %v, want %s", to, confirmPath)
	}

	return r.press(c.Value, to.Query().Get("next"))
}

// mailedToken is the token of the newest sign-in link in r's mail.
func (r *handlerRig) mailedToken() string {
	r.t.Helper()

	_, token, ok := strings.Cut(r.mail.last().Text, "/auth/magic?token=")
	if !ok {
		r.t.Fatal("no sign-in link in the email")
	}

	token, _, _ = strings.Cut(token, "\n")
	token, _, _ = strings.Cut(token, "&")

	return token
}

func (r *handlerRig) linkUsed(token string) bool {
	r.repo.mu.Lock()
	defer r.repo.mu.Unlock()

	return r.repo.links[HashToken(token)].used
}

// Work mail systems open every link in a message to check it before the
// person reads it. Opening the link must leave it working for the person.
func TestOpeningTheLinkSignsNobodyIn(t *testing.T) {
	for base, secure := range map[string]bool{"https://health.example": true, "http://localhost:8000": false} {
		r := newHandlerRig(t, base)

		if err := r.h.Auth.RequestMagicLink(context.Background(), "ada@example.com", "203.0.113.9"); err != nil {
			t.Fatal(err)
		}

		token := r.mailedToken()

		if !strings.Contains(r.mail.last().Text, "Open this link to sign in as ada@example.com:") {
			t.Errorf("the email does not say to open the link:\n%s", r.mail.last().Text)
		}

		// The scanner, then the person: both only look.
		for _, who := range []string{"the mail scanner", "the person"} {
			ex, out, err := r.open(token, "")
			if err != nil || location(t, out) != confirmPath {
				t.Fatalf("%s opening the link: %v, %v", who, out, err)
			}

			if cookieNamed(ex, SessionCookie) != nil {
				t.Fatalf("%s opening the link was signed in", who)
			}

			if strings.Contains(location(t, out), token) {
				t.Fatal("the confirm page's address holds the token")
			}

			if got := ex.ResponseHeader("Referrer-Policy"); got != "no-referrer" {
				t.Errorf("Referrer-Policy %q on the link, want no-referrer", got)
			}

			c := cookieNamed(ex, linkCookie)
			if c == nil || c.Value != token || !c.HttpOnly || c.Secure != secure || c.SameSite != http.SameSiteLaxMode ||
				c.Path != confirmPath || c.MaxAge != int(MagicLinkTTL/time.Second) {
				t.Fatalf("%s: link cookie %+v", base, c)
			}
		}

		if r.linkUsed(token) {
			t.Fatal("opening the link used it up")
		}

		// Pressing "Sign in" uses it.
		ex, out, err := r.press(token, "")
		if err != nil || location(t, out) != "/app" {
			t.Fatalf("pressing Sign in: %v, %v", out, err)
		}

		if c := cookieNamed(ex, SessionCookie); c == nil || c.Value == "" {
			t.Fatal("pressing Sign in set no session")
		}

		if c := cookieNamed(ex, linkCookie); c == nil || c.MaxAge >= 0 || c.Path != confirmPath {
			t.Errorf("the link cookie was not cleared: %+v", c)
		}

		// Spent: neither pressing again nor opening again signs in.
		ex, out, err = r.press(token, "")
		if statusOf(err) != http.StatusBadRequest || cookieNamed(ex, SessionCookie) != nil || !strings.Contains(html(t, out), "already used") {
			t.Fatalf("pressing a spent link: %v, %v", out, err)
		}

		ex, out, err = r.open(token, "")
		if statusOf(err) != http.StatusBadRequest || cookieNamed(ex, linkCookie) != nil || !strings.Contains(html(t, out), "already used") {
			t.Fatalf("opening a spent link: %v, %v", out, err)
		}
	}
}

func TestConfirmPage(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	ex := exchange("", nil)
	ex.Header.Set("Cookie", linkCookie+"=abc; "+halfCookie+"=def")
	ex.Query.Set("next", "/app/billing/checkout?plan=pro")

	out, err := r.req(r.h.MagicConfirmPage, ex, "")
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	for _, want := range []string{
		`<form method="post" action="/auth/magic/confirm" id="magic-confirm">`, `>Sign in</button>`,
		`name="next" value="/app/billing/checkout?plan=pro"`, "Signing you in",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the confirm page lacks %q", want)
		}
	}

	if strings.Contains(page, `name="email"`) {
		t.Error("the confirm page asks for an email address")
	}

	// A foreign next is dropped.
	ex = exchange("", nil)
	ex.Header.Set("Cookie", linkCookie+"=abc")
	ex.Query.Set("next", "https://evil.example/app")

	out, _ = r.req(r.h.MagicConfirmPage, ex, "")
	if strings.Contains(html(t, out), "evil.example") {
		t.Error("the confirm page carries a foreign next")
	}

	// Without the cookie there is nothing to press.
	out, err = r.req(r.h.MagicConfirmPage, exchange("", nil), "")
	if statusOf(err) != http.StatusBadRequest || strings.Contains(html(t, out), `action="/auth/magic/confirm"`) ||
		!strings.Contains(html(t, out), "Open the sign-in link from your email again") {
		t.Fatalf("confirm page without the link: %v", err)
	}
}

func TestPressingSignInNeedsTheLinkFromThisSite(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	if err := r.h.Auth.RequestMagicLink(context.Background(), "ada@example.com", "203.0.113.9"); err != nil {
		t.Fatal(err)
	}

	token := r.mailedToken()

	// No cookie: cookies off, or a request made up elsewhere.
	ex, out, err := r.press("", "")
	if statusOf(err) != http.StatusBadRequest || cookieNamed(ex, SessionCookie) != nil ||
		!strings.Contains(html(t, out), "Open the sign-in link from your email again") {
		t.Fatalf("press without the link: %v, %v", out, err)
	}

	// From another site, with the cookie: refused, and the link still works.
	ex = exchange("", url.Values{})
	ex.Header.Set("Cookie", linkCookie+"="+token)
	ex.Header.Set("Sec-Fetch-Site", "cross-site")

	if _, err := r.req(r.h.MagicConfirm, ex, ""); statusOf(err) != http.StatusForbidden || cookieNamed(ex, SessionCookie) != nil {
		t.Fatalf("cross-site press: %v", err)
	}

	if r.linkUsed(token) {
		t.Fatal("a refused press used the link")
	}

	// The link expires while the page sits open.
	r.clk.add(MagicLinkTTL + time.Second)

	if ex, _, err := r.press(token, ""); statusOf(err) != http.StatusBadRequest || cookieNamed(ex, SessionCookie) != nil {
		t.Fatalf("press after expiry: %v", err)
	}
}

// While nobody can sign in, a link that does not work leads to the waitlist,
// not to a sign-in page with no form on it.
func TestBrokenLinkWhileSigninIsClosed(t *testing.T) {
	off := newLaunchRig(t, nothing)

	bad := exchange("", nil)
	bad.Query.Set("token", "not-a-real-link")

	noCookie := exchange("", nil)

	pressed := exchange("", nil)
	pressed.Header.Set("Origin", "https://health.example")

	for name, c := range map[string]struct {
		h  gofr.Handler
		ex *httpx.Exchange
	}{
		"GET /auth/magic":          {off.h.Magic, bad},
		"GET /auth/magic/confirm":  {off.h.MagicConfirmPage, noCookie},
		"POST /auth/magic/confirm": {off.h.MagicConfirm, pressed},
	} {
		out, err := off.req(c.h, c.ex, "")
		page := html(t, out)

		if statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %v, want a 400", name, err)
		}

		for _, want := range []string{"does not work while accounts are closed", `<form method="post" action="/waitlist"`, `name="feature" value="signin"`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}

		if strings.Contains(page, "Request a new one") || strings.Contains(page, "request a new one") {
			t.Errorf("%s asks for a new link, which cannot be had", name)
		}
	}

	// With sign-in open the page is the sign-in page, with its form.
	on := newLaunchRig(t, nil)
	bad = exchange("", nil)
	bad.Query.Set("token", "not-a-real-link")

	out, err := on.req(on.h.Magic, bad, "")
	if statusOf(err) != http.StatusBadRequest || !strings.Contains(html(t, out), `action="/signin"`) || !strings.Contains(html(t, out), "already used") {
		t.Errorf("a broken link with sign-in open: %v", err)
	}
}
