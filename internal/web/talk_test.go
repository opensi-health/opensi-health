package web

import (
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
)

func talkTo(t *testing.T, w *Web, form map[string]string) out {
	t.Helper()

	return do(t, w.talkSend, in{method: "POST", url: talkPath, form: form})
}

// A person can be reached in one press from any page, signed in or not, and
// also by somebody who can't sign in.
func TestN5ThereIsAWayToAPersonOnEveryPage(t *testing.T) {
	w, _ := issueSite(t)
	w.Plans = []Plan{{Name: "Free", Price: "$0", CTA: "Start free", Href: "/signin"}, {Name: "Enterprise", CTA: "Talk to us", Href: "/contact?about=custom", Contact: true}}
	account := func(name string, data map[string]any) out {
		return do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, name, data) }, in{url: "/x"})
	}

	pages := map[string]out{
		"home": do(t, w.home, in{}), "tools": do(t, w.tools, in{}), "a status page": do(t, w.status, in{path: map[string]string{"slug": "openai"}}),
		"about": do(t, w.static_("about"), in{}), "a report": do(t, w.issue, in{url: issuePath}),
	}
	for name, page := range pages {
		if strings.Count(page.body, `href="/contact"`) < 2 {
			t.Errorf("%s: the way to a person is not in the menu and the footer", name)
		}
	}

	// The pricing page offers it also where no plan is sold by conversation.
	w.Plans = w.Plans[:1]
	w.cache = map[string]cached{}

	if body := do(t, w.static_("pricing"), in{}).body; !strings.Contains(body, `<section id="custom"`) || !strings.Contains(body, `href="/contact?about=custom"`) {
		t.Error("without a plan sold by conversation, /pricing has no way to ask for a custom setup")
	}

	for name, page := range map[string]struct {
		out
		link string
	}{
		"pricing":                          {do(t, w.static_("pricing"), in{}), `href="/contact?about=custom"`},
		"a 404":                            {do(t, w.notFound, in{}), `href="/contact?about=wrong"`},
		"sign-in":                          {account("app_signin", map[string]any{}), `href="/contact?about=signin"`},
		"the page after asking for a link": {account("app_signin_sent", map[string]any{"Email": "ann@example.com"}), `href="/contact?about=signin"`},
	} {
		if !strings.Contains(page.body, page.link) {
			t.Errorf("%s has no %s", name, page.link)
		}
	}

	// Nowhere to keep a message: no page, and no link to one.
	w.Issues = nil
	w.cache = map[string]cached{}

	if do(t, w.talk, in{url: talkPath}).code != 404 || talkTo(t, w, map[string]string{"text": "x"}).code != 404 {
		t.Error("the form answers with nowhere to keep a message")
	}

	if strings.Contains(do(t, w.static_("about"), in{}).body+account("app_signin", map[string]any{}).body, `"/contact`) {
		t.Error("a page links to a form that is not there")
	}
}

func TestN5TheFormAsksForAMessageAndNothingElse(t *testing.T) {
	w, _ := issueSite(t)
	w.MakerName, w.ContactEmail = "Ann", "hello@site.example"
	open := func(query map[string]string, from string) string {
		return do(t, w.talk, in{url: talkPath, query: query, header: map[string]string{"Referer": "https://opensi.health" + from}}).body
	}
	form := func(body string) string {
		_, body, _ = strings.Cut(body, `<form id="issue-form"`)
		body, _, _ = strings.Cut(body, "</form>")

		return body
	}

	body := open(nil, "/status/openai")
	for _, want := range []string{
		"Talk to us</h1>", "A person reads every message and answers by email. You don’t need an account.", `value="question" checked`, `action="/contact"`, "for the answer <span", "(optional)",
		`About this page: <b>OpenAI status</b>`, `Prefer to write an email? <a href="mailto:hello@site.example">`, `/privacy#issues`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the form has no %q", want)
		}
	}

	if f := form(body); strings.Count(f, "required") != 1 || strings.Count(f, `type="radio"`) != 4 || strings.Count(f, "<button") != 1 {
		t.Errorf("the form asks for more than a message: %s", f)
	}

	for about, want := range map[string]string{"custom": "custom", "partner": "partner", "wrong": "wrong", "signin": "wrong", "security": "question", "nonsense": "question", "": "question"} {
		if f := form(open(map[string]string{"about": about}, "/pricing")); !strings.Contains(f, `value="`+want+`" checked`) || strings.Count(f, `type="radio" name="about" value`) != 4 || strings.Count(f, " checked>") != 2 {
			t.Errorf("?about=%s doesn't pick %s: %s", about, want, f)
		}
	}

	if f := form(open(map[string]string{"about": "signin"}, "")); !strings.Contains(f, "About this page: <b>Sign in</b>") {
		t.Errorf("from the sign-in page: %s", f)
	}

	w.Viewer = as(Viewer{SignedIn: true, Email: "ann@example.com"})
	if body := open(nil, "/app"); !strings.Contains(body, `value="ann@example.com" checked> <span>Answer me at`) || strings.Contains(body, "You don’t need an account") {
		t.Error("signed in, the answer doesn't go to the account's address by itself")
	}

	// An address they typed is not changed into the account's.
	if o := talkTo(t, w, map[string]string{"text": "", "email": "other@example.com"}); !strings.Contains(o.body, `type="email" maxlength="254" autocomplete="email" placeholder="you@company.com" class="in" value="other@example.com"`) {
		t.Error("a refused message changed the address to answer at")
	}
}

