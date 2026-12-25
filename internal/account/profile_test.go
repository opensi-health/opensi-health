package account

import (
	"context"
	"errors"
	stdhtml "html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// alertToken is the token of the newest confirmation link in r's mail.
func (r *handlerRig) alertToken() string {
	r.t.Helper()

	_, rest, ok := strings.Cut(r.mail.last().Text, "/alert-email?token=")
	if !ok {
		r.t.Fatalf("no confirmation link in the email: %q", r.mail.last().Text)
	}

	token, _, _ := strings.Cut(rest, "\n")

	return token
}

// emails are the addresses of a team's email channels.
func (r *handlerRig) emails(team uint64) []string {
	var out []string

	for _, c := range r.alerts.channels {
		if c.TeamID == team && c.Kind == ChannelEmail {
			out = append(out, c.Target)
		}
	}

	return out
}

// confirmAlert opens a confirmation link and presses Confirm, signed out.
func (r *handlerRig) confirmAlert(token string) (any, error) {
	r.t.Helper()

	ex := exchange("", nil)
	ex.Query.Set("token", token)

	out, err := r.req(r.h.AlertEmailOpen, ex, "")
	if err != nil {
		return out, err
	}

	c := cookieNamed(ex, alertLinkCookie)
	if c == nil || location(r.t, out) != alertEmailConfirmPath {
		r.t.Fatalf("opening the link: %v, cookie %v", out, c)
	}

	press := exchange("", url.Values{})
	press.Header.Set("Cookie", alertLinkCookie+"="+c.Value)

	return r.req(r.h.AlertEmailConfirm, press, "")
}

// An address changes nothing until its link is confirmed: no channel goes
// there, no new channel is made to it, and the page says it is waiting.
func TestI62AnUnconfirmedAddressGetsNoAlert(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")

	if _, err := r.post(r.h.AlertAdd, cookie, "/app/alerts", url.Values{"service": {"openai"}}, ""); err != nil {
		t.Fatal(err)
	}

	out, err := r.post(r.h.AlertEmailAsk, cookie, "/app/settings/alert-email", url.Values{"email": {" Ops@Example.org "}}, "")
	if err != nil || location(t, out) != "/app/settings?msg=link_sent" {
		t.Fatalf("asking: %v, %v", out, err)
	}

	m := r.mail.last()
	if m.To != "ops@example.org" || strings.Contains(m.Text+m.HTML, "ada@example.com") || !strings.Contains(m.Text, "a***@example.com") {
		t.Fatalf("the link went to %s, or names the account in full:\n%s", m.To, m.Text)
	}

	// A new channel goes to the address that is confirmed, which is not this one.
	r.alerts.channels = nil
	if _, err := r.post(r.h.ChannelAdd, cookie, "/app/channels", url.Values{"kind": {ChannelEmail}}, ""); err != nil {
		t.Fatal(err)
	}

	if got := r.emails(s.TeamID); !slices.Equal(got, []string{"ada@example.com"}) {
		t.Fatalf("alerts go to %v before the address was confirmed", got)
	}

	page := r.pages(cookie, "/app/settings", "/app/channels")
	for _, want := range []string{"Waiting for <strong>ops@example.org</strong> to be confirmed", "Send again", "Cancel</button>", "Goes to ada@example.com"} {
		if !strings.Contains(page, want) {
			t.Errorf("the pages lack %q", want)
		}
	}
}

// Mail systems open every link. Opening confirms nothing, however often; the
// page says what Confirm does and how to refuse, and names neither the
// account nor the token.
func TestI62OpeningTheLinkConfirmsNothing(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	_, s := r.signIn("ada@example.com")

	if sent, err := r.h.Profiles.AskAlertEmail(context.Background(), s.UserID, "ops@example.org", "1.1.1.1"); err != nil || !sent {
		t.Fatal(sent, err)
	}

	token := r.alertToken()

	for range 3 {
		ex := exchange("", nil)
		ex.Query.Set("token", token)

		out, err := r.req(r.h.AlertEmailOpen, ex, "")
		if err != nil || location(t, out) != "/alert-email/confirm" {
			t.Fatalf("opening: %v, %v", out, err)
		}

		if ex.ResponseHeader("Referrer-Policy") != "no-referrer" || ex.ResponseHeader("Cache-Control") != "no-store" {
			t.Error("the redirect of the link may be kept, or name itself to the next page")
		}

		c := cookieNamed(ex, alertLinkCookie)
		if c == nil || !c.HttpOnly || !c.Secure || c.Path != "/alert-email/confirm" {
			t.Fatalf("cookie = %+v", c)
		}

		show := exchange("", nil)
		show.Header.Set("Cookie", alertLinkCookie+"="+c.Value)

		out, err = r.req(r.h.AlertEmailConfirmPage, show, "")
		if err != nil {
			t.Fatal(err)
		}

		page := html(t, out)
		for _, want := range []string{"a***@example.com", "ops@example.org", `<form method="post" action="/alert-email/confirm">`, ">Confirm</button>",
			"Close this page; nothing will be sent."} {
			if !strings.Contains(page, want) {
				t.Errorf("the page lacks %q", want)
			}
		}

		if strings.Contains(page, token) || strings.Contains(page, "ada@example.com") || strings.Contains(page, "<script") {
			t.Error("the page holds the token, the account's address or a script")
		}

		clean(t, "the confirm page", tagsRe.ReplaceAllString(page, " "))
	}

	if p, _ := r.h.Profiles.Get(context.Background(), s.UserID); p.AlertEmail != "" || p.Pending != "ops@example.org" {
		t.Fatalf("opening changed something: %+v", p)
	}
}

// Confirm uses the link once. The person's email channels move in every team
// they are in; a team never gets two channels to one address, and nobody
// else's channel is touched.
func TestI62ConfirmingMovesTheChannelsEverywhereOnce(t *testing.T) {
	r := newAuditRig(t, 365)
	_, ada := r.signIn("ada@example.com")
	bobCookie, bob := r.signIn("bob@example.com")
	r.plan(ada.TeamID, Team)
	r.invite(ada, "bob@example.com")

	add := func(team uint64, to string) {
		r.alerts.next++
		r.alerts.channels = append(r.alerts.channels, store.AlertChannel{ID: r.alerts.next, TeamID: team, Kind: ChannelEmail, Target: to})
	}
	add(bob.TeamID, "bob@example.com")
	add(bob.TeamID, "bob@example.org") // there already
	add(ada.TeamID, "ada@example.com")
	add(ada.TeamID, "bob@example.com")

	if _, err := r.h.Profiles.AskAlertEmail(r.ctx, bob.UserID, "bob@example.org", "1.1.1.1"); err != nil {
		t.Fatal(err)
	}

	token := r.alertToken()

	out, err := r.confirmAlert(token)
	if err != nil || !strings.Contains(html(t, out), "Address confirmed") {
		t.Fatalf("confirming: %v", err)
	}

	if got := r.emails(bob.TeamID); !slices.Equal(got, []string{"bob@example.org"}) {
		t.Errorf("his own team: %v", got)
	}

	if got := r.emails(ada.TeamID); !slices.Equal(got, []string{"ada@example.com", "bob@example.org"}) {
		t.Errorf("the team he is a member of: %v", got)
	}

	if s := r.look(bobCookie); s.AlertAddress() != "bob@example.org" || s.Email != "bob@example.com" {
		t.Errorf("session = %+v", s)
	}

	// The owner of the shared team sees that it moved, masked.
	var teams []uint64

	for _, row := range r.audit.all() {
		if row.Action == ActAlertEmail {
			teams = append(teams, row.TeamID)

			if parseDetail(row.Detail).Name != "b***@example.org" {
				t.Errorf("detail = %s", row.Detail)
			}
		}
	}

	if len(teams) != 2 {
		t.Errorf("the change is recorded in teams %v, want both", teams)
	}

	// Once.
	if _, err := r.confirmAlert(token); !errors.As(err, new(httpx.Error)) || statusOf(err) != http.StatusBadRequest {
		t.Fatalf("the link a second time: %v", err)
	}

	// New channels go there, and back again takes no confirmation.
	r.alerts.channels = nil
	if _, err := r.post(r.h.ChannelAdd, bobCookie, "/app/channels", url.Values{"kind": {ChannelEmail}}, ""); err != nil {
		t.Fatal(err)
	}

	if got := r.emails(bob.TeamID); !slices.Equal(got, []string{"bob@example.org"}) {
		t.Errorf("a new channel goes to %v", got)
	}

	if out, err := r.post(r.h.AlertEmailReset, bobCookie, "/app/settings/alert-email/reset", nil, ""); err != nil || location(t, out) != "/app/settings?msg=alert_reset" {
		t.Fatalf("going back: %v, %v", out, err)
	}

	if got := r.emails(bob.TeamID); !slices.Equal(got, []string{"bob@example.com"}) || r.look(bobCookie).AlertEmail != "" {
		t.Errorf("after going back alerts go to %v", got)
	}
}

// The first alert's own channel goes to the confirmed address too.
func TestI62TheFirstChannelGoesToTheAlertAddress(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")

	if _, err := r.h.Profiles.AskAlertEmail(r.ctx, s.UserID, "ops@example.org", "1.1.1.1"); err != nil {
		t.Fatal(err)
	}

	if _, err := r.confirmAlert(r.alertToken()); err != nil {
		t.Fatal(err)
	}

	if page := r.pages(cookie, "/app/alerts"); !strings.Contains(page, "Your first alert adds your alert email.") {
		t.Error("the alerts page names another address")
	}

	if _, err := r.post(r.h.AlertAdd, cookie, "/app/alerts", url.Values{"service": {"openai"}}, ""); err != nil {
		t.Fatal(err)
	}

	if got := r.emails(s.TeamID); !slices.Equal(got, []string{"ops@example.org"}) {
		t.Fatalf("the first channel goes to %v", got)
	}
}

// A link dies after 24 hours, when it is cancelled and when a newer one is
// sent; a form of another site cannot confirm; and a wrong token is refused.
func TestI62WhatTheLinkRefuses(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")

	ask := func(email string) string {
		t.Helper()

		if _, err := r.h.Profiles.AskAlertEmail(r.ctx, s.UserID, email, "1.1.1.1"); err != nil {
			t.Fatal(err)
		}

		return r.alertToken()
	}

	refused := func(what, token string) {
		t.Helper()

		out, err := r.confirmAlert(token)
		if statusOf(err) != http.StatusBadRequest || !strings.Contains(html(t, out), "Address not confirmed") {
			t.Errorf("%s: %v", what, err)
		}

		if now := r.look(cookie); now.AlertEmail != "" {
			t.Fatalf("%s: it was confirmed all the same", what)
		}
	}

	refused("no token", "")
	refused("an unknown token", "nope")

	first := ask("one@example.org")

	if _, err := r.post(r.h.AlertEmailAgain, cookie, "/app/settings/alert-email/again", nil, ""); err != nil || r.mail.last().To != "one@example.org" {
		t.Fatalf("send again: %v, to %s", err, r.mail.last().To)
	}

	second := r.alertToken()
	refused("the link before Send again", first)

	if _, err := r.post(r.h.AlertEmailCancel, cookie, "/app/settings/alert-email/cancel", nil, ""); err != nil {
		t.Fatal(err)
	}

	refused("a cancelled link", second)

	if _, err := r.post(r.h.AlertEmailAgain, cookie, "/app/settings/alert-email/again", nil, ""); statusOf(err) != http.StatusBadRequest {
		t.Errorf("send again with nothing waiting: %v", err)
	}

	late := ask("two@example.org")
	r.clk.add(AlertEmailTTL)
	refused("a day later", late)

	// Another site's form, with the cookie in place.
	token := ask("three@example.org")
	ex := exchange("", url.Values{})
	ex.Header.Set("Cookie", alertLinkCookie+"="+token)
	ex.Header.Set("Sec-Fetch-Site", "cross-site")

	if _, err := r.req(r.h.AlertEmailConfirm, ex, ""); statusOf(err) != http.StatusForbidden || r.look(cookie).AlertEmail != "" {
		t.Errorf("a cross-site confirm: %v", err)
	}

	// The browser that did not keep the cookie.
	if _, err := r.req(r.h.AlertEmailConfirm, exchange("", url.Values{}), ""); statusOf(err) != http.StatusBadRequest {
		t.Errorf("no cookie: %v", err)
	}
}

// Asking sends mail to an address that may be a stranger's, so it is limited
// by person, by address and by where it comes from. What is refused is shown
// with the typed address still in the field.
func TestI62AskingIsLimitedAndChecked(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, ada := r.signIn("ada@example.com")

	ask := func(user uint64, email, ip string) error {
		_, err := r.h.Profiles.AskAlertEmail(r.ctx, user, email, ip)

		return err
	}

	many := func(what string, allowed int, next func(i int) error) {
		t.Helper()

		for i := range allowed {
			if err := next(i); err != nil {
				t.Fatalf("%s, request %d: %v", what, i+1, err)
			}
		}

		if err := next(allowed); !errors.Is(err, ErrTooMany) {
			t.Errorf("%s: request %d: %v, want a refusal", what, allowed+1, err)
		}

		r.clk.add(2 * time.Hour)
	}

	num := func(i int) string { return string(rune('a' + i)) }

	users := make([]uint64, 11)
	for i := range users {
		_, s := r.signIn("u" + num(i) + "@example.com")
		users[i] = s.UserID
	}

	many("one person", 5, func(i int) error { return ask(ada.UserID, num(i)+"@example.org", "10.0.0."+num(i)) })
	many("one address", 3, func(i int) error { return ask(users[i], "victim@example.org", "10.0.1."+num(i)) })
	many("one visitor address", 10, func(i int) error { return ask(users[i], num(i)+"@example.net", "10.0.2.1") })

	for typed, want := range map[string]string{
		"not an address": "does not look like an email address", "ada@example.com": "already go to that address",
	} {
		out, err := r.post(r.h.AlertEmailAsk, cookie, "/app/settings/alert-email", url.Values{"email": {typed}}, "")
		if statusOf(err) != http.StatusBadRequest {
			t.Fatalf("%q: %v", typed, err)
		}

		if page := html(t, out); !strings.Contains(page, want) || !strings.Contains(page, `value="`+typed+`"`) {
			t.Errorf("%q: the page does not say %q with the address in the field", typed, want)
		}
	}
}

// Without mail no link can be sent: the form is not offered and refuses.
func TestI62WithoutMailNoAddressCanBeAsked(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Mailer, d.GoogleClientID, d.GoogleClientSecret = nil, "id", "secret" })
	cookie, s := r.signIn("ada@example.com")

	if page := r.pages(cookie, "/app/settings"); strings.Contains(page, `action="/app/settings/alert-email"`) || !strings.Contains(page, "cannot send email") {
		t.Error("the profile offers a form that cannot work")
	}

	ex := exchange(cookie, url.Values{"csrf": {s.CSRF}, "email": {"ops@example.org"}})
	ex.Path = "/app/settings/alert-email"

	if _, err := r.req(r.h.AlertEmailAsk, ex, ""); statusOf(err) != http.StatusBadRequest || len(r.repo.profile.links) != 0 {
		t.Errorf("asking without mail: %v", err)
	}
}

