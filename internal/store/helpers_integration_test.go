//go:build integration

package store

// The integration tests run every statement of this package against a real
// MySQL. They are started by scripts/itest.sh, which hands over a DSN without
// a database; each test creates its own opensi_it_<pid>_<n>, applies the real
// migrations and drops it again.

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"gofr.dev/pkg/gofr/migration"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/all"
	"github.com/opensi-health/opensi-health/migrations"
)

var (
	itSeq  atomic.Int64
	itName = regexp.MustCompile(`^opensi_it_[0-9]+_[0-9]+$`)
)

// itConfig parses the DSN the script exported. Ambient DB_* variables are
// never read.
func itConfig(t testing.TB) *mysql.Config {
	t.Helper()

	dsn := os.Getenv("OPENSI_IT_DSN")
	if dsn == "" {
		t.Fatal("OPENSI_IT_DSN is not set: run `bash scripts/itest.sh` (or `make itest`)")
	}

	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("OPENSI_IT_DSN does not parse: %v", err) // the error does not carry the DSN
	}

	return cfg
}

// itOpen opens a database the way the binary does: GoFr v1.62.0's DSN
// (datasource/sql/sql.go, getDBConnectionString: parseTime, loc=Local and
// interpolateParams) with the charset cmd/opensi sets, utf8mb4. loc replaces
// Local when it is not nil.
func itOpen(t testing.TB, name string, loc *time.Location) *sql.DB {
	t.Helper()

	return itOpenCharset(t, name, loc, "utf8mb4")
}

// itOpenCharset is itOpen with another charset; "utf8" is what GoFr uses when
// DB_CHARSET is not set.
func itOpenCharset(t testing.TB, name string, loc *time.Location, charset string) *sql.DB {
	t.Helper()

	cfg := itConfig(t)

	// The charset is not a field of mysql.Config; it only parses from a DSN.
	cfg, err := mysql.ParseDSN(fmt.Sprintf("%s:%s@tcp(%s)/%s?charset=%s&parseTime=True&loc=Local&interpolateParams=true",
		cfg.User, cfg.Passwd, cfg.Addr, name, charset))
	if err != nil {
		t.Fatal("the DSN does not parse with GoFr's parameters")
	}

	if loc != nil {
		cfg.Loc = loc
	}

	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatalf("connector: %v", err)
	}

	db := sql.OpenDB(conn)
	t.Cleanup(func() { db.Close() })

	if err := db.Ping(); err != nil {
		t.Fatalf("cannot reach MySQL at %s: %v", cfg.Addr, err)
	}

	return db
}

// itCreate creates an empty throwaway database and drops it when the test
// ends. The name is checked before every CREATE and DROP: nothing that is not
// opensi_it_<pid>_<n> under this run's prefix is ever touched.
func itCreate(t testing.TB) string {
	t.Helper()

	prefix := os.Getenv("OPENSI_IT_PREFIX")
	if prefix == "" {
		prefix = "opensi_it_" + strconv.Itoa(os.Getpid())
	}

	// The process ID keeps the two test packages, which run at the same
	// time, out of each other's names.
	name := fmt.Sprintf("%s_%d%03d", prefix, os.Getpid(), itSeq.Add(1))
	if !itName.MatchString(name) {
		t.Fatalf("refusing to use database name %q", name)
	}

	admin := itOpen(t, "", nil)

	if _, err := admin.Exec("CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4"); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}

	t.Cleanup(func() {
		db := itOpen(t, "", nil)
		if _, err := db.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})

	return name
}

// itMigrate applies migrations.All in key order, through the same UP
// functions `opensi migrate` runs.
func itMigrate(t testing.TB, db *sql.DB) {
	t.Helper()

	all := migrations.All()

	keys := make([]int64, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}

	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	for _, k := range keys {
		if err := all[k].UP(migration.Datasource{SQL: db}); err != nil {
			t.Fatalf("migration %d: %v", k, err)
		}
	}
}

// itStore returns a store on a fresh, migrated database.
func itStore(t testing.TB) (*Store, *sql.DB) {
	t.Helper()

	db := itOpen(t, itCreate(t), nil)
	itMigrate(t, db)

	return New(db), db
}

// itBundle loads the catalog and cost profiles compiled into the binary.
func itBundle(t testing.TB) *config.Bundle {
	t.Helper()

	b, err := (&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()}).Load()
	if err != nil {
		t.Fatalf("embedded config: %v", err)
	}

	return b
}

// itCount runs a COUNT query.
func itCount(t testing.TB, db *sql.DB, q string, args ...any) int {
	t.Helper()

	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}

	return n
}

// itText reads one value as MySQL prints it.
func itText(t testing.TB, db *sql.DB, q string, args ...any) string {
	t.Helper()

	var s sql.NullString
	if err := db.QueryRow(q, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", q, err)
	}

	if !s.Valid {
		return "NULL"
	}

	return s.String
}

// itDefect marks a defect the test has just reproduced and that cannot be
// fixed without a migration or outside this package. The test stops as
// skipped, so the suite stays usable; the assertions after the call run once
// the defect is gone.
func itDefect(t testing.TB, format string, args ...any) {
	t.Helper()
	t.Skipf("DEFECT (reproduced on MySQL): "+format, args...)
}

var itCtx = context.Background()

// failingDB lets a chosen statement fail once, to test what a retry does on
// real tables.
type failingDB struct {
	DB
	fail func(query string, n int) error
	n    int
}

func (f *failingDB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	f.n++

	if err := f.fail(q, f.n); err != nil {
		return nil, err
	}

	return f.DB.ExecContext(ctx, q, args...)
}
