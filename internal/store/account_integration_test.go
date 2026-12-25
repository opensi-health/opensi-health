//go:build integration

package store

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestITUsersAndTeams(t *testing.T) {
	s, db := itStore(t)

	if _, ok, err := s.UserByEmail(itCtx, "nobody@example.test"); err != nil || ok {
		t.Fatalf("UserByEmail on an empty table = %v, %v", ok, err)
	}

	if _, ok, err := s.UserByGoogleSub(itCtx, "sub-1"); err != nil || ok {
		t.Fatalf("UserByGoogleSub on an empty table = %v, %v", ok, err)
	}

	if _, ok, err := s.TeamByID(itCtx, 1); err != nil || ok {
		t.Fatalf("TeamByID on an empty table = %v, %v", ok, err)
	}

	if ms, err := s.Memberships(itCtx, 1); err != nil || len(ms) != 0 {
		t.Fatalf("Memberships on an empty table = %v, %v", ms, err)
	}

	ada, err := s.CreateUser(itCtx, "ada@example.test", "Ada", "", at)
	if err != nil || ada == 0 {
		t.Fatalf("CreateUser = %d, %v", ada, err)
	}

	// Two users without a Google account: the unique index must not see two
	// empty subjects.
	bob, err := s.CreateUser(itCtx, "bob@example.test", "", "", at)
	if err != nil {
		t.Fatalf("a second user without a Google subject: %v", err)
	}

	if got := itText(t, db, `SELECT COALESCE(google_sub, 'NULL') FROM users WHERE id = ?`, ada); got != "NULL" {
		t.Fatalf("an empty Google subject is stored as %q", got)
	}

	// The address is unique, whatever its case (the column's collation).
	if _, err := s.CreateUser(itCtx, "ADA@example.test", "", "", at); err == nil {
		t.Fatal("a second user with the same address in capitals was created")
	}

	if u, ok, _ := s.UserByEmail(itCtx, "Ada@Example.Test"); !ok || u.ID != ada || u.Email != "ada@example.test" || u.Name != "Ada" || u.GoogleSub != "" {
		t.Fatalf("UserByEmail in another case = %+v, %v", u, ok)
	}

	// LinkGoogle keeps a name the user already has and fills an empty one.
	if err := s.LinkGoogle(itCtx, ada, "sub-ada", "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}

	if err := s.LinkGoogle(itCtx, bob, "sub-bob", "Bob"); err != nil {
		t.Fatal(err)
	}

	if u, ok, _ := s.UserByGoogleSub(itCtx, "sub-ada"); !ok || u.ID != ada || u.Name != "Ada" || u.GoogleSub != "sub-ada" {
		t.Fatalf("UserByGoogleSub = %+v, %v", u, ok)
	}

	if u, _, _ := s.UserByGoogleSub(itCtx, "sub-bob"); u.ID != bob || u.Name != "Bob" {
		t.Fatalf("the empty name was not filled: %+v", u)
	}

	// One Google account cannot be linked to two users.
	if err := s.LinkGoogle(itCtx, bob, "sub-ada", ""); err == nil {
		t.Fatal("the same Google subject was linked to a second user")
	}

	if err := s.TouchLogin(itCtx, ada, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', CAST(created_at AS CHAR), CAST(last_login_at AS CHAR)) FROM users WHERE id = ?`, ada); got != "2026-10-04 12:00:00.000|2026-10-04 13:00:00.000" {
		t.Fatalf("times stored as %s", got)
	}

	// Teams: the creator is the owner and has a seat; the plan starts as free.
	own, err := s.CreateTeam(itCtx, "Ada's team", ada, at)
	if err != nil {
		t.Fatal(err)
	}

	if tm, ok, _ := s.TeamByID(itCtx, own); !ok || tm.Name != "Ada's team" || tm.OwnerID != ada || tm.Plan != "free" {
		t.Fatalf("TeamByID = %+v, %v", tm, ok)
	}

	bobs, err := s.CreateTeam(itCtx, "Bob's team", bob, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	if n, _ := s.CountMembers(itCtx, own); n != 1 {
		t.Fatalf("CountMembers = %d", n)
	}

	// Ada is invited to Bob's team; inviting her twice changes nothing.
	if ok, err := s.AddMember(itCtx, bobs, ada, RoleMember, at.Add(2*time.Minute)); err != nil || !ok {
		t.Fatalf("AddMember = %v, %v", ok, err)
	}

	if ok, err := s.AddMember(itCtx, bobs, ada, RoleOwner, at.Add(3*time.Minute)); err != nil || ok {
		t.Fatalf("AddMember again = %v, %v; want false", ok, err)
	}

	ms, err := s.Members(itCtx, bobs)
	if err != nil || len(ms) != 2 || ms[0].UserID != bob || ms[0].Role != RoleOwner || ms[0].Seat != 1 ||
		ms[1].UserID != ada || ms[1].Role != RoleMember || ms[1].Email != "ada@example.test" || ms[1].Seat != 2 {
		t.Fatalf("Members = %+v, %v", ms, err)
	}

	if n, _ := s.CountMembers(itCtx, bobs); n != 2 {
		t.Fatalf("CountMembers = %d", n)
	}

	// Every team of a user, her own first, with the seat she holds in each.
	mine, err := s.Memberships(itCtx, ada)
	if err != nil || len(mine) != 2 {
		t.Fatalf("Memberships of Ada = %+v, %v", mine, err)
	}

	if m := mine[0]; m.TeamID != own || m.Name != "Ada's team" || m.Plan != "free" || m.Role != RoleOwner || m.Seat != 1 || !m.JoinedAt.Equal(at) {
		t.Fatalf("her own team = %+v", m)
	}

	if m := mine[1]; m.TeamID != bobs || m.Role != RoleMember || m.Seat != 2 || !m.JoinedAt.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("the team she was invited to = %+v", m)
	}

	if theirs, _ := s.Memberships(itCtx, bob); len(theirs) != 1 || theirs[0].TeamID != bobs || theirs[0].Seat != 1 {
		t.Fatalf("Memberships of Bob = %+v", theirs)
	}

	// The owner holds seat 1 even when a member's row is older.
	if _, err := db.Exec(`UPDATE team_members SET created_at = ? WHERE team_id = ? AND user_id = ?`, T(at.Add(-time.Hour)), bobs, ada); err != nil {
		t.Fatal(err)
	}

	seats := map[uint64]int{}

	ms, _ = s.Members(itCtx, bobs)
	for _, m := range ms {
		seats[m.UserID] = m.Seat
	}

	if len(ms) != 2 || seats[bob] != 1 || seats[ada] != 2 {
		t.Fatalf("with an older member row: %+v", ms)
	}

	if err := s.SetTeamPlan(itCtx, own, "team"); err != nil {
		t.Fatal(err)
	}

	if tm, _, _ := s.TeamByID(itCtx, own); tm.Plan != "team" {
		t.Fatalf("plan = %q", tm.Plan)
	}
}

func TestITSessions(t *testing.T) {
	s, db := itStore(t)
	user, team := itTeam(t, s, "ada@example.test", "pro")

	id := strings.Repeat("s", 64)
	expires := at.Add(time.Hour)

	if _, ok, err := s.SessionByID(itCtx, id, at); err != nil || ok {
		t.Fatalf("SessionByID on an empty table = %v, %v", ok, err)
	}

	if err := s.CreateSession(itCtx, id, user, team, strings.Repeat("c", 64), at, expires); err != nil {
		t.Fatal(err)
	}

	r, ok, err := s.SessionByID(itCtx, id, at)
	if err != nil || !ok {
		t.Fatalf("SessionByID = %v, %v", ok, err)
	}

	if r.ID != id || r.UserID != user || r.TeamID != team || r.CSRF != strings.Repeat("c", 64) || !r.ExpiresAt.Equal(expires) ||
		r.Email != "ada@example.test" || r.TeamName != "ada@example.test's team" || r.Plan != "pro" || r.Role != RoleOwner || r.Seat != 1 {
		t.Fatalf("session = %+v", r)
	}

	// The expiry boundary: live until the millisecond before, gone at it.
	if _, ok, _ := s.SessionByID(itCtx, id, expires.Add(-time.Millisecond)); !ok {
		t.Fatal("the session is gone one millisecond before it expires")
	}

	if _, ok, _ := s.SessionByID(itCtx, id, expires); ok {
		t.Fatal("the session is still live at its expiry time")
	}

	if _, ok, _ := s.SessionByID(itCtx, id, expires.Add(time.Millisecond)); ok {
		t.Fatal("the session is live after it expired")
	}

	// The same instant said in another zone is the same instant.
	if _, ok, _ := s.SessionByID(itCtx, id, expires.Add(-time.Millisecond).In(time.FixedZone("x", 9*3600))); !ok {
		t.Fatal("a time in another zone gave another answer")
	}

	// Switching the session to another team needs a seat there, and a live
	// session; it replaces the CSRF token.
	bob, bobs := itTeam(t, s, "bob@example.test", "")
	newCSRF := strings.Repeat("n", 64)

	if ok, err := s.SwitchSessionTeam(itCtx, id, bobs, newCSRF, at); err != nil || ok {
		t.Fatalf("SwitchSessionTeam to a team without a seat = %v, %v", ok, err)
	}

	if _, err := s.AddMember(itCtx, bobs, user, RoleMember, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if ok, err := s.SwitchSessionTeam(itCtx, id, bobs, newCSRF, expires); err != nil || ok {
		t.Fatalf("SwitchSessionTeam of an expired session = %v, %v", ok, err)
	}

	if ok, err := s.SwitchSessionTeam(itCtx, id, bobs, newCSRF, at); err != nil || !ok {
		t.Fatalf("SwitchSessionTeam = %v, %v", ok, err)
	}

	if r, ok, _ := s.SessionByID(itCtx, id, at); !ok || r.TeamID != bobs || r.CSRF != newCSRF || r.Role != RoleMember || r.Seat != 2 || r.Plan != "free" || r.UserID != user {
		t.Fatalf("after the switch = %+v, %v", r, ok)
	}

	if ok, err := s.SwitchSessionTeam(itCtx, id, team, strings.Repeat("c", 64), at); err != nil || !ok {
		t.Fatalf("SwitchSessionTeam back = %v, %v", ok, err)
	}

	_ = bob

	// A user removed from the team loses the session with the seat.
	if _, err := db.Exec(`DELETE FROM team_members WHERE team_id = ? AND user_id = ?`, team, user); err != nil {
		t.Fatal(err)
	}

	if _, ok, _ := s.SessionByID(itCtx, id, at); ok {
		t.Fatal("the session outlived the seat")
	}

	if _, err := s.AddMember(itCtx, team, user, RoleOwner, at); err != nil {
		t.Fatal(err)
	}

	// SweepAuth: what has expired at the given time goes, the rest stays.
	other := strings.Repeat("t", 64)
	if err := s.CreateSession(itCtx, other, user, team, strings.Repeat("d", 64), at, expires.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}

	if err := s.CreateMagicLink(itCtx, strings.Repeat("1", 64), "ada@example.test", at, expires); err != nil {
		t.Fatal(err)
	}

	if err := s.CreateMagicLink(itCtx, strings.Repeat("2", 64), "ada@example.test", at, expires.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}

	if err := s.SweepAuth(itCtx, expires.Add(-time.Millisecond)); err != nil {
		t.Fatal(err)
	}

	if itCount(t, db, `SELECT COUNT(*) FROM sessions`) != 2 || itCount(t, db, `SELECT COUNT(*) FROM magic_links`) != 2 {
		t.Fatal("SweepAuth removed something that had not expired")
	}

	if err := s.SweepAuth(itCtx, expires); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(LEFT(id, 1)) FROM sessions`); got != "t" {
		t.Fatalf("sessions left after the sweep: %s", got)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(LEFT(token_hash, 1)) FROM magic_links`); got != "2" {
		t.Fatalf("magic links left after the sweep: %s", got)
	}

	if err := s.DeleteSession(itCtx, other); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM sessions`); n != 0 {
		t.Fatalf("%d sessions after DeleteSession", n)
	}

	// Deleting the user takes the sessions along (the foreign key).
	if err := s.CreateSession(itCtx, id, user, team, strings.Repeat("c", 64), at, expires); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`DELETE FROM teams WHERE id = ?`, team); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`DELETE FROM users WHERE id = ?`, user); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM sessions`); n != 0 {
		t.Fatalf("%d sessions outlived their user", n)
	}
}