// Someone who leaves a team, or is removed from it, no longer gets its alert
// email. A mailbox another member uses too stays, and so does everyone else's.
func TestI64LeavingRemovesYourEmailChannel(t *testing.T) {
	for name, go_ := range map[string]func(r *auditRig, owner string, bob uint64, cookie string) (any, error){
		"leaves": func(r *auditRig, _ string, _ uint64, cookie string) (any, error) {
			return r.post(r.h.TeamLeave, cookie, "/app/team/leave", nil, "")
		},
		"is removed": func(r *auditRig, owner string, bob uint64, _ string) (any, error) {
			return r.post(r.h.TeamRemove, owner, "/app/team/remove", url.Values{"user": {idText(bob)}}, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAuditRig(t, 365)
			owner, ada := r.signIn("ada@example.com")
			cookie, bob := r.signIn("bob@example.com")
			r.plan(ada.TeamID, Team)
			r.invite(ada, "bob@example.com")

			if _, err := r.post(r.h.ChannelAdd, owner, "/app/channels", url.Values{"kind": {ChannelEmail}}, ""); err != nil {
				t.Fatal(err)
			}

			if _, err := r.post(r.h.ChannelAdd, cookie, "/app/channels", url.Values{"kind": {ChannelEmail}}, ""); err != nil {
				t.Fatal(err)
			}

			r.mustSwitch(cookie, ada.TeamID)

			if _, err := r.post(r.h.ChannelAdd, cookie, "/app/channels", url.Values{"kind": {ChannelEmail}}, ""); err != nil {
				t.Fatal(err)
			}

			if got := r.emails(ada.TeamID); len(got) != 2 {
				t.Fatalf("before: %v", got)
			}

			if _, err := go_(r, owner, bob.UserID, cookie); err != nil {
				t.Fatal(err)
			}

			if got := r.emails(ada.TeamID); !slices.Equal(got, []string{"ada@example.com"}) {
				t.Errorf("the team's alerts go to %v", got)
			}

			if got := r.emails(bob.TeamID); !slices.Equal(got, []string{"bob@example.com"}) {
				t.Errorf("his own team's alerts go to %v", got)
			}
		})
	}
}