// What is sent there is marked for a person, whatever it is about. So is a
// report about billing, an account or security. No other report is.
func TestN5WhatWaitsForAPersonIsMarked(t *testing.T) {
	w, b := issueSite(t)

	for i, c := range []struct {
		form   map[string]string
		about  string
		thanks string
	}{
		{map[string]string{"about": "custom", "text": "Forty people", "email": "ann@example.com", "page": "/pricing"}, "custom", "The answer comes by email to ann@example.com."},
		{map[string]string{"about": "wrong", "text": "The status is wrong", "page": "/status/openai"}, "status", "You left no email address, so we can’t answer you."},
		{map[string]string{"about": "wrong", "text": "I can't get in", "page": "/signin"}, "billing", ""},
		{map[string]string{"about": "security", "text": "Hello"}, "question", ""},
		{map[string]string{"text": "Hello there"}, "question", ""},
	} {
		o := talkTo(t, w, c.form)
		if !thanked(o) || !strings.Contains(o.body, c.thanks) || !strings.Contains(o.body, "Write another message") {
			t.Fatalf("message %d: HTTP %d %s", i, o.code, o.body)
		}

		if r := b.rows[len(b.rows)-1]; !r.Direct || r.About != c.about || r.Text != c.form["text"] || r.Page != c.form["page"] || r.Email != c.form["email"] {
			t.Errorf("message %d is kept as %+v", i, r)
		}
	}

	for about, want := range map[string]bool{"billing": true, "security": true, "other": false, "website": false} {
		send(t, w, "198.51.100.9", map[string]string{"about": about, "text": "A report about " + about, "name": "Acme"})

		if r := b.rows[len(b.rows)-1]; r.About != about || r.Direct != want {
			t.Errorf("a report about %s: %+v", about, r)
		}
	}

	// A subject of "Talk to us" can't be sent through the other form.
	send(t, w, "198.51.100.10", map[string]string{"about": "custom", "text": "x y z"})

	if r := b.rows[len(b.rows)-1]; r.About != "other" || r.Direct {
		t.Errorf("a choice of the other page: %+v", r)
	}
}

func TestN5ARefusedMessageKeepsTheChoice(t *testing.T) {
	w, b := issueSite(t)

	o := talkTo(t, w, map[string]string{"about": "partner", "text": "Hello", "email": "nonsense", "page": "/pricing"})
	for _, want := range []string{"That email address doesn’t look right", `value="partner" checked`, ">Hello</textarea>", `value="nonsense"`, `action="/contact"`, "<b>Pricing</b>"} {
		if o.code != 400 || !strings.Contains(o.body, want) {
			t.Errorf("HTTP %d, no %q", o.code, want)
		}
	}

	if o := do(t, w.talkSend, in{method: "POST", url: talkPath, form: map[string]string{"text": "x"}, header: map[string]string{"Sec-Fetch-Site": "cross-site"}}); o.code != 403 || len(b.rows) != 0 {
		t.Errorf("from another site: HTTP %d, %d kept", o.code, len(b.rows))
	}
}