func TestITMagicLinkIsSingleUseUnderConcurrency(t *testing.T) {
	s, db := itStore(t)

	hash := strings.Repeat("a", 64)
	expires := at.Add(15 * time.Minute)

	if _, ok, err := s.ConsumeMagicLink(itCtx, hash, at); err != nil || ok {
		t.Fatalf("ConsumeMagicLink of an unknown token = %v, %v", ok, err)
	}

	if err := s.CreateMagicLink(itCtx, hash, "ada@example.test", at, expires); err != nil {
		t.Fatal(err)
	}

	// Opening the link only looks, however often: it stays usable.
	for range 3 {
		if ok, err := s.MagicLinkUsable(itCtx, hash, at); err != nil || !ok {
			t.Fatalf("MagicLinkUsable of a fresh link = %v, %v", ok, err)
		}
	}

	if got := itText(t, db, `SELECT COALESCE(CAST(used_at AS CHAR), 'unused') FROM magic_links`); got != "unused" {
		t.Fatalf("looking at the link set used_at = %s", got)
	}

	// The same token twice is refused by the primary key.
	if err := s.CreateMagicLink(itCtx, hash, "eve@example.test", at, expires); err == nil {
		t.Fatal("a second link with the same token hash was stored")
	}

	const consumers = 20

	var (
		wg    sync.WaitGroup
		wins  atomic.Int32
		start = make(chan struct{})
	)

	for range consumers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			<-start

			email, ok, err := s.ConsumeMagicLink(itCtx, hash, at.Add(time.Minute))
			if err != nil {
				t.Error(err)
			}

			if ok {
				wins.Add(1)

				if email != "ada@example.test" {
					t.Errorf("the winner got %q", email)
				}
			}
		}()
	}

	close(start)
	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("%d of %d concurrent consumers signed in with one link", wins.Load(), consumers)
	}

	if got := itText(t, db, `SELECT CAST(used_at AS CHAR) FROM magic_links`); got != "2026-10-04 12:01:00.000" {
		t.Fatalf("used_at = %s", got)
	}

	if ok, err := s.MagicLinkUsable(itCtx, hash, at.Add(2*time.Minute)); err != nil || ok {
		t.Fatalf("MagicLinkUsable of a used link = %v, %v", ok, err)
	}

	if ok, err := s.MagicLinkUsable(itCtx, strings.Repeat("f", 64), at); err != nil || ok {
		t.Fatalf("MagicLinkUsable of an unknown token = %v, %v", ok, err)
	}

	// The expiry boundary, on fresh links.
	for i, c := range []struct {
		now  time.Time
		want bool
	}{{expires.Add(-time.Millisecond), true}, {expires, false}, {expires.Add(time.Second), false}} {
		h := strings.Repeat(string(rune('b'+i)), 64)
		if err := s.CreateMagicLink(itCtx, h, "x@example.test", at, expires); err != nil {
			t.Fatal(err)
		}

		if ok, err := s.MagicLinkUsable(itCtx, h, c.now); err != nil || ok != c.want {
			t.Errorf("MagicLinkUsable at %s = %v, %v; want %v", c.now.Format("15:04:05.000"), ok, err, c.want)
		}

		if _, ok, err := s.ConsumeMagicLink(itCtx, h, c.now); err != nil || ok != c.want {
			t.Errorf("ConsumeMagicLink at %s = %v, %v; want %v", c.now.Format("15:04:05.000"), ok, err, c.want)
		}
	}
}

