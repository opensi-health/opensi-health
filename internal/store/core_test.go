package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
)

var errDB = errors.New("mysql is away")

func okResult() driver.Result { return sqlmock.NewResult(0, 1) }

func TestMinuteRollups(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	ok := func(mon uint32, sec int, ttft, total int) probe.Result {
		return probe.Result{MonitorID: mon, At: at.Add(time.Duration(sec) * time.Second), Class: probe.OK, TTFT: ms(ttft), Total: ms(total)}
	}
	fail := func(mon uint32, sec int, class probe.ErrClass, total int) probe.Result {
		return probe.Result{MonitorID: mon, At: at.Add(time.Duration(sec) * time.Second), Class: class, Total: ms(total)}
	}
	page := func(mon uint32, sec int, state string) probe.Result {
		return probe.Result{MonitorID: mon, At: at.Add(time.Duration(sec) * time.Second), Class: probe.OK, Total: ms(150),
			Official: &probe.OfficialState{State: state}}
	}

	if got := MinuteRollups(nil); len(got) != 0 {
		t.Fatalf("no results gave %+v", got)
	}

	in := []probe.Result{
		ok(2, 61, 300, 400), // a second minute, listed first to check the ordering
		ok(2, 1, 100, 200), ok(2, 2, 200, 300), ok(2, 3, 900, 1000),
		fail(2, 4, probe.ServerError, 50),
		fail(2, 5, probe.Timeout, 30_000),
		fail(2, 6, probe.AuthError, 10), fail(2, 7, probe.RateLimited, 10), fail(2, 8, probe.Inconclusive, 10), // ours: left out
		ok(1, 59, 0, 80), // a liveness check: no first-token time
		page(3, 10, probe.OfficialOperational), page(3, 40, probe.OfficialPartial), page(3, 50, probe.OfficialMaintenance),
		{MonitorID: 4, At: at.Add(30 * time.Second).In(ist), Class: probe.OK, Total: ms(10)}, // the same minute, said in another zone
		fail(5, 0, probe.AuthError, 10), // only ours: no row at all
	}

	got := MinuteRollups(in)

	want := []Rollup{
		{Monitor: 1, Grain: engine.Grain1m, Bucket: engine.Bucket{At: at, N: 1, OK: 1, T50: 80, T95: 80, T99: 80}},
		{Monitor: 2, Grain: engine.Grain1m, Bucket: engine.Bucket{At: at, N: 5, OK: 3, P50: 200, P95: 900, T50: 300, T95: 30_000, T99: 30_000}},
		{Monitor: 2, Grain: engine.Grain1m, Bucket: engine.Bucket{At: at.Add(time.Minute), N: 1, OK: 1, P50: 300, P95: 300, T50: 400, T95: 400, T99: 400}},
		// A status page: "ok" is the page saying operational, and it has no latency.
		{Monitor: 3, Grain: engine.Grain1m, Bucket: engine.Bucket{At: at, N: 3, OK: 1}},
		{Monitor: 4, Grain: engine.Grain1m, Bucket: engine.Bucket{At: at, N: 1, OK: 1, T50: 10, T95: 10, T99: 10}},
	}

	if len(got) != len(want) {
		t.Fatalf("got %d rollups, want %d: %+v", len(got), len(want), got)
	}

	for i := range want {
		if got[i].Monitor != want[i].Monitor || got[i].Grain != want[i].Grain || !got[i].At.Equal(want[i].At) || got[i].At.Location() != time.UTC {
			t.Errorf("rollup %d is monitor %d at %s, want %d at %s UTC", i, got[i].Monitor, got[i].At, want[i].Monitor, want[i].At)
		}

		got[i].At = want[i].At
		if got[i].Bucket != want[i].Bucket {
			t.Errorf("rollup %d =\n %+v\nwant\n %+v", i, got[i].Bucket, want[i].Bucket)
		}

		if got[i].OK > got[i].N {
			t.Errorf("rollup %d has more successes than calls", i)
		}
	}
}

