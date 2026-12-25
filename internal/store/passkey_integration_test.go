//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestPasskeysOnRealMySQL(t *testing.T) {
	s, db := itStore(t)
	ctx, now := context.Background(), time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}

	ada, err := s.CreateUser(ctx, "ada@example.com", "", "", now)
	must(err)

	bob, err := s.CreateUser(ctx, "bob@example.com", "", "", now)
	must(err)

	for name, user := range map[string]uint64{"ada": ada, "bob": bob} {
		team, err := s.CreateTeam(ctx, name, user, now)
		must(err)
		must(s.CreateSession(ctx, name, user, team, "csrf", now, now.Add(time.Hour)))
	}

	if ok, err := s.AddPasskey(ctx, Passkey{ID: "x", UserID: ada, Handle: "h", Name: "Mac", Record: "{}", CreatedAt: now}, "bob", 3); ok || err != nil {
		t.Errorf("added from a session that is not hers: %v, %v", ok, err)
	}

	key := func(id string, user uint64) Passkey {
		return Passkey{ID: id, UserID: user, Handle: "h", Name: "iPhone", Record: `{"n":0}`, CreatedAt: now}
	}

	// Ten at once, where three have room: three get in.
	const most = 3

	got := make(chan bool, 10)

	for i := range 10 {
		go func() {
			ok, err := s.AddPasskey(ctx, key(fmt.Sprint("a", i), ada), "ada", most)
			if err != nil {
				t.Error(err)
			}

			got <- ok
		}()
	}

	n := 0

	for range 10 {
		if <-got {
			n++
		}
	}

	keys, err := s.Passkeys(ctx, ada)
	if must(err); n != most || len(keys) != most {
		t.Fatalf("%d said yes and %d are stored, want %d", n, len(keys), most)
	}

	mine := keys[0]
	if mine.UserID != ada || mine.Name != "iPhone" || mine.Record != `{"n":0}` || !mine.CreatedAt.Equal(now) || !mine.UsedAt.IsZero() {
		t.Errorf("stored as %+v", mine)
	}

	if ok, err := s.AddPasskey(ctx, key(mine.ID, bob), "bob", most); ok || err != nil {
		t.Errorf("one passkey is two people's: %v, %v", ok, err)
	}

	if k, ok, err := s.PasskeyByID(ctx, mine.ID); !ok || err != nil || k.Email != "ada@example.com" || k.Handle != "h" {
		t.Errorf("found %+v, %v, %v", k, ok, err)
	}

	if _, ok, err := s.PasskeyByID(ctx, "none"); ok || err != nil {
		t.Errorf("found one that is not there: %v, %v", ok, err)
	}

	for _, c := range []struct {
		was string
		ok  bool
	}{{`{"n":0}`, true}, {`{"n":0}`, false}, {`{"N":1}`, false}, {`{"n":1}`, true}} {
		now = now.Add(time.Minute)
		if ok, err := s.UsePasskey(ctx, mine.ID, c.was, `{"n":1}`, now); ok != c.ok || err != nil {
			t.Errorf("used as %s: %v, want %v (%v)", c.was, ok, c.ok, err)
		}
	}

	if ok, err := s.DeletePasskey(ctx, bob, mine.ID); ok || err != nil {
		t.Errorf("bob removes ada's: %v, %v", ok, err)
	}

	if ok, err := s.DeletePasskey(ctx, ada, mine.ID); !ok || err != nil {
		t.Errorf("ada removes hers: %v, %v", ok, err)
	}

	for _, q := range []string{`DELETE FROM sessions WHERE user_id = ?`, `DELETE FROM team_members WHERE user_id = ?`, `DELETE FROM teams WHERE owner_id = ?`, `DELETE FROM users WHERE id = ?`} {
		_, err = db.Exec(q, ada)
		must(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM passkeys`); n != 0 {
		t.Errorf("%d passkeys of a person who is gone", n)
	}
}
