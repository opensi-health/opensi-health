package seed

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/store"
)

var now = time.Date(2026, 10, 4, 15, 0, 30, 0, time.UTC)

const testCatalog = `
- slug: acme
  name: Acme AI
  category: llm-api
  official: { format: statuspage, url: "https://status.acme.example/api/v2/summary.json" }
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.example/v1
      key_env: ACME_KEY
      models:
        - { id: acme-mini }
        - { id: acme-large, tier: flagship }
- slug: relay
  name: Relay
  category: gateway
  monitors:
    - kind: llm.openai
      liveness: false
      base_url: https://relay.example/v1
      key_env: RELAY_KEY
      models:
        - { id: acme/acme-mini, provider: acme }
`

func bundle(t *testing.T) *config.Bundle {
	t.Helper()

	cost, err := fs.ReadFile(opensi.ConfigFS, "configs/cost.yaml")
	if err != nil {
		t.Fatal(err)
	}

	b, err := (&config.Loader{
		Embedded: fstest.MapFS{"configs/cost.yaml": {Data: cost}, "catalog/test.yaml": {Data: []byte(testCatalog)}},
		Kinds:    map[string]bool{"llm.openai": true, catalog.KindOfficial: true, catalog.KindHTTP: true},
	}).Load()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

var table = regexp.MustCompile(`(?i)(?:INTO|UPDATE|ALTER TABLE)\s+([a-z_]+)`)

// db records what the seed writes. Statements are counted by table; the one
// SELECT of a run (the partition list) is answered by sqlmock.
type db struct {
	t     *testing.T
	query *sql.DB

	stmts map[string]int // statements per table
	rows  map[string]int // rows per table, counting each (?,...) group
	args  map[string][][]any
	fail  string // a statement containing this fails
}

var errDB = errors.New("mysql is away")

func newDB(t *testing.T) *db {
	t.Helper()

	q, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = q.Close() })

	// No partitions yet: every day is created.
	mock.ExpectQuery("information_schema.PARTITIONS").WillReturnRows(sqlmock.NewRows([]string{"PARTITION_NAME"}))

	return &db{t: t, query: q, stmts: map[string]int{}, rows: map[string]int{}, args: map[string][][]any{}}
}

func (d *db) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	if d.fail != "" && strings.Contains(query, d.fail) {
		return nil, errDB
	}

	m := table.FindStringSubmatch(query)
	if m == nil {
		d.t.Errorf("a statement on no table: %.80s", query)

		return sqlmock.NewResult(1, 1), nil
	}

	d.stmts[m[1]]++
	d.rows[m[1]] += strings.Count(query, "(?")
	d.args[m[1]] = append(d.args[m[1]], args)

	return sqlmock.NewResult(1, 1), nil
}

func (d *db) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if d.fail != "" && strings.Contains(query, d.fail) {
		return nil, errDB
	}

	return d.query.QueryContext(ctx, query, args...)
}

func (d *db) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.query.QueryRowContext(ctx, query, args...)
}

func TestRunWritesWhatItReports(t *testing.T) {
	b := bundle(t)
	d := newDB(t)

	var logged []string

	res, err := Run(context.Background(), Options{
		Store: store.New(d), Bundle: b, Region: "bom", Now: now, Days: 3,
		Logf: func(format string, _ ...any) { logged = append(logged, format) },
	})
	if err != nil {
		t.Fatal(err)
	}

	// The summary is the truth: every figure equals what reached the database.
	if res.Probes == 0 || res.Probes != d.rows["probes"] {
		t.Errorf("reported %d probes, wrote %d", res.Probes, d.rows["probes"])
	}

	if res.Rollups == 0 || res.Rollups != d.rows["rollups"] {
		t.Errorf("reported %d rollups, wrote %d", res.Rollups, d.rows["rollups"])
	}

	if res.CrowdRows != d.rows["crowd_reports"] {
		t.Errorf("reported %d crowd rows, wrote %d", res.CrowdRows, d.rows["crowd_reports"])
	}

	if res.Incidents != d.stmts["incidents"] {
		t.Errorf("reported %d incidents, wrote %d", res.Incidents, d.stmts["incidents"])
	}

	if res.EvalRuns == 0 || res.EvalRuns != d.stmts["eval_runs"] {
		t.Errorf("reported %d drift runs, wrote %d", res.EvalRuns, d.stmts["eval_runs"])
	}

	if res.Took <= 0 {
		t.Errorf("took %s", res.Took)
	}

	// The catalog went in first: both services and all five monitors.
	if d.rows["services"] != len(b.Catalog.Services) || d.rows["monitors"] != len(b.Catalog.Monitors) {
		t.Errorf("synced %d services and %d monitors, the catalog has %d and %d",
			d.rows["services"], d.rows["monitors"], len(b.Catalog.Services), len(b.Catalog.Monitors))
	}

	// Raw probe rows only for the last two days (they are large); the three
	// days before "now" are covered by rollups.
	end := now.Truncate(time.Minute)
	oldest, newest := "9999", ""

	for _, stmt := range d.args["probes"] {
		for i := 1; i < len(stmt); i += 7 {
			at := stmt[i].(string)
			oldest, newest = min(oldest, at), max(newest, at)
		}
	}

	if oldest < store.T(end.Add(-48*time.Hour)) || newest >= store.T(end) {
		t.Errorf("raw probes span %s .. %s, want the 48 hours before %s", oldest, newest, store.T(end))
	}

	if oldest > store.T(end.Add(-47*time.Hour)) {
		t.Errorf("the oldest raw probe is %s: the two days are not covered", oldest)
	}

	daily := map[string]bool{}

	for _, stmt := range d.args["rollups"] {
		for i := 0; i < len(stmt); i += 10 {
			if stmt[i+1] == "1d" {
				daily[stmt[i+2].(string)] = true
			}
		}
	}

	if len(daily) < 3 || len(daily) > 4 {
		t.Errorf("daily rollups cover %d days, want the 3 seeded (4 when they straddle midnight)", len(daily))
	}

	// One drift run a day for each model probed directly; the model reached
	// through the gateway is the provider's and is not evaluated twice.
	if res.EvalRuns%2 != 0 || res.EvalRuns/2 < 2 || res.EvalRuns/2 > 3 {
		t.Errorf("%d drift runs for 2 models over 3 days", res.EvalRuns)
	}

	for _, stmt := range d.args["eval_runs"] {
		if score := stmt[3].(float64); score < 0 || score > 100 {
			t.Errorf("drift score %v is outside 0..100", score)
		}

		if stmt[0] == b.Catalog.Service("relay").Monitors[0].ID {
			t.Error("a model reached through a gateway got a drift run of its own")
		}
	}

	// Partitions were created for the raw rows and the days ahead.
	if d.stmts["probes"] == 0 {
		t.Error("no partition statement")
	}
}