func TestITBillingAndSubscriptions(t *testing.T) {
	s, db := itStore(t)
	_, team := itTeam(t, s, "ada@example.test", "")
	_, other := itTeam(t, s, "bob@example.test", "")

	// The insert is the idempotency check, per provider.
	if ok, err := s.InsertBillingEvent(itCtx, "stripe", "evt_1", at); err != nil || !ok {
		t.Fatalf("InsertBillingEvent = %v, %v", ok, err)
	}

	if ok, err := s.InsertBillingEvent(itCtx, "stripe", "evt_1", at.Add(time.Hour)); err != nil || ok {
		t.Fatalf("InsertBillingEvent of a duplicate = %v, %v; want false", ok, err)
	}

	if ok, err := s.InsertBillingEvent(itCtx, "razorpay", "evt_1", at); err != nil || !ok {
		t.Fatalf("the same event ID from the other provider = %v, %v", ok, err)
	}

	// Dodo is a provider of its own; a provider the column does not take
	// is an error, never a row with an empty provider reported as new.
	if ok, err := s.InsertBillingEvent(itCtx, "dodo", "evt_1", at); err != nil || !ok {
		t.Fatalf("a Dodo event = %v, %v", ok, err)
	}

	if ok, err := s.InsertBillingEvent(itCtx, "dodo", "evt_1", at); err != nil || ok {
		t.Fatalf("a Dodo redelivery = %v, %v; want false", ok, err)
	}

	if ok, err := s.InsertBillingEvent(itCtx, "paypal", "evt_1", at); err == nil || ok {
		t.Fatalf("an unknown provider = %v, %v; want an error", ok, err)
	}

	if n := itText(t, db, `SELECT CAST(COUNT(*) AS CHAR) FROM billing_events WHERE provider = ''`); n != "0" {
		t.Fatalf("%s events were stored with no provider", n)
	}

	if got := itText(t, db, `SELECT CAST(received_at AS CHAR) FROM billing_events WHERE provider = 'stripe'`); got != "2026-10-04 12:00:00.000" {
		t.Fatalf("the duplicate changed received_at to %s", got)
	}

	// Twenty deliveries of one event at once: one is processed.
	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)

	for range 20 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if ok, err := s.InsertBillingEvent(itCtx, "stripe", "evt_race", at); err != nil {
				t.Error(err)
			} else if ok {
				wins.Add(1)
			}
		}()
	}

	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("%d of 20 concurrent deliveries were accepted as new", wins.Load())
	}

	// A failed event is forgotten, so the provider's retry is new again.
	if err := s.DeleteBillingEvent(itCtx, "stripe", "evt_1"); err != nil {
		t.Fatal(err)
	}

	if ok, _ := s.InsertBillingEvent(itCtx, "stripe", "evt_1", at); !ok {
		t.Fatal("the retry of a forgotten event was refused")
	}

	// Subscriptions: one row per team.
	if _, ok, err := s.SubscriptionByTeam(itCtx, team); err != nil || ok {
		t.Fatalf("SubscriptionByTeam on an empty table = %v, %v", ok, err)
	}

	sub := Subscription{TeamID: team, Provider: "stripe", ExternalID: "sub_1", CustomerID: "cus_1", Plan: "pro", Status: "active",
		CurrentPeriodEnd: at.Add(30 * 24 * time.Hour), CancelAtPeriodEnd: true, UpdatedAt: at}

	if err := s.UpsertSubscription(itCtx, sub); err != nil {
		t.Fatal(err)
	}

	got, ok, err := s.SubscriptionByTeam(itCtx, team)
	if err != nil || !ok || got.Provider != "stripe" || got.ExternalID != "sub_1" || got.CustomerID != "cus_1" || got.Plan != "pro" ||
		got.Status != "active" || !got.CurrentPeriodEnd.Equal(sub.CurrentPeriodEnd) || !got.CancelAtPeriodEnd || !got.UpdatedAt.Equal(at) {
		t.Fatalf("SubscriptionByTeam = %+v, %v, %v", got, ok, err)
	}

	// An update without a customer keeps the customer; an unknown period end is NULL.
	sub.CustomerID, sub.Status, sub.Plan, sub.CurrentPeriodEnd, sub.UpdatedAt = "", "canceled", "free", time.Time{}, at.Add(time.Hour)
	sub.CancelAtPeriodEnd = false

	if err := s.UpsertSubscription(itCtx, sub); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM subscriptions`); n != 1 {
		t.Fatalf("%d subscription rows for one team", n)
	}

	got, ok, _ = s.SubscriptionByExternal(itCtx, "stripe", "sub_1")
	if !ok || got.TeamID != team || got.CustomerID != "cus_1" || got.Status != "canceled" || got.Plan != "free" || !got.CurrentPeriodEnd.IsZero() || got.CancelAtPeriodEnd || !got.UpdatedAt.Equal(at.Add(time.Hour)) {
		t.Fatalf("after the update = %+v, %v", got, ok)
	}

	// A row is updated only while it is as it was read.
	read, _, _ := s.SubscriptionByTeam(itCtx, team)
	stale := read
	stale.UpdatedAt = read.UpdatedAt.Add(-time.Millisecond)

	if ok, err := s.UpdateSubscriptionIf(itCtx, stale, "active", true, at.Add(2*time.Hour)); ok || err != nil {
		t.Fatalf("a row written since it was read was updated: %v, %v", ok, err)
	}

	if ok, err := s.UpdateSubscriptionIf(itCtx, read, "active", true, at.Add(2*time.Hour)); !ok || err != nil {
		t.Fatalf("the row as read was not updated: %v, %v", ok, err)
	}

	if now, _, _ := s.SubscriptionByTeam(itCtx, team); now.Status != "active" || !now.CancelAtPeriodEnd {
		t.Fatalf("after the update: %+v", now)
	}

	// Moving to the other provider replaces the row.
	sub.Provider, sub.ExternalID, sub.CustomerID, sub.Plan, sub.Status = "razorpay", "rzp_9", "cust_9", "team", "active"

	if err := s.UpsertSubscription(itCtx, sub); err != nil {
		t.Fatal(err)
	}

	if _, ok, _ := s.SubscriptionByExternal(itCtx, "stripe", "sub_1"); ok {
		t.Fatal("the old provider's subscription is still found")
	}

	if got, ok, _ := s.SubscriptionByExternal(itCtx, "razorpay", "rzp_9"); !ok || got.TeamID != team || got.CustomerID != "cust_9" || got.Plan != "team" {
		t.Fatalf("after the move = %+v, %v", got, ok)
	}

	// A Dodo subscription is stored as Dodo's.
	sub.Provider, sub.ExternalID, sub.CustomerID, sub.Plan = "dodo", "sub_dodo", "cus_dodo", "pro"

	if err := s.UpsertSubscription(itCtx, sub); err != nil {
		t.Fatalf("a Dodo subscription: %v", err)
	}

	if got, ok, _ := s.SubscriptionByExternal(itCtx, "dodo", "sub_dodo"); !ok || got.TeamID != team || got.Plan != "pro" {
		t.Fatalf("the Dodo subscription = %+v, %v", got, ok)
	}

	if _, ok, _ := s.SubscriptionByTeam(itCtx, other); ok {
		t.Fatal("the other team has a subscription")
	}
}

func TestITAPIKeysAndUsage(t *testing.T) {
	s, db := itStore(t)
	_, team := itTeam(t, s, "ada@example.test", "pro")
	_, other := itTeam(t, s, "bob@example.test", "")

	if ks, err := s.APIKeys(itCtx, team); err != nil || len(ks) != 0 {
		t.Fatalf("APIKeys on an empty table = %v, %v", ks, err)
	}

	if _, ok, err := s.APIKeyByHash(itCtx, strings.Repeat("0", 64)); err != nil || ok {
		t.Fatalf("APIKeyByHash on an empty table = %v, %v", ok, err)
	}

	if u, err := s.APIUsage(itCtx, "2026-10"); err != nil || len(u) != 0 {
		t.Fatalf("APIUsage on an empty table = %v, %v", u, err)
	}

	h1, h2 := strings.Repeat("1", 64), strings.Repeat("2", 64)

	k1, err := s.CreateAPIKey(itCtx, team, "ci", h1, "osk_abcd", at)
	if err != nil {
		t.Fatal(err)
	}

	k2, err := s.CreateAPIKey(itCtx, team, "laptop", h2, "osk_efgh", at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	// The hash is unique across teams.
	if _, err := s.CreateAPIKey(itCtx, other, "copy", h1, "osk_abcd", at); err == nil {
		t.Fatal("the same key hash was stored for a second team")
	}

	if o, ok, _ := s.APIKeyByHash(itCtx, h1); !ok || o.KeyID != k1 || o.TeamID != team || o.Plan != "pro" {
		t.Fatalf("APIKeyByHash = %+v, %v", o, ok)
	}

	if err := s.TouchAPIKey(itCtx, k1, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Revoking needs the right team, and works once.
	if ok, _ := s.RevokeAPIKey(itCtx, other, k2, at); ok {
		t.Fatal("a key was revoked through another team")
	}

	if ok, err := s.RevokeAPIKey(itCtx, team, k2, at.Add(2*time.Hour)); err != nil || !ok {
		t.Fatalf("RevokeAPIKey = %v, %v", ok, err)
	}

	if ok, _ := s.RevokeAPIKey(itCtx, team, k2, at.Add(3*time.Hour)); ok {
		t.Fatal("a revoked key was revoked again")
	}

	if _, ok, _ := s.APIKeyByHash(itCtx, h2); ok {
		t.Fatal("a revoked key still authenticates")
	}

	ks, err := s.APIKeys(itCtx, team)
	if err != nil || len(ks) != 2 {
		t.Fatalf("APIKeys = %+v, %v", ks, err)
	}

	// Newest first.
	if k := ks[0]; k.ID != k2 || k.Name != "laptop" || k.Prefix != "osk_efgh" || !k.CreatedAt.Equal(at.Add(time.Minute)) || !k.LastUsedAt.IsZero() || !k.RevokedAt.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("the revoked key lists as %+v", k)
	}

	if k := ks[1]; k.ID != k1 || !k.LastUsedAt.Equal(at.Add(time.Hour)) || !k.RevokedAt.IsZero() {
		t.Fatalf("the active key lists as %+v", k)
	}

	// Usage adds up per team and month, also under concurrency.
	var wg sync.WaitGroup

	for range 20 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if err := s.AddAPIUsage(itCtx, team, "2026-10", 5); err != nil {
				t.Error(err)
			}
		}()
	}

	wg.Wait()

	if err := s.AddAPIUsage(itCtx, team, "2026-09", 7); err != nil {
		t.Fatal(err)
	}

	if err := s.AddAPIUsage(itCtx, other, "2026-10", 1); err != nil {
		t.Fatal(err)
	}

	u, err := s.APIUsage(itCtx, "2026-10")
	if err != nil || len(u) != 2 || u[team] != 100 || u[other] != 1 {
		t.Fatalf("APIUsage = %v, %v", u, err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM api_usage`); n != 3 {
		t.Fatalf("%d usage rows", n)
	}
}

