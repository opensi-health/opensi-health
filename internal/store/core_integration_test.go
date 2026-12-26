//go:build integration

package store

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/migrations"
)

func itMS(n int) time.Duration { return time.Duration(n) * time.Millisecond }

// The tests apply the migrations with database/sql. This proves that gives
// the same schema as `opensi migrate`, which scripts/itest.sh ran on the base
// database.
func TestITSchemaMatchesMigrateCommand(t *testing.T) {
	base := os.Getenv("OPENSI_IT_MIGRATED")
	if base == "" {
		t.Skip("OPENSI_IT_MIGRATED is not set: the script did not run `opensi migrate`")
	}

	_, db := itStore(t)
	own := itText(t, db, "SELECT DATABASE()")

	shape := func(schema string) map[string]string {
		rows, err := db.Query(`
			SELECT CONCAT(TABLE_NAME, '.', COLUMN_NAME),
			       CONCAT_WS('|', COLUMN_TYPE, IS_NULLABLE, COALESCE(COLUMN_DEFAULT, 'NULL'), COLUMN_KEY, EXTRA, COALESCE(COLLATION_NAME, ''))
			  FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME NOT LIKE 'gofr\\_%'`, schema) // GoFr's own bookkeeping tables
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()

		out := map[string]string{}

		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				t.Fatal(err)
			}

			out[k] = v
		}

		return out
	}

	want, got := shape(base), shape(own)
	if len(want) < 100 {
		t.Fatalf("`opensi migrate` left only %d columns in %s", len(want), base)
	}

	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: `opensi migrate` made %q, the tests made %q", k, v, got[k])
		}
	}

	if len(got) != len(want) {
		t.Errorf("%d columns here, %d from `opensi migrate`", len(got), len(want))
	}

	// GoFr recorded each migration once.
	if n := itCount(t, db, "SELECT COUNT(*) FROM `"+base+"`.gofr_migrations"); n != len(migrations.All()) {
		t.Errorf("gofr_migrations has %d rows, want %d", n, len(migrations.All()))
	}

	// probes is partitioned, with only the catch-all to begin with.
	if n := itCount(t, db, `SELECT COUNT(*) FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = 'probes'`, base); n != 1 {
		t.Errorf("probes has %d partitions after migrate, want 1 (pmax)", n)
	}
}

