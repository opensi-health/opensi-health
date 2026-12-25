//go:build integration

package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/migrations"
)

// The open reports about billing, an account or security that have an address
// wait for a person, and none of them is mailed. Every other report is left.
func TestITOpenReportsFromBeforeWaitForAPerson(t *testing.T) {
	name := itCreate(t)
	db := itOpen(t, name, nil)
	itMigrate(t, db)

	s := New(db)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	rows := []Issue{
		{About: "billing", Email: "a@example.com"},
		{About: "security", Email: "b@example.com"},
		{About: "billing"},
		{About: "status", Email: "c@example.com"},
		{About: "other", Email: "d@example.com"},
		{About: "billing", Email: "closed@example.com"},
		{About: "billing", Email: "new@example.com", Direct: true},
	}

	for i, r := range rows {
		r.At, r.Text = now.Add(time.Duration(i)*time.Minute), "words"
		if err := s.SaveIssue(itCtx, r); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := db.Exec(`UPDATE issue_reports SET closed_at = created_at WHERE email = 'closed@example.com'`); err != nil {
		t.Fatal(err)
	}

	all := migrations.All()

	// Twice: a second run changes nothing. The columns are there already,
	// which the migration that adds them takes as done.
	for range 2 {
		for _, key := range []int64{20261228031001, 20261228044001} {
			if err := all[key].UP(migration.Datasource{SQL: db}); err != nil {
				t.Fatalf("%d: %v", key, err)
			}
		}

		for where, want := range map[string]int{
			`direct = 1`: 3,
			`direct = 1 AND mailed_at = created_at AND about IN ('billing','security') AND email IN ('a@example.com','b@example.com')`: 2,
			`mailed_at IS NOT NULL`: 2,
		} {
			if n := itCount(t, db, `SELECT COUNT(*) FROM issue_reports WHERE `+where); n != want {
				t.Errorf("%s: %d rows, want %d", where, n, want)
			}
		}
	}

	// Only the one that came after waits for its email.
	mail, err := s.IssuesToMail(itCtx, now.Add(-time.Hour), 10)
	if err != nil || len(mail) != 1 || mail[0].Email != "new@example.com" {
		t.Errorf("to mail: %+v, %v", mail, err)
	}

	if n, err := s.OpenIssues(itCtx); err != nil || n.Waiting != 3 {
		t.Errorf("open: %+v, %v", n, err)
	}
}

// Which subscriptions still pay an offer's price, and which pay by the year
// at a price that is not known.
func TestITOfferPricesHeldAndYearlyWithoutAPrice(t *testing.T) {
	st, _ := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	held := []string{"active", "halted"}

	_, team := itPerson(t, st, "ada@example.com", now)
	sub := func(status string) {
		t.Helper()

		if err := st.UpsertSubscription(ctx, Subscription{TeamID: team, Provider: "dodo", ExternalID: "sub_a", Plan: "pro", Status: status, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}

	sub("active")

	if err := st.KeepSoldPeriod(ctx, "dodo", "sub_a", true, now); err != nil {
		t.Fatal(err)
	}

	count := func(step string, yearly, offers int, at time.Time) {
		t.Helper()

		y, err := st.YearlyUnpriced(ctx, []string{"active"}, "pro")
		n, nerr := st.OfferPricesHeld(ctx, held, at, 14)

		if err != nil || nerr != nil || y != yearly || n != offers {
			t.Errorf("%s: %d yearly, %d offer prices, %v %v; want %d, %d", step, y, n, err, nerr, yearly, offers)
		}
	}

	count("a period only", 1, 0, now)

	if ids, err := st.Unpriced(ctx, "dodo", []string{"active"}, 5); err != nil || !slices.Equal(ids, []string{"sub_a"}) {
		t.Errorf("its price is still to be read: %v, %v", ids, err)
	}

	if err := st.KeepSoldPrice(ctx, SoldPrice{Provider: "dodo", ExternalID: "sub_a", OfferID: 1, USD: 9, KeepYears: 1, FullUSD: 12, SoldAt: now}); err != nil {
		t.Fatal(err)
	}

	// The offer was noted when the price came, not before.
	if _, err := st.DB.ExecContext(ctx, `UPDATE subscription_prices SET offer_id = 1`); err != nil {
		t.Fatal(err)
	}

	if err := st.KeepSoldPeriod(ctx, "dodo", "sub_a", true, now); err != nil {
		t.Fatal(err)
	}

	count("a price, which a period does not undo", 0, 1, now)
	count("after its year", 0, 0, now.AddDate(1, 0, 15))
	sub("halted")
	count("on hold", 0, 1, now)
	sub("canceled")
	count("over", 0, 0, now)
}
