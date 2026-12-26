//go:build integration

package store

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
)

func itoa(v uint32) string { return strconv.FormatUint(uint64(v), 10) }

// itPrime is what boot does with the raw rows it read back.
func itPrime(w *Writer, recent []probe.Result, now time.Time) { w.Prime(recent, now) }

// One flush of the batch writer on real tables: raw rows, minute rollups, an
// incident, a vendor event, crowd counts and spend, then the minute that was
// still in progress.
func TestITWriterFlush(t *testing.T) {
	s, db := itStore(t)
	b := writerBundle(t)
	page := officialMonitor(t, b)
	acme := b.Catalog.Service("acme")

	var model *catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		if m.Mode == catalog.ModeInference {
			model = m
		}
	}

	h := engine.NewHistory()
	crowd := engine.NewCrowd()
	guard := sched.NewGuard()
	w := &Writer{Store: s, History: h, Crowd: crowd, Guard: guard, Catalog: func() *catalog.Catalog { return b.Catalog }}

	prev, cur := at.Add(-time.Minute), at // the flush runs at 12:00:05

	w.Add(probe.Result{MonitorID: model.ID, At: prev.Add(5 * time.Second), Region: "bom", Class: probe.OK, TTFT: itMS(400), Total: itMS(600), HTTP: 200})
	w.Add(probe.Result{MonitorID: model.ID, At: prev.Add(5 * time.Second), Region: "fra", Class: probe.OK, TTFT: itMS(800), Total: itMS(900), HTTP: 200})
	w.Add(probe.Result{MonitorID: model.ID, At: prev.Add(35 * time.Second), Region: "bom", Class: probe.ServerError, Total: itMS(200), HTTP: 503})
	w.Add(probe.Result{MonitorID: model.ID, At: prev.Add(40 * time.Second), Region: "bom", Class: probe.RateLimited, Total: itMS(50), HTTP: 429}) // ours: stored, not counted
	w.Add(probe.Result{MonitorID: model.ID, At: cur.Add(2 * time.Second), Region: "bom", Class: probe.OK, TTFT: itMS(300), Total: itMS(500), HTTP: 200})
	w.Add(probe.Result{MonitorID: page.ID, At: prev.Add(10 * time.Second), Region: "bom", Class: probe.OK, Total: itMS(150), HTTP: 200,
		Official: &probe.OfficialState{State: probe.OfficialMajor, IncidentTitle: "API errors", IncidentStarted: prev.Add(-10 * time.Minute)}})

	w.AddIncident(incident.Event{Incident: incident.Incident{ID: 77, ServiceID: acme.ID, Severity: status.Major, StartedAt: prev, Summary: "Requests are failing"}})
	crowd.Add(acme.ID, 4, cur)
	guard.Record(model, probe.Result{MonitorID: model.ID, At: cur, Class: probe.OK, TokensIn: 1000, TokensOut: 1000}, b.Cost)

	if err := w.Flush(itCtx, cur.Add(5*time.Second)); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if last, pending, dropped, err := w.Status(); !last.Equal(cur.Add(5*time.Second)) || pending != 1 || dropped != 0 || err != nil {
		t.Fatalf("Status = %s, %d pending, %d dropped, %v", last, pending, dropped, err)
	}

	for q, want := range map[string]string{
		`SELECT COUNT(*) FROM probes`: "5",
		`SELECT CONCAT_WS('|', CAST(bucket AS CHAR), n, ok, ttft_p50_ms, ttft_p95_ms, total_p50_ms, total_p95_ms, total_p99_ms) FROM rollups WHERE grain = '1m' AND monitor_id = ` + itoa(model.ID): "2026-10-04 11:59:00.000|3|2|400|800|600|900|900",
		`SELECT CONCAT_WS('|', n, ok, COALESCE(ttft_p50_ms, 'NULL')) FROM rollups WHERE grain = '1m' AND monitor_id = ` + itoa(page.ID):                                                             "1|0|NULL",
		`SELECT COUNT(*) FROM rollups`: "2",
		`SELECT CONCAT_WS('|', id, severity, CAST(started_at AS CHAR), COALESCE(resolved_at, 'NULL'), summary) FROM incidents`: "77|" + itoa(uint32(status.Major)) + "|2026-10-04 11:59:00.000|NULL|Requests are failing",
		`SELECT CONCAT_WS('|', service, state, title, CAST(started AS CHAR), COALESCE(resolved, 'NULL')) FROM official_events`: "acme|major_outage|API errors|2026-10-04 11:49:00.000|NULL",
		`SELECT CONCAT_WS('|', service_id, CAST(bucket AS CHAR), n) FROM crowd_reports`:                                        itoa(acme.ID) + "|2026-10-04 12:00:00.000|4",
		`SELECT CONCAT_WS('|', DATE_FORMAT(day, '%Y-%m-%d'), service_id, calls) FROM spend_daily`:                              "2026-10-04|" + itoa(acme.ID) + "|1",
	} {
		if got := itText(t, db, q); got != want {
			t.Errorf("%s\n   got %s\n  want %s", q, got, want)
		}
	}

	if bs := h.Span(model.ID, engine.Grain1m, prev, cur); len(bs) != 1 || bs[0].N != 3 || bs[0].OK != 2 {
		t.Fatalf("memory holds %+v for the minute", bs)
	}

	// What MySQL holds is what a restart reads back.
	h2 := engine.NewHistory()
	if n, err := s.LoadHistory(itCtx, h2, cur); err != nil || n != 2 {
		t.Fatalf("LoadHistory = %d, %v", n, err)
	}

	if bs := h2.Span(model.ID, engine.Grain1m, prev, cur); len(bs) != 1 || bs[0] != h.Span(model.ID, engine.Grain1m, prev, cur)[0] {
		t.Fatalf("reloaded %+v, memory had %+v", bs, h.Span(model.ID, engine.Grain1m, prev, cur))
	}

	// The next minute: the page recovers, the incident ends, the buffered
	// result is written. Nothing of the first flush is written twice.
	w.Add(probe.Result{MonitorID: page.ID, At: cur.Add(10 * time.Second), Region: "bom", Class: probe.OK, Total: itMS(150), HTTP: 200,
		Official: &probe.OfficialState{State: probe.OfficialOperational}})
	w.AddIncident(incident.Event{Incident: incident.Incident{ID: 77, ServiceID: acme.ID, Severity: status.Major, StartedAt: prev, ResolvedAt: cur.Add(30 * time.Second), Summary: "Recovered"}})

	if err := w.Flush(itCtx, cur.Add(time.Minute+5*time.Second)); err != nil {
		t.Fatalf("second Flush: %v", err)
	}

	for q, want := range map[string]string{
		`SELECT COUNT(*) FROM probes`:                                                                       "7",
		`SELECT COUNT(*) FROM rollups`:                                                                      "4",
		`SELECT COUNT(*) FROM incidents`:                                                                    "1",
		`SELECT CONCAT_WS('|', CAST(resolved_at AS CHAR), summary) FROM incidents`:                          "2026-10-04 12:00:30.000|Recovered",
		`SELECT CAST(resolved AS CHAR) FROM official_events`:                                                "2026-10-04 12:00:10.000",
		`SELECT COUNT(*) FROM (SELECT 1 FROM probes GROUP BY monitor_id, at, region HAVING COUNT(*) > 1) d`: "0",
	} {
		if got := itText(t, db, q); got != want {
			t.Errorf("%s\n   got %s\n  want %s", q, got, want)
		}
	}

	if _, pending, _, _ := w.Status(); pending != 0 {
		t.Fatalf("%d results still pending", pending)
	}
}

