//go:build integration

package store

import (
	"testing"
	"time"
)

func TestFreeProPlacesOnRealMySQL(t *testing.T) {
	s, _ := itStore(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	if n, set, err := s.FreeProPlaces(itCtx); err != nil || set || n != 0 {
		t.Fatalf("before anybody set it: %d, %v, %v", n, set, err)
	}

	// Set twice, the second time to what it is: one row, the last number.
	for _, n := range []int{50, 0, 0, 1000} {
		if err := s.SetFreeProPlaces(itCtx, n, now); err != nil {
			t.Fatal(err)
		}

		if got, set, err := s.FreeProPlaces(itCtx); err != nil || !set || got != n {
			t.Errorf("set to %d: %d, %v, %v", n, got, set, err)
		}
	}

	var rows int
	if err := s.DB.QueryRowContext(itCtx, `SELECT COUNT(*) FROM free_pro_places`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d rows, %v", rows, err)
	}
}

// Who pays, for the last alert emails of a day.
func TestProIsFreeOnRealMySQL(t *testing.T) {
	s, db := itStore(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	paying := []string{"active", "trialing"}

	is := func(what string, team uint64, want bool) {
		t.Helper()

		if got, err := s.ProIsFree(itCtx, team, paying); err != nil || got != want {
			t.Errorf("%s: %v, %v", what, got, err)
		}
	}

	_, team := itTeam(t, s, "ada@example.com", "free")
	is("on Free", team, false)

	id, ok, err := s.GiveFreePro(itCtx, "ada@example.com", "", "", now.AddDate(0, 1, 0), now, 10)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}

	is("given, not started", team, false)

	if _, raised, err := s.StartFreePro(itCtx, id, team, now); err != nil || !raised {
		t.Fatal(raised, err)
	}

	is("started", team, true)

	set := func(state string) {
		t.Helper()

		if _, err := db.ExecContext(itCtx, `REPLACE INTO subscriptions (team_id, provider, external_id, plan, status, updated_at) VALUES (?, 'dodo', 'sub_1', 'pro', ?, ?)`, team, state, T(now)); err != nil {
			t.Fatal(err)
		}
	}

	set("active")
	is("pays as well", team, false)
	set("cancelled")
	is("pays no more", team, true)

	if _, ended, _, err := s.EndFreePro(itCtx, id, FreeProByAdmin, now, paying); err != nil || !ended {
		t.Fatal(ended, err)
	}

	is("ended", team, false)
}