func TestInsertProbesWritesWhatWasMeasured(t *testing.T) {
	st, m := mock(t)

	rs := []probe.Result{
		{MonitorID: 7, At: at.Add(1500 * time.Millisecond), Region: "bom", Class: probe.OK, TTFT: 320 * time.Millisecond, Total: 410 * time.Millisecond, HTTP: 200},
		// No first token; a total past what the column holds; a long region name.
		{MonitorID: 8, At: at.In(time.FixedZone("IST", 19800)), Region: "us-east", Class: probe.Timeout, Total: 2 * time.Minute},
		{MonitorID: 9, At: at, Class: probe.Network, Total: -time.Second},
	}

	m.ExpectExec(regexp.QuoteMeta("INSERT IGNORE INTO probes (monitor_id, at, region, class, ttft_ms, total_ms, http) VALUES (?,?,?,?,?,?,?),(?,?,?,?,?,?,?),(?,?,?,?,?,?,?)")).
		WithArgs(
			uint32(7), "2026-10-04 12:00:01.500", "bom", uint8(probe.OK), uint16(320), uint16(410), uint16(200),
			uint32(8), atSQL, "us-", uint8(probe.Timeout), nil, uint16(65535), uint16(0),
			uint32(9), atSQL, "", uint8(probe.Network), nil, uint16(0), uint16(0),
		).WillReturnResult(okResult())

	if err := st.InsertProbes(context.Background(), rs); err != nil {
		t.Fatal(err)
	}

	// Nothing to write is no statement at all.
	if err := st.InsertProbes(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestBulkSplitsIntoChunksAndStopsAtTheFirstError(t *testing.T) {
	st, m := mock(t)

	rows := make([]engine.CrowdRow, 2*chunk+1)
	for i := range rows {
		rows[i] = engine.CrowdRow{Service: uint32(i), Bucket: at, N: 1}
	}

	full := "VALUES " + strings.TrimSuffix(strings.Repeat("(?,?,?),", chunk), ",") + " AS new"

	m.ExpectExec(regexp.QuoteMeta(full)).WillReturnResult(okResult())
	m.ExpectExec(regexp.QuoteMeta(full)).WillReturnResult(okResult())
	m.ExpectExec(regexp.QuoteMeta("VALUES (?,?,?) AS new ON DUPLICATE KEY UPDATE n = new.n")).
		WithArgs(uint32(2*chunk), atSQL, uint32(1)).WillReturnResult(okResult())

	if err := st.SaveCrowd(context.Background(), rows); err != nil {
		t.Fatal(err)
	}

	m.ExpectExec("INSERT INTO crowd_reports").WillReturnError(errDB)

	if err := st.SaveCrowd(context.Background(), rows); !errors.Is(err, errDB) {
		t.Fatalf("err = %v; the second chunk must not be sent after the first failed", err)
	}
}

func TestUpsertRollupsReplacesTheBucket(t *testing.T) {
	st, m := mock(t)

	rows := []Rollup{
		{Monitor: 1, Grain: engine.Grain1h, Bucket: engine.Bucket{At: at, N: 60, OK: 59, P50: 300, P95: 800, T50: 400, T95: 900, T99: 950}},
		{Monitor: 2, Grain: engine.Grain1d, Bucket: engine.Bucket{At: at, N: 4, OK: 4, T50: 80, T95: 90, T99: 95}}, // no first-token data: NULL, not 0
	}

	// Run for the same hour twice: the same statement, which replaces.
	for range 2 {
		m.ExpectExec("INSERT INTO rollups .* ON DUPLICATE KEY UPDATE n = new.n, ok = new.ok").
			WithArgs(
				uint32(1), "1h", atSQL, uint32(60), uint32(59), uint32(300), uint32(800), uint32(400), uint32(900), uint32(950),
				uint32(2), "1d", atSQL, uint32(4), uint32(4), nil, nil, uint32(80), uint32(90), uint32(95),
			).WillReturnResult(okResult())

		if err := st.UpsertRollups(context.Background(), rows); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPruneRollupsKeepsWhatThePagesCanShow(t *testing.T) {
	st, m := mock(t)
	m.MatchExpectationsInOrder(false)

	now := time.Date(2026, 10, 4, 0, 10, 0, 0, time.UTC)

	// Strictly older than the cutoff: a bucket exactly at it is kept.
	for grain, cutoff := range map[string]string{
		"1m": "2026-10-01 00:10:00.000", "1h": "2026-08-25 00:10:00.000", "1d": "2025-08-30 00:10:00.000",
	} {
		m.ExpectExec(regexp.QuoteMeta("DELETE FROM rollups WHERE grain = ? AND bucket < ?")).WithArgs(grain, cutoff).WillReturnResult(okResult())
	}

	if err := st.PruneRollups(context.Background(), now); err != nil {
		t.Fatal(err)
	}

	m.ExpectExec("DELETE FROM rollups").WillReturnError(errDB)

	if err := st.PruneRollups(context.Background(), now); !errors.Is(err, errDB) {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadHistoryFillsEveryGrain(t *testing.T) {
	st, m := mock(t)
	m.MatchExpectationsInOrder(false)

	cols := []string{"monitor_id", "bucket", "n", "ok", "p50", "p95", "t50", "t95", "t99"}
	q := "SELECT monitor_id, bucket, n, ok, COALESCE"

	// The spans the pages show: a day of minutes, 30 days of hours, 90 of days.
	m.ExpectQuery(q).WithArgs("1m", "2026-10-03 12:00:00.000").WillReturnRows(sqlmock.NewRows(cols).
		AddRow(7, "2026-10-04 11:58:00", 2, 2, 100, 200, 150, 250, 260).
		AddRow(7, "2026-10-04 11:59:00.000", 2, 1, 110, 210, 160, 260, 270))
	m.ExpectQuery(q).WithArgs("1h", "2026-09-04 12:00:00.000").WillReturnRows(sqlmock.NewRows(cols).
		AddRow(7, time.Date(2026, 10, 4, 10, 0, 0, 0, time.Local), 60, 57, 0, 0, 90, 95, 99))
	m.ExpectQuery(q).WithArgs("1d", "2026-07-06 12:00:00.000").WillReturnRows(sqlmock.NewRows(cols))

	h := engine.NewHistory()

	n, err := st.LoadHistory(context.Background(), h, at)
	if err != nil || n != 3 {
		t.Fatalf("loaded %d, err %v", n, err)
	}

	mins := h.Span(7, engine.Grain1m, at.Add(-5*time.Minute), at)
	if len(mins) != 2 || mins[1].N != 2 || mins[1].OK != 1 || mins[1].P95 != 210 || mins[1].T99 != 270 || !mins[1].At.Equal(at.Add(-time.Minute)) {
		t.Errorf("minutes = %+v", mins)
	}

	// The driver labels the stored wall clock with the machine's zone; the
	// hour must land at 10:00 UTC wherever this test runs.
	hrs := h.Span(7, engine.Grain1h, at.Add(-3*time.Hour), at)
	if len(hrs) != 1 || hrs[0].N != 60 || !hrs[0].At.Equal(time.Date(2026, 10, 4, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("hours = %+v", hrs)
	}

	// A query that fails, and a row that cannot be read.
	st, m = mock(t)
	m.ExpectQuery(q).WillReturnError(errDB)

	if _, err := st.LoadHistory(context.Background(), engine.NewHistory(), at); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	st, m = mock(t)
	m.ExpectQuery(q).WillReturnRows(sqlmock.NewRows(cols).AddRow("seven", "2026-10-04 11:58:00", 2, 2, 0, 0, 0, 0, 0))

	if _, err := st.LoadHistory(context.Background(), engine.NewHistory(), at); err == nil {
		t.Error("a row that does not scan must be an error")
	}

	st, m = mock(t)
	m.ExpectQuery(q).WillReturnRows(sqlmock.NewRows(cols).AddRow(7, "2026-10-04 11:58:00", 2, 2, 0, 0, 0, 0, 0).RowError(0, errDB))

	if _, err := st.LoadHistory(context.Background(), engine.NewHistory(), at); !errors.Is(err, errDB) {
		t.Errorf("a broken result set: err = %v", err)
	}
}

func TestMetricsAndBaselines(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()

	m.ExpectQuery("FROM rollups WHERE monitor_id = . AND grain = . AND bucket >= . AND bucket < .").
		WithArgs(uint32(7), "1h", "2026-10-03 12:00:00.000", atSQL, 100).
		WillReturnRows(sqlmock.NewRows([]string{"bucket", "n", "ok", "p50", "p95", "t50", "t95", "t99"}).
			AddRow("2026-10-04 10:00:00", 60, 58, 300, 700, 350, 800, 900).AddRow("2026-10-04 11:00:00", 60, 60, 0, 0, 80, 90, 95))

	got, err := st.Metrics(ctx, 7, "1h", at.Add(-24*time.Hour), at, 100)
	if err != nil || len(got) != 2 || got[0].OK != 58 || got[0].P95 != 700 || got[1].P95 != 0 || !got[1].At.Equal(at.Add(-time.Hour)) {
		t.Fatalf("metrics = %+v, %v", got, err)
	}

	m.ExpectQuery("FROM rollups").WillReturnError(errDB)

	if _, err := st.Metrics(ctx, 7, "1h", at, at, 1); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM rollups").WillReturnRows(sqlmock.NewRows([]string{"bucket"}).AddRow("x"))

	if _, err := st.Metrics(ctx, 7, "1h", at, at, 1); err == nil {
		t.Error("a row with the wrong shape must be an error")
	}

	m.ExpectQuery("SELECT monitor_id, ROUND").WithArgs("2026-09-27 12:00:00.000").
		WillReturnRows(sqlmock.NewRows([]string{"monitor_id", "p95"}).AddRow(7, 640.0).AddRow(8, 95.0))

	base, err := st.Baselines(ctx, at)
	if err != nil || len(base) != 2 || base[7] != 640*time.Millisecond || base[8] != 95*time.Millisecond {
		t.Fatalf("baselines = %v, %v", base, err)
	}

	m.ExpectQuery("SELECT monitor_id, ROUND").WillReturnError(errDB)

	if _, err := st.Baselines(ctx, at); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("SELECT monitor_id, ROUND").WillReturnRows(sqlmock.NewRows([]string{"monitor_id", "p95"}).AddRow(7, "fast"))

	if _, err := st.Baselines(ctx, at); err == nil {
		t.Error("a baseline that is not a number must be an error")
	}
}

func partitions(names ...string) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{"PARTITION_NAME"})
	for _, n := range names {
		rows.AddRow(n)
	}

	return rows
}

func TestPartitionsAreCreatedAheadAndDroppedBehind(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 4, 0, 10, 0, 0, time.UTC)
	list := "SELECT PARTITION_NAME FROM information_schema.PARTITIONS"

	t.Run("a new table gets today and the next three days", func(t *testing.T) {
		st, m := mock(t)
		m.ExpectQuery(list).WillReturnRows(partitions("pmax"))
		m.ExpectExec(regexp.QuoteMeta("ALTER TABLE probes REORGANIZE PARTITION pmax INTO (" +
			"PARTITION p20261004 VALUES LESS THAN (TO_DAYS('2026-10-05')), " +
			"PARTITION p20261005 VALUES LESS THAN (TO_DAYS('2026-10-06')), " +
			"PARTITION p20261006 VALUES LESS THAN (TO_DAYS('2026-10-07')), " +
			"PARTITION p20261007 VALUES LESS THAN (TO_DAYS('2026-10-08')), " +
			"PARTITION pmax VALUES LESS THAN MAXVALUE)")).WillReturnResult(okResult())

		if n, err := st.EnsurePartitions(ctx, now, now.Add(3*24*time.Hour)); err != nil || n != 4 {
			t.Fatalf("created %d, err %v", n, err)
		}
	})

	t.Run("the daily run adds only the day that is missing", func(t *testing.T) {
		st, m := mock(t)
		// Listed out of order, as information_schema may.
		m.ExpectQuery(list).WillReturnRows(partitions("p20261006", "pmax", "p20261004", "p20261005"))
		m.ExpectExec(regexp.QuoteMeta("REORGANIZE PARTITION pmax INTO (PARTITION p20261007 VALUES LESS THAN (TO_DAYS('2026-10-08')), PARTITION pmax")).
			WillReturnResult(okResult())

		if n, err := st.EnsurePartitions(ctx, now, now.Add(3*24*time.Hour)); err != nil || n != 1 {
			t.Fatalf("created %d, err %v", n, err)
		}
	})

	t.Run("nothing to add is no statement", func(t *testing.T) {
		st, m := mock(t)
		m.ExpectQuery(list).WillReturnRows(partitions("p20261007", "p20261008"))

		if n, err := st.EnsurePartitions(ctx, now, now.Add(3*24*time.Hour)); err != nil || n != 0 {
			t.Fatalf("created %d, err %v", n, err)
		}
	})

	t.Run("errors are returned", func(t *testing.T) {
		st, m := mock(t)
		m.ExpectQuery(list).WillReturnError(errDB)

		if _, err := st.EnsurePartitions(ctx, now, now); !errors.Is(err, errDB) {
			t.Errorf("err = %v", err)
		}

		m.ExpectQuery(list).WillReturnRows(partitions())
		m.ExpectExec("ALTER TABLE probes REORGANIZE").WillReturnError(errDB)

		if _, err := st.EnsurePartitions(ctx, now, now); !errors.Is(err, errDB) {
			t.Errorf("err = %v", err)
		}

		m.ExpectQuery(list).WillReturnError(errDB)

		if _, err := st.DropPartitions(ctx, now, 14); !errors.Is(err, errDB) {
			t.Errorf("err = %v", err)
		}

		m.ExpectQuery(list).WillReturnRows(partitions("p20260101"))
		m.ExpectExec("ALTER TABLE probes DROP PARTITION").WillReturnError(errDB)

		if _, err := st.DropPartitions(ctx, now, 14); !errors.Is(err, errDB) {
			t.Errorf("err = %v", err)
		}
	})

	// Retention of 14 days on the 4th keeps the 20th of September, which is
	// 14 days back, and drops the 19th. The catch-all and anything not named
	// like a day is never touched.
	t.Run("only days past the retention are dropped", func(t *testing.T) {
		st, m := mock(t)
		m.ExpectQuery(list).WillReturnRows(partitions("p20260918", "p20260919", "p20260920", "p20260921", "p20261004", "pmax", "archive"))
		m.ExpectExec("^" + regexp.QuoteMeta("ALTER TABLE probes DROP PARTITION p20260918, p20260919") + "$").WillReturnResult(okResult())

		if n, err := st.DropPartitions(ctx, now, 14); err != nil || n != 2 {
			t.Fatalf("dropped %d, err %v", n, err)
		}
	})

	t.Run("nothing old enough is no statement", func(t *testing.T) {
		st, m := mock(t)
		m.ExpectQuery(list).WillReturnRows(partitions("p20260920", "p20261004", "pmax"))

		if n, err := st.DropPartitions(ctx, now, 14); err != nil || n != 0 {
			t.Fatalf("dropped %d, err %v", n, err)
		}
	})

	// Late on the 4th in UTC is already the 5th in India: the cutoff is a
	// UTC day whatever zone the caller's clock is in.
	t.Run("the cutoff is a UTC day", func(t *testing.T) {
		st, m := mock(t)
		m.ExpectQuery(list).WillReturnRows(partitions("p20260919", "p20260920"))
		m.ExpectExec("^" + regexp.QuoteMeta("ALTER TABLE probes DROP PARTITION p20260919") + "$").WillReturnResult(okResult())

		late := time.Date(2026, 10, 5, 4, 0, 0, 0, time.FixedZone("IST", 19800)) // 22:30 UTC on the 4th
		if n, err := st.DropPartitions(ctx, late, 14); err != nil || n != 1 {
			t.Fatalf("dropped %d, err %v", n, err)
		}
	})
}

func TestIncidentsAreSavedAndReadBack(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()
	b := writerBundle(t)
	acme := b.Catalog.Service("acme")

	inc := &incident.Incident{
		ID: 42, ServiceID: acme.ID, Severity: status.Major, StartedAt: at, ResolvedAt: at.Add(time.Hour),
		OfficialStartedAt: at.Add(5 * time.Minute), Summary: strings.Repeat("s", 600),
	}
	inc.Detail.Models = []string{"Small"}

	m.ExpectExec("INSERT INTO incidents").WithArgs(
		uint64(42), acme.ID, uint8(status.Major), atSQL, "2026-10-04 13:00:00.000", "2026-10-04 12:05:00.000",
		strings.Repeat("s", 500), sqlmock.AnyArg(),
	).WillReturnResult(okResult())

	if err := st.SaveIncident(ctx, inc); err != nil {
		t.Fatal(err)
	}

	cols := []string{"id", "service_id", "severity", "started_at", "resolved_at", "official_started_at", "summary", "affected"}

	m.ExpectQuery(regexp.QuoteMeta("WHERE ((started_at >= ? AND started_at < ?) OR resolved_at IS NULL) AND service_id = ? ORDER BY started_at DESC LIMIT ?")).
		WithArgs("2026-10-03 12:00:00.000", "2026-10-04 13:00:00.000", acme.ID, 50).
		WillReturnRows(sqlmock.NewRows(cols).
			AddRow(43, acme.ID, uint8(status.Partial), "2026-10-04 11:00:00", nil, nil, "still going", []byte(`{"models":["Small"]}`)).
			AddRow(42, acme.ID, uint8(status.Major), "2026-10-04 09:00:00", "2026-10-04 10:00:00", "2026-10-04 09:05:00", "over", []byte(`not json`)).
			AddRow(41, uint32(999), uint8(status.Major), "2026-10-04 08:00:00", nil, nil, "a service that left the catalog", nil))

	got, err := st.Incidents(ctx, b.Catalog, acme.ID, at.Add(-24*time.Hour), at.Add(time.Hour), 50)
	if err != nil || len(got) != 2 {
		t.Fatalf("incidents = %+v, %v; want two (the unknown service is left out)", got, err)
	}

	open, closed := got[0], got[1]
	if !open.Open() || open.Current != status.Partial || open.Service != "acme" || open.ServiceName != "Acme" ||
		len(open.Detail.Models) != 1 || !open.OfficialStartedAt.IsZero() {
		t.Errorf("open incident = %+v", open)
	}

	// A row from before the level now was kept, with no line about a change.
	if open.Detail.LevelNow != "" || open.LevelUnknown() {
		t.Errorf("the level of the open one = %q, unknown %v", open.Detail.LevelNow, open.LevelUnknown())
	}

	if closed.Open() || closed.Current != status.Operational || closed.Severity != status.Major ||
		closed.Duration(at) != time.Hour || !closed.OfficialStartedAt.Equal(time.Date(2026, 10, 4, 9, 5, 0, 0, time.UTC)) {
		t.Errorf("closed incident = %+v", closed)
	}

	// Every service: no service filter in the statement.
	m.ExpectQuery(regexp.QuoteMeta("OR resolved_at IS NULL) ORDER BY started_at DESC LIMIT ?")).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), 2000).WillReturnRows(sqlmock.NewRows(cols))

	if got, err := st.Incidents(ctx, b.Catalog, 0, at, at, 2000); err != nil || len(got) != 0 {
		t.Errorf("no rows = %+v, %v", got, err)
	}

	m.ExpectQuery("FROM incidents").WillReturnError(errDB)

	if _, err := st.Incidents(ctx, b.Catalog, 0, at, at, 1); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM incidents").WillReturnRows(sqlmock.NewRows(cols[:1]).AddRow(1))

	if _, err := st.Incidents(ctx, b.Catalog, 0, at, at, 1); err == nil {
		t.Error("a row with the wrong shape must be an error")
	}
}

func TestOfficialEventsCrowdSpendAndSuggestions(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()

	// An open event: resolved is NULL. The title is cut to the column.
	m.ExpectExec("INSERT INTO official_events").
		WithArgs("acme", probe.OfficialMajor, strings.Repeat("t", 250), atSQL, nil).WillReturnResult(okResult())

	if err := st.SaveOfficialEvent(ctx, "acme", probe.OfficialMajor, strings.Repeat("t", 300), at, time.Time{}); err != nil {
		t.Fatal(err)
	}

	m.ExpectExec(regexp.QuoteMeta("UPDATE official_events SET resolved = ? WHERE service = ? AND resolved IS NULL")).
		WithArgs("2026-10-04 12:30:00.000", "acme").WillReturnResult(okResult())

	if err := st.ResolveOfficialEvents(ctx, "acme", at.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}

	m.ExpectQuery("FROM official_events WHERE resolved IS NULL").WillReturnRows(
		sqlmock.NewRows([]string{"service", "state", "title", "started"}).
			AddRow("acme", probe.OfficialPartial, "Older", "2026-10-04 09:00:00").
			AddRow("acme", probe.OfficialMajor, "Newer", "2026-10-04 11:00:00").
			AddRow("app", probe.OfficialDegraded, "Slow", "2026-10-04 10:00:00"))

	open, err := st.OpenOfficialEvents(ctx)
	if err != nil || len(open) != 2 {
		t.Fatalf("open = %+v, %v", open, err)
	}

	// Two open events for one service: the one that started last is its state.
	if a := open["acme"]; a.State != probe.OfficialMajor || a.IncidentTitle != "Newer" || a.Description != "Newer" ||
		!a.IncidentStarted.Equal(time.Date(2026, 10, 4, 11, 0, 0, 0, time.UTC)) {
		t.Errorf("acme = %+v", a)
	}

	m.ExpectQuery("FROM official_events").WillReturnError(errDB)

	if _, err := st.OpenOfficialEvents(ctx); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM official_events").WillReturnRows(sqlmock.NewRows([]string{"service"}).AddRow("acme"))

	if _, err := st.OpenOfficialEvents(ctx); err == nil {
		t.Error("a row with the wrong shape must be an error")
	}

	// Crowd: eight days are read back, as counts.
	m.ExpectQuery("SELECT service_id, bucket, n FROM crowd_reports WHERE bucket >= .").WithArgs("2026-09-26 12:00:00.000").
		WillReturnRows(sqlmock.NewRows([]string{"service_id", "bucket", "n"}).AddRow(9, "2026-10-04 11:55:00", 12))

	crowd := engine.NewCrowd()
	if err := st.LoadCrowd(ctx, crowd, at); err != nil {
		t.Fatal(err)
	}

	if v := crowd.View(9, at); v.LastHour != 12 || !v.Spike {
		t.Errorf("crowd view = %+v, want the 12 restored reports", v)
	}

	m.ExpectQuery("FROM crowd_reports").WillReturnError(errDB)

	if err := st.LoadCrowd(ctx, crowd, at); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM crowd_reports").WillReturnRows(sqlmock.NewRows([]string{"service_id", "bucket", "n"}).AddRow("x", "y", "z"))

	if err := st.LoadCrowd(ctx, crowd, at); err == nil {
		t.Error("a row that does not scan must be an error")
	}

	// Spend: written as absolute values for the day, read back from a day on.
	m.ExpectExec("INSERT INTO spend_daily .* ON DUPLICATE KEY UPDATE calls = new.calls, usd = new.usd").
		WithArgs("2026-10-04", uint32(9), "llm.openai", uint32(120), 0.42).WillReturnResult(okResult())

	if err := st.SaveSpend(ctx, []sched.Spend{{Day: "2026-10-04", Service: 9, Kind: "llm.openai", Calls: 120, USD: 0.42}}); err != nil {
		t.Fatal(err)
	}

	// 03:00 on the 5th in India is still the 4th in UTC.
	m.ExpectQuery("FROM spend_daily").WithArgs("2026-10-04").WillReturnRows(
		sqlmock.NewRows([]string{"day", "service_id", "kind", "calls", "usd"}).AddRow("2026-10-04", 9, "llm.openai", 120, 0.42))

	spend, err := st.Spend(ctx, time.Date(2026, 10, 5, 3, 0, 0, 0, time.FixedZone("IST", 19800)))
	if err != nil || len(spend) != 1 || spend[0] != (sched.Spend{Day: "2026-10-04", Service: 9, Kind: "llm.openai", Calls: 120, USD: 0.42}) {
		t.Fatalf("spend = %+v, %v", spend, err)
	}

	// What was read is what the guard is restored from.
	g := sched.NewGuard()
	g.Load(spend, at)

	if total, _ := g.Today(at); total != 0.42 {
		t.Errorf("guard after a restart = %v", total)
	}

	m.ExpectQuery("FROM spend_daily").WillReturnError(errDB)

	if _, err := st.Spend(ctx, at); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM spend_daily").WillReturnRows(sqlmock.NewRows([]string{"day"}).AddRow("x"))

	if _, err := st.Spend(ctx, at); err == nil {
		t.Error("a row with the wrong shape must be an error")
	}
}

func TestSyncCatalogDisablesWhatLeftAndUpsertsTheRest(t *testing.T) {
	ctx := context.Background()
	b := writerBundle(t)
	acme := b.Catalog.Service("acme")

	st, m := mock(t)

	m.ExpectExec("^UPDATE monitors SET enabled = 0$").WillReturnResult(okResult())
	m.ExpectExec("^UPDATE services SET enabled = 0$").WillReturnResult(okResult())
	m.ExpectExec("INSERT INTO services .* enabled = 1").
		WithArgs(acme.ID, "acme", "Acme", string(acme.Category), acme.OfficialPage()).WillReturnResult(okResult())

	var args []driver.Value

	for _, mon := range acme.Monitors {
		tier := mon.Tier
		if mon.Mode != catalog.ModeInference {
			tier = mon.Mode
		}

		args = append(args, mon.ID, acme.ID, mon.Kind, mon.Target, tier, int(b.Interval(mon)/time.Second))
	}

	m.ExpectExec("INSERT INTO monitors .* enabled = 1").WithArgs(args...).WillReturnResult(okResult())

	if err := st.SyncCatalog(ctx, b); err != nil {
		t.Fatal(err)
	}

	// The interval written is the profile's: 30 s liveness, 60 s cheap model, 60 s status page.
	every := map[string]int{}
	for i := 0; i < len(args); i += 6 {
		every[args[i+4].(string)] = args[i+5].(int)
	}

	if every[catalog.ModeLiveness] != 30 || every["cheap"] != 60 || every[catalog.ModeOfficial] != 60 {
		t.Errorf("intervals written = %v", every)
	}

	// Each step's failure stops the sync and is reported.
	for step := range 4 {
		st, m = mock(t)

		for i, q := range []string{"UPDATE monitors", "UPDATE services", "INSERT INTO services", "INSERT INTO monitors"} {
			if i == step {
				m.ExpectExec(q).WillReturnError(errDB)
				break
			}

			m.ExpectExec(q).WillReturnResult(okResult())
		}

		if err := st.SyncCatalog(ctx, b); !errors.Is(err, errDB) {
			t.Errorf("step %d failing: err = %v", step, err)
		}
	}
}

// A cut through the middle of a character leaves bytes MySQL refuses, and the
// incident or vendor event would never be written (found on a real MySQL:
// Error 1406 for the summary). The cut has to end on a whole character.
func TestLongTextIsCutOnACharacterBoundary(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()
	acme := writerBundle(t).Catalog.Service("acme")

	// Byte 500 is the first half of a two-byte character.
	summary := strings.Repeat("a", 499) + strings.Repeat("é", 10)

	m.ExpectExec("INSERT INTO incidents").WithArgs(
		uint64(7), acme.ID, uint8(status.Major), atSQL, nil, nil, strings.Repeat("a", 499), sqlmock.AnyArg(),
	).WillReturnResult(okResult())

	if err := st.SaveIncident(ctx, &incident.Incident{ID: 7, ServiceID: acme.ID, Severity: status.Major, StartedAt: at, Summary: summary}); err != nil {
		t.Fatal(err)
	}

	// Byte 250 is the middle of a three-byte character.
	title := strings.Repeat("t", 248) + strings.Repeat("日", 10)

	m.ExpectExec("INSERT INTO official_events").
		WithArgs("acme", probe.OfficialMajor, strings.Repeat("t", 248), atSQL, nil).WillReturnResult(okResult())

	if err := st.SaveOfficialEvent(ctx, "acme", probe.OfficialMajor, title, at, time.Time{}); err != nil {
		t.Fatal(err)
	}

	// A cut that falls between characters keeps all of them.
	if got := cut(strings.Repeat("é", 300), 500); got != strings.Repeat("é", 250) {
		t.Errorf("cut on a boundary kept %d bytes", len(got))
	}

	if got := cut("short", 500); got != "short" {
		t.Errorf("a short text became %q", got)
	}
}

func TestSpendIsStoredRoundedUp(t *testing.T) {
	for in, want := range map[float64]float64{0: 0, 0.0000034: 0.000004, 0.000003: 0.000003, 0.00004: 0.00004, 1.25: 1.25} {
		if got := microUSD(in); got != want {
			t.Errorf("microUSD(%v) = %v, want %v", in, got, want)
		}

		if got := microUSD(microUSD(in)); got != want {
			t.Errorf("a second write of %v moves it to %v", in, got)
		}
	}
}
