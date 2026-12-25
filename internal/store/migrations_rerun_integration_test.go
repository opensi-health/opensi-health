//go:build integration

package store

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/migrations"
)

var errCutOff = errors.New("the start was cut off")

// cutDB takes so many statements and no more.
type cutDB struct {
	*sql.DB
	left int
}

func (c *cutDB) Exec(q string, args ...any) (sql.Result, error) {
	if c.left == 0 {
		return nil, errCutOff
	}

	c.left--

	return c.DB.Exec(q, args...)
}

// MySQL commits each table change on its own, so a start cut off before a
// migration was recorded runs it again. Wherever it was cut off, the second
// run succeeds, and what was copied is there once.
func TestMigrationsRunAgainAfterACutOffStartOnRealMySQL(t *testing.T) {
	const issues, services = 20261226015001, 20261226030001

	all := migrations.All()

	var keys []int64
	for k := range all {
		keys = append(keys, k)
	}

	slices.Sort(keys)

	for _, key := range []int64{issues, services} {
		for after := 0; ; after++ {
			db := itOpen(t, itCreate(t), nil)

			for _, k := range keys[:slices.Index(keys, key)] {
				if err := all[k].UP(migration.Datasource{SQL: db}); err != nil {
					t.Fatalf("migration %d: %v", k, err)
				}
			}

			if _, err := db.Exec(`INSERT INTO suggestions (name, url, created_at) VALUES ('One', '', NOW(3)), ('Two', '', NOW(3))`); err != nil {
				t.Fatal(err)
			}

			err := all[key].UP(migration.Datasource{SQL: &cutDB{DB: db, left: after}})
			cut := errors.Is(err, errCutOff)

			if err != nil && !cut {
				t.Fatalf("migration %d: %v", key, err)
			}

			// Run again, as the next start does: also where every statement
			// was made and only the record of it was not.
			if err := all[key].UP(migration.Datasource{SQL: db}); err != nil {
				t.Errorf("migration %d, cut off after %d statements: %v", key, after, err)
			} else if key == issues {
				if n := itCount(t, db, `SELECT COUNT(*) FROM issue_reports`); n != 2 {
					t.Errorf("cut off after %d statements: %d reports, want 2", after, n)
				}
			}

			if !cut {
				break
			}
		}
	}
}