// ---- deleting an account ----

func (r *auditRig) deleteForm(cookie string, form url.Values) (any, error) {
	return r.post(r.h.AccountDelete, cookie, "/app/settings/delete", form, "")
}

// The first press asks, on the server, with the whole list; it and a wrong
// address delete nothing.
func TestI63DeletingAsksFirstAndWantsTheAddress(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")

	if _, err := r.post(r.h.AlertAdd, cookie, "/app/alerts", url.Values{"service": {"openai"}}, ""); err != nil {
		t.Fatal(err)
	}

	if page := r.pages(cookie, "/app/settings"); !strings.Contains(page, `action="/app/settings/delete" class="inline"><input type="hidden" name="ask" value="1">`) {
		t.Error("the button on the profile does not ask first")
	}

	mails := r.mail.count()

	out, err := r.deleteForm(cookie, url.Values{"ask": {"1"}})
	if err != nil {
		t.Fatal(err)
	}

	_, ask, ok := strings.Cut(stdhtml.UnescapeString(html(t, out)), `id="delete-ask"`)
	ask, _, _ = strings.Cut(ask, "</form>")

	for _, want := range []string{"Delete your account?", "ada@example.com", "“ada's team”: 1 alert, 1 channel, its plan, its activity log",
		"Type ada@example.com to confirm", `name="csrf"`, "Delete my account</button>"} {
		if !ok || !strings.Contains(ask, want) {
			t.Errorf("the question lacks %q", want)
		}
	}

	if strings.Contains(ask, `name="ask"`) {
		t.Error("the answer would be asked again")
	}

	clean(t, "the question", tagsRe.ReplaceAllString(ask, " "))

	for _, typed := range []string{"", "ada", "bob@example.com"} {
		out, err := r.deleteForm(cookie, url.Values{"email": {typed}})
		if statusOf(err) != http.StatusBadRequest || !strings.Contains(html(t, out), `id="delete-error"`) {
			t.Errorf("typed %q: %v", typed, err)
		}
	}

	if out, err := r.deleteForm(cookie, url.Values{"email": {"ada@example.com"}, "csrf": {"wrong"}}); statusOf(err) != http.StatusForbidden {
		t.Errorf("without the form's token: %v, %v", out, err)
	}

	if now := r.look(cookie); now.UserID != s.UserID || r.mail.count() != mails {
		t.Error("something happened before the address was typed")
	}
}