func TestITPrivateTargets(t *testing.T) {
	s, _ := itStore(t)
	_, team := itTeam(t, s, "ada@example.test", "pro")
	_, other := itTeam(t, s, "bob@example.test", "")

	if ts, err := s.PrivateTargets(itCtx, team); err != nil || len(ts) != 0 {
		t.Fatalf("PrivateTargets on an empty table = %v, %v", ts, err)
	}

	if ds, err := s.DuePrivateTargets(itCtx, at); err != nil || len(ds) != 0 {
		t.Fatalf("DuePrivateTargets on an empty table = %v, %v", ds, err)
	}

	creds := []byte{0, 0xff, '\'', '"', '\\', 0x1a, 0}

	first, err := s.CreatePrivateTarget(itCtx, PrivateTarget{TeamID: team, Name: "Prod", Kind: "llm.openai", BaseURL: "https://llm.internal.test/v1",
		Model: "gpt-x", CredentialsEnc: creds, EveryS: 300}, at)
	if err != nil {
		t.Fatal(err)
	}

	second, err := s.CreatePrivateTarget(itCtx, PrivateTarget{TeamID: team, Name: "Staging", Kind: "llm.openai", CredentialsEnc: creds, EveryS: 60}, at)
	if err != nil {
		t.Fatal(err)
	}

	theirs, err := s.CreatePrivateTarget(itCtx, PrivateTarget{TeamID: other, Name: "Theirs", Kind: "llm.openai", CredentialsEnc: []byte{1}, EveryS: 300}, at)
	if err != nil {
		t.Fatal(err)
	}

	ts, err := s.PrivateTargets(itCtx, team)
	if err != nil || len(ts) != 2 {
		t.Fatalf("PrivateTargets = %+v, %v", ts, err)
	}

	if p := ts[0]; p.ID != first || p.Name != "Prod" || p.BaseURL != "https://llm.internal.test/v1" || p.Model != "gpt-x" || string(p.CredentialsEnc) != string(creds) ||
		p.EveryS != 300 || !p.Enabled || p.LastClass != -1 || p.LastTTFTMS != -1 || !p.LastCheckedAt.IsZero() || !p.CreatedAt.Equal(at) {
		t.Fatalf("the first target reads back as %+v", p)
	}

	if n, _ := s.CountPrivateTargets(itCtx, team); n != 2 {
		t.Fatalf("CountPrivateTargets = %d", n)
	}

	// Never checked: all three are due, each with its team's plan and its
	// position inside its own team.
	due, err := s.DuePrivateTargets(itCtx, at)
	if err != nil || len(due) != 3 {
		t.Fatalf("DuePrivateTargets = %+v, %v", due, err)
	}

	if due[0].ID != first || due[0].Plan != "pro" || due[0].Position != 1 || due[1].ID != second || due[1].Position != 2 ||
		due[2].ID != theirs || due[2].Plan != "free" || due[2].Position != 1 {
		t.Fatalf("due = %+v", due)
	}

	// A result: class 0 with a first-token time, and a failure without one.
	if err := s.SavePrivateResult(itCtx, team, first, PrivateResult{Class: 0, TTFTMS: 812, At: at}); err != nil {
		t.Fatal(err)
	}

	if err := s.SavePrivateResult(itCtx, team, second, PrivateResult{Class: 3, TTFTMS: -1, At: at, Streak: 2, FailingSince: at.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}

	// Through the wrong team nothing is written.
	if err := s.SavePrivateResult(itCtx, team, theirs, PrivateResult{Class: 5, TTFTMS: 1, At: at}); err != nil {
		t.Fatal(err)
	}

	ts, _ = s.PrivateTargets(itCtx, team)
	if ts[0].LastClass != 0 || ts[0].LastTTFTMS != 812 || !ts[0].LastCheckedAt.Equal(at) || ts[1].LastClass != 3 || ts[1].LastTTFTMS != -1 ||
		ts[0].FailStreak != 0 || !ts[0].FailingSince.IsZero() || ts[1].FailStreak != 2 || !ts[1].FailingSince.Equal(at.Add(-time.Minute)) {
		t.Fatalf("after the results: %+v", ts)
	}

	if other, _ := s.PrivateTargets(itCtx, other); other[0].LastClass != -1 {
		t.Fatalf("a result was written through another team: %+v", other[0])
	}

	// Due again exactly when the interval has passed, not a millisecond before.
	ids := func(now time.Time) string {
		ds, err := s.DuePrivateTargets(itCtx, now)
		if err != nil {
			t.Fatal(err)
		}

		var out []string
		for _, d := range ds {
			out = append(out, map[uint64]string{first: "first", second: "second", theirs: "theirs"}[d.ID])
		}

		return strings.Join(out, ",")
	}

	for now, want := range map[time.Time]string{
		at.Add(59*time.Second + 999*time.Millisecond): "theirs",
		at.Add(60 * time.Second):                      "second,theirs",
		at.Add(300*time.Second - time.Millisecond):    "second,theirs",
		at.Add(300 * time.Second):                     "first,second,theirs",
	} {
		if got := ids(now); got != want {
			t.Errorf("due at +%s: %s, want %s", now.Sub(at), got, want)
		}
	}

	if ok, _ := s.DeletePrivateTarget(itCtx, other, first); ok {
		t.Fatal("a target was deleted through another team")
	}

	if ok, err := s.DeletePrivateTarget(itCtx, team, first); err != nil || !ok {
		t.Fatalf("DeletePrivateTarget = %v, %v", ok, err)
	}

	// The second target moves up to position 1.
	if due, _ := s.DuePrivateTargets(itCtx, at.Add(time.Hour)); len(due) != 2 || due[0].ID != second || due[0].Position != 1 {
		t.Fatalf("after the delete: %+v", due)
	}

	// A reported check: no credentials, never due for our cron, found by its
	// token's hash with its plan and position, and its token is unique.
	hash := strings.Repeat("c", 64)

	reported, err := s.CreatePrivateTarget(itCtx, PrivateTarget{TeamID: team, Name: "Mine", Kind: "llm.openai", Model: "gpt-x",
		CredentialsEnc: []byte{}, ReportHash: hash, ServiceID: 7, EveryS: 60}, at)
	if err != nil {
		t.Fatal(err)
	}

	if due, _ := s.DuePrivateTargets(itCtx, at.Add(time.Hour)); len(due) != 2 {
		t.Fatalf("a reported check is due for the cron: %+v", due)
	}

	d, ok, err := s.ReportedTarget(itCtx, hash)
	if err != nil || !ok || d.ID != reported || d.TeamID != team || !d.Reported || d.Plan != "pro" || d.Position != 2 || len(d.CredentialsEnc) != 0 || d.ServiceID != 7 {
		t.Fatalf("ReportedTarget = %+v, %v, %v", d, ok, err)
	}

	if _, ok, err := s.ReportedTarget(itCtx, strings.Repeat("d", 64)); ok || err != nil {
		t.Fatalf("ReportedTarget of an unknown hash = %v, %v", ok, err)
	}

	if _, err := s.CreatePrivateTarget(itCtx, PrivateTarget{TeamID: other, Name: "Copy", Kind: "llm.openai", CredentialsEnc: []byte{},
		ReportHash: hash, EveryS: 60}, at); err == nil {
		t.Fatal("two checks share a report token")
	}

	if ts, _ := s.PrivateTargets(itCtx, team); len(ts) != 2 || ts[0].Reported || !ts[1].Reported || ts[0].ServiceID != 0 {
		t.Fatalf("reported marks after the add: %+v", ts)
	}
}

func TestITNewsletter(t *testing.T) {
	s, db := itStore(t)

	token, next := strings.Repeat("a", 64), strings.Repeat("b", 64)

	if _, ok, err := s.NewsletterByEmail(itCtx, "ada@example.test"); err != nil || ok {
		t.Fatalf("NewsletterByEmail on an empty table = %v, %v", ok, err)
	}

	if ok, err := s.ConfirmNewsletter(itCtx, token, at); err != nil || ok {
		t.Fatalf("ConfirmNewsletter of an unknown token = %v, %v", ok, err)
	}

	if ok, err := s.UnsubscribeNewsletter(itCtx, token, at); err != nil || ok {
		t.Fatalf("UnsubscribeNewsletter of an unknown token = %v, %v", ok, err)
	}

	if rs, err := s.NewsletterRecipients(itCtx); err != nil || len(rs) != 0 {
		t.Fatalf("NewsletterRecipients on an empty table = %v, %v", rs, err)
	}

	if err := s.InsertNewsletter(itCtx, "ada@example.test", token, at); err != nil {
		t.Fatal(err)
	}

	// Signing up twice keeps the first row and its token.
	if err := s.InsertNewsletter(itCtx, "ada@example.test", next, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT CONCAT(COUNT(*), '|', MAX(LEFT(token_hash, 1))) FROM newsletter_subscribers`); got != "1|a" {
		t.Fatalf("after a second signup: %s", got)
	}

	if n, ok, _ := s.NewsletterByEmail(itCtx, "ada@example.test"); !ok || n.Confirmed || n.Unsubscribed {
		t.Fatalf("a new subscriber = %+v, %v", n, ok)
	}

	// A link's token finds its subscriber, and only its own.
	if n, ok, err := s.NewsletterByToken(itCtx, token); err != nil || !ok || n.Email != "ada@example.test" || n.Confirmed {
		t.Fatalf("NewsletterByToken = %+v, %v, %v", n, ok, err)
	}

	if _, ok, err := s.NewsletterByToken(itCtx, next); err != nil || ok {
		t.Fatalf("NewsletterByToken of an unknown token = %v, %v", ok, err)
	}

	// Not confirmed: not a recipient.
	if rs, _ := s.NewsletterRecipients(itCtx); len(rs) != 0 {
		t.Fatalf("an unconfirmed address is a recipient: %v", rs)
	}

	// Confirming twice succeeds twice and keeps the first time.
	for i, when := range []time.Time{at.Add(time.Hour), at.Add(2 * time.Hour)} {
		if ok, err := s.ConfirmNewsletter(itCtx, token, when); err != nil || !ok {
			t.Fatalf("ConfirmNewsletter %d = %v, %v", i+1, ok, err)
		}
	}

	if got := itText(t, db, `SELECT CAST(confirmed_at AS CHAR) FROM newsletter_subscribers`); got != "2026-10-04 13:00:00.000" {
		t.Fatalf("confirmed_at = %s", got)
	}

	if rs, _ := s.NewsletterRecipients(itCtx); len(rs) != 1 || rs[0] != "ada@example.test" {
		t.Fatalf("NewsletterRecipients = %v", rs)
	}

	// Unsubscribing twice succeeds twice and keeps the first time.
	for i, when := range []time.Time{at.Add(3 * time.Hour), at.Add(4 * time.Hour)} {
		if ok, err := s.UnsubscribeNewsletter(itCtx, token, when); err != nil || !ok {
			t.Fatalf("UnsubscribeNewsletter %d = %v, %v", i+1, ok, err)
		}
	}

	if got := itText(t, db, `SELECT CAST(unsubscribed_at AS CHAR) FROM newsletter_subscribers`); got != "2026-10-04 15:00:00.000" {
		t.Fatalf("unsubscribed_at = %s", got)
	}

	if rs, _ := s.NewsletterRecipients(itCtx); len(rs) != 0 {
		t.Fatalf("an unsubscribed address is a recipient: %v", rs)
	}

	// The confirm link carries the same token as the unsubscribe link and
	// outlives it. After unsubscribing it must confirm nothing, on real rows:
	// the answer is false and the row does not change.
	before := itText(t, db, `SELECT CONCAT_WS('|', CAST(confirmed_at AS CHAR), CAST(unsubscribed_at AS CHAR), token_hash) FROM newsletter_subscribers`)

	if ok, err := s.ConfirmNewsletter(itCtx, token, at.Add(5*time.Hour)); err != nil || ok {
		t.Fatalf("ConfirmNewsletter after unsubscribing = %v, %v; want false", ok, err)
	}

	if after := itText(t, db, `SELECT CONCAT_WS('|', CAST(confirmed_at AS CHAR), CAST(unsubscribed_at AS CHAR), token_hash) FROM newsletter_subscribers`); after != before {
		t.Fatalf("the old confirm link changed the row:\n  %s\n  %s", before, after)
	}

	if n, _, _ := s.NewsletterByEmail(itCtx, "ada@example.test"); !n.Confirmed || !n.Unsubscribed {
		t.Fatalf("after unsubscribing = %+v", n)
	}

	if rs, _ := s.NewsletterRecipients(itCtx); len(rs) != 0 {
		t.Fatalf("the old confirm link subscribed the address again: %v", rs)
	}

	// Coming back is a new signup: a new token, unconfirmed until its link is
	// used. The old token is dead for both links.
	if err := s.ResetNewsletter(itCtx, "ada@example.test", next); err != nil {
		t.Fatal(err)
	}

	if n, _, _ := s.NewsletterByEmail(itCtx, "ada@example.test"); n.Confirmed || n.Unsubscribed {
		t.Fatalf("after the reset = %+v", n)
	}

	if ok, _ := s.ConfirmNewsletter(itCtx, token, at); ok {
		t.Fatal("the old token confirmed the new signup")
	}

	if ok, _ := s.UnsubscribeNewsletter(itCtx, token, at); ok {
		t.Fatal("the old token unsubscribed the new signup")
	}

	if ok, err := s.ConfirmNewsletter(itCtx, next, at.Add(6*time.Hour)); err != nil || !ok {
		t.Fatalf("ConfirmNewsletter with the new token = %v, %v", ok, err)
	}

	// A second subscriber; recipients come in signup order.
	if err := s.InsertNewsletter(itCtx, "bob@example.test", strings.Repeat("c", 64), at); err != nil {
		t.Fatal(err)
	}

	if ok, _ := s.ConfirmNewsletter(itCtx, strings.Repeat("c", 64), at); !ok {
		t.Fatal("the second subscriber could not confirm")
	}

	if rs, _ := s.NewsletterRecipients(itCtx); strings.Join(rs, ",") != "ada@example.test,bob@example.test" {
		t.Fatalf("NewsletterRecipients = %v", rs)
	}
}
