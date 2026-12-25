package account

import (
	stdhtml "html"
	"net/url"
	"strings"
	"testing"
)

// A visitor who is not signed in and asks for alerts is told what they are
// and what is free, and the page names the service they came from, when it is
// one we know.
func TestSignedOutAlertsSaysWhatAlertsAre(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.caps = Capabilities{Mail: true, SignIn: true}

	// /alerts keeps the service on its way to the sign-in page.
	ex := exchange("", nil)
	ex.Query = url.Values{"service": {"openai"}}

	out, err := r.req(r.h.alias("/app/alerts"), ex, "")
	if err != nil || location(t, out) != "/app/alerts?service=openai" {
		t.Fatalf("/alerts?service=openai leads to %v, %v", out, err)
	}

	signin := func(next string) string {
		ex := exchange("", nil)
		ex.Query = url.Values{"next": {next}}

		out, err := r.req(r.h.SigninPage, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		return stdhtml.UnescapeString(html(t, out))
	}

	free := []string{"when it recovers", "up to 3 services", "Slack, Discord, Google Chat or a webhook", "email once a day", `name="next" value="/app/alerts`}

	for next, heading := range map[string]string{
		"/app/alerts?service=openai":         "<h1>Get alerts for OpenAI</h1>",
		"/app/alerts":                        "<h1>Get alerts</h1>",
		"/app/alerts?service=<b>no-such</b>": "<h1>Get alerts</h1>",
	} {
		page := signin(next)

		for _, want := range append(free, heading) {
			if !strings.Contains(page, want) {
				t.Errorf("next=%q lacks %q", next, want)
			}
		}
	}

	if page := signin("/app/keys"); !strings.Contains(page, "<h1>Sign in</h1>") || strings.Contains(page, "up to 3 services") {
		t.Error("sign-in for another page talks of alerts")
	}
}

// Whoever pressed Email on the setup page signs in for email alone: the page
// says so, and leads back to the places that need no account.
func TestSigningInForEmailSaysTheRestNeedsNoAccount(t *testing.T) {
	r := newConnectRig(t)
	r.h.d.GoogleClientID, r.h.d.GoogleClientSecret = "id", "secret"
	r.h.Auth.googleID, r.h.Auth.googleSecret = "id", "secret"

	ex := exchange("", nil)
	ex.Query = url.Values{"next": {"/app/alerts?service=svc-001&service=svc-002"}}

	out, err := r.req(r.h.SigninPage, ex, "")
	if err != nil {
		t.Fatal(err)
	}

	page := stdhtml.UnescapeString(html(t, out))
	for _, want := range []string{"Sign in to get alerts by email", "Slack, Discord, Google Chat and webhooks need no account",
		`href="/alerts?service=svc-001&service=svc-002"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %q", want)
		}
	}

	// Google's logo stands on its button, from this site and not from Google.
	if !strings.Contains(page, `<img src="/static/google-g.png" width="30" height="30" alt="">Continue with Google</a>`) {
		t.Error("the Google button does not show Google's logo")
	}
}

// An address of the visitor's own has to answer with a code. The page says so
// before the address is given.
func TestTheWebhookPageSaysThatACodeComesFirst(t *testing.T) {
	r := newConnectRig(t)

	const says = "a six-digit code, which you type in here"

	if page := r.see("/alerts?service=svc-001&to=webhook", nil); !strings.Contains(page, says) {
		t.Error("the webhook page does not speak of the code")
	}

	if page := r.see("/alerts?service=svc-001&to=slack", nil); strings.Contains(page, says) {
		t.Error("the Slack page speaks of a code nobody gets")
	}
}
