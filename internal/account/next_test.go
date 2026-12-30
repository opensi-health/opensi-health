package account

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSafeNextAcceptsOnlyKnownPages(t *testing.T) {
	for next, want := range map[string]string{
		"/app":                             "/app",
		"/app/billing/checkout?plan=pro":   "/app/billing/checkout?plan=pro",
		"/app?tab=keys":                    "/app?tab=keys",
		"":                                 "",
		"/":                                "",
		"/pricing":                         "/pricing",
		"/pricing?period=year":             "/pricing?period=year",
		"/status/openai":                   "/status/openai",
		"/admin/config":                    "/admin/config",
		"/#ask":                            "/#ask",
		"/down-or-me#ask":                  "/down-or-me#ask",
		"/#other":                          "",
		"/waitlist?feature=api":            "/waitlist?feature=api",
		"/statusx":                         "",
		"/terms":                           "",
		"/\\evil.example":                  "",
		"//evil.example":                   "",
		"/status//evil.example":            "",
		"/application":                     "",
		"//evil.example/app":               "",
		"https://evil.example/app":         "",
		"/app//evil.example":               "",
		"/app/\\evil.example":              "",
		"/app\r\nSet-Cookie: x=1":          "",
		"javascript:alert(1)":              "",
		"/app/" + strings.Repeat("a", 600): "",
		"/app@evil.example":                "",
	} {
		if got := SafeNext(next); got != want {
			t.Errorf("SafeNext(%q) = %q, want %q", next, got, want)
		}
	}
}

// TestChoosingProWhileSignedOutLandsOnCheckout pins the path a stranger
// takes from "Choose Pro": the sign-in page, the emailed link, and back to
// the checkout they asked for, not the dashboard.
func TestChoosingProWhileSignedOutLandsOnCheckout(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	const checkout = "/app/billing/checkout?plan=pro"

	ex := exchange("", nil)
	ex.Method, ex.Path = http.MethodGet, "/app/billing/checkout"
	ex.Query.Set("plan", "pro")

	out, err := r.req(r.h.Checkout, ex, "")
	if err != nil {
		t.Fatal(err)
	}

	to := location(t, out)
	if to != "/signin?next="+url.QueryEscape(checkout) {
		t.Fatalf("signed-out checkout sent to %q", to)
	}

	page := exchange("", nil)
	page.Query.Set("next", checkout)

	out, err = r.req(r.h.SigninPage, page, "")
	if err != nil {
		t.Fatal(err)
	}

	body := html(t, out)
	if !strings.Contains(body, `name="next" value="/app/billing/checkout?plan=pro"`) {
		t.Fatalf("the sign-in form does not carry where to go:\n%s", body)
	}

	if _, err := r.req(r.h.SigninPost, exchange("", url.Values{"email": {"ada@example.com"}, "next": {checkout}}), ""); err != nil {
		t.Fatal(err)
	}

	text := r.mail.last().Text
	if !strings.Contains(text, "&next="+url.QueryEscape(checkout)) {
		t.Fatalf("the link does not carry where to go:\n%s", text)
	}

	_, rest, _ := strings.Cut(text, "/auth/magic?")
	rest, _, _ = strings.Cut(rest, "\n")

	q, err := url.ParseQuery(rest)
	if err != nil {
		t.Fatal(err)
	}

	// Opening the link leads to the confirm page, which carries where to go
	// on to "Sign in".
	opened, out, err := r.open(q.Get("token"), q.Get("next"))
	if err != nil || location(t, out) != confirmPath+"?next="+url.QueryEscape(checkout) {
		t.Fatalf("opening the link: %v, %v", out, err)
	}

	page = exchange("", nil)
	page.Header.Set("Cookie", linkCookie+"="+cookieNamed(opened, linkCookie).Value)
	page.Query.Set("next", checkout)

	confirm, err := r.req(r.h.MagicConfirmPage, page, "")
	if err != nil || !strings.Contains(html(t, confirm), `name="next" value="`+checkout+`"`) {
		t.Fatalf("the confirm page does not carry where to go: %v", err)
	}

	press, out, err := r.redeem(q.Get("token"), q.Get("next"))
	if err != nil || location(t, out) != checkout || cookieNamed(press, SessionCookie) == nil {
		t.Fatalf("redeeming the link: %v, %v", out, err)
	}
}

