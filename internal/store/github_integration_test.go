//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

func TestGitHubAccountsOnRealMySQL(t *testing.T) {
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

	const huge = 1<<63 + 5 // GitHub's numbers only grow

	must(s.LinkGitHub(ctx, 42, "ada@example.com", now))
	must(s.LinkGitHub(ctx, huge, "ada@example.com", now.Add(time.Minute)))
	// One that is somebody's stays with them.
	must(s.LinkGitHub(ctx, 42, "bob@example.com", now))
	must(s.LinkGitHub(ctx, 43, "nobody@example.com", now))

	for id, want := range map[uint64]string{42: "ada@example.com", huge: "ada@example.com", 43: "", 44: ""} {
		if email, ok, err := s.EmailByGitHub(ctx, id); email != want || ok != (want != "") || err != nil {
			t.Errorf("%d is %q, %v, %v, want %q", id, email, ok, err, want)
		}
	}

	links, err := s.GitHubLinks(ctx, ada)
	if must(err); len(links) != 2 || links[0].ID != 42 || !links[0].CreatedAt.Equal(now) || links[1].ID != huge {
		t.Errorf("ada's are %+v", links)
	}

	if ok, err := s.UnlinkGitHub(ctx, bob, 42, now); ok || err != nil {
		t.Errorf("bob ends ada's: %v, %v", ok, err)
	}

	if ok, err := s.UnlinkGitHub(ctx, ada, 42, now); !ok || err != nil {
		t.Errorf("ada ends hers: %v, %v", ok, err)
	}

	_, err = db.Exec(`DELETE FROM users WHERE id = ?`, ada)
	must(err)

	if n := itCount(t, db, `SELECT COUNT(*) FROM github_accounts`); n != 0 {
		t.Errorf("%d are left of a person who is gone", n)
	}
}
