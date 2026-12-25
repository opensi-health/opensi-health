//go:build integration

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// itHash is a hash as the tables hold it: 64 characters.
func itHash(s string) string { return strings.Repeat("0", 64-len(s)) + s }

// itGrant connects an app for a person and gives it an access and a refresh
// token, named after the app.
func itGrant(t testing.TB, s *Store, user, team uint64, name string, now time.Time) uint64 {
	t.Helper()

	id, err := s.CreateAppGrant(itCtx, AppGrant{UserID: user, TeamID: team, Client: itHash("c" + name), Name: name, Host: "claude.ai"},
		AppToken{Hash: itHash(name + "code"), Kind: AppCode, Redirect: itHash("r"), Challenge: "ch", ExpiresAt: now.Add(5 * time.Minute)}, 20, now)
	if err != nil {
		t.Fatalf("CreateAppGrant %s: %v", name, err)
	}

	if err := s.AddAppTokens(itCtx, []AppToken{
		{Hash: itHash(name + "access"), GrantID: id, Kind: AppAccess, ExpiresAt: now.Add(time.Hour)},
		{Hash: itHash(name + "refresh"), GrantID: id, Kind: AppRefresh, ExpiresAt: now.Add(90 * 24 * time.Hour)},
	}, now); err != nil {
		t.Fatalf("AddAppTokens %s: %v", name, err)
	}

	return id
}

// itReads reports whether a token still opens something.
func itReads(t testing.TB, s *Store, token string, now time.Time) bool {
	t.Helper()

	_, ok, err := s.AppTokenByHash(itCtx, itHash(token), now)
	if err != nil {
		t.Fatalf("AppTokenByHash %s: %v", token, err)
	}

	return ok
}

func itGrantIDs(t testing.TB, s *Store, user uint64, now time.Time) []uint64 {
	t.Helper()

	list, err := s.AppGrants(itCtx, user, now)
	if err != nil {
		t.Fatal(err)
	}

	var out []uint64
	for _, g := range list {
		out = append(out, g.ID)
	}

	return out
}

