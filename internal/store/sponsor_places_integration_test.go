//go:build integration

package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

// placesRig sells signs on the real tables, by the real rules.
type placesRig struct {
	t   *testing.T
	st  *store.Store
	now time.Time
	n   int
}

func newPlacesRig(t *testing.T) *placesRig {
	st, _ := store.ITStore(t)

	return &placesRig{t: t, st: st, now: time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)}
}

// order is an ask that was approved, with a payment page that says "now".
func (r *placesRig) order(length string) uint64 {
	r.t.Helper()

	return r.orderFor(fmt.Sprintf("s%d", r.n+1), length)
}

// orderFor is order for a website that is named.
func (r *placesRig) orderFor(site, length string) uint64 {
	r.t.Helper()
	r.n++

	ctx, logo := context.Background(), fmt.Sprintf("%024d", r.n)

	id, err := r.st.AddSponsorOrder(ctx, store.SponsorOrder{
		Token: fmt.Sprintf("%040d", r.n), Name: fmt.Sprintf("Sponsor %d", r.n), URL: "https://" + site + ".com", Email: "a@b.com", LogoID: logo,
		Length: length, Price: 2900, Currency: "USD", CreatedAt: r.now, CheckedAt: r.now,
	}, []byte("logo"))
	if err != nil {
		r.t.Fatal(err)
	}

	if ok, err := r.st.AnswerSponsor(ctx, store.SponsorOrder{ID: id, Name: fmt.Sprintf("Sponsor %d", r.n), LogoID: logo, Proved: "hand"}, store.SponsorApproved, "", "", r.now); err != nil || !ok {
		r.t.Fatal(ok, err)
	}

	return id
}

func (r *placesRig) pay(id uint64, kind, payment string) error {
	pay := store.SponsorPayment{OrderID: id, Kind: kind, PaymentID: payment, ProductID: "pdt", Total: 3000, Currency: "USD", PaidAt: r.now}

	_, err := r.st.ChangeSponsors(context.Background(), id, &pay, r.now, func(b store.SponsorBook) (store.SponsorChange, error) {
		for _, p := range b.Payments {
			if p.PaymentID == payment {
				return sponsor.Pay(b, p, store.SponsorCheckout{Price: 2900, Currency: "USD", From: r.now, To: r.now.AddDate(0, 0, 7)}, r.now), nil
			}
		}

		return store.SponsorChange{}, fmt.Errorf("payment %s is not in the book", payment)
	})

	return err
}

func (r *placesRig) stop(id uint64, why string) error {
	_, err := r.st.ChangeSponsors(context.Background(), id, nil, r.now, func(b store.SponsorBook) (store.SponsorChange, error) {
		return sponsor.Stop(b, id, why, r.now), nil
	})

	return err
}

// at once does all of it at the same moment, and nothing may fail.
func (r *placesRig) atOnce(do ...func() error) {
	r.t.Helper()

	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		errs  = make([]error, len(do))
	)

	for i, f := range do {
		wg.Go(func() { <-start; errs[i] = f() })
	}

	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			r.t.Fatalf("number %d: %v", i, err)
		}
	}
}

func (r *placesRig) get(id uint64) store.SponsorOrder {
	r.t.Helper()

	o, ok, err := r.st.SponsorOrder(context.Background(), id)
	if err != nil || !ok {
		r.t.Fatal(ok, err)
	}

	return o
}

// sound: no two signs are in one place at the same time.
func (r *placesRig) sound() {
	r.t.Helper()

	all, err := r.st.SponsorOrders(context.Background(), 100)
	if err != nil {
		r.t.Fatal(err)
	}

	for i, a := range all {
		for _, b := range all[i+1:] {
			if a.Paid() && b.Paid() && a.Seat == b.Seat && a.StartsAt.Before(b.End()) && b.StartsAt.Before(a.End()) {
				r.t.Errorf("place %d has %s (%v to %v) and %s (%v to %v)", a.Seat, a.Name, a.StartsAt, a.End(), b.Name, b.StartsAt, b.End())
			}
		}
	}
}

func (r *placesRig) lit() []store.SponsorOrder {
	r.t.Helper()

	all, err := r.st.SponsorsToCome(context.Background(), false, r.now)
	if err != nil {
		r.t.Fatal(err)
	}

	return sponsor.Lit(all, r.now)
}

