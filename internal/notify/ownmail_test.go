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
