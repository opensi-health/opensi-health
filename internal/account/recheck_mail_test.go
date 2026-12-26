package account

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// sharedAlerts is two people whose alerts go to one mailbox, ada having
// confirmed it first and bob last, and the stop link of an email to it.
type sharedAlerts struct {
	*auditRig
	ada, bob *Session
}

func newSharedAlerts(t *testing.T) sharedAlerts {
	t.Helper()

	r := newAuditRig(t, 365)
	r.h.Profiles.secret = "a-secret"
	out := sharedAlerts{auditRig: r}
	cookie, ada := r.signIn("ada@example.com")
	out.ada = ada
	out.confirmShared(cookie)

	cookie, out.bob = r.signIn("bob@example.com")
	out.confirmShared(cookie)

	return out
}

func (r sharedAlerts) confirmShared(cookie string) {
	r.t.Helper()
	r.clk.add(25 * time.Hour)

	if _, err := r.post(r.h.AlertEmailAsk, cookie, "/app/settings/alert-email", url.Values{"email": {"ops@example.org"}}, ""); err != nil {
		r.t.Fatal(err)
	}

	if _, err := r.confirmAlert(r.alertToken()); err != nil {
		r.t.Fatal(err)
	}
}

func (r sharedAlerts) token() string {
	r.t.Helper()

	link, ok := r.h.Profiles.stopURL(r.ctx, "ops@example.org")
	if !ok {
		r.t.Fatal("no stop link")
	}

	u, err := url.Parse(link)
	if err != nil {
		r.t.Fatal(err)
	}

	return u.Query().Get("token")
}

func (r sharedAlerts) alertsTo(s *Session) string {
	r.t.Helper()

	p, err := r.h.Profiles.Get(r.ctx, s.UserID)
	if err != nil {
		r.t.Fatal(err)
	}

	return p.AlertEmail
}

// Everyone whose alerts a link stops is told at their sign-in address, from
// the alerts' share of the day, and the log does not say they did it.
func TestStoppingAlertsTellsEachSignInAddress(t *testing.T) {
	r := newSharedAlerts(t)

	for _, s := range []*Session{r.ada, r.bob} {
		r.plan(s.TeamID, Pro)
		r.alerts.channels = append(r.alerts.channels, store.AlertChannel{
			ID: s.UserID, TeamID: s.TeamID, Kind: ChannelEmail, Target: "ops@example.org"})
	}

	taken := 0
	r.h.Profiles.SetTakeNotice(func(context.Context) (func(), bool) { taken++; return func() { taken-- }, true })

	before := r.mail.count()

	if ok, err := r.h.Profiles.StopAlertEmail(r.ctx, r.token()); !ok || err != nil {
		t.Fatal(ok, err)
	}

	told := map[string]string{}
	for _, m := range r.mail.sent[before:] {
		told[m.To] = m.Text
	}

	for _, to := range []string{"ada@example.com", "bob@example.com"} {
		if !strings.Contains(told[to], "Somebody pressed the link that stops alerts in an email to o***@example.org. So your alerts come to this address") {
			t.Errorf("%s was told %q", to, told[to])
		}
	}

	if len(told) != 2 || taken != 2 {
		t.Errorf("%d emails, %d taken from the day", len(told), taken)
	}

	said := 0

	for _, row := range r.audit.rows {
		if row.Action == ActAlertEmail && strings.Contains(row.Detail, methodStopLink) {
			said++

			if row.ActorUserID != 0 {
				t.Errorf("the log says person %d did it", row.ActorUserID)
			}
		}
	}

	if said != 2 {
		t.Errorf("%d rows say the link stopped it, want 2", said)
	}
}

// failingReset is a repository that cannot move one person's alerts.
type failingReset struct {
	ProfileRepo
	user uint64
}

func (f *failingReset) ResetAlertEmail(ctx context.Context, userID uint64, now time.Time) (store.AlertEmailChange, error) {
	if userID == f.user {
		return store.AlertEmailChange{}, errors.New("database is away")
	}

	return f.ProfileRepo.ResetAlertEmail(ctx, userID, now)
}

// Whichever person's move fails, the link still works for the rest.
func TestAStopThatFailedHalfWayCanBePressedAgain(t *testing.T) {
	for _, first := range []bool{true, false} {
		r := newSharedAlerts(t)
		token := r.token()

		who := r.bob
		if first {
			who = r.ada
		}

		real := r.h.Profiles.repo
		r.h.Profiles.repo = &failingReset{ProfileRepo: real, user: who.UserID}

		if _, err := r.h.Profiles.StopAlertEmail(r.ctx, token); err == nil {
			t.Fatal("the failure was not reported")
		}

		r.h.Profiles.repo = real

		if ok, err := r.h.Profiles.StopAlertEmail(r.ctx, token); !ok || err != nil {
			t.Fatalf("%s failed, pressed again: %v, %v", who.Email, ok, err)
		}

		if a, b := r.alertsTo(r.ada), r.alertsTo(r.bob); a != "" || b != "" {
			t.Errorf("alerts still go to %q and %q", a, b)
		}
	}
}

