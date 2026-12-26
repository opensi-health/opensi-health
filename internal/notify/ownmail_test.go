package notify

import (
	"context"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// The day's emails: tests share a few, the last ones are for paying teams,
// and neither sign-ins nor alerts can take all of them from the other.
func TestTheDaysEmailsAreShared(t *testing.T) {
	ctx := context.Background()

	count := func(take func() bool) int {
		n := 0
		for n < 1000 && take() {
			n++
		}

		return n
	}

	r := newRig(t)

	if n := count(func() bool { return r.d.takeEmail(ctx, forTest) }); n != DayTests {
		t.Errorf("%d tests in a day", n)
	}

	if n := count(func() bool { return r.d.takeEmail(ctx, forFree) }); n != DailyEmailCap-PaidReserve-DayTests {
		t.Errorf("%d emails to Free after the tests", n)
	}

	if n := count(func() bool { return r.d.takeEmail(ctx, forPaid) }); n != PaidReserve {
		t.Errorf("%d emails kept for paying teams", n)
	}

	if n := count(func() bool { return r.d.TakeSignIn(ctx) }); n != ProviderDay-DailyEmailCap {
		t.Errorf("%d sign-ins after a day of alerts", n)
	}

	r = newRig(t)

	if n := count(func() bool { return r.d.TakeSignIn(ctx) }); n != ProviderDay-AlertsKept {
		t.Errorf("%d sign-ins on a day with no alert", n)
	}

	if n := count(func() bool { return r.d.takeEmail(ctx, forPaid) }); n != AlertsKept {
		t.Errorf("%d alerts after a day of sign-ins", n)
	}

	if useOf(account.Free) != forFree || useOf(account.Pro) != forPaid {
		t.Error("a plan's alerts are counted as another's")
	}
}

// The email that a way to sign in was changed has the sign-ins' room. When
// that is used up it has a few of the alerts' part, for all accounts together,
// and never the last ones, which are for paying teams.
func TestANoticeHasTheAlertsShare(t *testing.T) {
	ctx := context.Background()
	count := func(take func() bool) (n int) {
		for take() {
			n++
		}

		return n
	}

	r := newRig(t)
	count(func() bool { return r.d.TakeSignIn(ctx) })

	if n := count(func() bool { _, ok := r.d.TakeNotice(ctx); return ok }); n != DayNotices {
		t.Errorf("%d notices after a day of sign-ins, want %d", n, DayNotices)
	}

	if n := count(func() bool { return r.d.takeEmail(ctx, forPaid) }); n != AlertsKept-DayNotices {
		t.Errorf("%d alerts are left after them", n)
	}

	// Where alerts have left only the last of the day, a notice has none.
	r = newRig(t)
	count(func() bool { return r.d.TakeSignIn(ctx) })
	count(func() bool { return r.d.takeEmail(ctx, forFree) })

	if _, ok := r.d.TakeNotice(ctx); ok {
		t.Error("a notice took an email of those kept for paying teams")
	}

	if !r.d.takeEmail(ctx, forPaid) {
		t.Error("nothing was left for a paying team")
	}
}

// The sign-in emails of the day are counted again after a restart, and leave
// alerts what they leave them without one.
func TestSignInEmailsAreCountedAfterARestart(t *testing.T) {
	r := newRig(t)
	r.repo.signInsToday = 45
	ctx := context.Background()

	count := func(take func() bool) (n int) {
		for take() {
			n++
		}

		return n
	}

	if n := count(func() bool { return r.d.takeEmail(ctx, forPaid) }); n != ProviderDay-45 {
		t.Errorf("%d alerts, want %d", n, ProviderDay-45)
	}

	r = newRig(t)
	r.repo.signInsToday = 45

	if n := count(func() bool { return r.d.TakeSignIn(ctx) }); n != ProviderDay-AlertsKept-45 {
		t.Errorf("%d sign-ins, want %d", n, ProviderDay-AlertsKept-45)
	}
}