func TestITSyncCatalog(t *testing.T) {
	s, db := itStore(t)
	b := itBundle(t)

	// A service and a monitor that are no longer in the catalog.
	if _, err := db.Exec(`INSERT INTO services (id, slug, name, category) VALUES (1, 'gone', 'Gone', 'app')`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO monitors (id, service_id, kind, target, every_s) VALUES (1, 1, 'http', 'https://gone.test', 60)`); err != nil {
		t.Fatal(err)
	}

	for round := 1; round <= 2; round++ {
		if err := s.SyncCatalog(itCtx, b); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}

		if got := itCount(t, db, `SELECT COUNT(*) FROM services WHERE enabled = 1`); got != len(b.Catalog.Services) {
			t.Fatalf("round %d: %d enabled services, catalog has %d", round, got, len(b.Catalog.Services))
		}

		if got := itCount(t, db, `SELECT COUNT(*) FROM monitors WHERE enabled = 1`); got != len(b.Catalog.Monitors) {
			t.Fatalf("round %d: %d enabled monitors, catalog has %d", round, got, len(b.Catalog.Monitors))
		}

		// What left the catalog is kept, disabled.
		if itCount(t, db, `SELECT COUNT(*) FROM services WHERE id = 1 AND enabled = 0`) != 1 ||
			itCount(t, db, `SELECT COUNT(*) FROM monitors WHERE id = 1 AND enabled = 0`) != 1 {
			t.Fatalf("round %d: the removed service or monitor is not kept as disabled", round)
		}
	}

	// Every column survives as the catalog has it: nothing is truncated.
	for _, sv := range b.Catalog.Services {
		var slug, name, cat, page string
		if err := db.QueryRow(`SELECT slug, name, category, official_url FROM services WHERE id = ?`, sv.ID).Scan(&slug, &name, &cat, &page); err != nil {
			t.Fatalf("%s: %v", sv.Slug, err)
		}

		if slug != sv.Slug || name != sv.Name || cat != string(sv.Category) || page != sv.OfficialPage() {
			t.Errorf("%s stored as %q %q %q %q", sv.Slug, slug, name, cat, page)
		}

		for _, m := range sv.Monitors {
			var target string

			var every int
			if err := db.QueryRow(`SELECT target, every_s FROM monitors WHERE id = ?`, m.ID).Scan(&target, &every); err != nil {
				t.Fatalf("monitor %d of %s: %v", m.ID, sv.Slug, err)
			}

			if target != m.Target || every != int(b.Interval(m)/time.Second) {
				t.Errorf("monitor %d of %s stored as %q every %ds", m.ID, sv.Slug, target, every)
			}
		}
	}
}

// What sqlmock cannot see: the column types of probes.
func TestITProbeColumnTypes(t *testing.T) {
	s, db := itStore(t)

	in := []probe.Result{
		{MonitorID: 1, At: at.Add(123456789 * time.Nanosecond), Region: "bom", Class: probe.OK, TTFT: itMS(321), Total: itMS(654), HTTP: 200},
		// A 70 second answer: SMALLINT UNSIGNED holds 65535 ms at most.
		{MonitorID: 2, At: at, Region: "bom", Class: probe.Timeout, TTFT: 70 * time.Second, Total: 70 * time.Second},
		{MonitorID: 3, At: at, Region: "bom", Class: probe.ErrClass(255), Total: -itMS(5), HTTP: 65535},
		// Under a millisecond rounds down to zero, which is "no first token".
		{MonitorID: 4, At: at, Region: "ab", Class: probe.OK, TTFT: 400 * time.Microsecond, Total: itMS(1)},
		{MonitorID: 5, At: at.Add(999999 * time.Nanosecond), Region: "", Class: probe.Network},
	}

	if err := s.InsertProbes(itCtx, in); err != nil {
		t.Fatalf("InsertProbes: %v", err)
	}

	row := func(id int) string {
		return itText(t, db, `SELECT CONCAT_WS('|', CAST(at AS CHAR), region, class, COALESCE(ttft_ms, 'NULL'), total_ms, http) FROM probes WHERE monitor_id = ?`, id)
	}

	for id, want := range map[int]string{
		1: "2026-10-04 12:00:00.123|bom|0|321|654|200", // truncated to the millisecond, not rounded
		2: "2026-10-04 12:00:00.000|bom|1|65535|65535|0",
		3: "2026-10-04 12:00:00.000|bom|255|NULL|0|65535",
		4: "2026-10-04 12:00:00.000|ab|0|0|1|0",
		5: "2026-10-04 12:00:00.000||6|NULL|0|0",
	} {
		if got := row(id); got != want {
			t.Errorf("monitor %d stored as %s, want %s", id, got, want)
		}
	}

	got, err := s.RecentProbes(itCtx, at.Add(-time.Hour))
	if err != nil || len(got) != len(in) {
		t.Fatalf("RecentProbes = %d rows, %v", len(got), err)
	}

	by := map[uint32]probe.Result{}
	for _, r := range got {
		by[r.MonitorID] = r
	}

	if r := by[1]; !r.At.Equal(at.Add(123*time.Millisecond)) || r.At.Location() != time.UTC || r.TTFT != itMS(321) || r.Total != itMS(654) || r.HTTP != 200 {
		t.Errorf("monitor 1 read back as %+v", r)
	}

	// A timeout above 65.535 s reads back as 65.535 s: the raw row is capped.
	if r := by[2]; r.Total != itMS(65535) || r.TTFT != itMS(65535) || r.Class != probe.Timeout {
		t.Errorf("monitor 2 read back as %+v", r)
	}

	if r := by[4]; r.Region != "ab" || r.TTFT != 0 {
		t.Errorf("monitor 4 read back as %+v", r)
	}
}

// The driver is opened with loc=Local, as GoFr does. Stored times are UTC
// wall clocks, and every read has to give back the same instant whatever the
// machine's zone is.
func TestITTimesRoundTripInAnyZone(t *testing.T) {
	name := itCreate(t)
	itMigrate(t, itOpen(t, name, nil))

	want := at.Add(7*time.Hour + 30*time.Minute + 250*time.Millisecond) // 19:30:00.250 UTC, the next day in Tokyo

	for i, zone := range []string{"Asia/Kolkata", "America/Los_Angeles", "Asia/Tokyo", "UTC"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatalf("%s: %v", zone, err)
		}

		db := itOpen(t, name, loc)
		s := New(db)
		mon := uint32(100 + i)

		if err := s.InsertProbes(itCtx, []probe.Result{{MonitorID: mon, At: want.In(loc), Region: "bom", Total: itMS(1)}}); err != nil {
			t.Fatalf("%s: %v", zone, err)
		}

		if got := itText(t, db, `SELECT CAST(at AS CHAR) FROM probes WHERE monitor_id = ?`, mon); got != "2026-10-04 19:30:00.250" {
			t.Errorf("%s: stored wall clock is %s, want the UTC one", zone, got)
		}

		// What the driver alone returns carries the zone's label: that is the
		// trap store.Time exists for.
		var raw time.Time
		if err := db.QueryRow(`SELECT at FROM probes WHERE monitor_id = ?`, mon).Scan(&raw); err != nil {
			t.Fatal(err)
		}

		if zone != "UTC" && raw.Equal(want) {
			t.Errorf("%s: the driver returned the right instant by itself; the loc=Local trap is gone", zone)
		}

		rs, err := s.RecentProbes(itCtx, want.Add(-time.Second))
		if err != nil {
			t.Fatal(err)
		}

		found := false

		for _, r := range rs {
			if r.MonitorID == mon {
				found = true

				if !r.At.Equal(want) || r.At.Location() != time.UTC {
					t.Errorf("%s: read back %s, want %s", zone, r.At, want)
				}
			}
		}

		if !found {
			t.Errorf("%s: RecentProbes(since one second before) did not return the row", zone)
		}

		// A bound passed in another zone is the same instant.
		if rs, _ := s.RecentProbes(itCtx, want.Add(time.Millisecond).In(loc)); len(rs) != 0 {
			t.Errorf("%s: RecentProbes(since one millisecond after) returned %d rows", zone, len(rs))
		}

		if _, err := db.Exec(`DELETE FROM probes`); err != nil {
			t.Fatal(err)
		}
	}
}

// probes.region is CHAR(3). A REGION longer than that is cut by InsertProbes,
// so (i) rows read back after a restart carry another region than the live
// results did and (ii) two regions with the same first three letters share
// one primary key and one of the two results is silently dropped.
func TestITRegionLongerThanThreeCharacters(t *testing.T) {
	s, db := itStore(t)

	in := []probe.Result{
		{MonitorID: 1, At: at, Region: "us-east-1", Class: probe.OK, Total: itMS(100), HTTP: 200},
		{MonitorID: 1, At: at, Region: "us-west-2", Class: probe.ServerError, Total: itMS(900), HTTP: 503},
	}

	if err := s.InsertProbes(itCtx, in); err != nil {
		t.Fatalf("InsertProbes: %v", err)
	}

	stored := itCount(t, db, `SELECT COUNT(*) FROM probes`)
	region := itText(t, db, `SELECT GROUP_CONCAT(region ORDER BY region) FROM probes`)

	got, err := s.RecentProbes(itCtx, at.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	if stored == 1 && region == "us-" && len(got) == 1 && got[0].Region == "us-" && got[0].Class == probe.OK {
		itDefect(t, "internal/store/core.go InsertProbes: REGION=us-east-1 and us-west-2 are both stored as %q, "+
			"so one of the two results is lost (%d row for 2 results, the 503 is gone) and RecentProbes reloads region %q after a restart. "+
			"Smallest fix: a migration `ALTER TABLE probes MODIFY region VARCHAR(16) NOT NULL`, then drop the cut in InsertProbes", region, stored, got[0].Region)
	}

	if stored != 2 || len(got) != 2 || got[0].Region == got[1].Region {
		t.Fatalf("%d rows for 2 regions, regions %q, read back %+v", stored, region, got)
	}
}

func TestITInsertProbesIgnoresDuplicates(t *testing.T) {
	s, db := itStore(t)

	var rs []probe.Result
	for i := range 2*chunk + 201 { // three statements
		rs = append(rs, probe.Result{MonitorID: uint32(i), At: at, Region: "bom", Class: probe.OK, Total: itMS(i % 1000), HTTP: 200})
	}

	for round := 1; round <= 2; round++ {
		if err := s.InsertProbes(itCtx, rs); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}

		if n := itCount(t, db, `SELECT COUNT(*) FROM probes`); n != len(rs) {
			t.Fatalf("round %d: %d rows, want %d", round, n, len(rs))
		}
	}

	// The same monitor and time from another region is another row; a second
	// result in the same millisecond is not.
	more := []probe.Result{
		{MonitorID: 0, At: at, Region: "fra", Total: itMS(1)},
		{MonitorID: 0, At: at.Add(200 * time.Microsecond), Region: "bom", Class: probe.ServerError, Total: itMS(999)},
	}

	if err := s.InsertProbes(itCtx, more); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM probes WHERE monitor_id = 0`); n != 2 {
		t.Fatalf("monitor 0 has %d rows, want 2 (bom and fra)", n)
	}

	// The first write wins: a duplicate never overwrites.
	if got := itText(t, db, `SELECT CONCAT(class, '|', total_ms) FROM probes WHERE monitor_id = 0 AND region = 'bom'`); got != "0|0" {
		t.Fatalf("the duplicate overwrote the row: %s", got)
	}

	if err := s.InsertProbes(itCtx, nil); err != nil {
		t.Fatalf("no rows: %v", err)
	}
}

