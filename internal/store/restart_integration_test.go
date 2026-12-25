//go:build integration

package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"testing"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/migrations"
)

// The migrations up to this one have shipped. Those after it are the ones a
// server can be stopped in the middle of.
const shippedMigration = 20261222120002

var errStopped = errors.New("the process was stopped")

// stopping is a database whose process is stopped once left statements ran.
type stopping struct {
	*sql.DB
	left, ran int
}

func (s *stopping) Exec(q string, args ...any) (sql.Result, error) {
	return s.ExecContext(context.Background(), q, args...)
}

func (s *stopping) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if s.ran == s.left {
		return nil, errStopped
	}

	s.ran++

	return s.DB.ExecContext(ctx, q, args...)
}

// itShape is every table of a database as MySQL writes it down.
func itShape(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()

	rows, err := db.Query(`SHOW TABLES`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	var names []string

	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}

		names = append(names, n)
	}

	out := map[string]string{}

	for _, n := range names {
		var name, ddl string
		if err := db.QueryRow("SHOW CREATE TABLE `"+n+"`").Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}

		out[name] = ddl
	}

	return out
}

// A server stopped after any statement of a new migration, before GoFr
// recorded its version, starts again: the migration runs from its first
// statement, passes, and leaves the same tables as one that was never
// stopped.
func TestITAMigrationStoppedAfterAnyStatementRunsAgain(t *testing.T) {
	_, whole := itStore(t)
	want := itShape(t, whole)

	db := itOpen(t, itCreate(t), nil)
	all := migrations.All()

	stops := 0

	for _, key := range slices.Sorted(maps.Keys(all)) {
		up := func(d migration.SQL) error { return all[key].UP(migration.Datasource{SQL: d}) }

		if key > shippedMigration {
			// Stopped after its first statement, then after its second, and
			// so on, the last time with all of them done and not recorded.
			for n := 1; ; n++ {
				s := &stopping{DB: db, left: n}

				err := up(s)
				if err != nil && !errors.Is(err, errStopped) {
					t.Fatalf("migration %d, started again after %d statements: %v", key, n-1, err)
				}

				stops++

				if err == nil {
					break
				}
			}
		}

		if err := up(db); err != nil {
			t.Fatalf("migration %d: %v", key, err)
		}
	}

	if stops < 9 {
		t.Fatalf("stopped %d times: the new migrations have more statements than that", stops)
	}

	got := itShape(t, db)

	for name, ddl := range want {
		if got[name] != ddl {
			t.Errorf("%s is\n%s\nwant\n%s", name, got[name], ddl)
		}
	}

	if len(got) != len(want) {
		t.Errorf("%d tables, want %d", len(got), len(want))
	}
}
