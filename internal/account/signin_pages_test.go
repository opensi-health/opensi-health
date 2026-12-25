package account

import (
	stdhtml "html"
	"net/url"
	"strings"
	"testing"
)

// The page says what the visitor signs in for, and names only a service we
// know: the address is anyone's to write.
func TestTheSignInPageSaysWhoseServiceItIsFor(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.caps = Capabilities{Mail: true, SignIn: true}

	for next, heading := range map[string]string{
		"/status/openai/owner":   "Show us that OpenAI is yours",
		"/status/no-such/owner":  "Sign in",
		"/status/openai":         "Sign in",
		"/status/openai/x/owner": "Sign in",
	} {
		ex := exchange("", nil)
		ex.Query = url.Values{"next": {next}}

		out, err := r.req(r.h.SigninPage, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		page := stdhtml.UnescapeString(html(t, out))
		if !strings.Contains(page, "<h1>"+heading+"</h1>") || !strings.Contains(page, `name="next" value="`+next+`"`) {
			t.Errorf("next=%q: the page does not say %q, or does not lead back", next, heading)
		}
	}
}

// Only the mail services anybody can have an address at are linked.
func TestTheCheckYourInboxPageLinksToTheInbox(t *testing.T) {
	for email, want := range map[string]string{
		"ada@gmail.com": "https://mail.google.com/", " Ada@GMAIL.com ": "https://mail.google.com/", "ada@hotmail.com": "https://outlook.live.com/mail/",
		"ada@example.com": "", "gmail.com": "", "": "",
	} {
		got := ""
		if in := inboxOf(email); in != nil {
			got = in.URL
		}

		if got != want {
			t.Errorf("%q leads to %q, want %q", email, got, want)
		}
	}
}

// A link that is used up or unknown says so in the heading, and the form for
// a new one is on the same page.
func TestADeadLinkOffersANewOne(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.caps = Capabilities{Mail: true, SignIn: true}

	ex := exchange("", nil)
	ex.Query = url.Values{"token": {"nope"}, "next": {"/app/alerts"}}

	out, err := r.req(r.h.Magic, ex, "")
	page := html(t, out)

	if statusOf(err) != 400 || !strings.Contains(page, "<h1>This link no longer works</h1>") || !strings.Contains(page, `action="/signin"`) || strings.Count(page, `role="alert"`) != 1 {
		t.Errorf("a dead link: %v\n%s", err, page)
	}
}
