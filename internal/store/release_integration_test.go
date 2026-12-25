//go:build integration

package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// Two presses at once turn on one of two offers that would overlap.
func TestOverlappingOffersTurnedOnAtOnceOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	var offers []Offer

	for _, name := range []string{"one", "two"} {
		o := Offer{Name: name, Month: 9, Year: 79, StartsAt: now, EndsAt: now.Add(240 * time.Hour)}

		id, err := st.CreateOffer(ctx, o, now)
		if err != nil {
			t.Fatal(err)
		}

		if ok, err := st.ChangeOffer(ctx, func() Offer { o.ID = id; return o }()); err != nil || !ok {
			t.Fatal(ok, err)
		}

		o.ID = id
		offers = append(offers, o)
	}

	taken := errors.New("another one is on")
	alone := func(all []Offer) error {
		for _, o := range all {
			if !o.OnAt.IsZero() {
				return taken
			}
		}

		// Long enough for the other press to read too, were it let.
		time.Sleep(300 * time.Millisecond)

		return nil
	}

	var wg sync.WaitGroup

	for _, o := range offers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, err := st.TurnOnOffer(ctx, o, now, 100, alone); err != nil && !errors.Is(err, taken) {
				t.Error(err)
			}
		}()
	}

	wg.Wait()

	if n := itCount(t, db, `SELECT COUNT(*) FROM offers WHERE on_at IS NOT NULL`); n != 1 {
		t.Errorf("%d offers are on, want 1", n)
	}
}

// After its years an offer's price is the full one, an account takes its noted
// prices with it, and a removed GitHub account is remembered until it is
// linked again.
func TestSoldPricesAndGitHubRemovalsOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	user, team := itPerson(t, st, "ada@example.com", now)

	if err := st.UpsertSubscription(ctx, Subscription{TeamID: team, Provider: "dodo", ExternalID: "sub_a", Plan: "pro", Status: "active", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	paying := []string{"active"}

	if ids, err := st.Unpriced(ctx, "dodo", paying, 10); err != nil || !slices.Equal(ids, []string{"sub_a"}) {
		t.Fatalf("without a price: %v, %v", ids, err)
	}

	if err := st.KeepSoldPrice(ctx, SoldPrice{Provider: "dodo", ExternalID: "sub_a", OfferID: 1, USD: 9, KeepYears: 1, FullUSD: 12, SoldAt: now}); err != nil {
		t.Fatal(err)
	}

	for at, want := range map[time.Time]float64{now.AddDate(1, 0, 13): 9, now.AddDate(1, 0, 15): 12} {
		if usd, _, err := st.SoldPerMonth(ctx, paying, at, 14); err != nil || usd != want {
			t.Errorf("at %s a month brings %v, %v, want %v", at.Format("2 Jan 2006"), usd, err, want)
		}
	}

	if err := st.LinkGitHub(ctx, 42, "ada@example.com", now); err != nil {
		t.Fatal(err)
	}

	if ok, err := st.UnlinkGitHub(ctx, user, 42, now); !ok || err != nil {
		t.Fatal(ok, err)
	}

	removed := func() bool {
		ok, err := st.GitHubRemoved(ctx, 42, "ada@example.com")
		if err != nil {
			t.Fatal(err)
		}

		return ok
	}

	if !removed() {
		t.Error("the removal is not remembered")
	}

	if err := st.LinkGitHub(ctx, 42, "ada@example.com", now); err != nil || removed() {
		t.Errorf("linked again, the mark stays: %v", err)
	}

	if _, gone, err := st.DeleteAccount(ctx, user, func(Holdings) error { return nil }); err != nil || !gone {
		t.Fatal(gone, err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM subscription_prices`); n != 0 {
		t.Errorf("%d noted prices are left of an account that is gone", n)
	}
}
