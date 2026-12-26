//go:build integration

package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

var itPaying = []string{"active", "trialing", "past_due", "pending"}

// itPerson makes an account with a team of its own that was signed in to.
func itPerson(t *testing.T, st *Store, email string, now time.Time) (user, team uint64) {
	t.Helper()

	ctx := context.Background()

	user, err := st.CreateUser(ctx, email, "", "", now)
	if err != nil {
		t.Fatal(err)
	}

	if team, err = st.CreateTeam(ctx, "team", user, now); err != nil {
		t.Fatal(err)
	}

	if err := st.TouchLogin(ctx, user, now); err != nil {
		t.Fatal(err)
	}

	return user, team
}

func itPlan(t *testing.T, st *Store, team uint64) string {
	t.Helper()

	tm, ok, err := st.TeamByID(context.Background(), team)
	if err != nil || !ok {
		t.Fatalf("team %d: %v", team, err)
	}

	return tm.Plan
}

func itSub(t *testing.T, st *Store, team uint64, status string, now time.Time) {
	t.Helper()

	if err := st.UpsertSubscription(context.Background(), Subscription{
		TeamID: team, Provider: "dodo", ExternalID: "sub_1", CustomerID: "cus_1", Plan: "pro", Status: status, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFreeProOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	ends := time.Date(2027, 1, 27, 0, 0, 0, 0, time.UTC)

	give := func(email string, limit int) (uint64, bool, error) {
		return st.GiveFreePro(ctx, email, "a note", "Thank you, 谢谢.\n\nFor testing.", ends, now, limit)
	}

	id, ok, err := give("ada@example.com", 2)
	if err != nil || !ok || id == 0 {
		t.Fatalf("given: %d, %v, %v", id, ok, err)
	}

	if _, _, err := give("ada@example.com", 9); !errors.Is(err, ErrFreeProTaken) {
		t.Fatalf("a second one for the address: %v", err)
	}

	if _, ok, err := give("bob@example.com", 2); err != nil || !ok {
		t.Fatalf("the second place: %v, %v", ok, err)
	}

	if _, ok, err := give("cyd@example.com", 2); err != nil || ok {
		t.Fatalf("past the limit: %v, %v", ok, err)
	}

	f, ok, err := st.FreeProByID(ctx, id)
	if err != nil || !ok || f.Email != "ada@example.com" || f.Note != "a note" || f.Words != "Thank you, 谢谢.\n\nFor testing." || !f.EndsAt.Equal(ends) || !f.CreatedAt.Equal(now) ||
		!f.StartedAt.IsZero() || !f.EndedAt.IsZero() || !f.MailedAt.IsZero() || f.TeamID != 0 {
		t.Fatalf("read back: %+v, %v, %v", f, ok, err)
	}

	// Nothing starts without a sign-in: no account, and one nobody opened.
	due := func(email string) int {
		t.Helper()

		d, err := st.FreeProToStart(ctx, email, now)
		if err != nil {
			t.Fatal(err)
		}

		return len(d)
	}

	if due("") != 0 {
		t.Fatal("it can start with no account")
	}

	if _, err := st.CreateUser(ctx, "bob@example.com", "", "", now); err != nil {
		t.Fatal(err)
	}

	if due("") != 0 {
		t.Fatal("it can start for an account that nobody signed in to")
	}

	// The column compares without accents; an address does not.
	itPerson(t, st, "adä@example.com", now)

	if due("") != 0 {
		t.Fatal("it can start for an address that only looks alike")
	}

	if _, err := db.Exec(`UPDATE users SET email = 'x@example.com' WHERE email = 'adä@example.com' COLLATE utf8mb4_bin`); err != nil {
		t.Fatal(err)
	}

	_, ada := itPerson(t, st, "ada@example.com", now)

	if due("ada@example.com") != 1 || due("bob@example.com") != 0 || due("") != 1 {
		t.Fatal("what can start is not Ada's")
	}

	// Two servers at once: one starts it.
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)

	for range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			started, raised, err := st.StartFreePro(ctx, id, ada, now)

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				t.Error(err)
			}

			if started != raised {
				t.Error("started and raised differ for a team on Free")
			}

			if started {
				wins++
			}
		}()
	}

	wg.Wait()

	if wins != 1 || itPlan(t, st, ada) != "pro" {
		t.Fatalf("%d started it, the plan is %s", wins, itPlan(t, st, ada))
	}

	if n, err := st.FreeProRaised(ctx, itPaying); err != nil || n != 1 {
		t.Fatalf("on Pro without paying: %d, %v", n, err)
	}

	// The payment and the free Pro, in the order a webhook makes them.
	itSub(t, st, ada, "active", now)

	if n, _ := st.FreeProRaised(ctx, itPaying); n != 0 {
		t.Errorf("a team that pays is counted as unpaid")
	}

	itSub(t, st, ada, "cancelled", now)

	if kept, err := st.KeepFreePro(ctx, ada, now); err != nil || !kept || itPlan(t, st, ada) != "pro" {
		t.Fatalf("after the subscription: kept %v, %v", kept, err)
	}

	if kept, err := st.KeepFreePro(ctx, ada, ends); err != nil || kept {
		t.Fatalf("on the day it ends: kept %v, %v", kept, err)
	}

	// The end moves, and to where it is already is no error.
	later := ends.AddDate(0, 1, 0)
	for range 2 {
		if ok, err := st.ChangeFreePro(ctx, id, "a note", "More words.", later, now); err != nil || !ok {
			t.Fatalf("changed: %v, %v", ok, err)
		}
	}

	if f, _, err := st.FreeProByID(ctx, id); err != nil || f.Words != "More words." || !f.EndsAt.Equal(later) {
		t.Fatalf("after the change: %+v, %v", f, err)
	}

	if ok, err := st.ChangeFreePro(ctx, id, "", "", later, later); err != nil || ok {
		t.Fatalf("changed after its end: %v, %v", ok, err)
	}

	if over, err := st.FreeProOver(ctx, ends); err != nil || len(over) != 1 || over[0] == id {
		t.Fatalf("over at the first end: %v, %v; want only the one that did not move", over, err)
	}

	// Ended while the team pays again: the plan stays.
	itSub(t, st, ada, "active", now)

	if _, ended, lowered, err := st.EndFreePro(ctx, id, FreeProByAdmin, now, itPaying); err != nil || !ended || lowered || itPlan(t, st, ada) != "pro" {
		t.Fatalf("ended %v, lowered %v, %v, plan %s", ended, lowered, err, itPlan(t, st, ada))
	}

	if _, ended, _, err := st.EndFreePro(ctx, id, FreeProByAdmin, now, itPaying); err != nil || ended {
		t.Fatalf("ended twice: %v, %v", ended, err)
	}

	// The place is free, and the address can have another one.
	id, ok, err = give("ada@example.com", 2)
	if err != nil || !ok {
		t.Fatalf("again: %v, %v", ok, err)
	}

	// Over a plan that is paid for it raises nothing, and takes nothing.
	if started, raised, err := st.StartFreePro(ctx, id, ada, now); err != nil || !started || raised {
		t.Fatalf("over a paid plan: started %v, raised %v, %v", started, raised, err)
	}

	itSub(t, st, ada, "cancelled", now)

	if _, err := st.KeepFreePro(ctx, ada, now); err != nil {
		t.Fatal(err)
	}

	if err := st.SetTeamPlan(ctx, ada, "free"); err != nil {
		t.Fatal(err)
	}

	if teams, err := st.FreeProDropped(ctx, now); err != nil || len(teams) != 1 || teams[0] != ada {
		t.Fatalf("a plan that fell: %v, %v", teams, err)
	}

	if _, err := st.KeepFreePro(ctx, ada, now); err != nil {
		t.Fatal(err)
	}

	if _, ended, lowered, err := st.EndFreePro(ctx, id, FreeProByDate, ends, itPaying); err != nil || !ended || !lowered || itPlan(t, st, ada) != "free" {
		t.Fatalf("the end: %v, %v, %v, plan %s", ended, lowered, err, itPlan(t, st, ada))
	}

	if got, ok, err := st.FreeProOfTeam(ctx, ada); err != nil || !ok || got.ID != id || got.EndedBy != FreeProByDate {
		t.Fatalf("the team's: %+v, %v, %v", got, ok, err)
	}

	if list, err := st.FreeProEnded(ctx, 10); err != nil || len(list) != 2 || list[0].ID != id {
		t.Fatalf("ended: %+v, %v", list, err)
	}

	// A year later the ended rows go, and an open one stays.
	if n, err := st.PruneFreePro(ctx, ends.AddDate(1, 0, 0)); err != nil || n != 2 || itCount(t, db, `SELECT COUNT(*) FROM free_pro`) != 1 {
		t.Fatalf("pruned %d, %v", n, err)
	}
}

func TestFreeProEmailAndWaitlistOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	ends := now.AddDate(0, 1, 0).Truncate(24 * time.Hour)

	for _, e := range []string{"ada@example.com", "bob@example.com"} {
		for _, feature := range []string{"plan_pro", "api"} {
			if err := st.InsertWaitlist(ctx, e, feature, "/pricing", "", true, now); err != nil {
				t.Fatal(err)
			}
		}
	}

	pending := func() int {
		t.Helper()

		rows, err := st.WaitlistPending(ctx, []string{"plan_pro", "api"}, 0, 10)
		if err != nil {
			t.Fatal(err)
		}

		return len(rows)
	}

	id, _, err := st.GiveFreePro(ctx, "ada@example.com", "", "", ends, now, 5)
	if err != nil {
		t.Fatal(err)
	}

	if got := pending(); got != 3 {
		t.Fatalf("%d notices are owed, want 3: not Ada's about Pro", got)
	}

	f, _, _ := st.FreeProByID(ctx, id)

	for i, want := range []bool{true, false} {
		if won, err := st.ClaimFreeProMail(ctx, id, ends, now); err != nil || won != want {
			t.Fatalf("press %d: %v, %v", i+1, won, err)
		}
	}

	// A release of another claim than the one that holds changes nothing.
	if err := st.ReleaseFreeProMail(ctx, f, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}

	if won, err := st.ClaimFreeProMail(ctx, id, ends, now); err != nil || won {
		t.Fatalf("after a release of another claim: %v, %v", won, err)
	}

	if err := st.ReleaseFreeProMail(ctx, f, now); err != nil {
		t.Fatal(err)
	}

	// Not about a day that is no longer the last one.
	if won, err := st.ClaimFreeProMail(ctx, id, ends.AddDate(0, 0, -1), now); err != nil || won {
		t.Fatalf("about another day: %v, %v", won, err)
	}

	if won, err := st.ClaimFreeProMail(ctx, id, ends, now); err != nil || !won {
		t.Fatalf("after an email that failed: %v, %v", won, err)
	}

	if _, err := st.ChangeFreePro(ctx, id, "", "", ends.AddDate(0, 0, 7), now); err != nil {
		t.Fatal(err)
	}

	if won, err := st.ClaimFreeProMail(ctx, id, ends.AddDate(0, 0, 7), now); err != nil || !won {
		t.Fatalf("about a new last day: %v, %v", won, err)
	}

	if err := st.SettleWaitlist(ctx, "ada@example.com", "plan_pro", now); err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := st.EndFreePro(ctx, id, FreeProByAdmin, now, itPaying); err != nil {
		t.Fatal(err)
	}

	if got := pending(); got != 3 {
		t.Fatalf("%d notices are owed after the end, want 3", got)
	}

	// The alert emails of those who have it now, and of nobody else.
	_, team := itPerson(t, st, "cyd@example.com", now)
	cyd, _, err := st.GiveFreePro(ctx, "cyd@example.com", "", "", ends, now, 5)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := st.StartFreePro(ctx, cyd, team, now); err != nil {
		t.Fatal(err)
	}

	_, other := itPerson(t, st, "dee@example.com", now)

	for i, tm := range []uint64{team, other} {
		if _, err := db.Exec(`INSERT INTO alert_channels (id, team_id, kind, target, enabled, created_at) VALUES (?, ?, 'email', 'x@example.com', 1, ?)`,
			i+1, tm, T(now)); err != nil {
			t.Fatal(err)
		}

		if _, err := db.Exec(`INSERT INTO alert_deliveries (team_id, rule_id, channel_id, event, dedupe_key, status, created_at) VALUES (?, 0, ?, 'opened', ?, 'sent', ?)`,
			tm, i+1, i, T(now)); err != nil {
			t.Fatal(err)
		}
	}

	if n, err := st.FreeProEmails(ctx, now.Add(-time.Hour)); err != nil || n != 1 {
		t.Fatalf("their alert emails: %d, %v", n, err)
	}
}

// An account that is deleted takes its free Pro along, the ended ones too.
func TestDeletedAccountTakesItsFreeProOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	user, team := itPerson(t, st, "ada@example.com", now)

	for range 2 {
		id, _, err := st.GiveFreePro(ctx, "ada@example.com", "a note", "", now.AddDate(0, 1, 0), now, 5)
		if err != nil {
			t.Fatal(err)
		}

		if _, _, err := st.StartFreePro(ctx, id, team, now); err != nil {
			t.Fatal(err)
		}

		if itCount(t, db, `SELECT COUNT(*) FROM free_pro`) == 1 {
			if _, _, _, err := st.EndFreePro(ctx, id, FreeProByAdmin, now, itPaying); err != nil {
				t.Fatal(err)
			}
		}
	}

	if _, _, err := st.GiveFreePro(ctx, "bob@example.com", "", "", now.AddDate(0, 1, 0), now, 5); err != nil {
		t.Fatal(err)
	}

	if _, gone, err := st.DeleteAccount(ctx, user, func(Holdings) error { return nil }); err != nil || !gone {
		t.Fatalf("deleted: %v, %v", gone, err)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(email) FROM free_pro`); got != "bob@example.com" {
		t.Errorf("left: %q", got)
	}
}