// A next that leaves the app is dropped at every step: the form does not
// carry it, the link does not carry it, and the link lands on /app.
func TestForeignNextIsDropped(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	const evil = "https://evil.example/app"

	page := exchange("", nil)
	page.Query.Set("next", evil)

	out, err := r.req(r.h.SigninPage, page, "")
	if err != nil || strings.Contains(html(t, out), "evil.example") {
		t.Fatalf("the sign-in page carried a foreign next: %v", err)
	}

	if _, err := r.req(r.h.SigninPost, exchange("", url.Values{"email": {"ada@example.com"}, "next": {evil}}), ""); err != nil {
		t.Fatal(err)
	}

	text := r.mail.last().Text
	if strings.Contains(text, "next=") {
		t.Fatalf("the link carried a foreign next:\n%s", text)
	}

	_, token, _ := strings.Cut(text, "/auth/magic?token=")
	token, _, _ = strings.Cut(token, "\n")

	opened, out, err := r.open(token, evil)
	if err != nil || location(t, out) != confirmPath {
		t.Fatalf("a link with a foreign next carried it to %v (%v)", out, err)
	}

	link := cookieNamed(opened, linkCookie).Value

	// Even posted to the confirm form, the foreign next is dropped.
	_, out, err = r.press(link, evil)
	if err != nil || location(t, out) != "/app" {
		t.Fatalf("a link with a foreign next landed on %v (%v)", out, err)
	}
}

// A posted form is not carried: the sign-in brings the visitor to /app, not
// to a form that would be sent again.
func TestPostIsNotCarriedThroughSignIn(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	ex := exchange("", url.Values{})
	ex.Method, ex.Path = http.MethodPost, "/app/alerts"

	out, err := r.req(r.h.AlertAdd, ex, "")
	if err != nil {
		t.Fatal(err)
	}

	if to := location(t, out); to != "/signin" {
		t.Fatalf("a signed-out POST was sent to %q", to)
	}
}

// Google sends back only its state, so where to go waits in a cookie of its
// own, scoped to /auth, and is cleared on the way back.
func TestGoogleSignInLandsWhereTheVisitorWasGoing(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"id_token": idToken(goodClaims(r.clk))})
	}))
	defer srv.Close()

	r.h.Auth = NewAuth(r.repo, r.mail, "https://health.example", "client-1", "secret-1", r.clk.now, nil)
	r.h.Auth.googleTokenURL = srv.URL

	for next, want := range map[string]string{
		"/app/billing/checkout?plan=pro": "/app/billing/checkout?plan=pro",
		"https://evil.example/app":       "/app",
	} {
		ex := exchange("", nil)
		ex.Query.Set("next", next)

		out, err := r.req(r.h.GoogleStart, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		to, _ := url.Parse(location(t, out))
		oauth, carried := cookieNamed(ex, oauthCookie), cookieNamed(ex, nextCookie)

		if want == "/app" && carried != nil && carried.Value != "" {
			t.Fatalf("a foreign next was put in a cookie: %+v", carried)
		}

		back := exchange("", nil)
		back.Query = url.Values{"code": {"c"}, "state": {to.Query().Get("state")}}

		cookies := oauthCookie + "=" + oauth.Value
		if carried != nil {
			if !carried.HttpOnly || !carried.Secure || carried.Path != "/auth" {
				t.Fatalf("next cookie = %+v", carried)
			}

			cookies += "; " + nextCookie + "=" + carried.Value
		}

		back.Header.Set("Cookie", cookies)

		out, err = r.req(r.h.GoogleCallback, back, "")
		if err != nil || location(t, out) != want {
			t.Fatalf("next %q: landed on %v (%v), want %s", next, out, err, want)
		}

		if c := cookieNamed(back, nextCookie); c == nil || c.MaxAge >= 0 {
			t.Errorf("next %q: the next cookie was not cleared: %+v", next, c)
		}
	}
}