// Deleting removes the account and what hangs on it, tells the person once,
// leaves one row that names nobody, and signs them out. The same address then
// starts a new account.
func TestI63DeletingRemovesEverythingAndSignsOut(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	other, _ := r.signIn("ada@example.com") // a second device
	_, bob := r.signIn("bob@example.com")
	r.plan(bob.TeamID, Team)
	r.invite(bob, "ada@example.com")
	r.plan(s.TeamID, Pro)

	for _, team := range []uint64{s.TeamID, bob.TeamID} {
		r.alerts.channels = append(r.alerts.channels, store.AlertChannel{ID: 90 + team, TeamID: team, Kind: ChannelEmail, Target: "ada@example.com"})
	}

	r.h.Keys.Allow(s.TeamID, Pro)

	ex := exchange(cookie, url.Values{"email": {" Ada@Example.com "}, "csrf": {s.CSRF}})
	ex.Path = "/app/settings/delete"
	r.clk.add(time.Second)

	out, err := r.req(r.h.AccountDelete, ex, "")
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	if !strings.Contains(page, "Your account is deleted") || strings.Contains(page, "Back to the dashboard") {
		t.Error("the page is not the signed-out one that says it is done")
	}

	if c := cookieNamed(ex, SessionCookie); c == nil || c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("the session cookie is %+v", c)
	}

	for _, c := range []string{cookie, other} {
		if _, err := r.h.Auth.Lookup(r.ctx, c); !errors.Is(err, ErrNoSession) {
			t.Errorf("a session still works: %v", err)
		}
	}

	if _, ok, _ := r.repo.TeamByID(r.ctx, s.TeamID); ok || len(r.alerts.channels) != 0 {
		t.Errorf("the team or a channel to the address is left: %v", r.alerts.channels)
	}

	if err := r.h.Keys.Flush(r.ctx); err != nil || len(r.repo.usage) != 0 {
		t.Errorf("a count was written for a team that is gone: %v", r.repo.usage)
	}

	if m := r.mail.last(); m.To != "ada@example.com" || m.Subject != "Your OpenSI Health account was deleted" {
		t.Errorf("the last mail is %q to %s", m.Subject, m.To)
	}

	rows := r.audit.all()
	if last := rows[len(rows)-1]; last.Action != ActAccountDeleted || last.TeamID != 0 || last.ActorUserID != 0 || last.TargetID != "" || last.Detail != "{}" {
		t.Errorf("the row that stays says more than that an account was deleted: %+v", last)
	}

	_, again := r.signIn("ada@example.com")
	if again.UserID == s.UserID || again.TeamID == s.TeamID || again.Plan != Free || again.AlertEmail != "" {
		t.Errorf("signing in again gave the old account: %+v", again)
	}
}

