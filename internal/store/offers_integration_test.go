//go:build integration

package store

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestOffersOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	first, end := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)

	if _, err := db.ExecContext(ctx, `DELETE FROM offers`); err != nil {
		t.Fatal(err)
	}

	o := Offer{Name: "Launch offer", Month: 9, Year: 79}

	id, err := st.CreateOffer(ctx, o, now)
	if err != nil {
		t.Fatal(err)
	}

	got, ok, err := st.OfferByID(ctx, id)
	if err != nil || !ok || got.Name != o.Name || !got.StartsAt.IsZero() || !got.EndsAt.IsZero() || !got.OnAt.IsZero() || got.Buyers != 0 {
		t.Fatalf("a draft without days reads back as %+v, %v", got, err)
	}

	// Without days it does not open, and neither does one that was changed
	// after it was read.
	if on, err := st.TurnOnOffer(ctx, got, now, 100, anyOffer); err != nil || on {
		t.Fatalf("a draft without days opened: %v", err)
	}

	got.StartsAt, got.EndsAt, got.MaxBuyers, got.KeepYears, got.Code = first, end, 2, 1, "FRIENDS"

	for range 2 { // the same again changes no row and is no failure
		if ok, err := st.ChangeOffer(ctx, got); err != nil || !ok {
			t.Fatalf("change: %v %v", ok, err)
		}
	}

	stale := got
	stale.Month = 10

	if on, err := st.TurnOnOffer(ctx, stale, now, 100, anyOffer); err != nil || on {
		t.Fatalf("an offer that is not the stored one opened: %v", err)
	}

	got.FullMonth, got.FullYear, got.Mode = 12, 99, "live"
	got.MonthCode, got.MonthRef, got.YearCode, got.YearRef = "OFFER1M", "dsc_1", "OFFER1Y", "dsc_2"

	for i, want := range []bool{true, false} {
		if on, err := st.TurnOnOffer(ctx, got, now, 100, anyOffer); err != nil || on != want {
			t.Fatalf("press %d: %v %v", i+1, on, err)
		}
	}

	if ok, err := st.ChangeOffer(ctx, got); err != nil || ok {
		t.Fatalf("an open offer was changed: %v", err)
	}

	if ok, err := st.DeleteOffer(ctx, id); err != nil || ok {
		t.Fatalf("an open offer was deleted: %v", err)
	}

	got, _, err = st.OfferByID(ctx, id)
	if err != nil || !got.OnAt.Equal(now) || !got.EndsAt.Equal(end) || got.FullYear != 99 || got.YearCode != "OFFER1Y" || got.MonthRef != "dsc_1" || got.Mode != "live" {
		t.Fatalf("the open offer reads back as %+v, %v", got, err)
	}

	// Two buyers, one by the year, and one at the full price.
	for i, p := range []SoldPrice{
		{ExternalID: "sub_a", OfferID: id, USD: 9, KeepYears: 1, FullUSD: 12},
		{ExternalID: "sub_b", OfferID: id, USD: 79, Yearly: true, KeepYears: 1, FullUSD: 99},
		{ExternalID: "sub_c", USD: 12},
	} {
		p.Provider, p.SoldAt = "dodo", now
		_, team := itPerson(t, st, string(rune('a'+i))+"@example.com", now)

		if err := st.UpsertSubscription(ctx, Subscription{TeamID: team, Provider: "dodo", ExternalID: p.ExternalID, Plan: "pro", Status: "active", UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}

		for range 2 {
			if err := st.KeepSoldPrice(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
	}

	list, err := st.Offers(ctx, 10)
	if err != nil || len(list) != 1 || list[0].Buyers != 2 {
		t.Fatalf("the list is %+v, %v", list, err)
	}

	usd, n, err := st.SoldPerMonth(ctx, itPaying, now, 14)
	if err != nil || n != 3 || math.Abs(usd-(9+79.0/12+12)) > 0.01 {
		t.Fatalf("a month brings %v from %d, %v", usd, n, err)
	}

	// A change of period keeps the offer that it was sold through.
	if err := st.KeepSoldPrice(ctx, SoldPrice{Provider: "dodo", ExternalID: "sub_a", Yearly: true, SoldAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	p, ok, err := st.SoldPriceOf(ctx, "dodo", "sub_a")
	if err != nil || !ok || p.OfferID != id || p.USD != 0 || !p.Yearly || !p.SoldAt.Equal(now) {
		t.Fatalf("after the change: %+v, %v", p, err)
	}

	if _, n, err := st.SoldPerMonth(ctx, itPaying, now, 14); err != nil || n != 2 {
		t.Fatalf("%d known prices, want 2: %v", n, err)
	}

	for i, want := range []bool{true, false} {
		if ok, err := st.StopOffer(ctx, id, first); err != nil || ok != want {
			t.Fatalf("stop %d: %v %v", i+1, ok, err)
		}
	}
}

func TestOfferFloorOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	is := func(month, year int) {
		t.Helper()

		if m, y, ok, err := st.OfferFloor(ctx); err != nil || !ok || m != month || y != year {
			t.Fatalf("the floor is %d and %d (%v, %v), want %d and %d", m, y, ok, err, month, year)
		}
	}

	change := func(was, to [2]int, want bool) {
		t.Helper()

		if ok, err := st.ChangeOfferFloor(ctx, was, to, now); err != nil || ok != want {
			t.Fatalf("from %v to %v: %v, %v, want %v", was, to, ok, err, want)
		}
	}

	is(9, 79)
	change([2]int{8, 79}, [2]int{7, 60}, false) // read before somebody changed it
	is(9, 79)
	change([2]int{9, 79}, [2]int{7, 60}, true)
	is(7, 60)
	change([2]int{7, 60}, [2]int{9, 79}, true) // a draft at $9 holds nothing up

	// One that is turned on does, until its end or until it is stopped.
	if _, err := db.ExecContext(ctx, `UPDATE offers SET on_at = ?, starts_at = ?, ends_at = ?`, now, now.Add(24*time.Hour), now.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}

	change([2]int{9, 79}, [2]int{9, 80}, false)
	change([2]int{9, 79}, [2]int{10, 79}, false)
	is(9, 79)
	change([2]int{9, 79}, [2]int{8, 79}, true) // down is free
	change([2]int{8, 79}, [2]int{9, 79}, true) // up to what it is sold for

	if _, err := db.ExecContext(ctx, `UPDATE offers SET stopped_at = ?`, now); err != nil {
		t.Fatal(err)
	}

	change([2]int{9, 79}, [2]int{10, 80}, true)
	is(10, 80)
}

// The migration leaves one offer ready, off and without days.
func TestTheReadyOfferIsADraft(t *testing.T) {
	st, _ := itStore(t)

	list, err := st.Offers(context.Background(), 10)
	if err != nil || len(list) != 1 || !list[0].OnAt.IsZero() || !list[0].EndsAt.IsZero() || list[0].Month != 9 || list[0].Year != 79 {
		t.Fatalf("a new database holds %+v, %v", list, err)
	}
}

func anyOffer([]Offer) error { return nil }
