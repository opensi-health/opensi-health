//go:build integration

package main

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A person asks for alerts on a service, signed out, and ends where they were
// going: on the alerts of a new account, with that service picked.
func TestJourneySignInKeepsTheService(t *testing.T) {
	j := startJourney(t)
	b := j.browser()

	// "/alerts?service=" is what people type and what the pages link to. It
	// offers a channel without an account, and email, which needs one.
	b.open("/alerts?service=openai").at("/alerts").sees("Set up alerts", "Email")
	b.open("/alerts?service=openai&to=email").at("/signin").answered(http.StatusOK).
		sees("Get alerts for OpenAI", "We tell you when a service has trouble and when it recovers, free for up to 3 services.",
			"Sign in to get alerts by email, once a day.")

	b.open("/signin/link?next=" + url.QueryEscape("/app/alerts?service=openai"))

	link := j.signInLink(b, "ada@acme.example")

	// A mail scanner opens every link before the person does, twice here, in
	// a browser of its own. It signs nobody in and uses nothing up.
	for range 2 {
		scanner := j.browser().open(link).at("/auth/magic/confirm").answered(http.StatusOK)
		scanner.open("/app").at("/signin")
	}

	if n := j.count(`SELECT COUNT(*) FROM users`); n != 0 {
		t.Fatalf("%d accounts made by opening the link", n)
	}

	b.open(link).at("/auth/magic/confirm")

	// The token is in no address the next pages could pass on.
	if strings.Contains(b.url.String(), "token") {
		t.Errorf("the confirm page's address holds the token: %s", b.url)
	}

	b.form("/auth/magic/confirm").press("Sign in").at("/app/alerts?service=openai").answered(http.StatusOK)

	if got := b.form("/app/alerts", "Cancel").ticked("service"); len(got) != 1 || got[0] != "openai" {
		t.Errorf("ticked in the panel: %v, want openai alone", got)
	}

	if n := j.count(`SELECT COUNT(*) FROM users WHERE email = 'ada@acme.example'`); n != 1 {
		t.Errorf("%d accounts, want 1", n)
	}

	// The same link again, by someone else who has the mail.
	j.browser().open(link).answered(http.StatusBadRequest).sees("This sign-in link has expired or was already used. Request a new one.").
		form("/signin")

	// Signed in, the sign-in page and the short addresses lead on.
	b.open("/signin").at("/app")
	b.open("/alerts?service=anthropic").at("/app/alerts?service=anthropic")
	b.open("/account").at("/app/settings").sees("ada@acme.example")

	// And out: the session is gone, not only the cookie.
	jar := b.http.Jar.Cookies(b.url)
	b.form("/signout").press("Sign out").at("/")

	thief := j.browser()
	thief.http.Jar.SetCookies(b.url, jar)
	thief.open("/app").at("/signin")
}

// Links that do not work say so and offer the form for a new one.
func TestJourneySignInLinksThatDoNotWork(t *testing.T) {
	j := startJourney(t)

	const refused = "This sign-in link has expired or was already used. Request a new one."

	b := j.browser().open("/signin/link?next=" + url.QueryEscape("/app/billing/checkout?plan=pro"))
	link := j.signInLink(b, "ada@acme.example")

	// Fifteen minutes after it was asked for, the link is dead, also for a
	// person who opened it in time and left the page.
	late := j.browser().open(link).at("/auth/magic/confirm")

	j.wait(15*time.Minute + time.Second)
	b.open(link).answered(http.StatusBadRequest).sees(refused)
	late.form("/auth/magic/confirm").press("Sign in").answered(http.StatusBadRequest).sees(refused)

	// A link nobody was sent.
	b.open("/auth/magic?token=" + strings.Repeat("0", 64)).answered(http.StatusBadRequest).sees(refused)
	b.open("/auth/magic").answered(http.StatusBadRequest).sees(refused)
	b.open("/auth/magic/confirm").answered(http.StatusBadRequest).sees("Open the sign-in link from your email again, in this browser.")

	if n := j.count(`SELECT COUNT(*) FROM users`) + j.count(`SELECT COUNT(*) FROM sessions`); n != 0 {
		t.Fatalf("%d accounts and sessions from links that do not work", n)
	}

	// The page that said no has the form for a new link, and that one works.
	good := j.signInLink(b, "ada@acme.example")
	b.open(good).form("/auth/magic/confirm").press("Sign in").at("/app")

	// An address that is none is refused with what was typed still there.
	b = j.browser().open("/signin/link").form("/signin").fill("email", "ada at acme").press("").
		answered(http.StatusBadRequest).sees("That does not look like an email address.")
	if got := b.form("/signin").values().Get("email"); got != "ada at acme" {
		t.Errorf("the form holds %q", got)
	}

	// "next" never leads off the site.
	b = j.browser().open("/signin/link?next=" + url.QueryEscape("https://evil.example/app"))
	b.open(j.signInLink(b, "bob@acme.example")).form("/auth/magic/confirm").press("Sign in").at("/app")
}

// An account with a password, from the page to the database: made, used from
// another browser, forgotten and replaced.
func TestJourneyAPassword(t *testing.T) {
	j := startJourney(t)

	const first, second = "seven-green-otters", "nine-loud-kettles"

	b := j.browser().open("/signup?next="+url.QueryEscape("/app/alerts")).sees("Create an account to get alerts by email", "At least 10 characters")

	b.form("/signup").fill("email", "ada@acme.example").fill("password", "password123").press("").
		answered(http.StatusBadRequest).sees("easy to guess")
	b.form("/signup").fill("email", "ada@acme.example").fill("password", first).press("").answered(http.StatusOK).sees("Check your inbox")

	if n := j.count(`SELECT COUNT(*) FROM users`) + j.count(`SELECT COUNT(*) FROM passwords`); n != 0 {
		t.Fatalf("%d accounts and passwords before the address is proved", n)
	}

	mail := j.outside.mail("ada@acme.example")
	b.open(linkInMail.FindString(mail[len(mail)-1].Text)).form("/auth/magic/confirm").press("Sign in").at("/app/alerts").answered(http.StatusOK)

	if n := j.count(`SELECT COUNT(*) FROM passwords WHERE hash LIKE '$argon2id$%' AND hash NOT LIKE '%otters%'`); n != 1 {
		t.Errorf("%d passwords, want one hash", n)
	}

	other := j.browser().open("/signin")
	other.form("/signin/password").fill("email", "ada@acme.example").fill("password", second).press("").
		answered(http.StatusBadRequest).sees("don’t match")
	other.form("/signin/password").fill("email", "ada@acme.example").fill("password", first).press("").at("/app").answered(http.StatusOK)

	// Forgotten: a link by email, a new one, and both browsers are out.
	forgot := j.browser().open("/signin/forgot").sees("Choose a new password")
	forgot.open(j.signInLink(forgot, "ada@acme.example")).form("/auth/magic/confirm").press("Sign in").at("/app/password")
	forgot.form("/app/password").fill("password", second).press("").at("/app/settings?msg=password_set").sees("Your password is set")

	b.open("/app").at("/signin")
	other.open("/app").at("/signin")

	last := j.browser().open("/signin")
	last.form("/signin/password").fill("email", "ada@acme.example").fill("password", second).press("").at("/app").answered(http.StatusOK)
}
