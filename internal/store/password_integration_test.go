//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Passwords against a real MySQL 8: one per person, the other sessions gone
// with it, and nothing left behind by a deleted account.
func TestPasswordsOnRealMySQL(t *testing.T) {
	s, db := itStore(t)
	ctx, now := context.Background(), time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}

	id, err := s.CreateUser(ctx, "ada@example.com", "", "", now)
	must(err)

	team, err := s.CreateTeam(ctx, "ada's team", id, now)
	must(err)

	bob, err := s.CreateUser(ctx, "bob@example.com", "", "", now)
	must(err)

	bobs, err := s.CreateTeam(ctx, "bob's team", bob, now)
	must(err)

	if _, _, ok, err := s.PasswordOf(ctx, id); ok || err != nil {
		t.Fatalf("a new person has a password: %v, %v", ok, err)
	}

	for _, sess := range []struct {
		id         string
		user, team uint64
	}{{"a0", id, team}, {"b", id, team}, {"c", bob, bobs}} {
		must(s.CreateSession(ctx, sess.id, sess.user, sess.team, "csrf", now, now.Add(time.Hour)))
	}

	set := func(was, hash, keep, fresh string, at time.Time, want bool) {
		t.Helper()

		if ok, err := s.SetPassword(ctx, id, was, hash, keep, fresh, at); ok != want || err != nil {
			t.Fatalf("%q in place of %q, from session %s: %v, %v, want %v", hash, was, keep, ok, err, want)
		}
	}

	must(s.CreateMagicLink(ctx, "link", "ada@example.com", now, now.Add(time.Hour)))
	must(s.CreateMagicLink(ctx, "bobs", "bob@example.com", now, now.Add(time.Hour)))

	set("", "$hash$1", "a0", "a1", now, true)
	set("$hash$1", "$hash$2", "a1", "a", now.Add(time.Minute), true)

	// Not over another one, nor from a session that ended or is another's.
	set("$hash$1", "$hash$x", "a", "x", now, false)
	set("", "$hash$x", "a", "x", now, false)
	set("$hash$2", "$hash$x", "b", "x", now, false)
	set("$hash$2", "$hash$x", "c", "x", now, false)
	set("$hash$2", "$hash$x", "a", "x", now.Add(2*time.Hour), false)

	for link, want := range map[string]bool{"link": false, "bobs": true} {
		if ok, err := s.MagicLinkUsable(ctx, link, now); ok != want || err != nil {
			t.Errorf("the sign-in link %s works: %v, want %v (%v)", link, ok, want, err)
		}
	}

	for hash, want := range map[string]bool{"$hash$1": false, "$hash$2": true} {
		if ok, err := s.PasswordIs(ctx, id, hash); ok != want || err != nil {
			t.Errorf("%s is the password: %v, want %v (%v)", hash, ok, want, err)
		}
	}

	if ok, err := s.PasswordIs(ctx, bob, ""); ok || err != nil {
		t.Errorf("bob, who has none, has one: %v, %v", ok, err)
	}

	if hash, at, ok, err := s.PasswordOf(ctx, id); hash != "$hash$2" || !at.Equal(now.Add(time.Minute)) || !ok || err != nil {
		t.Errorf("the password is %q of %v, %v, %v", hash, at, ok, err)
	}

	for sess, want := range map[string]bool{"a": true, "b": false, "c": true} {
		if _, ok, err := s.SessionByID(ctx, sess, now); ok != want || err != nil {
			t.Errorf("session %s is there: %v, want %v (%v)", sess, ok, want, err)
		}
	}

	// A new cost never brings an old password back.
	if ok, err := s.RehashPassword(ctx, id, "$hash$1", "$hash$3"); ok != false || err != nil {
		t.Errorf("rehashing $hash$1: %v, %v", ok, err)
	}

	if hash, _, _, _ := s.PasswordOf(ctx, id); hash != "$hash$2" {
		t.Errorf("rehashing an old password left %q", hash)
	}

	if ok, err := s.RehashPassword(ctx, id, "$hash$2", "$hash$3"); ok != true || err != nil {
		t.Errorf("rehashing $hash$2: %v, %v", ok, err)
	}

	if hash, _, _, _ := s.PasswordOf(ctx, id); hash != "$hash$3" {
		t.Errorf("rehashing left %q", hash)
	}

	// One that waits: for its address, in its time, once.
	must(s.SavePendingPassword(ctx, "p1", "eve@example.com", "$hash$e", now.Add(time.Minute)))

	for _, c := range []struct {
		email string
		at    time.Time
		ok    bool
	}{{"ada@example.com", now, false}, {"eve@example.com", now.Add(time.Hour), false}, {"eve@example.com", now, true}, {"eve@example.com", now, false}} {
		if hash, ok, err := s.TakePendingPassword(ctx, "p1", c.email, c.at); ok != c.ok || ok != (hash == "$hash$e") || err != nil {
			t.Errorf("%s at %v takes %q, %v, %v", c.email, c.at, hash, ok, err)
		}
	}

	must(s.SavePendingPassword(ctx, "p2", "eve@example.com", "$hash$e", now.Add(time.Minute)))
	must(s.SweepAuth(ctx, now.Add(2*time.Minute)))

	left := func(q string) (n int) {
		t.Helper()
		must(db.QueryRow(q).Scan(&n))

		return n
	}

	if n := left(`SELECT COUNT(*) FROM pending_passwords`); n != 0 {
		t.Errorf("the sweep left %d passwords nobody proved an address for", n)
	}

	for _, q := range []string{`DELETE FROM sessions WHERE user_id = ?`, `DELETE FROM team_members WHERE user_id = ?`, `DELETE FROM teams WHERE owner_id = ?`, `DELETE FROM users WHERE id = ?`} {
		_, err = db.Exec(q, id)
		must(err)
	}

	if n := left(`SELECT COUNT(*) FROM passwords`); n != 0 {
		t.Errorf("%d passwords of a person who is gone", n)
	}
}

// Two changes at once, and a sign-in while one is under way: one of the two
// wins, and the sign-in hears of it.
func TestPasswordChangesOneAfterTheOther(t *testing.T) {
	s, _ := itStore(t)
	ctx, now := context.Background(), time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	id, err := s.CreateUser(ctx, "ada@example.com", "", "", now)
	if err != nil {
		t.Fatal(err)
	}

	team, err := s.CreateTeam(ctx, "ada's team", id, now)
	if err != nil {
		t.Fatal(err)
	}

	const n = 6

	for i := range n {
		if err := s.CreateSession(ctx, fmt.Sprint("s", i), id, team, "csrf", now, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}

	type result struct {
		i   int
		ok  bool
		err error
	}

	results := make(chan result, n)

	for i := range n {
		go func() {
			ok, err := s.SetPassword(ctx, id, "", fmt.Sprint("$hash$", i), fmt.Sprint("s", i), fmt.Sprint("t", i), now)
			results <- result{i, ok, err}
		}()
	}

	won := -1

	for range n {
		switch r := <-results; {
		case r.err != nil:
			t.Error(r.err)
		case r.ok && won >= 0:
			t.Errorf("changes %d and %d both won", won, r.i)
		case r.ok:
			won = r.i
		}
	}

	if ok, err := s.PasswordIs(ctx, id, fmt.Sprint("$hash$", won)); !ok || err != nil {
		t.Errorf("the winner's password is not the one stored: %v, %v", ok, err)
	}

	if _, ok, err := s.SessionByID(ctx, fmt.Sprint("t", won), now); !ok || err != nil {
		t.Errorf("the winner is signed out: %v, %v", ok, err)
	}
}
