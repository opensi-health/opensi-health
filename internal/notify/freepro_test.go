package notify

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The page about Pro given for free says how many alert emails the site sends
// a day.
func TestTheFreeProPageKnowsTheDaysEmails(t *testing.T) {
	if DailyEmailCap != account.SiteMails || PaidReserve != account.PaidMails {
		t.Errorf("%d alert emails a day, %d for those who pay, and the page says %d and %d", DailyEmailCap, PaidReserve, account.SiteMails, account.PaidMails)
	}
}

// Two teams on Pro hear of one incident: team 1 pays, team 2 has it for free.
// They draw on the same emails until the last of the day, and those are for
// the one that pays.
func TestTheLastEmailsAreForWhoPays(t *testing.T) {
	const open = DailyEmailCap - PaidReserve // 55

	for _, c := range []struct {
		name       string
		used       int
		pays, free string // how each ended
		why        string
		asked      int
		err        error
	}{
		{"two are left for all", open - 2, store.DeliverySent, store.DeliverySent, "", 0, nil},
		{"only the kept ones are left", open, store.DeliverySent, store.DeliveryCapped, store.CappedPaid, 2, nil},
		{"one of them has gone", open + 1, store.DeliverySent, store.DeliveryCapped, store.CappedPaid, 2, nil},
		{"none is left", DailyEmailCap, store.DeliveryCapped, store.DeliveryCapped, capReached, 2, nil},
		{"who pays can't be read", open, store.DeliverySent, store.DeliverySent, "", 2, errors.New("away")},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.repo.emailsToday, r.repo.freePros, r.repo.freeErr = c.used, map[uint64]bool{2: true}, c.err

			var ch [2]uint64

			for i, to := range []string{"pays@example.com", "free@example.com"} {
				r.team(uint64(i+1), "pro", 7)
				ch[i] = r.channel(t, uint64(i+1), account.ChannelEmail, to, "")
			}

			r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

			pays, free := r.repo.lastOf(ch[0]), r.repo.lastOf(ch[1])
			if pays.status != c.pays || free.status != c.free || free.err != c.why {
				t.Errorf("the one that pays: %s %q; the other: %s %q, want %s, %s %q", pays.status, pays.err, free.status, free.err, c.pays, c.free, c.why)
			}

			if r.repo.asked != c.asked {
				t.Errorf("asked %d times who pays, want %d", r.repo.asked, c.asked)
			}
		})
	}
}

// Sending it again on that day finds the same, and the next day it goes.
func TestAnAlertToAFreeProGoesTheNextDay(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.repo.emailsToday, r.repo.freePros = DailyEmailCap-PaidReserve, map[uint64]bool{1: true}

	r.team(1, "pro", 7)
	ch := r.channel(t, 1, account.ChannelEmail, "free@example.com", "")
	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))

	d := r.repo.lastOf(ch)
	if _, err := r.d.Retry(ctx, 1, d.id); err == nil || err.Error() != store.CappedPaid || r.mail.count() != 0 {
		t.Fatalf("sent again the same day: %v, %d emails", err, r.mail.count())
	}

	// Its own services wait for the daily email, and the page says so.
	if !r.d.OwnMail(ctx, 1, account.ParsePlan("pro")).Out || r.d.OwnMail(ctx, 3, account.ParsePlan("pro")).Out {
		t.Error("the page of own services doesn't tell the two apart")
	}

	if _, _, ok := r.d.takeOwn(ctx, 1, account.ParsePlan("pro")); ok {
		t.Error("an alert about an own service took a kept email")
	}

	if _, _, ok := r.d.takeOwn(ctx, 3, account.ParsePlan("pro")); !ok {
		t.Error("one of a team that pays did not get it")
	}

	r.d.o.Now = func() time.Time { return t0.Add(24 * time.Hour) }
	r.repo.emailsToday = 0

	if _, err := r.d.Retry(ctx, 1, d.id); err != nil || r.mail.count() != 1 {
		t.Fatalf("the next day: %v, %d emails", err, r.mail.count())
	}
}
