package account

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// One network, however many addresses it has, takes only its share of the
// hashes a minute gives to browsers we do not know.
func TestOneNetworkTakesOnlyItsShareOfTheHashes(t *testing.T) {
	r := pwRig(t)
	owner := r.browser(t)
	owner.signUp("ada@example.com", goodOne)
	r.clk.add(pwWindow)

	a, ctx := r.h.Auth, context.Background()
	taken := 0

	// A /48: every try from another /64 and at another address.
	for i := range hashMinute {
		_, err := a.PasswordSignIn(ctx, fmt.Sprintf("x%d@example.com", i), goodOne, fmt.Sprintf("2001:db8:7:%x::1", i), "")
		if errors.Is(err, ErrBadPassword) {
			taken++
		}
	}

	if taken != hashSiteMinute || hashSiteMinute > hashMinute/4 {
		t.Errorf("one network had %d of %d hashes", taken, hashMinute)
	}

	if _, err := a.RequestAccount(ctx, "new@example.com", goodOne, "2001:db8:7:ffff::1", ""); !errors.Is(err, errNetworkBusy) {
		t.Errorf("an account asked from the same network: %v", err)
	}

	if _, err := a.PasswordSignIn(ctx, "other@example.com", goodOne, "2001:db8:8::1", ""); !errors.Is(err, ErrBadPassword) {
		t.Errorf("another network: %v", err)
	}

	if _, err := a.PasswordSignIn(ctx, "ada@example.com", goodOne, "2001:db8:7::2", owner.jar[knownCookie]); err != nil {
		t.Errorf("a browser that was signed in before, from that network: %v", err)
	}
}

// A try that the network's share refuses says why, and uses up none of the
// tries of the connection or of the address.
func TestATryTheNetworksShareRefusesIsNotCounted(t *testing.T) {
	r := pwRig(t)
	a, ctx := r.h.Auth, context.Background()

	for i := range hashSiteMinute {
		_, _ = a.PasswordSignIn(ctx, fmt.Sprintf("x%d@example.com", i), goodOne, "10.8.0.1", "")
	}

	// Without a mark, and with one that does not hold.
	for _, mark := range []string{"", "not-a.mark"} {
		for range pwFromTries + pwAddress {
			if _, err := a.PasswordSignIn(ctx, "ada@example.com", goodOne, "10.8.0.1", mark); !errors.Is(err, errNetworkBusy) {
				t.Fatalf("past the share: %v", err)
			}
		}

		for range pwFromTries {
			if _, err := a.RequestAccount(ctx, "ada@example.com", goodOne, "10.8.0.1", ""); !errors.Is(err, errNetworkBusy) {
				t.Fatalf("an account past the share: %v", err)
			}
		}
	}

	if want := "Too many sign-ins at once from your network. Try again in a minute."; errNetworkBusy.Error() != want {
		t.Errorf("it says %q", errNetworkBusy.Error())
	}

	r.clk.add(time.Minute)

	// All the connection's tries at the address are still there.
	for i := range pwTries {
		if _, err := a.PasswordSignIn(ctx, "ada@example.com", goodOne, "10.8.0.1", ""); !errors.Is(err, ErrBadPassword) {
			t.Fatalf("try %d a minute later: %v", i+1, err)
		}
	}

	r.clk.add(time.Minute)

	if _, err := a.RequestAccount(ctx, "new@example.com", goodOne, "10.8.0.1", ""); errors.Is(err, errNetworkBusy) {
		t.Errorf("an account a minute later: %v", err)
	}
}

