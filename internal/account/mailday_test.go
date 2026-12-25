package account

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Links that confirm an alert address come out of the day's emails, and are
// limited by person, by address and by network.
func TestAlertAddressLinksHaveADaysLimit(t *testing.T) {
	r := newAuditRig(t, 365)

	// An hour apart, so that the hourly limits play no part.
	ask := func(userEmail, to, ip string) error {
		r.clk.add(61 * time.Minute)
		_, who := r.signIn(userEmail)
		_, err := r.h.Profiles.AskAlertEmail(r.ctx, who.UserID, to, ip)

		return err
	}

	for i := range alertLinksAPerson {
		if err := ask("ada@example.com", fmt.Sprintf("a%d@example.org", i), "192.0.2.1"); err != nil {
			t.Fatal(err)
		}
	}

	if err := ask("ada@example.com", "more@example.org", "192.0.2.2"); !errors.Is(err, ErrManyAlertLinks) {
		t.Errorf("one person past their limit: %v", err)
	}

	for i := range alertLinksAnAddress {
		if err := ask(fmt.Sprintf("u%d@example.com", i), "shared@example.org", "192.0.2.3"); err != nil {
			t.Fatal(err)
		}
	}

	if err := ask("v@example.com", "shared@example.org", "192.0.2.4"); !errors.Is(err, ErrManyAlertLinks) {
		t.Errorf("one address past its limit: %v", err)
	}

	for i := range mailsANetwork {
		ip := fmt.Sprintf("2001:db8:1:%x::1", i)
		if err := ask(fmt.Sprintf("n%d@example.com", i), fmt.Sprintf("n%d@example.org", i), ip); err != nil {
			t.Fatal(err)
		}
	}

	if err := ask("w@example.com", "w@example.org", "2001:db8:1:ffff::1"); !errors.Is(err, ErrManyAlertLinks) {
		t.Errorf("one network past its limit: %v", err)
	}

}

// With no room in the day's emails nothing is sent and nothing is stored, and
// a deletion still succeeds without saying an email went.
func TestNoRoomInTheDaysEmails(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")

	room := true
	r.h.Profiles.SetTakeMail(mailRoom(&room))

	if _, err := r.h.Profiles.AskAlertEmail(r.ctx, s.UserID, "kept@example.org", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}

	room = false
	mails := r.mail.count()

	if _, err := r.h.Profiles.AskAlertEmail(r.ctx, s.UserID, "new@example.org", "192.0.2.1"); !errors.Is(err, ErrMailFull) {
		t.Fatalf("asking with no room: %v", err)
	}

	p, err := r.h.Profiles.Get(r.ctx, s.UserID)
	if err != nil || p.Pending != "kept@example.org" || r.mail.count() != mails {
		t.Fatalf("after a refusal: pending %q, %d emails, %v", p.Pending, r.mail.count()-mails, err)
	}

	out, err := r.deleteForm(cookie, url.Values{"email": {"ada@example.com"}})
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	if !strings.Contains(page, "Your account is deleted") || strings.Contains(page, "one last email") || r.mail.count() != mails {
		t.Errorf("deleting with no room: %d emails, page:\n%s", r.mail.count()-mails, page)
	}
}

// Invitations come out of the day's emails, up to a number a day for a team
// and for an address. Past it the person is added and the page says that no
// email went.
func TestInvitationEmailsHaveADaysLimit(t *testing.T) {
	r := newAuditRig(t, 365)
	r.h.caps.Mail = true

	invite := func(owner, to string) (mailed bool) {
		t.Helper()

		cookie, s := r.signIn(owner)
		r.plan(s.TeamID, Team)

		before := r.mail.count()

		out, err := r.post(r.h.TeamInvite, cookie, "/app/team/invite", url.Values{"email": {to}}, "")
		if err != nil {
			t.Fatal(err)
		}

		mailed = r.mail.count() > before
		if got := location(t, out); strings.Contains(got, "invited_nomail") == mailed {
			t.Fatalf("mailed %v, and the page is %s", mailed, got)
		}

		return mailed
	}

	for i := range invitesAnAddress {
		if !invite(fmt.Sprintf("o%d@example.com", i), "guest@example.com") {
			t.Fatal("an invitation within the limit was not emailed")
		}
	}

	if invite("last@example.com", "guest@example.com") {
		t.Error("an address got more invitations than a day allows")
	}

	cookie, s := r.signIn("big@example.com")
	r.plan(s.TeamID, Team)

	before := r.mail.count()

	for i := range invitesATeam + 1 {
		to := fmt.Sprintf("m%d@example.com", i)
		if _, err := r.post(r.h.TeamInvite, cookie, "/app/team/invite", url.Values{"email": {to}}, ""); err != nil {
			t.Fatal(err)
		}

		// The seat is given back, so that the plan's seats do not end the loop.
		u, _, _ := r.repo.UserByEmail(r.ctx, to)
		if _, err := r.post(r.h.TeamRemove, cookie, "/app/team/remove", url.Values{"user": {idText(u.ID)}}, ""); err != nil {
			t.Fatal(err)
		}
	}

	if n := r.mail.count() - before; n != invitesATeam {
		t.Errorf("one team sent %d invitations in a day, want %d", n, invitesATeam)
	}

	r.h.SetTakeInviteMail(mailRoom(new(bool)))

	if invite("full@example.com", "someone@example.com") {
		t.Error("an invitation went with no room in the day's emails")
	}
}

// mailRoom is a day's emails that has room while *room is true.
func mailRoom(room *bool) TakeMail {
	return func(context.Context) (func(), bool) { return func() {}, *room }
}
