//go:build integration

package store_test

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/migrations"
)

// paidBack is what is owed of the payments of these orders, by order.
func (r *placesRig) paidBack(ids []uint64) map[uint64]int {
	r.t.Helper()

	refunds, err := r.st.SponsorRefunds(context.Background(), ids)
	if err != nil {
		r.t.Fatal(err)
	}

	out := map[uint64]int{}
	for _, f := range refunds {
		out[f.OrderID] += f.Amount
	}

	return out
}

// owedForCuts says that each order got back exactly the days it lost.
func (r *placesRig) owedForCuts(ids []uint64) {
	r.t.Helper()

	payments, err := r.st.SponsorPayments(context.Background(), ids)
	if err != nil {
		r.t.Fatal(err)
	}

	back := r.paidBack(ids)

	for _, p := range payments {
		want, o := 0, r.get(p.OrderID)

		if !o.CutAt.IsZero() {
			from := p.From
			if o.CutAt.After(from) {
				from = o.CutAt
			}

			n, of := sponsor.DaysLeft(from, p.To), max(1, sponsor.DaysLeft(p.From, p.To))
			want = (p.Total*n*2 + of) / (2 * of)
		}

		if back[p.OrderID] != want {
			r.t.Errorf("order %d (%s): %d is owed, want %d", p.OrderID, o.CutWhy, back[p.OrderID], want)
		}
	}
}

// A sign that was to make room on a later day is cut again for an earlier one:
// the second payment goes through, and each day is owed once.
func TestASecondSecuredWeekCutsASignAgain(t *testing.T) {
	r := newPlacesRig(t)
	base := r.now

	var ids []uint64

	buy := func(site, length string, day int) uint64 {
		r.now = base.AddDate(0, 0, day)
		id := r.orderFor(site, length)
		ids = append(ids, id)

		if err := r.pay(id, sponsor.KindSlot, fmt.Sprintf("p%d", id)); err != nil {
			t.Fatalf("day %d, %s buys %s: %v", day, site, length, err)
		}

		return id
	}

	x := buy("x", sponsor.Week, 0)
	buy("a", sponsor.Month, 1)

	r.now = base.AddDate(0, 0, 2)
	if err := r.stop(x, sponsor.Stopped); err != nil {
		t.Fatal(err)
	}

	buy("b", sponsor.Month, 3)
	buy("c", sponsor.Month, 3)
	buy("d", sponsor.Week, 3)
	buy("a", sponsor.Secured, 3)
	last := buy("e", sponsor.Secured, 4)

	if !r.get(last).Paid() {
		t.Fatal("the last payment bought nothing")
	}

	refunds, err := r.st.SponsorRefunds(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}

	twice := map[uint64]int{}
	for _, f := range refunds {
		if f.Why == sponsor.Replaced {
			twice[f.Payment]++
		}
	}

	if !slices.Contains([]int{twice[2], twice[3], twice[4]}, 2) {
		t.Errorf("no payment is owed twice: %v", twice)
	}

	r.sound()

	// x was taken down, which the rule below counts too.
	r.owedForCuts(ids)
}

// What is asked for twice at the same moment happens once, with no key of the
// table to lean on.
func TestAtTheSameMomentEverythingHappensOnce(t *testing.T) {
	r := newPlacesRig(t)
	ctx := context.Background()

	var ids []uint64

	for i := range sponsor.Seats {
		ids = append(ids, r.order(sponsor.Month))

		if err := r.pay(ids[i], sponsor.KindSlot, fmt.Sprintf("first%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	r.now = r.now.Add(48 * time.Hour)

	// One payment, told of by five events at once.
	week := r.order(sponsor.Secured)
	ids = append(ids, week)
	event := func() error { return r.pay(week, sponsor.KindSlot, "week") }
	r.atOnce(event, event, event, event, event)

	// Another sign is taken down by an operator and by the job, one of them
	// twice.
	var other uint64

	for _, id := range ids[:sponsor.Seats] {
		if r.get(id).CutAt.IsZero() {
			other = id
		}
	}

	down := func(why string) func() error { return func() error { return r.stop(other, why) } }
	r.atOnce(down(sponsor.Stopped), down(sponsor.Stopped), down(sponsor.Unfit), down(sponsor.Unfit))

	r.sound()
	r.owedForCuts(ids)

	refunds, err := r.st.SponsorRefunds(ctx, ids)
	if err != nil || len(refunds) != 2 {
		t.Fatalf("%d refunds, %v: %+v", len(refunds), err, refunds)
	}

	mails, err := r.st.SponsorMailsDue(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}

	said := map[string]int{}
	for _, m := range mails {
		said[fmt.Sprint(m.OrderID, " ", m.Kind)]++
	}

	for what, n := range said {
		if n != 1 {
			t.Errorf("%d emails %q", n, what)
		}
	}

	// The minute job of two servers and a press of an operator send it once.
	var won, moved atomic.Int32

	press := func() error {
		ok, err := r.st.PressSponsorRefund(ctx, refunds[0].ID, r.now)
		if ok {
			won.Add(1)
		}

		return err
	}
	r.atOnce(press, press, press, press)

	done := func() error {
		f := refunds[0]
		f.State, f.DoneAt = store.RefundDone, r.now

		ok, err := r.st.MoveSponsorRefund(ctx, f, []string{store.RefundAsked, store.RefundSent}, "refunded", r.now)
		if ok {
			moved.Add(1)
		}

		return err
	}
	r.atOnce(done, done, done, done)

	if won.Load() != 1 || moved.Load() != 1 {
		t.Errorf("pressed %d times, finished %d times", won.Load(), moved.Load())
	}
}

// The seats migration runs again after it stopped at any of its steps.
func TestSponsorSeatsMigrationRunsAgain(t *testing.T) {
	_, db := store.ITStore(t)
	up := migrations.All()[20261228080001].UP

	keys := func() (out []string) {
		rows, err := db.Query(`SELECT DISTINCT index_name FROM information_schema.statistics
			WHERE table_schema = DATABASE() AND table_name = 'sponsor_refunds' ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()

		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}

			out = append(out, s)
		}

		return out
	}
	want := []string{"ix_sponsor_refunds_payment", "ix_sponsor_refunds_state", "PRIMARY"}

	// Stopped after the column, after the new key, and after all of it.
	for _, before := range [][]string{
		{"ADD UNIQUE KEY uq_sponsor_refunds_why (payment, why)", "DROP KEY ix_sponsor_refunds_payment"},
		{"ADD UNIQUE KEY uq_sponsor_refunds_why (payment, why)"},
		nil,
	} {
		for _, s := range before {
			if _, err := db.Exec("ALTER TABLE sponsor_refunds " + s); err != nil {
				t.Fatal(err)
			}
		}

		if err := up(migration.Datasource{SQL: db}); err != nil {
			t.Fatalf("after %v: %v", before, err)
		}

		if got := keys(); !slices.Equal(got, want) {
			t.Errorf("after %v the keys are %v", before, got)
		}
	}
}