// The list names every part an account has: the alert address, what each team
// holds, and the seats in other people's teams.
func TestI63TheListNamesWhatGoes(t *testing.T) {
	got := strings.Join(goes(store.Holdings{
		Email: "ada@example.com", AlertEmail: "ops@example.org", Member: []string{"Bob's team"}, Apps: 1, Claims: 1,
		Owned: []store.OwnedTeam{{Name: "A", Alerts: 3, Channels: 1, Checks: 2, Services: 4, Keys: 1}, {Name: "B"}},
	}), "\n")

	for _, want := range []string{"ada@example.com, your alert address ops@example.org", "“A”: 3 alerts, 1 channel, 4 services of your own, 2 checks of your own calls, 1 API key, its plan",
		"The access of 1 connected app.", "Your 1 claim to a service, with the corrections you sent.",
		"“B”: its plan", "Your seat in “Bob's team”, and its alert email to you.", "weekly email, waitlist entries"} {
		if !strings.Contains(got, want) {
			t.Errorf("the list lacks %q:\n%s", want, got)
		}
	}

	clean(t, "the list", got)
}

// An owner whose team has other people, or is still paying, is told what to
// do first. The same is asked again as it deletes.
func TestI63WhatStopsADelete(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Team)
	r.invite(s, "bob@example.com")

	refused := func(want ...string) {
		t.Helper()

		for _, form := range []url.Values{{"ask": {"1"}}, {"email": {"ada@example.com"}}} {
			out, err := r.deleteForm(cookie, form)
			if statusOf(err) != http.StatusBadRequest {
				t.Fatalf("%v: %v, want a refusal", form, err)
			}

			page := stdhtml.UnescapeString(html(t, out))
			for _, w := range want {
				if !strings.Contains(page, w) {
					t.Errorf("%v: the page lacks %q", form, w)
				}
			}

			if strings.Contains(page, `id="delete-ask"`) {
				t.Errorf("%v: it asks what it would refuse", form)
			}
		}
	}

	refused("“ada's team” is your team and has 1 other member", "Remove them first")

	bob, _, _ := r.repo.UserByEmail(r.ctx, "bob@example.com")
	if _, err := r.repo.RemoveMember(r.ctx, s.TeamID, bob.ID); err != nil {
		t.Fatal(err)
	}

	for _, st := range []string{"active", "trialing", "past_due", "pending", "halted", "paused"} {
		r.repo.subs[s.TeamID] = store.Subscription{TeamID: s.TeamID, Provider: Dodo, Status: st, CurrentPeriodEnd: time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC)}
		refused("has a paid plan that can still be charged", "Billing page")
	}

	// Cancelled at the period's end with a payment still owed: it is tried.
	r.repo.subs[s.TeamID] = store.Subscription{TeamID: s.TeamID, Provider: Dodo, Status: "past_due", CancelAtPeriodEnd: true}
	refused("has a paid plan that can still be charged")

	// A plan that has ended stops nothing.
	for _, ended := range []store.Subscription{
		{Provider: Dodo, Status: "cancelled"}, {Provider: Stripe, Status: "paused"}, {Provider: Dodo, Status: "active", CancelAtPeriodEnd: true},
	} {
		if stillPaying(ended) {
			t.Errorf("%+v stops a delete", ended)
		}
	}

	// Nor does one that was cancelled and runs until the end of its period.
	r.repo.subs[s.TeamID] = store.Subscription{TeamID: s.TeamID, Provider: Dodo, Status: "active", CancelAtPeriodEnd: true}

	if _, err := r.deleteForm(cookie, url.Values{"email": {"ada@example.com"}}); err != nil {
		t.Fatalf("after the plan ended: %v", err)
	}
}

