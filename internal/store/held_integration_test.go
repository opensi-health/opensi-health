//go:build integration

package store

import (
	"slices"
	"testing"
	"time"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/migrations"
)

// The number of the migration that lets a held name lapse.
const itSettle = 20261230010001

// A name that waited for its owner before the upgrade waits its days from the
// upgrade, and only what still waits as it did lapses.
func TestITS9AnOldHeldNameDoesNotLapseAtOnce(t *testing.T) {
	db := itOpen(t, itCreate(t), nil)
	all := migrations.All()

	var keys []int64

	for k := range all {
		if k < itSettle {
			keys = append(keys, k)
		}
	}

	slices.Sort(keys)

	run := func(k int64) {
		t.Helper()

		if err := all[k].UP(migration.Datasource{SQL: db}); err != nil {
			t.Fatalf("migration %d: %v", k, err)
		}
	}

	for _, k := range keys {
		run(k)
	}

	s := New(db)
	long := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Millisecond)

	for _, r := range [][2]string{{"waits.example", "name"}, {"proved.example", "owner"}, {"closed.example", "name"}} {
		if err := s.AskSiteReview(itCtx, r[0], ReviewHeld, r[1], long); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.SettleSiteReview(itCtx, "closed.example", ReviewHeld, "no", long); err != nil {
		t.Fatal(err)
	}

	from := time.Now().Add(-time.Minute)

	run(itSettle)
	run(itSettle) // a second run changes nothing

	rows, err := s.SiteReviews(itCtx)
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range rows {
		if got, want := r.HeldFrom.After(from), r.Host == "waits.example"; got != want || !r.CreatedAt.Equal(long) {
			t.Errorf("%s: asked %v, counted from %v", r.Host, r.CreatedAt, r.HeldFrom)
		}
	}

	for _, c := range []struct {
		host, said string
		want       bool
	}{{"proved.example", "name", false}, {"closed.example", "name", false}, {"nobody.example", "name", false}, {"waits.example", "name", true}, {"waits.example", "name", false}} {
		got, err := s.LapseSiteReview(itCtx, c.host, ReviewHeld, c.said, time.Now())
		if err != nil || got != c.want {
			t.Errorf("%s: closed %v, %v; want %v", c.host, got, err, c.want)
		}
	}

	if rows, err = s.SiteReviews(itCtx); err != nil || len(rows) != 3 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
}