// The raw rows could not be written; the next flush retries them. On real
// tables that must leave each row once and each result counted once.
func TestITWriterRetryAfterAFailedInsert(t *testing.T) {
	_, db := itStore(t)
	h := engine.NewHistory()

	lost := errors.New("connection lost")
	fail := true
	w := &Writer{History: h, Store: New(&failingDB{DB: db, fail: func(q string, _ int) error {
		if fail && strings.Contains(q, "INTO probes") {
			return lost
		}

		return nil
	}})}

	minute := at.Add(-time.Minute)
	for i := range 3 {
		w.Add(result(7, minute.Add(time.Duration(10*i)*time.Second), probe.OK, itMS(100)))
	}

	if err := w.Flush(itCtx, at); !errors.Is(err, lost) {
		t.Fatalf("Flush with the probes table away = %v", err)
	}

	// The rollup went through; the raw rows wait.
	if got := itText(t, db, `SELECT CONCAT(n, '|', ok) FROM rollups`); got != "3|3" || itCount(t, db, `SELECT COUNT(*) FROM probes`) != 0 {
		t.Fatalf("after the failed flush: rollup %s, %d probes", got, itCount(t, db, `SELECT COUNT(*) FROM probes`))
	}

	fail = false

	w.Add(result(7, minute.Add(50*time.Second), probe.Timeout, 30*time.Second)) // and a late one arrives

	if err := w.Flush(itCtx, at.Add(time.Minute)); err != nil {
		t.Fatalf("the retry: %v", err)
	}

	if got := itText(t, db, `SELECT CONCAT(n, '|', ok) FROM rollups`); got != "4|3" || itCount(t, db, `SELECT COUNT(*) FROM probes`) != 4 || itCount(t, db, `SELECT COUNT(*) FROM rollups`) != 1 {
		t.Fatalf("after the retry: rollup %s, %d probes, %d rollups", got, itCount(t, db, `SELECT COUNT(*) FROM probes`), itCount(t, db, `SELECT COUNT(*) FROM rollups`))
	}

	if bs := h.Span(7, engine.Grain1m, minute, at); len(bs) != 1 || bs[0].N != 4 || bs[0].OK != 3 {
		t.Fatalf("memory holds %+v", bs)
	}
}