// An API key is a team's, not a person's: a request with one and no session
// is sent to the sign-in page, and nothing under /api deletes an account.
func TestI63AnAPIKeyCannotDeleteAnAccount(t *testing.T) {
	r := newAuditRig(t, 365)
	_, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Pro)

	key, err := r.h.Keys.Create(r.ctx, s.TeamID, Pro, "ci")
	if err != nil {
		t.Fatal(err)
	}

	ex := exchange("", url.Values{"email": {"ada@example.com"}, "csrf": {s.CSRF}})
	ex.Path = "/app/settings/delete"
	ex.Header.Set("X-API-Key", key)
	ex.Header.Set("Authorization", "Bearer "+key)

	out, err := r.req(r.h.AccountDelete, ex, "")
	if err != nil || !strings.HasPrefix(location(t, out), "/signin") || len(r.repo.users) != 1 {
		t.Fatalf("with an API key: %v, %v", out, err)
	}
}

// Every form of the profile needs a session and its token.
func TestProfileFormsNeedTheSessionAndItsToken(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, _ := r.signIn("ada@example.com")

	for path, h := range map[string]gofr.Handler{
		"/app/settings/time-zone": r.h.TimeZoneSet, "/app/settings/alert-email": r.h.AlertEmailAsk,
		"/app/settings/alert-email/again": r.h.AlertEmailAgain, "/app/settings/alert-email/cancel": r.h.AlertEmailCancel,
		"/app/settings/alert-email/reset": r.h.AlertEmailReset, "/app/settings/delete": r.h.AccountDelete,
	} {
		if out, err := r.req(h, exchange("", url.Values{}), ""); err != nil || !strings.HasPrefix(location(t, out), "/signin") {
			t.Errorf("%s signed out: %v, %v", path, out, err)
		}

		if _, err := r.post(h, cookie, path, url.Values{"csrf": {"wrong"}, "email": {"ada@example.com"}}, ""); statusOf(err) != http.StatusForbidden {
			t.Errorf("%s without the token: %v", path, err)
		}

		if got := routeOf(path); got != path {
			t.Errorf("the audit log keeps %s as %s", path, got)
		}
	}
}