func TestAnOldStopLinkDoesNotUndoANewConfirmation(t *testing.T) {
	r := newSharedAlerts(t)
	old := r.token()

	// bob, whom the link names, moves away and confirms the address again.
	if err := r.h.Profiles.UseSigninEmail(r.ctx, r.bob.UserID); err != nil {
		t.Fatal(err)
	}

	cookie, _ := r.signIn("bob@example.com")
	r.confirmShared(cookie)

	if ok, err := r.h.Profiles.StopAlertEmail(r.ctx, old); ok || err != nil {
		t.Fatalf("the old link was taken: %v, %v", ok, err)
	}

	// Nor does a link stop somebody who confirmed after it was made.
	made := r.token()
	cookie, carol := r.signIn("carol@example.com")
	r.confirmShared(cookie)

	if ok, err := r.h.Profiles.StopAlertEmail(r.ctx, made); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if r.alertsTo(r.bob) != "" || r.alertsTo(carol) != "ops@example.org" {
		t.Errorf("bob's go to %q, carol's to %q", r.alertsTo(r.bob), r.alertsTo(carol))
	}
}

// day counts the emails taken from it and not handed back.
type day struct {
	used  int
	empty bool
}

func (d *day) take(context.Context) (func(), bool) {
	if d.empty {
		return nil, false
	}

	d.used++

	return func() { d.used-- }, true
}

func TestAnAlertLinkThatIsNotSentIsNotCounted(t *testing.T) {
	r := newAuditRig(t, 365)
	_, s := r.signIn("ada@example.com")
	d := &day{}
	r.h.Profiles.SetTakeMail(d.take)

	ask := func() error {
		r.clk.add(61 * time.Minute)
		_, err := r.h.Profiles.AskAlertEmail(r.ctx, s.UserID, "ops@example.org", "192.0.2.1")

		return err
	}

	// Refused for want of room, then not sent: neither counts.
	for _, full := range []bool{true, false} {
		d.empty, r.mail.down = full, errors.New("mail is down")

		for range alertLinksAPerson + 1 {
			if err := ask(); errors.Is(err, ErrManyAlertLinks) || err == nil {
				t.Fatalf("no room %v: %v", full, err)
			}
		}
	}

	r.mail.down = nil

	if err := ask(); err != nil || d.used != 1 {
		t.Errorf("after the failures: %v, %d emails taken", err, d.used)
	}
}

func TestASignInEmailThatIsNotSentIsNotCounted(t *testing.T) {
	r := newAuditRig(t, 365)
	d := &day{}
	r.h.Auth.SetTakeMail(d.take)

	ask := func() error {
		r.clk.add(MagicLinkTTL + time.Second)

		return r.h.Auth.RequestMagicLink(r.ctx, "new@example.com", "192.0.2.9")
	}

	for _, full := range []bool{true, false} {
		d.empty, r.mail.down = full, errors.New("mail is down")

		for range mailsAPair + 1 {
			if err := ask(); errors.Is(err, ErrManyMails) || err == nil {
				t.Fatalf("no room %v: %v", full, err)
			}
		}
	}

	r.mail.down = nil

	if err := ask(); err != nil || d.used != 1 {
		t.Errorf("after the failures: %v, %d emails taken", err, d.used)
	}
}

func TestAnInvitationOrDeletionEmailThatIsNotSentIsNotCounted(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Team)

	d := &day{}
	r.h.SetTakeInviteMail(d.take)
	r.h.Profiles.SetTakeMail(d.take)
	r.mail.down = errors.New("mail is down")

	for i := range invitesATeam + 1 {
		to := fmt.Sprintf("m%d@example.com", i)
		if _, err := r.h.invite(r.ctx, r.look(cookie), to); err == nil {
			t.Fatalf("invitation %d: no error although the mail is down", i)
		}

		u, _, _ := r.repo.UserByEmail(r.ctx, to)
		if _, err := r.post(r.h.TeamRemove, cookie, "/app/team/remove", url.Values{"user": {idText(u.ID)}}, ""); err != nil {
			t.Fatal(err)
		}
	}

	r.mail.down = nil

	if mailed, err := r.h.invite(r.ctx, r.look(cookie), "last@example.com"); !mailed || err != nil || d.used != 1 {
		t.Errorf("after the failures: mailed %v, %v, %d emails taken", mailed, err, d.used)
	}

	_, gone := r.signIn("gone@example.com")
	r.mail.down = errors.New("mail is down")

	if told, err := r.h.Profiles.DeleteAccount(r.ctx, gone.UserID, "gone@example.com"); told || err != nil || d.used != 1 {
		t.Errorf("deletion: told %v, %v, %d emails taken", told, err, d.used)
	}
}

// Sign-in emails, alert links and the weekly email's confirm mail are counted
// together for one network.
func TestOneNetworkHasOneCountOfEmailsADay(t *testing.T) {
	r := newAuditRig(t, 365)
	_, s := r.signIn("ada@example.com")

	const ip = "192.0.2.50"

	r.clk.add(25 * time.Hour)

	if err := r.h.Newsletter.Subscribe(r.ctx, "reader@example.com", ip); err != nil {
		t.Fatal(err)
	}

	for i := range mailsANetwork - 1 {
		r.clk.add(MagicLinkTTL + time.Second)

		if err := r.h.Auth.RequestMagicLink(r.ctx, fmt.Sprintf("p%d@example.com", i), ip); err != nil {
			t.Fatalf("sign-in %d: %v", i, err)
		}
	}

	if _, err := r.h.Profiles.AskAlertEmail(r.ctx, s.UserID, "ops@example.org", ip); !errors.Is(err, ErrManyAlertLinks) {
		t.Errorf("an alert link past the network's emails of the day: %v", err)
	}

	if err := r.h.Newsletter.Subscribe(r.ctx, "second@example.com", ip); !errors.Is(err, errManyConfirms) {
		t.Errorf("a confirm email past the network's emails of the day: %v", err)
	}
}
