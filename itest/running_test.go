//go:build integration

package itest

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const extraService = `
- slug: itest-extra
  name: Itest Extra
  category: infra
  http:
    - { name: Website, url: "https://itest-extra.invalid/" }
`

// SIGHUP re-reads CONFIG_DIR. A valid change is applied and reaches the
// tables; an invalid one is refused and the running config is kept.
func TestSIGHUPReloadsAValidConfigAndKeepsTheRunningOneOnAnInvalidOne(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	dir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(dir, "catalog"), 0o755); err != nil {
		t.Fatal(err)
	}

	embedded, err := os.ReadFile("../configs/cost.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(embedded), "profile: lean") {
		t.Fatal("the embedded cost.yaml no longer starts on the lean profile; adjust this test")
	}

	cost := func(content string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(dir, "cost.yaml"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	p := h.start("reload", name, map[string]string{"CONFIG_DIR": dir})

	if !strings.Contains(p.log(), "profile lean") {
		t.Fatalf("the server did not boot on the lean profile:\n%s", tail(p.log(), 5))
	}

	// What a profile changes in MySQL: the interval of every monitor.
	intervals := func() string {
		var s string
		if err := db.QueryRow(`SELECT GROUP_CONCAT(DISTINCT every_s ORDER BY every_s) FROM monitors WHERE enabled = 1`).Scan(&s); err != nil {
			t.Fatal(err)
		}

		return s
	}

	services := func() int { return count(t, db, `SELECT COUNT(*) FROM services WHERE enabled = 1`) }

	lean, catalog := intervals(), services()

	hup := func(want ...string) {
		t.Helper()

		before := strings.Count(p.log(), "SIGHUP:")

		if err := p.cmd.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}

		eventually(t, 15*time.Second, "the answer to SIGHUP in the log", func() bool { return strings.Count(p.log(), "SIGHUP:") > before })

		lines := strings.Split(strings.TrimSpace(p.log()), "\n")

		var last string

		for _, l := range lines {
			if strings.Contains(l, "SIGHUP:") {
				last = l
			}
		}

		for _, w := range want {
			if !strings.Contains(last, w) {
				t.Fatalf("after SIGHUP the log says\n  %s\nwant it to contain %q", last, w)
			}
		}

		if !p.alive() {
			t.Fatal("the server died on SIGHUP")
		}
	}

	// 1. A valid change: the full profile.
	cost(strings.Replace(string(embedded), "profile: lean", "profile: full", 1))
	hup("config reloaded", "profile full")

	eventually(t, 10*time.Second, "the new intervals in the monitors table", func() bool { return intervals() != lean })

	full := intervals()
	if full == lean {
		t.Fatalf("intervals are still %s after the reload", full)
	}

	// 2. Invalid: a profile that does not exist.
	cost(strings.Replace(string(embedded), "profile: lean", "profile: nope", 1))
	hup("config reload refused, keeping the running config")

	// 3. Invalid: not YAML at all.
	cost("cost: [this is { not yaml\n")
	hup("config reload refused, keeping the running config")

	// 4. Invalid: a field that does not exist (a typo must not be ignored).
	cost(string(embedded) + "\nflagz: { drift: true }\n")
	hup("config reload refused, keeping the running config")

	time.Sleep(time.Second)

	if got := intervals(); got != full {
		t.Fatalf("after three refused reloads the intervals are %s; the running config had %s", got, full)
	}

	if code, _ := p.get("/api/v1/status"); code != 200 {
		t.Fatalf("/api/v1/status = %d after refused reloads", code)
	}

	// 5. Valid again, with a service added by a catalog file.
	cost(strings.Replace(string(embedded), "profile: lean", "profile: standard", 1))

	extra := filepath.Join(dir, "catalog", "zz-itest.yaml")
	if err := os.WriteFile(extra, []byte(extraService), 0o644); err != nil {
		t.Fatal(err)
	}

	hup("config reloaded", "profile standard")

	eventually(t, 10*time.Second, "the added service in the services table", func() bool { return services() == catalog+1 })
	eventually(t, 25*time.Second, "the added service in /api/v1/status", func() bool { _, ok := p.status()["itest-extra"]; return ok })

	standard := intervals()
	if standard == full {
		t.Fatalf("intervals are still %s after the reload to standard", standard)
	}

	// 6. Invalid catalog: a category that does not exist. The service added in step
	// 5 stays, because the running config stays.
	if err := os.WriteFile(extra, []byte(strings.Replace(extraService, "category: infra", "category: nonsense", 1)), 0o644); err != nil {
		t.Fatal(err)
	}

	hup("config reload refused, keeping the running config")

	time.Sleep(time.Second)

	if services() != catalog+1 || intervals() != standard {
		t.Fatalf("a refused catalog changed the tables: %d services, intervals %s", services(), intervals())
	}

	if _, ok := p.status()["itest-extra"]; !ok {
		t.Fatal("a refused catalog removed the service from the running config")
	}

	// 7. The file is removed: the service leaves the catalog and is kept,
	// disabled.
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}

	hup("config reloaded", "profile standard")

	eventually(t, 10*time.Second, "the removed service to be disabled", func() bool {
		return count(t, db, `SELECT COUNT(*) FROM services WHERE slug = 'itest-extra' AND enabled = 0`) == 1 && services() == catalog
	})

	// The same server, with text a person can type: a name with a four-byte
	// character goes through the form, the handler, the driver and the table.
	form := url.Values{"name": {"Acme 🚀 AI"}, "url": {"https://acme.invalid/"}}

	code, body := p.post("/suggest", map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": p.base}, []byte(form.Encode()))
	if code != 303 && code != 302 {
		t.Errorf("POST /suggest with an emoji in the name = %d, want a redirect\n%s", code, tail(string(body), 3))
	}

	var stored string
	_ = db.QueryRow(`SELECT name FROM issue_reports`).Scan(&stored)

	if stored != "Acme 🚀 AI" {
		t.Errorf("the suggestion is stored as %q", stored)
	}

	p.stop(syscall.SIGTERM, grace+5*time.Second)
	p.noRealCalls(db)
}