// The page says that a last email was sent only when it was.
func TestI63TheLastEmailIsNamedOnlyWhenItWasSent(t *testing.T) {
	const last = "We sent one last email to say so."

	for name, c := range map[string]struct {
		down error
		mail bool
		says bool
	}{
		"sent":                     {nil, true, true},
		"the mail service is down": {errors.New("mail service is down"), true, false},
		"there is no mail service": {nil, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAuditRig(t, 365)
			cookie, _ := r.signIn("ada@example.com")
			r.mail.down, r.h.caps.Mail = c.down, c.mail

			out, err := r.deleteForm(cookie, url.Values{"email": {"ada@example.com"}})
			if err != nil {
				t.Fatal(err)
			}

			page := html(t, out)
			if !strings.Contains(page, "Your account is deleted") || !strings.Contains(page, "Signing in with the same address again") || strings.Contains(page, last) != c.says {
				t.Errorf("names the email: %v, want %v", strings.Contains(page, last), c.says)
			}
		})
	}
}

// Settings names every way to sign in that works here.
func TestTheProfileNamesTheWaysToSignIn(t *testing.T) {
	for want, c := range map[string][2]bool{ // mail, Google
		"<dd>Email link</dd>": {true, false}, "<dd>Email link or Google</dd>": {true, true}, "<dd>Google</dd>": {false, true},
	} {
		r := newAuditRig(t, 365)
		cookie, _ := r.signIn("ada@example.com")
		r.h.caps.Mail, r.h.caps.Google = c[0], c[1]

		if page := r.pages(cookie, "/app/settings"); !strings.Contains(page, want) {
			t.Errorf("mail %v, Google %v: the profile lacks %q", c[0], c[1], want)
		} else if strings.Contains(page, `href="/app/password"`) != c[0] {
			t.Errorf("mail %v: a password is offered or missing", c[0])
		}
	}
}