// The process restarts while a result for a minute it has already written is
// still on its way: a probe worker in another region kept its batch while the
// main instance was down and posts it once it is back. The minute's rollup
// has to hold the results of both runs.
func TestITWriterLateResultAfterARestart(t *testing.T) {
	s, db := itStore(t)

	minute := at.Add(-time.Minute)

	first := &Writer{Store: s, History: engine.NewHistory()}
	for i := range 3 {
		first.Add(result(7, minute.Add(time.Duration(10*i)*time.Second), probe.OK, itMS(100)))
	}

	// The last flush of the first run, on SIGTERM: the minute in progress goes too.
	if err := first.Flush(itCtx, minute.Add(40*time.Second).Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT CONCAT(n, '|', ok) FROM rollups`); got != "3|3" {
		t.Fatalf("the first run wrote %s", got)
	}

	// The second run boots: history and the recent raw rows are read back.
	now := minute.Add(50 * time.Second)

	h := engine.NewHistory()
	if _, err := s.LoadHistory(itCtx, h, now); err != nil {
		t.Fatal(err)
	}

	recent, err := s.RecentProbes(itCtx, now.Add(-engine.RingSpan))
	if err != nil {
		t.Fatal(err)
	}

	second := &Writer{Store: s, History: h}
	itPrime(second, recent, now)

	late := result(7, minute.Add(25*time.Second), probe.ServerError, itMS(900))
	late.Region = "fra"
	second.Add(late)

	if err := second.Flush(itCtx, at.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM probes`); n != 4 {
		t.Fatalf("%d raw rows, want 4", n)
	}

	if got := itText(t, db, `SELECT CONCAT(n, '|', ok) FROM rollups`); got != "4|3" {
		t.Errorf("the minute's rollup is %s after the restart, want 4|3: the late result replaced the three the first run had counted", got)
	}

	if bs := h.Span(7, engine.Grain1m, minute, at); len(bs) != 1 || bs[0].N != 4 || bs[0].OK != 3 {
		t.Errorf("memory holds %+v for the minute, want n=4 ok=3", bs)
	}
}

// A probe worker that did not see the answer to its batch sends the batch
// again. The raw row is written once (INSERT IGNORE); the rollup has to count
// the result once too.
func TestITWriterCountsARedeliveredResultOnce(t *testing.T) {
	s, db := itStore(t)
	h := engine.NewHistory()
	w := &Writer{Store: s, History: h}

	minute := at.Add(-time.Minute)
	r := result(7, minute.Add(10*time.Second), probe.OK, itMS(100))
	r.Region = "fra"

	w.Add(r)
	w.Add(r) // twice in one flush

	if err := w.Flush(itCtx, at); err != nil {
		t.Fatal(err)
	}

	w.Add(r) // and once more after it was written

	if err := w.Flush(itCtx, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM probes`); n != 1 {
		t.Fatalf("%d raw rows for one result", n)
	}

	if got := itText(t, db, `SELECT CONCAT(n, '|', ok) FROM rollups`); got != "1|1" {
		t.Errorf("the rollup counts the result as %s, want 1|1 (the raw table holds one row)", got)
	}

	if bs := h.Span(7, engine.Grain1m, minute, at); len(bs) != 1 || bs[0].N != 1 {
		t.Errorf("memory holds %+v, want n=1", bs)
	}
}

// A page that shows a problem and names no incident is stored with no title:
// our description of its state would come back as one.
func TestITWriterStoresNoTitleForAPageThatGaveNone(t *testing.T) {
	s, db := itStore(t)
	b := writerBundle(t)
	page := officialMonitor(t, b)
	w := &Writer{Store: s, History: engine.NewHistory(), Catalog: func() *catalog.Catalog { return b.Catalog }}

	w.Add(probe.Result{MonitorID: page.ID, At: at, Region: "bom", Class: probe.OK,
		Official: &probe.OfficialState{State: probe.OfficialPartial, Description: probe.OwnPartial}})

	if err := w.Flush(itCtx, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT title FROM official_events`); got != "" {
		t.Errorf("stored %q as its title", got)
	}

	open, err := s.OpenOfficialEvents(itCtx)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %v, %v", open, err)
	}
}