// The cron jobs as GoFr runs them, over three minutes of a running server.
func TestCronJobsOnARunningServer(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	// The server's first tick must come after this test knows its minute, so it
	// is not started when the minute may turn before it is ready.
	if left := time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)); left < 15*time.Second {
		time.Sleep(left + time.Second)
	}

	p := h.start("crons", name, nil)

	// The first tick after boot.
	t0 := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	if time.Until(t0) < 2*time.Second {
		t0 = t0.Add(time.Minute) // too close to tell whether this tick was the first
	}

	in := func(q string, minute time.Time) int {
		return count(t, db, q, sqlTime(minute), sqlTime(minute.Add(time.Minute)))
	}

	const probesIn = `SELECT COUNT(*) FROM probes WHERE at >= ? AND at < ?`
	const rollupsIn = `SELECT COUNT(*) FROM rollups WHERE grain = '1m' AND bucket >= ? AND bucket < ?`

	// Before the first tick nothing has been dispatched.
	sleepUntil(t0.Add(-time.Second))

	if n := count(t, db, `SELECT COUNT(*) FROM probes`); n != 0 {
		t.Errorf("%d probe rows before the first tick", n)
	}

	for i := range 3 {
		minute := t0.Add(time.Duration(i) * time.Minute)

		// dispatch: fired within the first seconds of this minute.
		sleepUntil(minute.Add(5 * time.Second))

		if got := int(p.metric("opensi_dispatch_lag_seconds_count")); got < i+1 {
			t.Errorf("minute %s: %d dispatches so far, want %d", minute.Format("15:04"), got, i+1)
		}

		if lag := p.metric("opensi_dispatch_lag_seconds_sum"); lag > float64(3*(i+1)) {
			t.Errorf("minute %s: the dispatch job fired %.1f s into its minutes in total", minute.Format("15:04"), lag)
		}

		// flush: this minute is still in memory, the one before it is written.
		if n := in(probesIn, minute); n != 0 {
			t.Errorf("minute %s: %d of its rows are in MySQL while it is still running", minute.Format("15:04"), n)
		}

		if i > 0 {
			prev := minute.Add(-time.Minute)

			if in(probesIn, prev) == 0 || in(rollupsIn, prev) == 0 {
				t.Errorf("minute %s was not flushed by %s: %d probes, %d rollups", prev.Format("15:04"), minute.Add(5*time.Second).Format("15:04:05"),
					in(probesIn, prev), in(rollupsIn, prev))
			}
		}
	}

	end := t0.Add(3 * time.Minute)
	sleepUntil(end.Add(5 * time.Second))

	monitors := count(t, db, `SELECT COUNT(*) FROM monitors WHERE enabled = 1`)
	t.Logf("%d monitors; probes per minute from %s: %d, %d, %d; minute rollups: %d, %d, %d", monitors, t0.Format("15:04"),
		in(probesIn, t0), in(probesIn, t0.Add(time.Minute)), in(probesIn, t0.Add(2*time.Minute)),
		in(rollupsIn, t0), in(rollupsIn, t0.Add(time.Minute)), in(rollupsIn, t0.Add(2*time.Minute)))

	// Every flushed minute: a rollup per monitor that ran, counting its rows.
	rollupsAgreeWithProbes(t, db, end)

	// The first dispatch runs every monitor (all are new); the later ones
	// what their interval makes due, plus the monitors of a service the
	// simulation has in trouble, which run every minute for a while (the
	// adaptive burst). Never everything again, and never less than is due
	// (give or take the checks stamped just across a minute's edge).
	if got := count(t, db, "SELECT COUNT(DISTINCT monitor_id) FROM probes WHERE at >= ? AND at < ?", sqlTime(t0), sqlTime(t0.Add(64*time.Second))); got != monitors {
		t.Errorf("the first dispatch ran %d of %d monitors", got, monitors)
	}

	const steadyIn = `SELECT COUNT(*) FROM probes p JOIN monitors m ON m.id = p.monitor_id WHERE m.` + steady + ` AND p.at >= ? AND p.at < ?`

	for i := 1; i <= 2; i++ {
		minute := t0.Add(time.Duration(i) * time.Minute)
		got, due := in(probesIn, minute), dueIn(t, db, minute, "TRUE")

		if got >= monitors*9/10 {
			t.Errorf("minute %s: %d checks ran for %d monitors: everything was probed again", minute.Format("15:04"), got, monitors)
		}

		if got < due-monitors/10 {
			t.Errorf("minute %s: %d checks ran, %d were due", minute.Format("15:04"), got, due)
		}

		// The monitors with a fixed interval: what is due, give or take the
		// few checks stamped just across the edge of a minute.
		if ran, want := in(steadyIn, minute), dueIn(t, db, minute, steady); ran > want+6 || ran < want-6 {
			t.Errorf("minute %s: %d fixed-interval checks ran, %d were due", minute.Format("15:04"), ran, want)
		}
	}

	// The hourly rollups job runs at minute 2 of the hour and the retention
	// job at 00:10 UTC. They are asserted when the clock brought them into
	// these three minutes; otherwise internal/store's
	// TestITHourlyRollupsAndRetentionAsTheCronJobsDoThem runs the same
	// functions on real tables.
	hourly, retention := false, false

	// The jobs read the in-memory history, which is empty until the first
	// flush, at t0 + 1 minute; that flush and a job in the same second race.
	for m := t0.Add(2 * time.Minute); m.Before(end); m = m.Add(time.Minute) {
		hourly = hourly || m.Minute() == 2
		retention = retention || (m.Hour() == 0 && m.Minute() == 10)
	}

	if hourly {
		if n := count(t, db, `SELECT COUNT(*) FROM rollups WHERE grain = '1h'`); n == 0 {
			t.Error("the rollups job ran at minute 2 and wrote no hourly row")
		}

		if n := count(t, db, `SELECT COUNT(*) FROM rollups WHERE grain = '1d'`); n == 0 {
			t.Error("the rollups job ran at minute 2 and wrote no daily row")
		}

		t.Log("the hourly rollups job fell inside the run and was asserted")
	} else {
		t.Logf("the hourly rollups job (minute 2) did not fall inside %s to %s; not reached by the clock", t0.Format("15:04"), end.Format("15:04"))
	}

	if retention {
		if n := count(t, db, `SELECT COUNT(*) FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'probes'`); n != 5 {
			t.Errorf("after the retention job probes has %d partitions, want 5", n)
		}

		t.Log("the retention job fell inside the run and was asserted")
	} else {
		t.Log("the retention job (00:10 UTC) did not fall inside the run; not reached by the clock")
	}

	p.stop(syscall.SIGTERM, grace+5*time.Second)
	p.noRealCalls(db)
}