// The channels page says that nothing is sent to someone who left the team,
// offers the removal and no test, and the alerts page does not count it.
func TestI64AFormerMembersChannelIsShown(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.d.Alerts = scopedAlerts{fakeAlerts: r.alerts}
	r.h.SetChannelTest(func(context.Context, uint64, uint64, Plan) error { return nil })

	cookie, s := r.signIn("ada@example.com")
	at := time.Date(2026, 12, 18, 11, 22, 0, 0, time.UTC)
	gone := store.AlertChannel{ID: 1, TeamID: s.TeamID, Kind: ChannelEmail, Target: "bob@example.com", Left: true, LastStatus: store.DeliverySent, LastAt: at}
	r.alerts.channels = []store.AlertChannel{gone, {ID: 2, TeamID: s.TeamID, Kind: ChannelEmail, Target: "ops@example.com"}}
	r.alerts.rules = []store.AlertRule{{ID: 5, TeamID: s.TeamID, ServiceID: 1, Kind: store.RuleStatus, Channels: []uint64{1}}}

	words := func(page string) string { return strings.Join(strings.Fields(tagsRe.ReplaceAllString(page, " ")), " ") }

	page := r.pages(cookie, "/app/channels")
	if w := words(page); !strings.Contains(w, "Not sent This person left the team.") || strings.Contains(w, "Delivered") {
		t.Errorf("channels page: %s", w)
	}

	for want, there := range map[string]bool{"/app/channels/1/delete": true, "/app/channels/1/test": false, "/app/channels/2/test": true} {
		if strings.Contains(page, `action="`+want+`"`) != there {
			t.Errorf("%s offered: %v", want, !there)
		}
	}

	// An alert that goes to them alone goes nowhere.
	if w, nowhere := sentTo([]uint64{1}, r.alerts.channels); w != "Nowhere" || !nowhere {
		t.Errorf("sentTo = %q, %v", w, nowhere)
	}

	if text, _ := sentResult(s, store.SentAlert{Status: store.DeliveryLeft, Kind: ChannelEmail}, at); text != "Not sent: this person left the team" {
		t.Errorf("history: %q", text)
	}

	r.alerts.channels = []store.AlertChannel{gone}
	if w := words(r.pages(cookie, "/app/alerts")); !strings.Contains(w, "No alert is sent: your channels go only to people who left the team. Add one under Channels.") {
		t.Errorf("alerts page: %s", w)
	}

	// The first alert adds the visitor's own address, as with no channel.
	if ok, err := r.h.firstChannel(context.Background(), s); !ok || err != nil {
		t.Errorf("firstChannel = %v, %v", ok, err)
	}
}