func TestPasswordsMadeOfOurNamesOrDoubledWords(t *testing.T) {
	for _, p := range []string{
		"opensihealth2026", "opensi-health-1", "0pens!-h3alth-1", "0pen$!he@lth", "OpenSI Health!", "password password", "password-password",
		"dragon.dragon", "correcthorse", "Correct Horse 1", "ilovemydog1", "I love my dog", "iloveyousophie",
	} {
		if GoodPassword(p, "ada@example.com") == nil {
			t.Errorf("%q was accepted", p)
		}
	}

	for _, p := range []string{goodOne, "purple tractor winter", "my opensi password is a long tale", "i love the sea at dawn"} {
		if err := GoodPassword(p, "ada@example.com"); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
}

func TestANewPasswordSaysToCheckAppsAndKeys(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)
	b.signUp("ada@example.com", goodOne)

	m := passwordMail("ada@example.com", "https://health.example/f", false, r.clk.now())
	for _, part := range []string{m.Text, m.HTML} {
		if !strings.Contains(part, "check your connected apps and API keys") {
			t.Errorf("the email does not say it:\n%s", part)
		}
	}

	page, _, err := b.do(r.h.PasswordPage, nil, nil)
	if err != nil || !strings.Contains(page, "also check your connected apps and API keys") {
		t.Errorf("the page does not say it: %v", err)
	}
}

// The email that a way to sign in was changed is counted by its own count.
func TestTheNoticeHasItsOwnCount(t *testing.T) {
	r := pwRig(t)
	b := r.browser(t)
	b.signUp("ada@example.com", goodOne)

	r.h.Auth.SetTakeMail(mailRoom(new(bool)))
	room := true
	r.h.Auth.SetTakeNotice(mailRoom(&room))

	mails := r.mail.count()

	if _, err := r.h.Auth.ChangePassword(context.Background(), b.session(), "", "another-fine-one", true); err != nil {
		t.Fatal(err)
	}

	if r.mail.count() != mails+1 || !strings.Contains(r.mail.last().Subject, "password was set") {
		t.Errorf("%d emails", r.mail.count()-mails)
	}
}

// The day moved to B and back to A: each email has a name of its own, so the
// mail service sends each. One handed over again after it failed keeps its.
func TestEachEmailAboutAFreeProHasItsOwnName(t *testing.T) {
	r := newFreeRig(t)

	if _, err := r.press("do", "give-mail", "email", "ada@example.com", "last", "2026-12-31"); err != nil {
		t.Fatal(err)
	}

	id := idText(r.one().ID)

	for _, last := range []string{"2027-01-31", "2026-12-31"} {
		r.clk.add(1)

		if _, err := r.press("do", "change", "id", id, "last", last, "note", ""); err != nil {
			t.Fatal(err)
		}

		if _, err := r.press("do", "mail", "id", id); err != nil {
			t.Fatal(err)
		}
	}

	keys := map[string]bool{}
	for _, m := range r.mail.sent {
		keys[m.Key] = true
	}

	if len(r.mail.sent) != 3 || len(keys) != 3 {
		t.Errorf("%d emails under %d names", len(r.mail.sent), len(keys))
	}

	f := r.one()
	if a, b := freeProMail(f, freeProLetter{SignIn: "u"}).Key, freeProMail(f, freeProLetter{SignIn: "u"}).Key; a != b || a == "" {
		t.Errorf("the same email has two names: %q, %q", a, b)
	}
}

// movingDay changes the last day right after it was read.
type movingDay struct {
	freeProStore
	move func()
}

func (m *movingDay) FreeProByID(ctx context.Context, id uint64) (store.FreePro, bool, error) {
	f, ok, err := m.freeProStore.FreeProByID(ctx, id)

	if move := m.move; move != nil {
		m.move = nil
		move()
	}

	return f, ok, err
}

func TestNoEmailNamesADayThatWasJustMoved(t *testing.T) {
	r := newFreeRig(t)

	if _, err := r.press("do", "give", "email", "ada@example.com", "last", "2026-12-31"); err != nil {
		t.Fatal(err)
	}

	row := r.repo.free[0]
	repo := r.h.FreePros.repo
	moving := &movingDay{freeProStore: repo}
	r.h.FreePros.repo = moving

	// openFreePro reads first, then the send reads: the day moves after that.
	reads := 0
	var move func()
	move = func() {
		if reads++; reads < 2 {
			moving.move = move

			return
		}

		row.EndsAt = row.EndsAt.AddDate(0, 0, 7)
	}
	moving.move = move

	page, err := r.press("do", "mail", "id", idText(row.ID))
	if len(r.mail.sent) != 0 || !strings.Contains(page, "changed just now") {
		t.Errorf("%d emails, %v", len(r.mail.sent), err)
	}
}