func TestConnectedAppsOnRealMySQL(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	now := time.Date(2026, 12, 25, 10, 0, 0, 123e6, time.UTC)
	ada, adas := itTeam(t, s, "ada@example.com", "pro")
	bob, bobs := itTeam(t, s, "bob@example.com", "free")

	g := AppGrant{UserID: ada, TeamID: adas, Client: itHash("client"), Name: "Claude 🤖 für Ada", Host: "claude.ai"}
	code := AppToken{Hash: itHash("code"), Kind: AppCode, Redirect: itHash("redirect"), Challenge: "Challenge_x-1", ExpiresAt: now.Add(5 * time.Minute)}

	id, err := s.CreateAppGrant(itCtx, g, code, 20, now)
	if err != nil || id == 0 {
		t.Fatal(id, err)
	}

	// Everything that was stored comes back, with the person it acts for.
	c, ok, err := s.AppTokenByHash(itCtx, code.Hash, now)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}

	g.ID, g.CreatedAt, code.GrantID = id, now, id

	if !c.Grant.CreatedAt.Equal(now) || !c.Token.ExpiresAt.Equal(code.ExpiresAt) {
		t.Errorf("times %v and %v", c.Grant.CreatedAt, c.Token.ExpiresAt)
	}

	c.Grant.CreatedAt, c.Token.ExpiresAt = now, code.ExpiresAt

	if c.Grant != g || c.Token != code || c.Email != "ada@example.com" {
		t.Errorf("read %+v", c)
	}

	// A hash that is unknown, and one that expires at this very moment.
	if _, ok, err := s.AppTokenByHash(itCtx, itHash("other"), now); ok || err != nil {
		t.Errorf("an unknown token: %v, %v", ok, err)
	}

	if itReads(t, s, "code", code.ExpiresAt) || !itReads(t, s, "code", code.ExpiresAt.Add(-time.Millisecond)) {
		t.Error("the code does not end when it expires")
	}

	// With a code alone nothing is connected yet.
	if ids := itGrantIDs(t, s, ada, now); len(ids) != 0 {
		t.Errorf("listed before the code was traded: %v", ids)
	}

	// Spent once, and still found after: that is how a second use is noticed.
	for n, want := range []bool{true, false} {
		if ok, err := s.SpendAppToken(itCtx, code.Hash, now.Add(time.Second)); ok != want || err != nil {
			t.Errorf("spend %d: %v, %v", n, ok, err)
		}
	}

	if c, ok, _ := s.AppTokenByHash(itCtx, code.Hash, now.Add(time.Minute)); !ok || !c.Token.SpentAt.Equal(now.Add(time.Second)) {
		t.Errorf("a spent code: %v, %+v", ok, c.Token)
	}

	if ok, err := s.SpendAppToken(itCtx, itHash("other"), now); ok || err != nil {
		t.Errorf("an unknown token was spent: %v, %v", ok, err)
	}

	// The same hash is never stored twice.
	if err := s.AddAppTokens(itCtx, []AppToken{code}, now); err == nil {
		t.Error("a token was stored twice")
	}

	// Two connections, newest first, each person's own.
	first := itGrant(t, s, ada, adas, "first", now)
	second := itGrant(t, s, ada, adas, "second", now)
	hers := itGrant(t, s, bob, bobs, "bobs", now)

	if ids := itGrantIDs(t, s, ada, now); !slices.Equal(ids, []uint64{second, first}) {
		t.Errorf("connections %v, want %v", ids, []uint64{second, first})
	}

	if ids := itGrantIDs(t, s, bob, now); !slices.Equal(ids, []uint64{hers}) {
		t.Errorf("the other person's connections %v", ids)
	}

	// Used: only the one that was.
	if err := s.TouchAppGrant(itCtx, first, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	list, _ := s.AppGrants(itCtx, ada, now)
	if !list[0].UsedAt.IsZero() || !list[1].UsedAt.Equal(now.Add(time.Minute)) || list[1].Name != "first" || list[1].Host != "claude.ai" || list[1].TeamID != adas {
		t.Errorf("connections %+v", list)
	}

	// A connection whose tokens are all spent or expired is not listed.
	if ok, err := s.SpendAppToken(itCtx, itHash("secondrefresh"), now); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if ids := itGrantIDs(t, s, ada, now.Add(2*time.Hour)); !slices.Equal(ids, []uint64{first}) {
		t.Errorf("connections after two hours %v, want %v", ids, []uint64{first})
	}

	// Nobody ends another person's connection.
	if ok, err := s.DeleteAppGrant(itCtx, bob, first); ok || err != nil {
		t.Errorf("another person's delete: %v, %v", ok, err)
	}

	if !itReads(t, s, "firstaccess", now) || itCount(t, db, `SELECT COUNT(*) FROM app_grants`) != 4 {
		t.Error("another person's delete changed something")
	}

	// Their own ends it, and what the app was given with it.
	if ok, err := s.DeleteAppGrant(itCtx, ada, first); !ok || err != nil {
		t.Errorf("delete: %v, %v", ok, err)
	}

	for _, token := range []string{"firstcode", "firstaccess", "firstrefresh"} {
		if itReads(t, s, token, now) {
			t.Errorf("%s still opens something", token)
		}
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM app_tokens WHERE grant_id = ?`, first); n != 0 {
		t.Errorf("%d tokens of a removed connection", n)
	}

	if !itReads(t, s, "secondaccess", now) || !itReads(t, s, "bobsaccess", now) {
		t.Error("the delete reached another connection")
	}

	if ok, err := s.DeleteAppGrant(itCtx, ada, first); ok || err != nil {
		t.Errorf("a second delete: %v, %v", ok, err)
	}

	// An app that had its connection ended gets nothing more.
	if err := s.AddAppTokens(itCtx, []AppToken{{Hash: itHash("late"), GrantID: first, Kind: AppAccess, ExpiresAt: now.Add(time.Hour)}}, now); err == nil {
		t.Error("a removed connection was given a token")
	}
}

// Many callers with the same code: one gets it.
func TestATokenIsSpentOnceWhoeverRaces(t *testing.T) {
	t.Parallel()

	s, _ := itStore(t)
	now := time.Now().UTC()
	user, team := itTeam(t, s, "ada@example.com", "free")

	for round := range 10 {
		name := fmt.Sprint("n", round)
		itGrant(t, s, user, team, name, now)

		var (
			wg    sync.WaitGroup
			won   atomic.Int64
			start = make(chan struct{})
		)

		for range 8 {
			wg.Add(1)

			go func() {
				defer wg.Done()

				<-start

				ok, err := s.SpendAppToken(itCtx, itHash(name+"code"), now)
				if err != nil {
					t.Error(err)
				}

				if ok {
					won.Add(1)
				}
			}()
		}

		close(start)
		wg.Wait()

		if n := won.Load(); n != 1 {
			t.Errorf("round %d: %d callers spent the code", round, n)
		}
	}
}

func TestAPersonKeepsTheirNewestConnections(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	now := time.Now().UTC()
	ada, adas := itTeam(t, s, "ada@example.com", "free")
	bob, bobs := itTeam(t, s, "bob@example.com", "free")
	itGrant(t, s, bob, bobs, "bobs", now)

	var ids []uint64

	for i := range 5 {
		id, err := s.CreateAppGrant(itCtx, AppGrant{UserID: ada, TeamID: adas, Client: itHash("c"), Name: "x", Host: "claude.ai"},
			AppToken{Hash: itHash(fmt.Sprint("k", i)), Kind: AppAccess, ExpiresAt: now.Add(time.Hour)}, 3, now)
		if err != nil {
			t.Fatal(err)
		}

		ids = append([]uint64{id}, ids...)
	}

	if got := itGrantIDs(t, s, ada, now); !slices.Equal(got, ids[:3]) {
		t.Errorf("kept %v, want %v", got, ids[:3])
	}

	if itReads(t, s, "k0", now) || itReads(t, s, "k1", now) || !itReads(t, s, "k2", now) {
		t.Error("the tokens of an old connection still work, or those of a kept one do not")
	}

	if !itReads(t, s, "bobsaccess", now) || itCount(t, db, `SELECT COUNT(*) FROM app_grants WHERE user_id = ?`, bob) != 1 {
		t.Error("another person's connection went")
	}
}

func TestSweepDropsWhatExpired(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	user, team := itTeam(t, s, "ada@example.com", "free")

	kept := itGrant(t, s, user, team, "kept", now)

	// Allowed, and the app never came for its tokens.
	_, err := s.CreateAppGrant(itCtx, AppGrant{UserID: user, TeamID: team, Client: itHash("c"), Name: "left", Host: "claude.ai"},
		AppToken{Hash: itHash("leftcode"), Kind: AppCode, ExpiresAt: now.Add(5 * time.Minute)}, 20, now)
	if err != nil {
		t.Fatal(err)
	}

	// Allowed, and the code could not be stored: no connection is said to be
	// there, and the row waits for the sweep.
	broken := New(&failingDB{DB: db, fail: func(q string, _ int) error {
		if strings.Contains(q, "INTO app_tokens") {
			return errors.New("gone away")
		}

		return nil
	}})

	if _, err := broken.CreateAppGrant(itCtx, AppGrant{UserID: user, TeamID: team, Client: itHash("c"), Name: "broken", Host: "claude.ai"},
		AppToken{Hash: itHash("brokencode"), Kind: AppCode, ExpiresAt: now.Add(5 * time.Minute)}, 20, now); err == nil {
		t.Fatal("a connection without a code is no error")
	}

	if ids := itGrantIDs(t, s, user, now); !slices.Equal(ids, []uint64{kept}) {
		t.Errorf("listed %v", ids)
	}

	for _, step := range []struct {
		after          time.Duration
		tokens, grants int
	}{
		{0, 4, 3},                      // nothing has expired
		{5 * time.Minute, 2, 3},        // both codes; a new connection is left an hour
		{59 * time.Minute, 2, 3},       //
		{time.Hour, 1, 1},              // the access token, and the two without any
		{89 * 24 * time.Hour, 1, 1},    // the refresh token holds the connection
		{90 * 24 * time.Hour, 0, 0},    // and goes with it
		{90*24*time.Hour + 1000, 0, 0}, // again is no error
	} {
		if err := s.SweepApps(itCtx, now.Add(step.after)); err != nil {
			t.Fatal(err)
		}

		tokens, grants := itCount(t, db, `SELECT COUNT(*) FROM app_tokens`), itCount(t, db, `SELECT COUNT(*) FROM app_grants`)
		if tokens != step.tokens || grants != step.grants {
			t.Errorf("after %s: %d tokens and %d connections, want %d and %d", step.after, tokens, grants, step.tokens, step.grants)
		}
	}
}

// Whatever goes first, the person or the team, no token opens anything after.
func TestConnectionsGoWithThePersonAndTheTeam(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		remove func(t *testing.T, db *sql.DB, ada, adas, bob uint64)
		// left are the connections of the other person and of the other team.
		left []string
	}{
		// MySQL lets nobody go who still owns a team.
		{"the person", func(t *testing.T, db *sql.DB, ada, adas, bob uint64) {
			itDo(t, db, `UPDATE teams SET owner_id = ? WHERE id = ?`, bob, adas)
			itDo(t, db, `DELETE FROM users WHERE id = ?`, ada)
		}, []string{"bobs", "guest"}},
		{"the team", func(t *testing.T, db *sql.DB, _, adas, _ uint64) {
			itDo(t, db, `DELETE FROM teams WHERE id = ?`, adas)
		}, []string{"bobs", "abroad"}},
		{"the account", func(t *testing.T, db *sql.DB, ada, adas, _ uint64) {
			itDo(t, db, `DELETE FROM teams WHERE id = ?`, adas)
			itDo(t, db, `DELETE FROM users WHERE id = ?`, ada)
		}, []string{"bobs"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			s, db := itStore(t)
			now := time.Now().UTC()
			ada, adas := itTeam(t, s, "ada@example.com", "pro")
			bob, bobs := itTeam(t, s, "bob@example.com", "pro")

			itGrant(t, s, ada, adas, "adas", now)
			itGrant(t, s, ada, bobs, "abroad", now) // Ada's, in Bob's team
			itGrant(t, s, bob, adas, "guest", now)  // Bob's, in Ada's team
			itGrant(t, s, bob, bobs, "bobs", now)

			c.remove(t, db, ada, adas, bob)

			for _, name := range []string{"adas", "abroad", "guest", "bobs"} {
				want := slices.Contains(c.left, name)

				for _, kind := range []string{AppCode, AppAccess, AppRefresh} {
					if got := itReads(t, s, name+kind, now); got != want {
						t.Errorf("%s %s opens something: %v, want %v", name, kind, got, want)
					}
				}
			}

			if n := itCount(t, db, `SELECT COUNT(*) FROM app_grants`); n != len(c.left) {
				t.Errorf("%d connections left, want %d", n, len(c.left))
			}

			if n := itCount(t, db, `SELECT COUNT(*) FROM app_tokens t LEFT JOIN app_grants g ON g.id = t.grant_id WHERE g.id IS NULL`); n != 0 {
				t.Errorf("%d tokens belong to nobody", n)
			}
		})
	}
}

func itDo(t testing.TB, db *sql.DB, q string, args ...any) {
	t.Helper()

	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}