func TestOperatorsSeeWhoWaitsAndMarkItAnswered(t *testing.T) {
	w, b := issueSite(t)
	w.IssueMailbox = "hello@site.example"

	var logged []string

	w.IssuesChanged = func(_ *gofr.Context, n int, what string) { logged = append(logged, Count(n, "x", "x")+" "+what) }
	w.Viewer, w.Admin = as(Viewer{SignedIn: true, Admin: true, Email: "op@example.com", CSRF: "tok"}), nil

	talkTo(t, w, map[string]string{"about": "custom", "text": "Forty people", "email": "ann@example.com"})
	talkTo(t, w, map[string]string{"about": "question", "text": "No address"})
	send(t, w, "198.51.100.9", map[string]string{"text": "Just a report", "email": "bob@example.com"})

	list := func(state string) string {
		return do(t, w.adminIssues, in{url: issuesPath, query: map[string]string{"state": state}}).body
	}
	press := func(action string, form map[string]string, query map[string]string) out {
		form["csrf"], form["action"] = "tok", action

		return do(t, w.adminIssuesSwitch, in{method: "POST", url: issuesPath, form: form, query: query})
	}

	all := list("")
	if strings.Count(all, "To answer</span>") != 1 || !strings.Contains(all, "3 open, 1 to answer") || !strings.Contains(all, "To answer (1)") || !strings.Contains(all, "Custom setup") || !strings.Contains(all, "also go to hello@site.example, in at most 10 emails a day") {
		t.Errorf("the list: %s", all)
	}

	if waiting := list("waiting"); !strings.Contains(waiting, "Forty people") || strings.Contains(waiting, "No address") || strings.Contains(waiting, "Just a report") {
		t.Error("“To answer” lists something else")
	}

	press("answer", map[string]string{}, nil)

	if b.rows[0].Answered.IsZero() == false || len(logged) != 0 {
		t.Fatal("with nothing picked something was marked")
	}

	press("answer", map[string]string{"id": "1"}, nil)

	if r := b.rows[0]; r.Answered.IsZero() || r.Closed.IsZero() || !b.rows[1].Closed.IsZero() || len(logged) != 1 || !strings.HasSuffix(logged[0], "answered") {
		t.Fatalf("%+v, logged %v", b.rows, logged)
	}

	if closed := list("closed"); !strings.Contains(closed, "Answered ") || strings.Contains(closed, "To answer</span>") {
		t.Error("an answered message is not shown as one")
	}

	if !strings.Contains(list("waiting"), "Nobody waits for an answer") {
		t.Error("the empty list says something else")
	}

	press("open", map[string]string{"id": "1"}, map[string]string{"state": "closed"})

	if r := b.rows[0]; !r.Answered.IsZero() || !r.Closed.IsZero() {
		t.Errorf("opened again: %+v", r)
	}

	press("answer", map[string]string{"scope": "all", "upto": "3"}, map[string]string{"state": "waiting"})

	if b.rows[0].Answered.IsZero() || !b.rows[1].Answered.IsZero() || !b.rows[2].Answered.IsZero() {
		t.Errorf("all that wait: %+v", b.rows)
	}

	if o := press("remove", map[string]string{"id": "1"}, nil); !strings.Contains(o.body, "A copy that went out by email stays in the mailbox") {
		t.Error("removing doesn't say that the mailbox keeps its copy")
	}
}

func TestThePrivacyPageSaysThatAMessageIsMailed(t *testing.T) {
	w, _ := issueSite(t)
	const mailed = "also goes by email to our own mailbox"

	if body := do(t, w.static_("privacy"), in{}).body; strings.Contains(body, mailed) || !strings.Contains(body, `href="/contact">Talk to us`) {
		t.Error("without mail, /privacy says that a copy is mailed, or leaves the form out")
	}

	w.IssueMailbox = "hello@site.example"
	w.cache = map[string]cached{}

	if body := do(t, w.static_("privacy"), in{}).body; !strings.Contains(body, mailed) || !strings.Contains(body, "that email holds your address and not the text") {
		t.Error("/privacy doesn't say that a copy is mailed")
	}
}
