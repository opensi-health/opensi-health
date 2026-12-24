//go:build integration

package itest

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/sched"
)

// grace is GoFr's default SHUTDOWN_GRACE_PERIOD (v1.62.0, shutdown.go).
const grace = 30 * time.Second

// ours are the classes left out of the rollups: rate_limited, auth_error and
// inconclusive (probe.ErrClass.Ours).
const ours = "(2, 4, 7)"

func perMonitor(t *testing.T, db *sql.DB) map[uint32]int {
	t.Helper()

	rows, err := db.Query(`SELECT monitor_id, COUNT(*) FROM probes GROUP BY monitor_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	out := map[uint32]int{}

	for rows.Next() {
		var (
			id uint32
			n  int
		)

		if err := rows.Scan(&id, &n); err != nil {
			t.Fatal(err)
		}

		out[id] = n
	}

	return out
}

// failedSince counts the failed checks (any class but probe.OK, 0) of each
// service from at on.
func failedSince(t *testing.T, db *sql.DB, at time.Time) map[string]int {
	t.Helper()

	rows, err := db.Query(`SELECT s.slug, COUNT(*) FROM probes p JOIN monitors m ON m.id = p.monitor_id JOIN services s ON s.id = m.service_id
		WHERE p.at >= ? AND p.class <> 0 GROUP BY s.slug`, sqlTime(at))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	out := map[string]int{}

	for rows.Next() {
		var (
			slug string
			n    int
		)

		if err := rows.Scan(&slug, &n); err != nil {
			t.Fatal(err)
		}

		out[slug] = n
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

// perService counts the stored probes of each service by slug, all of them or,
// with a non-zero before, those taken before it.
func perService(t *testing.T, db *sql.DB, before time.Time) map[string]int {
	t.Helper()

	q := `SELECT s.slug, COUNT(*) FROM probes p JOIN monitors m ON m.id = p.monitor_id JOIN services s ON s.id = m.service_id`
	args := []any{}

	if !before.IsZero() {
		q += ` WHERE p.at < ?`
		args = append(args, sqlTime(before))
	}

	rows, err := db.Query(q+` GROUP BY s.slug`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	out := map[string]int{}

	for rows.Next() {
		var (
			slug string
			n    int
		)

		if err := rows.Scan(&slug, &n); err != nil {
			t.Fatal(err)
		}

		out[slug] = n
	}

	return out
}

// steady are the monitors whose interval never changes while the server runs:
// status pages, plain HTTP checks and liveness checks. An inference monitor
// runs every minute while its service, or the gateway it goes through, is in
// trouble (the adaptive burst), and the simulation always has someone in
// trouble; for the steady ones "due" is exact. monitors.tier holds the mode
// for them (store.SyncCatalog).
const steady = `tier IN ('official', 'http', 'liveness')`

// dueIn counts the checks the scheduler plans for one minute for monitors
// that have run before (sched.Offsets with never=false), from the intervals
// the server wrote to the monitors table. where narrows the monitors.
func dueIn(t *testing.T, db *sql.DB, minute time.Time, where string) int {
	t.Helper()

	rows, err := db.Query(`SELECT id, every_s FROM monitors WHERE enabled = 1 AND ` + where)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	n := 0

	for rows.Next() {
		var (
			id    uint32
			every int
		)

		if err := rows.Scan(&id, &every); err != nil {
			t.Fatal(err)
		}

		n += len(sched.Offsets(id, time.Duration(every)*time.Second, minute.Unix()/60, false))
	}

	return n
}

// rollupsAgreeWithProbes checks that every minute rollup counts exactly the
// raw rows of its monitor and minute, and that no minute with raw rows is
// without a rollup. A minute counted twice, or written over by a later
// flush, shows here. seeded are buckets the test wrote itself, without raw
// rows (seedDay); every other bucket is checked.
func rollupsAgreeWithProbes(t *testing.T, db *sql.DB, before time.Time, seeded ...time.Time) {
	t.Helper()

	skip, skipped := "", []any{}
	for _, at := range seeded {
		skip += " AND bucket <> ?"
		skipped = append(skipped, sqlTime(at))
	}

	rows, err := db.Query(`
		SELECT monitor_id, bucket, n, raw FROM (
			SELECT r.monitor_id, CAST(r.bucket AS CHAR) AS bucket, r.n,
			       (SELECT COUNT(*) FROM probes p WHERE p.monitor_id = r.monitor_id AND p.at >= r.bucket
			           AND p.at < r.bucket + INTERVAL 1 MINUTE AND p.class NOT IN `+ours+`) AS raw
			  FROM rollups r WHERE r.grain = '1m' AND r.bucket < ?) x
		 WHERE n <> raw`+skip+` LIMIT 5`, append([]any{sqlTime(before)}, skipped...)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id     uint32
			bucket string
			n, raw int
		)

		if err := rows.Scan(&id, &bucket, &n, &raw); err != nil {
			t.Fatal(err)
		}

		t.Errorf("monitor %d, minute %s: the rollup counts %d results, the raw table holds %d", id, bucket, n, raw)
	}

	minutes := count(t, db, `SELECT COUNT(*) FROM (SELECT 1 FROM probes WHERE class NOT IN `+ours+` AND at < ?
		GROUP BY monitor_id, DATE_FORMAT(at, '%Y-%m-%d %H:%i')) m`, sqlTime(before))
	rolled := count(t, db, `SELECT COUNT(*) FROM rollups WHERE grain = '1m' AND bucket < ?`+skip, append([]any{sqlTime(before)}, skipped...)...)

	if minutes != rolled {
		t.Errorf("%d monitor-minutes have raw rows, %d have a rollup", minutes, rolled)
	}
}

// seedDay gives every monitor of a new database 120 good calls six hours ago,
// as minute rollups: an uptime figure takes engine.MinFigureCalls calls, more
// than a run of a few minutes makes. The monitors are written by a boot, so
// the server is started once and stopped before its first dispatch.
func seedDay(t *testing.T, h *harness, name string, db *sql.DB) time.Time {
	t.Helper()

	if s := time.Now().Second(); s > 40 {
		sleepUntil(time.Now().Truncate(time.Minute).Add(62 * time.Second))
	}

	h.start("seed", name, nil).stop(syscall.SIGTERM, grace+5*time.Second)

	if n := count(t, db, `SELECT COUNT(*) FROM probes`); n != 0 {
		t.Fatalf("the boot that writes the monitors also stored %d checks", n)
	}

	at := time.Now().UTC().Truncate(time.Minute).Add(-6 * time.Hour)

	if _, err := db.Exec(`INSERT INTO rollups (monitor_id, grain, bucket, n, ok) SELECT id, '1m', ?, 120, 120 FROM monitors`, sqlTime(at)); err != nil {
		t.Fatal(err)
	}

	return at
}

var readyLine = regexp.MustCompile(`opensi ready: (\d+) services, (\d+) monitors, profile (\w+), region (\w+), (\d+) rollups, (\d+) incidents, (\d+) recent probes`)

// Boot, run, stop on SIGTERM, start again: what was measured survives, the
// minute in progress included, and the restart does not probe everything
// again.
func TestBootStopRestart(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	seeded := seedDay(t, h, name, db)
	first := h.start("first", name, nil)

	monitors := count(t, db, `SELECT COUNT(*) FROM monitors WHERE enabled = 1`)
	if monitors < 20 {
		t.Fatalf("only %d monitors in the catalog", monitors)
	}

	// Boot made the day partitions: today and the three days after it.
	if n := count(t, db, `SELECT COUNT(*) FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'probes'`); n != 5 {
		t.Errorf("probes has %d partitions after boot, want 4 days and the catch-all", n)
	}

	// Nothing reaches MySQL before the first flush: one dispatch at the top of
	// the minute, one flush a minute later.
	eventually(t, 150*time.Second, "the first flush", func() bool { return count(t, db, `SELECT COUNT(*) FROM probes`) > 0 })

	var firstAt time.Time
	if err := db.QueryRow(`SELECT MIN(at) FROM probes`).Scan(&firstAt); err != nil {
		t.Fatal(err)
	}

	t0 := firstAt.Truncate(time.Minute)

	// The uptime figures are worked out once a minute, at the first snapshot
	// of the minute. When that snapshot is taken just before the flush, the
	// first figures appear a minute later.
	withUptime := func(m map[string]serviceStatus) int {
		n := 0

		for _, s := range m {
			if s.Uptime24h != nil {
				n++
			}
		}

		return n
	}

	// The figures change once a minute, and the public API allows 60 requests
	// a minute: asking four times a second gets a 429 before they appear.
	eventually(t, 100*time.Second, "uptime figures on /api/v1/status", func() bool {
		time.Sleep(time.Second)

		return withUptime(first.status()) >= 10
	})

	// Stop in the middle of a minute, so that a part of it is still buffered.
	now := time.Now().UTC()
	if s := now.Second(); s < 25 {
		sleepUntil(now.Truncate(time.Minute).Add(25 * time.Second))
	} else if s > 45 {
		sleepUntil(now.Truncate(time.Minute).Add(85 * time.Second))
	}

	before := first.status()
	final := time.Now().UTC().Truncate(time.Minute)
	ranBefore := int(first.metric("opensi_probes_total"))
	storedBefore := count(t, db, `SELECT COUNT(*) FROM probes`)
	finalBefore := count(t, db, `SELECT COUNT(*) FROM probes WHERE at >= ?`, sqlTime(final))

	if finalBefore != 0 {
		t.Fatalf("%d results of the minute in progress are in MySQL before the stop; they should still be buffered", finalBefore)
	}

	if ranBefore <= storedBefore {
		t.Fatalf("%d probes ran and %d are stored: nothing is buffered, the stop would prove nothing", ranBefore, storedBefore)
	}

	took := first.stop(syscall.SIGTERM, grace+5*time.Second)
	if took >= grace {
		t.Errorf("the process took %s to exit; the grace period is %s", took, grace)
	}

	if first.exitErr != nil {
		t.Errorf("the process exited with %v", first.exitErr)
	}

	if strings.Contains(first.log(), "last flush:") {
		t.Errorf("the last flush logged an error:\n%s", tail(first.log(), 10))
	}

	finalAfter := count(t, db, `SELECT COUNT(*) FROM probes WHERE at >= ?`, sqlTime(final))
	storedAfter := count(t, db, `SELECT COUNT(*) FROM probes`)

	t.Logf("first run: %d monitors, first dispatch at %s, %d probes ran, %d stored before SIGTERM, %d after; minute in progress %s: %d rows before, %d after; exit in %s",
		monitors, t0.Format("15:04"), ranBefore, storedBefore, storedAfter, final.Format("15:04"), finalBefore, finalAfter, took.Round(time.Millisecond))

	// The last-flush job wrote the minute in progress.
	if finalAfter == 0 {
		t.Errorf("no result of the minute in progress (%s) reached MySQL on SIGTERM", final.Format("15:04"))
	}

	// Every probe that had run when the signal was sent is in MySQL.
	if storedAfter < ranBefore {
		t.Errorf("%d probes had run before SIGTERM, %d are stored after the exit: %d lost", ranBefore, storedAfter, ranBefore-storedAfter)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM rollups WHERE grain = '1m' AND bucket = ?`, sqlTime(final)); n == 0 {
		t.Errorf("no rollup of the minute in progress was written on SIGTERM")
	}

	// The first dispatch of a fresh instance probes every monitor: each one is
	// new. This is the number the restart must stay below.
	if n := count(t, db, `SELECT COUNT(DISTINCT monitor_id) FROM probes WHERE at >= ? AND at < ?`, sqlTime(t0), sqlTime(t0.Add(64*time.Second))); n != monitors {
		t.Errorf("the first dispatch probed %d of %d monitors", n, monitors)
	}

	rollupsAgreeWithProbes(t, db, time.Now().UTC().Add(time.Hour), seeded)

	// What each service's figure is worked out from. The figure before the
	// stop was taken at the first snapshot of a minute, which can come before
	// that minute's flush: it covers at least the results older than a minute
	// before the stop. The figure after the restart covers all of them.
	shared := perService(t, db, final.Add(-time.Minute))
	all := perService(t, db, time.Time{})
	late := failedSince(t, db, final.Add(-time.Minute))

	counts := perMonitor(t, db)

	// --- the second run ------------------------------------------------------

	// Not across the top of a minute: the first dispatch of the second run
	// must be the one this test looks at.
	if now := time.Now(); now.Second() > 45 {
		sleepUntil(now.Truncate(time.Minute).Add(62 * time.Second))
	}

	second := h.start("second", name, nil)

	m := readyLine.FindStringSubmatch(second.log())
	if m == nil {
		t.Fatal("the second run did not log what it loaded")
	}

	rollups, _ := strconv.Atoi(m[5])
	recent, _ := strconv.Atoi(m[7])

	if rollups == 0 || recent != storedAfter {
		t.Errorf("the second run loaded %d rollups and %d recent probes; MySQL holds %d probes", rollups, recent, storedAfter)
	}

	// (i) The page a visitor sees is the one from before the stop.
	after := second.status()
	compared := 0

	for slug, b := range before {
		a, ok := after[slug]
		if !ok {
			t.Errorf("%s is gone after the restart", slug)

			continue
		}

		// The status before the stop did not cover the last results either:
		// where some of those failed, as when one of the sample outages is
		// starting, they may make it worse. Nothing else may change it.
		if a.Status != b.Status && (late[slug] == 0 || a.Status == "operational" || a.Status == "no-data") {
			t.Errorf("%s was %q before the restart and is %q after it, with %d failed checks in the last minute", slug, b.Status, a.Status, late[slug])
		}

		// A figure that was there must still be there. One that appears only
		// after the restart is not a loss: the results that were still in the
		// buffer at the stop were written by the last flush and read back.
		if b.Uptime24h != nil && a.Uptime24h == nil {
			t.Errorf("%s: uptime before the restart %v, after it %v", slug, fmtUptime(b.Uptime24h), fmtUptime(a.Uptime24h))

			continue
		}

		if b.Uptime24h == nil {
			continue
		}

		if b.Uptime24h != nil {
			compared++

			// The figure before the stop was up to a minute old, and the last
			// flush added the minute in progress. Results that only the figure
			// after the restart covers can move it by at most their share of
			// all the results: with a few dozen per service that is a few
			// points, with one or two (a monitor with a long interval) it is
			// anything. A history that was not read back shows no figure at all.
			tol := 0.06
			if n := all[slug]; n > 0 {
				tol = math.Max(tol, float64(n-shared[slug])/float64(n))
			}

			if *b.Uptime24h > 1.5 { // a percentage
				tol *= 100
			}

			if math.Abs(*a.Uptime24h-*b.Uptime24h) > tol {
				t.Errorf("%s: uptime %v before the restart, %v after it, more than the %.2f that %d of %d results not in both can explain",
					slug, *b.Uptime24h, *a.Uptime24h, tol, all[slug]-shared[slug], all[slug])
			}
		}
	}

	if compared < 10 {
		t.Errorf("only %d services had an uptime to compare", compared)
	}

	// (ii) The first dispatch after the restart runs what is due, not
	// everything. It is the first minute that starts after the second run
	// was ready.
	t1 := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	sleepUntil(t1.Add(2*time.Minute + 3*time.Second)) // the flush of t1+1 has run

	inT1 := count(t, db, `SELECT COUNT(*) FROM probes WHERE at >= ? AND at < ?`, sqlTime(t1), sqlTime(t1.Add(time.Minute)))
	steadyT1 := count(t, db, `SELECT COUNT(*) FROM probes p JOIN monitors m ON m.id = p.monitor_id WHERE m.`+steady+` AND p.at >= ? AND p.at < ?`,
		sqlTime(t1), sqlTime(t1.Add(time.Minute)))
	due, steadyDue := dueIn(t, db, t1, "TRUE"), dueIn(t, db, t1, steady)
	steadyAll := count(t, db, `SELECT COUNT(*) FROM monitors WHERE enabled = 1 AND `+steady)

	t.Logf("second run: %d rollups and %d recent probes loaded; first dispatch at %s ran %d checks (%d due) for %d monitors; of the %d with a fixed interval %d ran (%d due)",
		rollups, recent, t1.Format("15:04"), inT1, due, monitors, steadyAll, steadyT1, steadyDue)

	if steadyDue >= steadyAll || steadyAll < 20 {
		t.Fatalf("%d of %d fixed-interval monitors are due at %s: this minute cannot tell a normal dispatch from probing everything", steadyDue, steadyAll, t1.Format("15:04"))
	}

	if inT1 == 0 {
		t.Errorf("the second run did not dispatch at %s", t1.Format("15:04"))
	}

	// A check that starts in the last seconds of its minute is stamped in the
	// next one, so fewer than due is normal. More than due means monitors were
	// treated as new: it is the first dispatch, nothing can have spilled in
	// from the minute before.
	if steadyT1 > steadyDue {
		t.Errorf("the first dispatch after the restart ran %d of the %d fixed-interval monitors; %d were due: monitors were treated as new", steadyT1, steadyAll, steadyDue)
	}

	if inT1 >= monitors*9/10 {
		t.Errorf("the first dispatch after the restart ran %d checks for %d monitors: everything was probed again", inT1, monitors)
	}

	// (iii) Nothing was lost or doubled around the restart.
	second.stop(syscall.SIGTERM, grace+5*time.Second)

	now2 := perMonitor(t, db)
	for id, n := range counts {
		if now2[id] < n {
			t.Errorf("monitor %d had %d rows before the restart and has %d after it", id, n, now2[id])
		}
	}

	if n := count(t, db, `SELECT COUNT(*) FROM (SELECT 1 FROM probes GROUP BY monitor_id, at, region HAVING COUNT(*) > 1) d`); n != 0 {
		t.Errorf("%d probe rows are duplicated", n)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM (SELECT 1 FROM rollups GROUP BY monitor_id, grain, bucket HAVING COUNT(*) > 1) d`); n != 0 {
		t.Errorf("%d rollup rows are duplicated", n)
	}

	rollupsAgreeWithProbes(t, db, time.Now().UTC().Add(time.Hour), seeded)

	first.noRealCalls(db)
	second.noRealCalls(db)
}

func fmtUptime(v *float64) string {
	if v == nil {
		return "none"
	}

	return fmt.Sprint(*v)
}

// signedBatch builds an ingest request the way sched.Remote does.
func signedBatch(t *testing.T, secret string, at time.Time, results ...sched.Wire) (map[string]string, []byte) {
	t.Helper()

	body, err := json.Marshal(sched.Batch{Results: results})
	if err != nil {
		t.Fatal(err)
	}

	ts := at.Unix()

	return map[string]string{
		"Content-Type":        "application/json",
		sched.HeaderTimestamp: strconv.FormatInt(ts, 10),
		sched.HeaderSignature: sched.Sign(secret, ts, body),
	}, body
}

type ingestAnswer struct {
	Data struct {
		Accepted int `json:"accepted"`
		Dropped  int `json:"dropped"`
	} `json:"data"`
}

// A process stopped inside its first minute loses what it has buffered: the
// last-flush job only starts waiting for the signal at the first cron tick.
// This is a known gap (docs/DECISIONS.md, "The flush on shutdown ... starts waiting
// at the first cron tick"); the test pins the behaviour as it is today.
//
// The scheduler itself dispatches nothing before the first tick either, so
// what can be lost in that window is what arrives through /internal/ingest
// from probe instances in other regions.
func TestStopWithinTheFirstMinuteLosesTheBuffer(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	key := secret()

	// Start early enough in a minute to be ready, ingest and stop before its end.
	if now := time.Now(); now.Second() > 35 {
		sleepUntil(now.Truncate(time.Minute).Add(61 * time.Second))
	}

	started := time.Now()
	p := h.start("young", name, map[string]string{"INGEST_SECRET": key})

	var monitor uint32
	if err := db.QueryRow(`SELECT id FROM monitors WHERE enabled = 1 ORDER BY id LIMIT 1`).Scan(&monitor); err != nil {
		t.Fatal(err)
	}

	send := func(p *proc, region string) {
		t.Helper()

		now := time.Now().UTC()
		header, body := signedBatch(t, key, now,
			sched.Wire{MonitorID: monitor, At: now.Add(-2 * time.Second), Region: region, Class: 0, TTFTms: 300, Totalms: 500, HTTP: 200},
			sched.Wire{MonitorID: monitor, At: now.Add(-time.Second), Region: region, Class: 3, Totalms: 900, HTTP: 503},
		)

		code, raw := p.post("/internal/ingest", header, body)

		var ans ingestAnswer
		_ = json.Unmarshal(raw, &ans)

		if code != 200 || ans.Data.Accepted != 2 || ans.Data.Dropped != 0 {
			t.Fatalf("ingest = %d %s", code, raw)
		}
	}

	send(p, "aaa")

	if time.Now().Truncate(time.Minute) != started.Truncate(time.Minute) {
		t.Skip("the minute turned before the process could be stopped; the first cron tick has run")
	}

	took := p.stop(syscall.SIGTERM, grace+5*time.Second)

	lost := count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'aaa'`) == 0
	t.Logf("stopped %s after the start, inside the first minute; exit in %s; the 2 accepted results are in MySQL: %v",
		time.Since(started).Round(time.Second), took.Round(time.Millisecond), !lost)

	if !lost {
		t.Fatalf("the two results accepted in the first minute reached MySQL. The gap documented in docs/DECISIONS.md is closed: " +
			"change this test to require it, and remove the line from docs/DECISIONS.md")
	}

	// The same thing after the first tick is not lost: that is the difference
	// the last-flush job makes.
	p = h.start("older", name, map[string]string{"INGEST_SECRET": key})

	sleepUntil(time.Now().Truncate(time.Minute).Add(63 * time.Second)) // the first tick has parked the job
	send(p, "bbb")
	p.stop(syscall.SIGTERM, grace+5*time.Second)

	if n := count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'bbb'`); n != 2 {
		t.Errorf("after the first tick, %d of the 2 accepted results reached MySQL on SIGTERM", n)
	}

	p.noRealCalls(db)
}