// Six pay for three places at the same moment, and two of the payments are told
// twice. Three are up, each in a place of its own, and three wait: nobody has
// another's place and nobody is owed money.
func TestTheLastPlaceIsSoldOnceOnRealMySQL(t *testing.T) {
	r := newPlacesRig(t)

	var (
		ids []uint64
		do  []func() error
	)

	for i := range 8 {
		if i < 6 {
			ids = append(ids, r.order(sponsor.Week))
		}

		id, pay := ids[i%6], fmt.Sprintf("pay_%d", i%6)
		do = append(do, func() error { return r.pay(id, sponsor.KindSlot, pay) })
	}

	r.atOnce(do...)
	r.sound()

	up, later := r.lit(), 0
	if len(up) != sponsor.Seats || up[0].Seat != 0 || up[1].Seat != 1 || up[2].Seat != 2 {
		t.Fatalf("up are %+v", up)
	}

	for _, id := range ids {
		if o := r.get(id); o.StartsAt.Equal(r.now.AddDate(0, 0, 7)) {
			later++
		}
	}

	if later != 3 {
		t.Errorf("%d start after the first week, want 3", later)
	}

	if owed, err := r.st.OpenSponsorRefunds(t.Context()); err != nil || len(owed) != 0 {
		t.Errorf("owed %+v, %v", owed, err)
	}
}

// With all places taken, a secured week, a sign that is taken down, one that is
// secured and an ordinary order come at the same moment, in whatever order the
// database takes them. A secured sign is never cut short, the one that is taken
// down is paid back once and alone, and each keeps its place.
func TestPlacesChangeAtOnceOnRealMySQL(t *testing.T) {
	for round := range 6 {
		r := newPlacesRig(t)

		var ids []uint64
		for i := range sponsor.Seats {
			ids = append(ids, r.order(sponsor.Month))
			if err := r.pay(ids[i], sponsor.KindSlot, fmt.Sprintf("first_%d", i)); err != nil {
				t.Fatal(err)
			}

			r.now = r.now.Add(24 * time.Hour)
		}

		rich, week := r.order(sponsor.Secured), r.order(sponsor.Week)
		do := []func() error{
			func() error { return r.pay(rich, sponsor.KindSlot, "rich") },
			func() error { return r.stop(ids[1], sponsor.Stopped) },
			func() error { return r.pay(ids[2], sponsor.KindSecure, "secure") },
			func() error { return r.pay(week, sponsor.KindSlot, "week") },
		}

		for range round % len(do) {
			do = append(do[1:], do[0])
		}

		r.atOnce(do...)
		r.sound()

		for seat, id := range ids {
			if o := r.get(id); o.Seat != seat {
				t.Errorf("round %d: order %d went from place %d to %d", round, id, seat, o.Seat)
			}
		}

		if o := r.get(ids[2]); !sponsor.IsSecured(o, r.now) || !o.CutAt.IsZero() {
			t.Errorf("round %d: the secured one: %+v", round, o)
		}

		if o := r.get(rich); !o.StartsAt.Equal(r.now) || !sponsor.IsSecured(o, r.now) {
			t.Errorf("round %d: the secured week starts %v", round, o.StartsAt)
		}

		owed, err := r.st.OpenSponsorRefunds(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		// Who is first decides whether the secured week finds the place that came
		// free, or takes that of a sign with less time left. It ends one at most,
		// and whoever ends early is owed once.
		of, replaced := map[uint64]int{}, 0
		for _, f := range owed {
			if of[f.OrderID]++; f.Why == sponsor.Replaced {
				replaced++
			}
		}

		for _, id := range append(ids, rich, week) {
			if o := r.get(id); of[id] > 1 || of[id] == 1 != !o.CutAt.IsZero() {
				t.Errorf("round %d: order %d ends early at %v and is owed %d times", round, id, o.CutAt, of[id])
			}
		}

		if replaced > 1 || r.get(ids[1]).CutAt.IsZero() || of[ids[2]]+of[rich] != 0 {
			t.Errorf("round %d: %d replaced, owed %+v", round, replaced, owed)
		}
	}
}