func TestRunDefaults(t *testing.T) {
	b := bundle(t)
	d := newDB(t)

	// No days given: 30, with 2 of raw probes. No Logf: nothing to call.
	res, err := Run(context.Background(), Options{Store: store.New(d), Bundle: b, Region: "bom", Now: now})
	if err != nil {
		t.Fatal(err)
	}

	daily := map[string]bool{}

	for _, stmt := range d.args["rollups"] {
		for i := 0; i < len(stmt); i += 10 {
			if stmt[i+1] == "1d" {
				daily[stmt[i+2].(string)] = true
			}
		}
	}

	if len(daily) < 30 || len(daily) > 31 {
		t.Errorf("the default run covers %d days, want 30", len(daily))
	}

	// 29 or 30 daily runs for each of the two models.
	if res.EvalRuns < 58 || res.EvalRuns > 60 {
		t.Errorf("%d drift runs", res.EvalRuns)
	}

	// More raw days than seeded days is cut to the default.
	d2 := newDB(t)

	short, err := Run(context.Background(), Options{Store: store.New(d2), Bundle: b, Region: "bom", Now: now, Days: 1, ProbeDays: 9})
	if err != nil {
		t.Fatal(err)
	}

	oldest := "9999"

	for _, stmt := range d2.args["probes"] {
		for i := 1; i < len(stmt); i += 7 {
			oldest = min(oldest, stmt[i].(string))
		}
	}

	if short.Probes == 0 || oldest < store.T(now.Truncate(time.Minute).Add(-24*time.Hour)) {
		t.Errorf("a one-day seed wrote %d raw probes back to %s", short.Probes, oldest)
	}
}

func TestRunStopsAtTheFirstFailureAndSaysWhere(t *testing.T) {
	b := bundle(t)

	tests := []struct {
		fail string // part of the statement that fails
		want string
	}{
		{"UPDATE monitors", "sync catalog: "},
		{"information_schema.PARTITIONS", "partitions: "},
		{"INTO probes", "probes: "},
		{"INTO rollups", "rollups: "},
		{"INTO crowd_reports", "crowd: "},
		{"INTO eval_runs", "drift: "},
	}

	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			d := newDB(t)
			d.fail = tc.fail

			_, err := Run(context.Background(), Options{Store: store.New(d), Bundle: b, Region: "bom", Now: now, Days: 1})
			if !errors.Is(err, errDB) || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q wrapping the database error", err, tc.want)
			}

			// Nothing later in the run was attempted.
			if tc.fail == "INTO rollups" && (d.stmts["crowd_reports"] != 0 || d.stmts["eval_runs"] != 0) {
				t.Errorf("the run went on after the rollups failed: %v", d.stmts)
			}
		})
	}
}

func TestRunStopsWhenTheContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	d := newDB(t)

	res, err := Run(ctx, Options{Store: store.New(d), Bundle: bundle(t), Region: "bom", Now: now, Days: 1})
	if !errors.Is(err, context.Canceled) || res.Probes != 0 || d.stmts["rollups"] != 0 {
		t.Fatalf("err = %v, result %+v", err, res)
	}
}
