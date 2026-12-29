package notify

import (
	"context"
	"testing"
	"time"
)

// However many people follow a doctor (internal/human), alerts about outages
// have three quarters of the day's emails, and the last ones stay for paying
// teams.
func TestAppointmentsLeaveAlertsTheirEmails(t *testing.T) {
	r, ctx := newRig(t), context.Background()

	now := t0
	r.d.o.Now = func() time.Time { return now }

	taken := func() int {
		for n := range 200 {
			if _, ok := r.d.TakeAppointment(ctx); !ok {
				return n
			}
		}

		return 200
	}

	if n := taken(); n != DailyEmailCap/4 {
		t.Fatalf("appointments got %d of %d", n, DailyEmailCap)
	}

	free := 0
	for r.d.takeEmail(ctx, 0, forFree) {
		free++
	}

	paid := 0
	for r.d.takeEmail(ctx, 0, forPaid) {
		paid++
	}

	if free != DailyEmailCap-DailyEmailCap/4-PaidReserve || paid != PaidReserve {
		t.Fatalf("alerts then got %d on Free and %d on a paid plan", free, paid)
	}

	// A server that restarts knows what went out before it.
	now = now.Add(24 * time.Hour)
	r.repo.emailsToday, r.repo.appointmentsToday = 30, DailyEmailCap/4-1

	back, ok := r.d.TakeAppointment(ctx)
	if !ok {
		t.Fatal("the last one of the share was refused")
	}

	if _, ok := r.d.TakeAppointment(ctx); ok {
		t.Fatal("a restart began the share anew")
	}

	if back(); taken() != 1 {
		t.Fatal("an email that was given back is not there once")
	}

	// On a day of outages they stop before the last emails.
	now = now.Add(24 * time.Hour)
	r.repo.emailsToday, r.repo.appointmentsToday = DailyEmailCap-PaidReserve, 0

	if n := taken(); n != 0 {
		t.Fatalf("appointments got %d of the emails kept for alerts", n)
	}
}

// The weekly email and appointments share one half of the day, so that on its day
// a worsening is still told.
func TestAppointmentsAndTheWeeklyEmailShareOneHalf(t *testing.T) {
	r, ctx := newRig(t), context.Background()

	n := 0
	for ; n < 200; n++ {
		if _, ok := r.d.TakeAppointment(ctx); !ok {
			break
		}
	}

	for ; n < 200; n++ {
		if _, ok := r.d.TakeWeekly(ctx); !ok {
			break
		}
	}

	if n != DailyEmailCap/2 {
		t.Fatalf("they got %d of %d together", n, DailyEmailCap)
	}

	if !r.d.takeEmail(ctx, 0, forWorse) {
		t.Fatal("none is left for an outage that gets worse")
	}
}