// A flush that failed half way is retried with all of its results.
func TestITInsertProbesRetryAfterPartialFailure(t *testing.T) {
	s, db := itStore(t)

	var rs []probe.Result
	for i := range 2*chunk + 201 {
		rs = append(rs, probe.Result{MonitorID: uint32(i), At: at, Region: "bom", Class: probe.OK, Total: itMS(10), HTTP: 200})
	}

	lost := errors.New("connection lost")
	broken := New(&failingDB{DB: db, fail: func(_ string, n int) error {
		if n == 2 {
			return lost
		}

		return nil
	}})

	if err := broken.InsertProbes(itCtx, rs); !errors.Is(err, lost) {
		t.Fatalf("InsertProbes on a failing connection = %v", err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM probes`); n != chunk {
		t.Fatalf("%d rows after the failure, want the first statement's %d", n, chunk)
	}

	if err := s.InsertProbes(itCtx, rs); err != nil {
		t.Fatalf("the retry: %v", err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM probes`); n != len(rs) {
		t.Fatalf("%d rows after the retry, want %d", n, len(rs))
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM (SELECT monitor_id FROM probes GROUP BY monitor_id, at, region HAVING COUNT(*) > 1) d`); n != 0 {
		t.Fatalf("%d duplicated rows", n)
	}
}

func TestITRollups(t *testing.T) {
	s, db := itStore(t)

	// Empty tables.
	if got, err := s.Metrics(itCtx, 7, engine.Grain1m, at.Add(-time.Hour), at.Add(time.Hour), 10); err != nil || len(got) != 0 {
		t.Fatalf("Metrics on an empty table = %v, %v", got, err)
	}

	if got, err := s.Baselines(itCtx, at); err != nil || len(got) != 0 {
		t.Fatalf("Baselines on an empty table = %v, %v", got, err)
	}

	h := engine.NewHistory()
	if n, err := s.LoadHistory(itCtx, h, at); err != nil || n != 0 {
		t.Fatalf("LoadHistory on an empty table = %d, %v", n, err)
	}

	if ok, err := s.Seeded(itCtx); err != nil || ok {
		t.Fatalf("Seeded on an empty table = %v, %v", ok, err)
	}

	if err := s.UpsertRollups(itCtx, nil); err != nil {
		t.Fatalf("no rows: %v", err)
	}

	minute := at.Add(-10 * time.Minute)
	first := Rollup{Monitor: 7, Grain: engine.Grain1m, Bucket: engine.Bucket{At: minute, N: 3, OK: 2, P50: 100, P95: 200, T50: 300, T95: 400, T99: 500}}

	// The same bucket twice: the second write replaces the first.
	second := first
	second.N, second.OK, second.P50, second.P95, second.T50 = 5, 5, 0, 0, 70_000 // no first-token time; a 70 s total fits here

	for _, r := range []Rollup{first, second} {
		if err := s.UpsertRollups(itCtx, []Rollup{r}); err != nil {
			t.Fatal(err)
		}
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM rollups`); n != 1 {
		t.Fatalf("%d rows for one bucket", n)
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', CAST(bucket AS CHAR), n, ok, COALESCE(ttft_p50_ms, 'NULL'), COALESCE(ttft_p95_ms, 'NULL'), total_p50_ms, total_p95_ms, total_p99_ms) FROM rollups`); got != "2026-10-04 11:50:00.000|5|5|NULL|NULL|70000|400|500" {
		t.Fatalf("the bucket holds %s", got)
	}

	// The three grains of one monitor are three rows with the same bucket.
	rows := []Rollup{
		{Monitor: 7, Grain: engine.Grain1h, Bucket: engine.Bucket{At: at.Add(-2 * time.Hour), N: 60, OK: 30, P50: 100, P95: 1000, T50: 1, T95: 2, T99: 3}},
		{Monitor: 7, Grain: engine.Grain1h, Bucket: engine.Bucket{At: at.Add(-time.Hour), N: 60, OK: 10, P50: 100, P95: 2000, T50: 1, T95: 2, T99: 3}},
		{Monitor: 7, Grain: engine.Grain1h, Bucket: engine.Bucket{At: at.Add(-8 * 24 * time.Hour), N: 60, OK: 60, P95: 9000}}, // older than the baseline's week
		{Monitor: 7, Grain: engine.Grain1d, Bucket: engine.Bucket{At: at.Truncate(24 * time.Hour), N: 1440, OK: 1400, P50: 150, P95: 1500, T50: 1, T95: 2, T99: 3}},
		{Monitor: 8, Grain: engine.Grain1h, Bucket: engine.Bucket{At: at.Add(-time.Hour), N: 60, OK: 0, T50: 30_000, T95: 30_000, T99: 30_000}}, // no success: no baseline
		{Monitor: 9, Grain: engine.Grain1d, Bucket: engine.Bucket{At: at.Add(-100 * 24 * time.Hour).Truncate(24 * time.Hour), N: 1, OK: 1}},     // older than the 90 days kept in memory
	}

	if err := s.UpsertRollups(itCtx, rows); err != nil {
		t.Fatal(err)
	}

	if ok, err := s.Seeded(itCtx); err != nil || !ok {
		t.Fatalf("Seeded with a daily row = %v, %v", ok, err)
	}

	// Baselines: p95 weighted by the successes, over the last seven days.
	base, err := s.Baselines(itCtx, at)
	if err != nil || len(base) != 1 || base[7] != itMS(1250) { // (1000*30 + 2000*10) / 40
		t.Fatalf("Baselines = %v, %v", base, err)
	}

	// Metrics: [from, to), oldest first, at most limit rows.
	got, err := s.Metrics(itCtx, 7, engine.Grain1h, at.Add(-2*time.Hour), at.Add(-time.Hour), 10)
	if err != nil || len(got) != 1 || !got[0].At.Equal(at.Add(-2*time.Hour)) || got[0].N != 60 || got[0].OK != 30 || got[0].P95 != 1000 || got[0].T99 != 3 {
		t.Fatalf("Metrics [from, to) = %+v, %v", got, err)
	}

	got, err = s.Metrics(itCtx, 7, engine.Grain1h, at.Add(-30*24*time.Hour), at, 2)
	if err != nil || len(got) != 2 || !got[0].At.Equal(at.Add(-8*24*time.Hour)) || !got[1].At.Equal(at.Add(-2*time.Hour)) {
		t.Fatalf("Metrics LIMIT 2 = %+v, %v", got, err)
	}

	if got, err := s.Metrics(itCtx, 7, engine.Grain1h, at.Add(-30*24*time.Hour), at, 0); err != nil || len(got) != 0 {
		t.Fatalf("Metrics LIMIT 0 = %+v, %v", got, err)
	}

	// A bucket without first-token data reads back as zero, not as an error.
	if got, _ := s.Metrics(itCtx, 7, engine.Grain1m, minute, minute.Add(time.Minute), 1); len(got) != 1 || got[0].P50 != 0 || got[0].P95 != 0 || got[0].T50 != 70_000 {
		t.Fatalf("Metrics of the NULL bucket = %+v", got)
	}

	// LoadHistory: a day of minutes, 30 days of hours, 90 days of days.
	h = engine.NewHistory()

	n, err := s.LoadHistory(itCtx, h, at)
	if err != nil || n != 6 {
		t.Fatalf("LoadHistory = %d rows, %v; want 6 of 7 (the 100 day old one is out)", n, err)
	}

	if bs := h.Span(7, engine.Grain1h, at.Add(-3*time.Hour), at); len(bs) != 2 || bs[0].OK != 30 || bs[1].OK != 10 || bs[1].P95 != 2000 {
		t.Fatalf("hours in memory = %+v", bs)
	}

	if bs := h.Span(7, engine.Grain1m, minute, minute.Add(time.Minute)); len(bs) != 1 || bs[0].N != 5 || !bs[0].At.Equal(minute) {
		t.Fatalf("minutes in memory = %+v", bs)
	}

	// PruneRollups: 3 days of minutes, 40 of hours, 400 of days. A row exactly
	// at the edge is kept.
	edge := []Rollup{
		{Monitor: 20, Grain: engine.Grain1m, Bucket: engine.Bucket{At: at.Add(-3 * 24 * time.Hour), N: 1}},
		{Monitor: 20, Grain: engine.Grain1m, Bucket: engine.Bucket{At: at.Add(-3*24*time.Hour - time.Minute), N: 1}},
		{Monitor: 20, Grain: engine.Grain1h, Bucket: engine.Bucket{At: at.Add(-40 * 24 * time.Hour), N: 1}},
		{Monitor: 20, Grain: engine.Grain1h, Bucket: engine.Bucket{At: at.Add(-40*24*time.Hour - time.Hour), N: 1}},
		{Monitor: 20, Grain: engine.Grain1d, Bucket: engine.Bucket{At: at.Add(-400 * 24 * time.Hour), N: 1}},
		{Monitor: 20, Grain: engine.Grain1d, Bucket: engine.Bucket{At: at.Add(-401 * 24 * time.Hour), N: 1}},
	}

	if err := s.UpsertRollups(itCtx, edge); err != nil {
		t.Fatal(err)
	}

	before := itCount(t, db, `SELECT COUNT(*) FROM rollups`)

	if err := s.PruneRollups(itCtx, at); err != nil {
		t.Fatal(err)
	}

	if after := itCount(t, db, `SELECT COUNT(*) FROM rollups`); before-after != 3 {
		t.Fatalf("PruneRollups removed %d rows, want 3", before-after)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM rollups WHERE monitor_id = 20`); n != 3 {
		t.Fatalf("%d of the edge rows are left, want the 3 exactly at the edge", n)
	}
}

func itParts(t *testing.T, s *Store) string {
	t.Helper()

	ps, err := s.Partitions(itCtx)
	if err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(ps))
	for _, p := range ps {
		names = append(names, p.Format("0102"))
	}

	return strings.Join(names, ",")
}

func TestITPartitions(t *testing.T) {
	s, db := itStore(t)

	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	in := func(part string) int { return itCount(t, db, "SELECT COUNT(*) FROM probes PARTITION ("+part+")") }
	put := func(mon uint32, when time.Time) {
		t.Helper()

		if err := s.InsertProbes(itCtx, []probe.Result{{MonitorID: mon, At: when, Region: "bom", Total: itMS(1)}}); err != nil {
			t.Fatal(err)
		}
	}

	if got := itParts(t, s); got != "" {
		t.Fatalf("a fresh table has day partitions %s", got)
	}

	// Before any day partition exists everything is in the catch-all.
	put(1, day(1).Add(12*time.Hour))

	if in("pmax") != 1 {
		t.Fatal("the row is not in pmax")
	}

	// Boot at 23:59:59.999 on the 4th: the 4th to the 7th.
	now := day(5).Add(-time.Millisecond)

	if n, err := s.EnsurePartitions(itCtx, now, now.Add(3*24*time.Hour)); err != nil || n != 4 {
		t.Fatalf("EnsurePartitions = %d, %v", n, err)
	}

	if got := itParts(t, s); got != "1004,1005,1006,1007" {
		t.Fatalf("partitions %s", got)
	}

	// The row that was already there, older than the first partition, moved
	// into the first one.
	if in("p20261004") != 1 || in("pmax") != 0 {
		t.Fatalf("the old row is in p20261004: %d, pmax: %d", in("p20261004"), in("pmax"))
	}

	// The same call again adds nothing.
	if n, err := s.EnsurePartitions(itCtx, now, now.Add(3*24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("EnsurePartitions again = %d, %v", n, err)
	}

	// One millisecond later it is the 5th: one more day.
	now = day(5)

	if n, err := s.EnsurePartitions(itCtx, now, now.Add(3*24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("EnsurePartitions across midnight = %d, %v", n, err)
	}

	if got := itParts(t, s); got != "1004,1005,1006,1007,1008" {
		t.Fatalf("partitions %s", got)
	}

	// Where rows go: the edges of a day, before the first partition, and
	// beyond the last one.
	put(2, day(6))                        // 00:00:00.000 is the 6th
	put(3, day(7).Add(-time.Millisecond)) // 23:59:59.999 is still the 6th
	put(4, day(2))                        // before the first partition: the first one takes it
	put(5, day(10).Add(time.Hour))        // beyond the last one: the catch-all

	for part, want := range map[string]int{"p20261004": 2, "p20261005": 0, "p20261006": 2, "p20261007": 0, "p20261008": 0, "pmax": 1} {
		if got := in(part); got != want {
			t.Errorf("%s holds %d rows, want %d", part, got, want)
		}
	}

	// A range that ends before the newest partition adds nothing.
	if n, err := s.EnsurePartitions(itCtx, day(5), day(6)); err != nil || n != 0 {
		t.Fatalf("EnsurePartitions for days that exist = %d, %v", n, err)
	}

	// The server was down for three days: it comes back on the 11th. The first
	// new partition takes the days nobody made a partition for, with the row
	// that waited in the catch-all.
	now = day(11).Add(9 * time.Hour)

	if n, err := s.EnsurePartitions(itCtx, now, now.Add(3*24*time.Hour)); err != nil || n != 4 {
		t.Fatalf("EnsurePartitions after a gap = %d, %v", n, err)
	}

	if got := itParts(t, s); got != "1004,1005,1006,1007,1008,1011,1012,1013,1014" {
		t.Fatalf("partitions %s", got)
	}

	if in("p20261011") != 1 || in("pmax") != 0 {
		t.Fatalf("the row of the 10th is in p20261011: %d, pmax: %d", in("p20261011"), in("pmax"))
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM probes`); n != 5 {
		t.Fatalf("%d rows after reorganising, want 5", n)
	}

	// Retention of 5 days on the 11th: the 6th is the oldest day kept.
	if n, err := s.DropPartitions(itCtx, now, 5); err != nil || n != 2 {
		t.Fatalf("DropPartitions = %d, %v", n, err)
	}

	if got := itParts(t, s); got != "1006,1007,1008,1011,1012,1013,1014" {
		t.Fatalf("partitions %s", got)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM probes`); n != 3 {
		t.Fatalf("%d rows after the drop, want 3", n)
	}

	if n, err := s.DropPartitions(itCtx, now, 5); err != nil || n != 0 {
		t.Fatalf("DropPartitions again = %d, %v", n, err)
	}

	// A result older than every partition left still has a place.
	put(6, day(1))

	if in("p20261006") != 3 {
		t.Fatalf("the late row is not in the oldest partition left")
	}

	// Dropping everything leaves the catch-all, and the table still takes rows.
	if n, err := s.DropPartitions(itCtx, day(30), 0); err != nil || n != 7 {
		t.Fatalf("DropPartitions of every day = %d, %v", n, err)
	}

	put(7, day(30))

	if got := itParts(t, s); got != "" || in("pmax") != 1 || itCount(t, db, `SELECT COUNT(*) FROM probes`) != 1 {
		t.Fatalf("after dropping every day: partitions %q, pmax %d", got, in("pmax"))
	}

	// And the next boot starts again from today.
	if n, err := s.EnsurePartitions(itCtx, day(30), day(30).Add(3*24*time.Hour)); err != nil || n != 4 {
		t.Fatalf("EnsurePartitions after dropping every day = %d, %v", n, err)
	}
}

func TestITIncidents(t *testing.T) {
	s, _ := itStore(t)
	b := itBundle(t)
	c := b.Catalog

	if got, err := s.Incidents(itCtx, c, 0, at.Add(-time.Hour), at.Add(time.Hour), 10); err != nil || len(got) != 0 {
		t.Fatalf("Incidents on an empty table = %v, %v", got, err)
	}

	a, other := c.Services[0], c.Services[1]

	inc := incident.Incident{
		ID: 1 << 62, ServiceID: a.ID, Severity: status.Major, StartedAt: at.Add(250 * time.Millisecond), Summary: "Requests are failing",
		Detail: incident.Detail{Models: []string{"m-1"}, Regions: []string{"bom", "fra"}, MinSuccess: 0.25, PeakReports: 40},
	}

	if err := s.SaveIncident(itCtx, &inc); err != nil {
		t.Fatalf("SaveIncident: %v", err)
	}

	got, err := s.Incidents(itCtx, c, 0, at, at.Add(time.Hour), 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("Incidents = %+v, %v", got, err)
	}

	g := got[0]
	if g.ID != inc.ID || g.Service != a.Slug || g.ServiceName != a.Name || g.Severity != status.Major || g.Current != status.Major ||
		!g.StartedAt.Equal(inc.StartedAt) || !g.Open() || !g.OfficialStartedAt.IsZero() || g.Summary != inc.Summary ||
		g.Detail.MinSuccess != 0.25 || g.Detail.PeakReports != 40 || strings.Join(g.Detail.Regions, ",") != "bom,fra" {
		t.Fatalf("read back %+v", g)
	}

	// It eases, and is read back as it is now: a restart does not make it
	// worse. The incident itself is left as it was.
	inc.Current = status.Partial

	if err := s.SaveIncident(itCtx, &inc); err != nil || inc.Detail.LevelNow != "" {
		t.Fatalf("SaveIncident: %v, level %q", err, inc.Detail.LevelNow)
	}

	if got, err = s.Incidents(itCtx, c, 0, at, at.Add(time.Hour), 10); err != nil || len(got) != 1 || got[0].Current != status.Partial || got[0].Severity != status.Major {
		t.Fatalf("after it eased: %+v, %v", got, err)
	}

	// The same ID again updates the row.
	inc.ResolvedAt, inc.OfficialStartedAt, inc.Summary = at.Add(30*time.Minute), at.Add(5*time.Minute), "Recovered"

	if err := s.SaveIncident(itCtx, &inc); err != nil {
		t.Fatal(err)
	}

	got, _ = s.Incidents(itCtx, c, 0, at, at.Add(time.Hour), 10)
	if len(got) != 1 || got[0].Open() || !got[0].ResolvedAt.Equal(inc.ResolvedAt) || !got[0].OfficialStartedAt.Equal(inc.OfficialStartedAt) ||
		got[0].Current != status.Operational || got[0].Severity != status.Major || got[0].Summary != "Recovered" {
		t.Fatalf("after the update: %+v", got)
	}

	// Range, service filter, the open one outside the range, and a service
	// that left the catalog.
	more := []incident.Incident{
		{ID: 2, ServiceID: a.ID, Severity: status.Degraded, StartedAt: at.Add(-48 * time.Hour), Summary: "old and open"},
		{ID: 3, ServiceID: other.ID, Severity: status.Degraded, StartedAt: at.Add(10 * time.Minute), ResolvedAt: at.Add(20 * time.Minute), Summary: "other"},
		{ID: 4, ServiceID: 1, Severity: status.Major, StartedAt: at.Add(15 * time.Minute), Summary: "service 1 is not in the catalog"},
		{ID: 5, ServiceID: a.ID, Severity: status.Degraded, StartedAt: at.Add(time.Hour), ResolvedAt: at.Add(2 * time.Hour), Summary: "at the end of the range"},
	}

	for i := range more {
		if err := s.SaveIncident(itCtx, &more[i]); err != nil {
			t.Fatal(err)
		}
	}

	ids := func(is []incident.Incident) string {
		var out []string
		for _, i := range is {
			out = append(out, map[uint64]string{1 << 62: "first", 2: "old-open", 3: "other", 4: "gone", 5: "end"}[i.ID])
		}

		return strings.Join(out, ",")
	}

	// [from, to), newest first, plus the open one from two days ago.
	got, err = s.Incidents(itCtx, c, 0, at, at.Add(time.Hour), 10)
	if err != nil || ids(got) != "other,first,old-open" {
		t.Fatalf("Incidents in the hour = %s, %v", ids(got), err)
	}

	if got, _ := s.Incidents(itCtx, c, a.ID, at, at.Add(time.Hour), 10); ids(got) != "first,old-open" {
		t.Fatalf("Incidents of one service = %s", ids(got))
	}

	if got, _ := s.Incidents(itCtx, c, 0, at, at.Add(2*time.Hour), 10); ids(got) != "end,other,first,old-open" {
		t.Fatalf("Incidents in two hours = %s", ids(got))
	}

	// LIMIT counts rows before the service check and cuts from the old end:
	// with a limit of 3 the row of the unknown service uses one place, and the
	// open incident, being the oldest, is the one that falls off.
	if got, _ := s.Incidents(itCtx, c, 0, at, at.Add(2*time.Hour), 3); ids(got) != "end,other" {
		t.Fatalf("Incidents LIMIT 3 = %s", ids(got))
	}
}

// A summary or a vendor's title longer than the column is cut by bytes. A cut
// through the middle of a character is not valid UTF-8, and MySQL refuses it.
func TestITTruncationKeepsValidUTF8(t *testing.T) {
	s, db := itStore(t)
	b := itBundle(t)

	// 499 bytes of ASCII, then two-byte characters: byte 500 is half of one.
	summary := strings.Repeat("a", 499) + strings.Repeat("é", 10)
	if utf8.ValidString(summary[:500]) {
		t.Fatal("the fixture does not split a character at byte 500")
	}

	inc := incident.Incident{ID: 9, ServiceID: b.Catalog.Services[0].ID, Severity: status.Major, StartedAt: at, Summary: summary}
	if err := s.SaveIncident(itCtx, &inc); err != nil {
		t.Fatalf("SaveIncident with a long summary: %v", err)
	}

	if got := itText(t, db, `SELECT summary FROM incidents WHERE id = 9`); got != strings.Repeat("a", 499) {
		t.Fatalf("summary stored as %d bytes ending %q", len(got), got[len(got)-4:])
	}

	title := strings.Repeat("t", 249) + strings.Repeat("ü", 10)
	if err := s.SaveOfficialEvent(itCtx, "acme", probe.OfficialMajor, title, at, time.Time{}); err != nil {
		t.Fatalf("SaveOfficialEvent with a long title: %v", err)
	}

	if got := itText(t, db, `SELECT title FROM official_events WHERE service = 'acme'`); got != strings.Repeat("t", 249) {
		t.Fatalf("title stored as %d bytes", len(got))
	}
}

func TestITOfficialEvents(t *testing.T) {
	s, db := itStore(t)

	if got, err := s.OpenOfficialEvents(itCtx); err != nil || len(got) != 0 {
		t.Fatalf("OpenOfficialEvents on an empty table = %v, %v", got, err)
	}

	if err := s.SaveOfficialEvent(itCtx, "acme", probe.OfficialDegraded, "Elevated errors", at, time.Time{}); err != nil {
		t.Fatal(err)
	}

	// Polling the same incident again updates it.
	if err := s.SaveOfficialEvent(itCtx, "acme", probe.OfficialMajor, "Outage", at, time.Time{}); err != nil {
		t.Fatal(err)
	}

	// A second incident of the same service, and one of another service.
	if err := s.SaveOfficialEvent(itCtx, "acme", probe.OfficialPartial, "Later", at.Add(time.Hour), time.Time{}); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveOfficialEvent(itCtx, "other", probe.OfficialDegraded, "Slow", at, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM official_events`); n != 3 {
		t.Fatalf("%d rows, want 3", n)
	}

	open, err := s.OpenOfficialEvents(itCtx)
	if err != nil || len(open) != 1 {
		t.Fatalf("OpenOfficialEvents = %+v, %v", open, err)
	}

	// The newest open incident of a service is the one reported.
	if o := open["acme"]; o.State != probe.OfficialPartial || o.IncidentTitle != "Later" || o.Description != "Later" || !o.IncidentStarted.Equal(at.Add(time.Hour)) {
		t.Fatalf("acme is open as %+v", o)
	}

	// The page names the first one again: the later one is over.
	if err := s.ResolveOtherOfficialEvents(itCtx, "acme", at, at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if open, err := s.OpenOfficialEvents(itCtx); err != nil || open["acme"].IncidentTitle != "Outage" {
		t.Fatalf("OpenOfficialEvents after closing the others = %+v, %v", open, err)
	}

	if err := s.ResolveOfficialEvents(itCtx, "acme", at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if open, _ := s.OpenOfficialEvents(itCtx); len(open) != 0 {
		t.Fatalf("still open: %+v", open)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(CAST(resolved AS CHAR) ORDER BY id) FROM official_events`); got != "2026-10-04 14:00:00.000,2026-10-04 14:00:00.000,2026-10-04 12:01:00.000" {
		t.Fatalf("resolved = %s", got)
	}
}

func TestITCrowdSpendAndSuggestions(t *testing.T) {
	s, db := itStore(t)

	// Crowd counts: absolute values, replaced on a second write.
	bucket := at.Truncate(5 * time.Minute)

	if err := s.SaveCrowd(itCtx, []engine.CrowdRow{{Service: 7, Bucket: bucket, N: 3}, {Service: 7, Bucket: bucket.Add(-9 * 24 * time.Hour), N: 99}}); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveCrowd(itCtx, []engine.CrowdRow{{Service: 7, Bucket: bucket, N: 5}}); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(n ORDER BY bucket) FROM crowd_reports`); got != "99,5" {
		t.Fatalf("crowd rows %s", got)
	}

	crowd := engine.NewCrowd()
	if err := s.LoadCrowd(itCtx, crowd, at); err != nil {
		t.Fatal(err)
	}

	// Loaded buckets are not written again unless they change.
	if rows := crowd.Drain(at); len(rows) != 0 {
		t.Fatalf("a loaded crowd drains %+v", rows)
	}

	// Spend: empty, then absolute values per day, service and kind.
	if got, err := s.Spend(itCtx, at); err != nil || len(got) != 0 {
		t.Fatalf("Spend on an empty table = %v, %v", got, err)
	}

	rows := []sched.Spend{
		{Day: "2026-10-04", Service: 7, Kind: "openai", Calls: 10, USD: 0.001234},
		{Day: "2026-10-04", Service: 8, Kind: "anthropic", Calls: 4, USD: 0.5},
		{Day: "2026-10-03", Service: 7, Kind: "openai", Calls: 100, USD: 1.25},
		{Day: "2026-10-05", Service: 7, Kind: "openai", Calls: 1, USD: 0.0000004}, // below what DECIMAL(12,6) holds: rounded up, never to 0
	}

	if err := s.SaveSpend(itCtx, rows); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveSpend(itCtx, []sched.Spend{{Day: "2026-10-04", Service: 7, Kind: "openai", Calls: 12, USD: 0.002}}); err != nil {
		t.Fatal(err)
	}

	// Since a time on the 4th, in any zone: the 4th and later, newest day
	// first, the larger amount first.
	got, err := s.Spend(itCtx, at.In(time.FixedZone("west", -11*3600)))
	if err != nil || len(got) != 3 {
		t.Fatalf("Spend = %+v, %v", got, err)
	}

	// SaveSpend rounds up to the column's six decimals (microUSD), so a
	// restart never reads back less than was spent: $0.0000004 is $0.000001.
	if got[0] != (sched.Spend{Day: "2026-10-05", Service: 7, Kind: "openai", Calls: 1, USD: 0.000001}) ||
		got[1] != (sched.Spend{Day: "2026-10-04", Service: 8, Kind: "anthropic", Calls: 4, USD: 0.5}) ||
		got[2] != (sched.Spend{Day: "2026-10-04", Service: 7, Kind: "openai", Calls: 12, USD: 0.002}) {
		t.Fatalf("Spend = %+v", got)
	}

	// The guard takes what was read back.
	guard := sched.NewGuard()
	guard.Load(got, at)

	if total, _ := guard.Today(at); total < 0.5019 || total > 0.5021 {
		t.Fatalf("the guard's total for the 4th = %v", total)
	}

	// An offer from /contribute, with the longest note the form lets through
	// and a character outside the basic plane.
	note := strings.Repeat("note ", 199) + "🙂 ok!"
	if err := s.SaveContribution(itCtx, "tokens", "ann@example.com", "OpenAI", note, at); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', kind, email, provider, CHAR_LENGTH(note), RIGHT(note, 5), CAST(created_at AS CHAR)) FROM contributions`); got != "tokens|ann@example.com|OpenAI|1000|🙂 ok!|2026-10-04 12:00:00.000" {
		t.Fatalf("contribution stored as %s", got)
	}
}

// Names typed by people (a team, a suggestion, a Google display name) and a
// vendor's incident title can hold four-byte characters. Every table is
// utf8mb4; the connection has to be too. GoFr's own default, charset=utf8, is
// three bytes per character, and MySQL refuses the text on it: that is why
// cmd/opensi sets DB_CHARSET=utf8mb4 (defaultCharset).
func TestITFourByteCharacters(t *testing.T) {
	name := itCreate(t)
	db := itOpen(t, name, nil)
	itMigrate(t, db)

	s := New(db)
	b := itBundle(t)
	text := "Acme 🚀 AI"

	if err := s.SaveIssue(itCtx, Issue{At: at, About: "website", Name: text}); err != nil {
		t.Fatalf("SaveIssue with an emoji: %v", err)
	}

	if got := itText(t, db, `SELECT name FROM issue_reports`); got != text {
		t.Fatalf("the name is stored as %q", got)
	}

	user, err := s.CreateUser(itCtx, "ada@example.test", "Ada 👩‍💻", "", at)
	if err != nil {
		t.Fatalf("CreateUser with an emoji in the name: %v", err)
	}

	if _, err := s.CreateTeam(itCtx, "Team 🚀", user, at); err != nil {
		t.Fatalf("CreateTeam with an emoji in the name: %v", err)
	}

	if u, _, _ := s.UserByEmail(itCtx, "ada@example.test"); u.Name != "Ada 👩‍💻" {
		t.Fatalf("the user's name reads back as %q", u.Name)
	}

	if err := s.SaveOfficialEvent(itCtx, "acme", probe.OfficialMajor, "🔥 Elevated error rates", at, time.Time{}); err != nil {
		t.Fatalf("SaveOfficialEvent with an emoji in the title: %v", err)
	}

	inc := incident.Incident{ID: 5, ServiceID: b.Catalog.Services[0].ID, Severity: status.Major, StartedAt: at, Summary: "Requests are failing 🔥"}
	if err := s.SaveIncident(itCtx, &inc); err != nil {
		t.Fatalf("SaveIncident with an emoji in the summary: %v", err)
	}

	if got, _ := s.Incidents(itCtx, b.Catalog, 0, at, at.Add(time.Hour), 10); len(got) != 1 || got[0].Summary != inc.Summary {
		t.Fatalf("the incident reads back as %+v", got)
	}

	// A cut in the middle of a four-byte character is still a clean cut.
	long := strings.Repeat("a", 498) + "🚀🚀"
	inc = incident.Incident{ID: 6, ServiceID: b.Catalog.Services[0].ID, Severity: status.Major, StartedAt: at, Summary: long}

	if err := s.SaveIncident(itCtx, &inc); err != nil {
		t.Fatalf("SaveIncident with a long summary ending in emoji: %v", err)
	}

	if got := itText(t, db, `SELECT summary FROM incidents WHERE id = 6`); got != strings.Repeat("a", 498) {
		t.Fatalf("the long summary is stored as %d bytes", len(got))
	}

	// The same statement on the connection GoFr opens by default.
	narrow := New(itOpenCharset(t, name, nil, "utf8"))
	if err := narrow.SaveIssue(itCtx, Issue{At: at, About: "website", Name: text}); err == nil {
		t.Log("MySQL accepted a four-byte character on a charset=utf8 connection; the default in cmd/opensi is no longer what makes this work")
	} else if !strings.Contains(err.Error(), "1366") {
		t.Fatalf("on charset=utf8 the statement failed with %v; expected Error 1366 (Incorrect string value)", err)
	}
}

// The hourly `rollups` job (minute 2 of every hour) and the daily `retention`
// job (00:10 UTC) of cmd/opensi/main.go cannot be waited for in a test. This
// runs the same store functions, in the same order and with the same
// arguments as the two jobs, on real tables.
func TestITHourlyRollupsAndRetentionAsTheCronJobsDoThem(t *testing.T) {
	s, db := itStore(t)

	const retention = 14 // RETENTION_DAYS

	day := 24 * time.Hour
	now := time.Date(2026, 10, 24, 0, 10, 0, 0, time.UTC)

	// Twenty days of running: boot made the first partitions, the retention
	// job added a day each night, and the writer stored a row a day.
	for d := 20; d >= 1; d-- {
		then := now.Add(-time.Duration(d) * day)

		if _, err := s.EnsurePartitions(itCtx, then, then.Add(3*day)); err != nil {
			t.Fatal(err)
		}

		if err := s.InsertProbes(itCtx, []probe.Result{{MonitorID: 7, At: then.Add(12 * time.Hour), Region: "bom", Total: itMS(100), HTTP: 200}}); err != nil {
			t.Fatal(err)
		}
	}

	// The live history: three hours of minutes for one monitor, as the writer
	// adds them.
	h := engine.NewHistory()

	var minutes []Rollup

	for m := now.Add(-3 * time.Hour); m.Before(now); m = m.Add(time.Minute) {
		b := engine.Bucket{At: m, N: 2, OK: 2, P50: 300, P95: 500, T50: 400, T95: 600, T99: 700}
		if m.Minute() == 30 {
			b.OK = 1 // one failure every hour
		}

		h.AddMinute(7, b)
		minutes = append(minutes, Rollup{Monitor: 7, Grain: engine.Grain1m, Bucket: b})
	}

	if err := s.UpsertRollups(itCtx, minutes); err != nil {
		t.Fatal(err)
	}

	// Old rollups that the retention job must prune.
	old := []Rollup{
		{Monitor: 7, Grain: engine.Grain1m, Bucket: engine.Bucket{At: now.Add(-4 * day), N: 1, OK: 1}},
		{Monitor: 7, Grain: engine.Grain1h, Bucket: engine.Bucket{At: now.Add(-41 * day).Truncate(time.Hour), N: 1, OK: 1}},
		{Monitor: 7, Grain: engine.Grain1d, Bucket: engine.Bucket{At: now.Add(-401 * day).Truncate(day), N: 1, OK: 1}},
	}

	if err := s.UpsertRollups(itCtx, old); err != nil {
		t.Fatal(err)
	}

	// --- the `rollups` job, twice (two hours in a row) -----------------------
	hourly := func(at time.Time) {
		t.Helper()

		var rows []Rollup

		h.Since(engine.Grain1h, at.Add(-3*time.Hour).Truncate(time.Hour), func(id uint32, b engine.Bucket) {
			rows = append(rows, Rollup{Monitor: id, Grain: engine.Grain1h, Bucket: b})
		})
		h.Since(engine.Grain1d, at.Add(-48*time.Hour).Truncate(24*time.Hour), func(id uint32, b engine.Bucket) {
			rows = append(rows, Rollup{Monitor: id, Grain: engine.Grain1d, Bucket: b})
		})

		if len(rows) == 0 {
			t.Fatal("the history gave the job no hourly or daily bucket")
		}

		if err := s.UpsertRollups(itCtx, rows); err != nil {
			t.Fatalf("hourly and daily rollups: %v", err)
		}
	}

	hourly(now)
	hourly(now) // rewriting the last buckets must not add rows

	// MySQL holds what memory holds: per hour the sum of its minutes.
	inMemory := h.Span(7, engine.Grain1h, now.Add(-4*time.Hour), now.Add(time.Hour))
	if len(inMemory) < 3 {
		t.Fatalf("memory holds %d hours", len(inMemory))
	}

	stored, err := s.Metrics(itCtx, 7, engine.Grain1h, now.Add(-4*time.Hour), now.Add(time.Hour), 100)
	if err != nil || len(stored) != len(inMemory) {
		t.Fatalf("MySQL holds %d hours, memory %d (%v)", len(stored), len(inMemory), err)
	}

	for i := range stored {
		if stored[i] != inMemory[i] {
			t.Errorf("hour %s: MySQL %+v, memory %+v", inMemory[i].At.Format("15:04"), stored[i], inMemory[i])
		}
	}

	var n, ok uint32
	for _, b := range stored {
		n += b.N
		ok += b.OK
	}

	if n != 360 || ok != 357 {
		t.Errorf("the hours hold %d results, %d ok; the minutes held 360 and 357", n, ok)
	}

	if got := itCount(t, db, `SELECT COUNT(*) FROM rollups WHERE grain = '1d' AND bucket >= ?`, T(now.Add(-48*time.Hour))); got == 0 {
		t.Error("no daily row was written")
	}

	// A restart reads back the same hours.
	h2 := engine.NewHistory()
	if _, err := s.LoadHistory(itCtx, h2, now); err != nil {
		t.Fatal(err)
	}

	if back := h2.Span(7, engine.Grain1h, now.Add(-4*time.Hour), now.Add(time.Hour)); len(back) != len(inMemory) || back[0] != inMemory[0] {
		t.Errorf("after a reload the hours are %+v, they were %+v", back, inMemory)
	}

	// --- the `retention` job ------------------------------------------------
	if _, err := s.EnsurePartitions(itCtx, now, now.Add(3*day)); err != nil {
		t.Fatalf("create partitions: %v", err)
	}

	dropped, err := s.DropPartitions(itCtx, now, retention)
	if err != nil {
		t.Fatalf("drop partitions: %v", err)
	}

	if err := s.PruneRollups(itCtx, now); err != nil {
		t.Fatalf("prune rollups: %v", err)
	}

	// Days 4 to 9 October are older than 14 days on the 24th; the 10th stays.
	if dropped != 6 {
		t.Errorf("the job dropped %d partitions, want 6", dropped)
	}

	parts, _ := s.Partitions(itCtx)
	if len(parts) != 18 || !parts[0].Equal(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)) || !parts[len(parts)-1].Equal(time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("partitions after the job: %d, from %s to %s; want 18, from the 10th to the 27th", len(parts), parts[0].Format("01-02"), parts[len(parts)-1].Format("01-02"))
	}

	if got := itText(t, db, `SELECT CONCAT(COUNT(*), '|', MIN(DATE(at))) FROM probes`); got != "14|2026-10-10" {
		t.Errorf("raw rows after the job: %s; want 14 rows, the oldest from the 10th", got)
	}

	if got := itCount(t, db, `SELECT COUNT(*) FROM rollups WHERE bucket < ?`, T(now.Add(-3*day))); got != 0 {
		t.Errorf("%d rollups older than what the job keeps are left", got)
	}

	if got := itCount(t, db, `SELECT COUNT(*) FROM rollups WHERE grain = '1m'`); got != 180 {
		t.Errorf("%d minute rollups left, want the 180 of the last three hours", got)
	}

	// The job again on the same night changes nothing.
	if n, err := s.DropPartitions(itCtx, now, retention); err != nil || n != 0 {
		t.Errorf("the job again dropped %d partitions, %v", n, err)
	}
}

// The record of the time without a reading is written and read back, and a
// rewrite replaces only what may have changed.
func TestITUnread(t *testing.T) {
	st, db := itStore(t)
	ctx := t.Context()
	day := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	span := func(a, b int) incident.Period {
		return incident.Period{From: day.Add(time.Duration(a) * time.Hour), To: day.Add(time.Duration(b) * time.Hour)}
	}
	since := day.Add(-48 * time.Hour)

	save := func(after time.Time, gaps ...incident.Period) {
		t.Helper()

		if err := st.SaveUnread(ctx, since, []engine.UnreadChange{{Service: engine.AllServices, After: after, Gaps: gaps}}); err != nil {
			t.Fatal(err)
		}
	}

	save(day, span(-30, -29), span(1, 2), span(5, 6))
	// The last one grows; the middle one turns out to have been read.
	save(day, span(-30, -29), span(5, 9))

	got, err := st.LoadUnread(ctx, day.Add(-92*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	if !got.Since.Equal(since) {
		t.Errorf("since %v, want %v", got.Since, since)
	}

	all := got.Gaps[engine.AllServices]
	if len(got.Gaps) != 1 || len(all) != 2 || !all[0].From.Equal(day.Add(-30*time.Hour)) ||
		!all[1].From.Equal(day.Add(5*time.Hour)) || !all[1].To.Equal(day.Add(9*time.Hour)) {
		t.Errorf("gaps %v", got.Gaps)
	}

	if err := st.PruneUnread(ctx, day.Add(500*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, "SELECT COUNT(*) FROM unread"); n != 1 {
		t.Errorf("%d rows after pruning, want the start of the record", n)
	}

	if at, err := st.LastMinute(ctx); err != nil || !at.IsZero() {
		t.Errorf("last minute of no rollups: %v, %v", at, err)
	}

	if err := st.UpsertRollups(ctx, []Rollup{{Monitor: 1, Grain: engine.Grain1m, Bucket: engine.Bucket{At: day, N: 1, OK: 1}}}); err != nil {
		t.Fatal(err)
	}

	at, err := st.LastMinute(ctx)
	rows, rerr := st.Minutes(ctx, day)

	if err != nil || rerr != nil || !at.Equal(day) || len(rows) != 1 || rows[0].Monitor != 1 || rows[0].OK != 1 {
		t.Errorf("last minute %v (%v), minutes %v (%v)", at, err, rows, rerr)
	}
}
