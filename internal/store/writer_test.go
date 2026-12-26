package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
)

const writerCost = `
cost: { profile: full, daily_budget_usd: 1 }
profiles: { full: { liveness: 30s, inference: 60s, flagship: 3m, drift: daily, official: 1m, http: 1m } }
adaptive: { enabled: true, burst_every: 60s, calm_after: 30m, triggers: [liveness_fail] }
prices: { default: { in: 1, out: 4 } }
flags: { drift: true, crowd: true, social_posting: false }
`

const writerCatalog = `
- slug: acme
  name: Acme
  category: llm-api
  official: { format: statuspage, url: "https://status.acme.test/api/v2/summary.json" }
  monitors:
    - { kind: llm.openai, base_url: "https://api.acme.test/v1", key_env: K, models: [{ id: small, tier: cheap, name: Small }] }
`

func writerBundle(t *testing.T) *config.Bundle {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(writerCost)}, "catalog/c.yaml": {Data: []byte(writerCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func officialMonitor(t *testing.T, b *config.Bundle) *catalog.Monitor {
	t.Helper()

	for _, m := range b.Catalog.Monitors {
		if m.Mode == catalog.ModeOfficial {
			return m
		}
	}

	t.Fatal("no official monitor in the test catalog")

	return nil
}

func result(monitor uint32, t time.Time, class probe.ErrClass, total time.Duration) probe.Result {
	return probe.Result{MonitorID: monitor, At: t, Region: "bom", Class: class, Total: total, HTTP: 200}
}

func minuteOf(t *testing.T, h *engine.History, monitor uint32, minute time.Time) engine.Bucket {
	t.Helper()

	bs := h.Span(monitor, engine.Grain1m, minute, minute.Add(time.Minute))
	if len(bs) != 1 {
		t.Fatalf("minute %s has %d buckets, want 1", minute.Format("15:04"), len(bs))
	}

	return bs[0]
}

// A probe is stamped with the time it started. One that starts late in a
// minute, or times out, finishes after that minute has been flushed.
func TestALateResultIsAddedToItsMinuteNotWrittenOverIt(t *testing.T) {
	h := engine.NewHistory()
	w := &Writer{History: h}
	ctx := context.Background()

	w.Add(result(7, at.Add(5*time.Second), probe.OK, time.Second))
	w.Add(result(7, at.Add(35*time.Second), probe.OK, time.Second))

	if err := w.Flush(ctx, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 2 || b.OK != 2 {
		t.Fatalf("after the first flush: n=%d ok=%d, want 2 and 2", b.N, b.OK)
	}

	// Started at :50, timed out at :20 of the next minute.
	w.Add(result(7, at.Add(50*time.Second), probe.Timeout, 30*time.Second))

	if err := w.Flush(ctx, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 3 || b.OK != 2 {
		t.Errorf("after the late result: n=%d ok=%d, want 3 and 2 (the two flushed earlier must still count)", b.N, b.OK)
	}

	// The hour is rebuilt from the minute, so it carries the same three.
	if hrs := h.Span(7, engine.Grain1h, at, at.Add(time.Hour)); len(hrs) != 1 || hrs[0].N != 3 || hrs[0].OK != 2 {
		t.Errorf("hour = %+v, want one bucket with n=3 ok=2", hrs)
	}
}

// A flush that could not write the raw rows is tried again; the retry must
// not count those results twice.
func TestARetriedFlushCountsEachResultOnce(t *testing.T) {
	st, m := mock(t)
	h := engine.NewHistory()
	w := &Writer{Store: st, History: h}
	ctx := context.Background()

	w.Add(result(7, at.Add(5*time.Second), probe.OK, time.Second))
	w.Add(result(7, at.Add(35*time.Second), probe.ServerError, time.Second))

	m.ExpectExec("INSERT IGNORE INTO probes").WillReturnError(errors.New("mysql is away"))
	m.ExpectExec("INSERT INTO rollups").WillReturnResult(sqlmock.NewResult(0, 1))

	if err := w.Flush(ctx, at.Add(time.Minute)); err == nil {
		t.Fatal("a failed insert must be reported")
	}

	if _, pending, _, err := w.Status(); pending != 2 || err == nil {
		t.Fatalf("pending = %d, err = %v: the two results must wait for the retry", pending, err)
	}

	m.ExpectExec("INSERT IGNORE INTO probes").WithArgs(
		uint32(7), "2026-10-04 12:00:05.000", "bom", uint8(probe.OK), nil, uint16(1000), uint16(200),
		uint32(7), "2026-10-04 12:00:35.000", "bom", uint8(probe.ServerError), nil, uint16(1000), uint16(200),
	).WillReturnResult(sqlmock.NewResult(0, 2))
	m.ExpectExec("INSERT INTO rollups").WithArgs(
		uint32(7), engine.Grain1m, atSQL, uint32(2), uint32(1), nil, nil, uint32(1000), uint32(1000), uint32(1000),
	).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := w.Flush(ctx, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 2 || b.OK != 1 {
		t.Errorf("after the retry: n=%d ok=%d, want 2 and 1", b.N, b.OK)
	}

	if last, pending, _, err := w.Status(); pending != 0 || err != nil || !last.Equal(at.Add(2*time.Minute)) {
		t.Errorf("status after the retry: last=%s pending=%d err=%v", last, pending, err)
	}
}

func TestFlushKeepsTheCurrentMinuteAndLeavesOutWhatIsOurs(t *testing.T) {
	h := engine.NewHistory()
	w := &Writer{History: h, Skip: func(r probe.Result) bool { return r.Class == probe.Network }}

	w.Add(result(7, at.Add(5*time.Second), probe.OK, time.Second))
	w.Add(result(7, at.Add(6*time.Second), probe.Network, time.Second))     // our own outage: skipped
	w.Add(result(7, at.Add(7*time.Second), probe.RateLimited, time.Second)) // our key: never counted
	w.Add(result(7, at.Add(61*time.Second), probe.OK, time.Second))         // the minute still running

	if err := w.Flush(context.Background(), at.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 1 || b.OK != 1 {
		t.Errorf("flushed minute: n=%d ok=%d, want 1 and 1", b.N, b.OK)
	}

	if bs := h.Span(7, engine.Grain1m, at.Add(time.Minute), at.Add(2*time.Minute)); len(bs) != 0 {
		t.Errorf("the running minute was rolled up early: %+v", bs)
	}

	if _, pending, _, _ := w.Status(); pending != 1 {
		t.Errorf("pending = %d, want the one result of the running minute", pending)
	}
}

func TestAddDropsTheOldestWhenTheDatabaseStaysAway(t *testing.T) {
	w := &Writer{}

	for i := range maxPending + 1 {
		w.Add(probe.Result{MonitorID: uint32(i)})
	}

	_, pending, dropped, _ := w.Status()
	if dropped != maxPending/10 || pending != maxPending-maxPending/10+1 {
		t.Fatalf("pending = %d, dropped = %d", pending, dropped)
	}

	if first := w.results[0].MonitorID; first != maxPending/10 {
		t.Errorf("oldest kept = %d, want %d: the oldest tenth goes first", first, maxPending/10)
	}
}

func TestFlushWritesIncidentsCrowdAndSpendAndRetriesAFailedIncident(t *testing.T) {
	st, m := mock(t)
	b := writerBundle(t)
	crowd, guard := engine.NewCrowd(), sched.NewGuard()
	w := &Writer{Store: st, Crowd: crowd, Guard: guard, Catalog: func() *catalog.Catalog { return b.Catalog }}
	ctx := context.Background()

	inc := incident.Incident{ID: 42, ServiceID: 9, Severity: status.Partial, StartedAt: at, Summary: "Elevated errors"}
	w.AddIncident(incident.Event{Incident: inc})

	crowd.Add(9, 3, at)
	guard.Record(b.Catalog.Monitors[0], probe.Result{At: at, TokensIn: 1_000_000}, b.Cost)

	m.ExpectExec("INSERT INTO incidents").WillReturnError(errors.New("deadlock"))
	m.ExpectExec("INSERT INTO crowd_reports").WithArgs(uint32(9), atSQL, uint32(3)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO spend_daily").
		WithArgs("2026-10-04", b.Catalog.Monitors[0].ServiceID, b.Catalog.Monitors[0].Kind, uint32(1), 1.0).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := w.Flush(ctx, at.Add(time.Minute)); err == nil {
		t.Fatal("the failed incident write must be reported")
	}

	// Nothing new for crowd or spend; the incident is written again.
	m.ExpectExec("INSERT INTO incidents").
		WithArgs(uint64(42), uint32(9), uint8(status.Partial), atSQL, nil, nil, "Elevated errors", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := w.Flush(ctx, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func TestOfficialEventsAreWrittenWhenAPageChangesItsMind(t *testing.T) {
	b := writerBundle(t)
	om := officialMonitor(t, b)
	started := at.Add(-10 * time.Minute)

	page := func(sec int, state, title string, since time.Time) probe.Result {
		return probe.Result{MonitorID: om.ID, At: at.Add(time.Duration(sec) * time.Second), Class: probe.OK, HTTP: 200,
			Official: &probe.OfficialState{State: state, Description: "headline", IncidentTitle: title, IncidentStarted: since}}
	}

	// A page with one entry for the incident, dated anew at each update.
	again := func(sec int, id string, since time.Time) probe.Result {
		r := page(sec, probe.OfficialPartial, "Elevated errors", since)
		r.Official.Notices = probe.PackNotices([]probe.Notice{{ID: id, Title: "Elevated errors", Started: since, Redated: true}})

		return r
	}

	tests := []struct {
		name   string
		feed   []probe.Result
		expect func(m sqlmock.Sqlmock)
	}{
		{
			name: "another entry of the page is another incident",
			feed: []probe.Result{again(0, "one", started), again(10, "two", started.Add(5*time.Minute))},
			expect: func(m sqlmock.Sqlmock) {
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialPartial, "Elevated errors", "2026-10-04 11:50:00.000", nil).
					WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:00.000", "acme", "2026-10-04 11:50:00.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialPartial, "Elevated errors", "2026-10-04 11:55:00.000", nil).
					WillReturnResult(sqlmock.NewResult(2, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:10.000", "acme", "2026-10-04 11:55:00.000").
					WillReturnResult(sqlmock.NewResult(0, 1))
			},
		},
		{
			name: "an entry the page dates anew is the same incident",
			feed: []probe.Result{again(0, "one", started), again(10, "one", started.Add(5*time.Minute)), again(20, "one", started.Add(8*time.Minute))},
			expect: func(m sqlmock.Sqlmock) {
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialPartial, "Elevated errors", "2026-10-04 11:50:00.000", nil).
					WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:00.000", "acme", "2026-10-04 11:50:00.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
			},
		},
		{
			name: "an incident is written once however often the page repeats it",
			feed: []probe.Result{page(0, probe.OfficialPartial, "API errors", started), page(10, probe.OfficialPartial, "API errors", started)},
			expect: func(m sqlmock.Sqlmock) {
				m.ExpectExec("INSERT INTO official_events").
					WithArgs("acme", probe.OfficialPartial, "API errors", "2026-10-04 11:50:00.000", nil).
					WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:00.000", "acme", "2026-10-04 11:50:00.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
			},
		},
		{
			name: "an escalation updates it and the recovery closes it",
			feed: []probe.Result{
				page(0, probe.OfficialPartial, "API errors", started), page(10, probe.OfficialMajor, "API errors", started),
				page(20, probe.OfficialOperational, "", time.Time{}),
			},
			expect: func(m sqlmock.Sqlmock) {
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialPartial, "API errors", sqlmock.AnyArg(), nil).
					WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:00.000", "acme", "2026-10-04 11:50:00.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialMajor, "API errors", sqlmock.AnyArg(), nil).
					WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:10.000", "acme", "2026-10-04 11:50:00.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
				m.ExpectExec("UPDATE official_events SET resolved").WithArgs("2026-10-04 12:00:20.000", "acme").
					WillReturnResult(sqlmock.NewResult(0, 1))
			},
		},
		{
			name: "a page that gives no start gets ours, and one that gives no title none",
			feed: []probe.Result{page(30, probe.OfficialDegraded, "", time.Time{})},
			expect: func(m sqlmock.Sqlmock) {
				m.ExpectExec("INSERT INTO official_events").
					WithArgs("acme", probe.OfficialDegraded, "", "2026-10-04 12:00:30.000", nil).
					WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:30.000", "acme", "2026-10-04 12:00:30.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
			},
		},
		{
			name: "a later incident with the same title and state is written",
			feed: []probe.Result{
				page(0, probe.OfficialPartial, "Elevated errors", started), page(10, probe.OfficialPartial, "Elevated errors", started.Add(5*time.Minute)),
			},
			expect: func(m sqlmock.Sqlmock) {
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialPartial, "Elevated errors", "2026-10-04 11:50:00.000", nil).
					WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:00.000", "acme", "2026-10-04 11:50:00.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialPartial, "Elevated errors", "2026-10-04 11:55:00.000", nil).
					WillReturnResult(sqlmock.NewResult(2, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:10.000", "acme", "2026-10-04 11:55:00.000").
					WillReturnResult(sqlmock.NewResult(0, 1))
			},
		},
		{
			// The first may be over while the second is not: only the one the
			// page names now stays open.
			name: "a page that moves on to a later incident closes the one before",
			feed: []probe.Result{
				page(0, probe.OfficialPartial, "API errors", started), page(10, probe.OfficialPartial, "Slow replies", started.Add(5*time.Minute)),
			},
			expect: func(m sqlmock.Sqlmock) {
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialPartial, "API errors", "2026-10-04 11:50:00.000", nil).
					WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:00.000", "acme", "2026-10-04 11:50:00.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
				m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialPartial, "Slow replies", "2026-10-04 11:55:00.000", nil).
					WillReturnResult(sqlmock.NewResult(2, 1))
				m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:00:10.000", "acme", "2026-10-04 11:55:00.000").
					WillReturnResult(sqlmock.NewResult(0, 0))
			},
		},
		{
			// The writer starts with no memory of what it wrote before the
			// restart. An incident that ended while we were down would stay
			// open in the table, and the next restart would put it back.
			name: "the first healthy reading after a restart closes what was left open",
			feed: []probe.Result{page(0, probe.OfficialOperational, "", time.Time{}), page(10, probe.OfficialOperational, "", time.Time{})},
			expect: func(m sqlmock.Sqlmock) {
				m.ExpectExec("UPDATE official_events SET resolved").WithArgs("2026-10-04 12:00:00.000", "acme").
					WillReturnResult(sqlmock.NewResult(0, 1))
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, m := mock(t)
			w := &Writer{Store: st, Catalog: func() *catalog.Catalog { return b.Catalog }}

			for _, r := range tc.feed {
				w.Add(r)
			}

			m.ExpectExec("INSERT IGNORE INTO probes").WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectExec("INSERT INTO rollups").WillReturnResult(sqlmock.NewResult(0, 1))
			tc.expect(m)

			if err := w.Flush(context.Background(), at.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The writer remembers the state it wrote so as to write only changes. If
// the write failed, it has to be tried again with the next reading.
func TestAFailedOfficialEventWriteIsTriedAgain(t *testing.T) {
	st, m := mock(t)
	b := writerBundle(t)
	om := officialMonitor(t, b)
	w := &Writer{Store: st, Catalog: func() *catalog.Catalog { return b.Catalog }}
	ctx := context.Background()

	bad := func(d time.Duration) probe.Result {
		return probe.Result{MonitorID: om.ID, At: at.Add(d), Class: probe.OK, HTTP: 200,
			Official: &probe.OfficialState{State: probe.OfficialMajor, IncidentTitle: "Down", IncidentStarted: at}}
	}

	w.Add(bad(0))
	m.ExpectExec("INSERT IGNORE INTO probes").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO rollups").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO official_events").WillReturnError(errors.New("lock wait timeout"))

	if err := w.Flush(ctx, at.Add(time.Minute)); err == nil {
		t.Fatal("the failed write must be reported")
	}

	w.Add(bad(time.Minute))
	m.ExpectExec("INSERT IGNORE INTO probes").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO rollups").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialMajor, "Down", atSQL, nil).
		WillReturnResult(sqlmock.NewResult(1, 1))
	m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WithArgs("2026-10-04 12:01:00.000", "acme", atSQL).
		WillReturnResult(sqlmock.NewResult(0, 0))

	if err := w.Flush(ctx, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

// The incident is written but the others could not be closed: both are tried
// again, or an incident that is over stays open.
func TestAFailedClosingOfOtherOfficialEventsIsTriedAgain(t *testing.T) {
	st, m := mock(t)
	b := writerBundle(t)
	om := officialMonitor(t, b)
	w := &Writer{Store: st, Catalog: func() *catalog.Catalog { return b.Catalog }}
	ctx := context.Background()

	bad := func(d time.Duration) probe.Result {
		return probe.Result{MonitorID: om.ID, At: at.Add(d), Class: probe.OK, HTTP: 200,
			Official: &probe.OfficialState{State: probe.OfficialMajor, IncidentTitle: "Down", IncidentStarted: at}}
	}

	const others = "UPDATE official_events SET resolved .* started <> "

	failed := errors.New("lock wait timeout")

	w.Add(bad(0))
	m.ExpectExec("INSERT IGNORE INTO probes").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO rollups").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialMajor, "Down", atSQL, nil).
		WillReturnResult(sqlmock.NewResult(1, 1))
	m.ExpectExec(others).WithArgs("2026-10-04 12:00:00.000", "acme", atSQL).WillReturnError(failed)

	if err := w.Flush(ctx, at.Add(time.Minute)); !errors.Is(err, failed) {
		t.Fatalf("Flush = %v, want the failed write", err)
	}

	w.Add(bad(time.Minute))
	m.ExpectExec("INSERT IGNORE INTO probes").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO rollups").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO official_events").WithArgs("acme", probe.OfficialMajor, "Down", atSQL, nil).
		WillReturnResult(sqlmock.NewResult(1, 1))
	m.ExpectExec(others).WithArgs("2026-10-04 12:01:00.000", "acme", atSQL).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := w.Flush(ctx, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

// A page that recovers before the failed closing is tried again still has the
// row that was written closed.
func TestARecoveryAfterAFailedClosingClosesTheIncident(t *testing.T) {
	st, m := mock(t)
	b := writerBundle(t)
	om := officialMonitor(t, b)
	w := &Writer{Store: st, Catalog: func() *catalog.Catalog { return b.Catalog }}

	read := func(d time.Duration, state string) probe.Result {
		return probe.Result{MonitorID: om.ID, At: at.Add(d), Class: probe.OK, HTTP: 200,
			Official: &probe.OfficialState{State: state, IncidentTitle: "Down", IncidentStarted: at}}
	}

	flush := func(r probe.Result, expect func()) error {
		w.Add(r)
		m.ExpectExec("INSERT IGNORE INTO probes").WillReturnResult(sqlmock.NewResult(0, 1))
		m.ExpectExec("INSERT INTO rollups").WillReturnResult(sqlmock.NewResult(0, 1))
		expect()

		return w.Flush(context.Background(), r.At.Add(time.Minute))
	}

	healthy := func(stamp string) func() {
		return func() {
			m.ExpectExec("UPDATE official_events SET resolved").WithArgs(stamp, "acme").WillReturnResult(sqlmock.NewResult(0, 1))
		}
	}

	if err := flush(read(0, probe.OfficialOperational), healthy("2026-10-04 12:00:00.000")); err != nil {
		t.Fatal(err)
	}

	failed := errors.New("lock wait timeout")
	err := flush(read(time.Minute, probe.OfficialMajor), func() {
		m.ExpectExec("INSERT INTO official_events").WillReturnResult(sqlmock.NewResult(1, 1))
		m.ExpectExec("UPDATE official_events SET resolved .* started <> ").WillReturnError(failed)
	})

	if !errors.Is(err, failed) {
		t.Fatalf("Flush = %v, want the failed write", err)
	}

	if err := flush(read(2*time.Minute, probe.OfficialOperational), healthy("2026-10-04 12:02:00.000")); err != nil {
		t.Fatal(err)
	}

	if err := m.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// The scheduler's workers, the ingest endpoint, the ten-second snapshot tick
// and the minute flush all touch the engine and the writer at once. Run with
// -race; the counts must also add up, with nothing lost and nothing doubled.
func TestTheLivePathUnderConcurrentWritersAndFlushes(t *testing.T) {
	b := writerBundle(t)
	h := engine.NewHistory()
	eng := engine.New(engine.Options{Config: config.Static(b), History: h, Region: "bom", Getenv: func(string) string { return "k" }})
	guard := sched.NewGuard()
	w := &Writer{History: h, Guard: guard, Skip: eng.Blind}

	var model *catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		if m.Mode == catalog.ModeInference {
			model = m
		}
	}

	const workers, each = 8, 300

	var wg sync.WaitGroup

	for g := range workers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for i := range each {
				// Spread over five minutes; every third call fails. Each writer is
				// a region: the same monitor, instant and region is one result.
				r := probe.Result{MonitorID: model.ID, At: at.Add(time.Duration(i) * time.Second), Region: "r" + string(rune('0'+g)), Class: probe.OK,
					HTTP: 200, TTFT: time.Duration(100+g) * time.Millisecond, Total: 200 * time.Millisecond, TokensIn: 12, TokensOut: 2}
				if i%3 == 0 {
					r.Class, r.HTTP, r.TTFT = probe.ServerError, 500, 0
				}

				eng.Ingest(r)
				w.Add(r)
				guard.Record(model, r, b.Cost)
			}
		}()
	}

	stop := make(chan struct{})

	var bg sync.WaitGroup

	for _, fn := range []func(now time.Time){
		func(now time.Time) { _ = w.Flush(context.Background(), now) },
		func(now time.Time) { eng.Step(now); eng.Build(now) },
		func(now time.Time) { guard.State(b.Cost, now); guard.Drain(); w.Status() },
	} {
		bg.Add(1)

		go func() {
			defer bg.Done()

			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					fn(at.Add(time.Duration(i%6) * time.Minute))
				}
			}
		}()
	}

	wg.Wait()
	close(stop)
	bg.Wait()

	// The last flush, after everything has arrived.
	if err := w.Flush(context.Background(), at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	var n, ok uint32

	for _, bk := range h.Span(model.ID, engine.Grain1m, at, at.Add(10*time.Minute)) {
		n += bk.N
		ok += bk.OK
	}

	if n != workers*each || ok != workers*each*2/3 {
		t.Errorf("history holds %d calls, %d ok; want %d and %d", n, ok, workers*each, workers*each*2/3)
	}

	if hrs := h.Span(model.ID, engine.Grain1h, at, at.Add(time.Hour)); len(hrs) != 1 || hrs[0].N != n || hrs[0].OK != ok {
		t.Errorf("hour = %+v, want the same %d and %d as its minutes", hrs, n, ok)
	}

	if _, pending, dropped, _ := w.Status(); pending != 0 || dropped != 0 {
		t.Errorf("pending %d, dropped %d after the last flush", pending, dropped)
	}

	if total, rows := guard.Today(at); len(rows) != 1 || rows[0].Calls != workers*each || total <= 0 {
		t.Errorf("guard counted %+v", rows)
	}

	if v := eng.Build(at.Add(5 * time.Minute)).Service("acme"); v.Status != status.Partial {
		t.Errorf("acme at 67%% success = %s, want partial outage", v.Status.Label())
	}
}

// slowDB holds the first statement until released.
type slowDB struct {
	DB
	entered, release chan struct{}
	first            atomic.Bool
}

func (s *slowDB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if s.first.CompareAndSwap(false, true) {
		close(s.entered)
		<-s.release
	}

	return s.DB.ExecContext(ctx, q, args...)
}

// The cron starts a flush every minute whether or not the last one has
// finished. With a slow database two would run at once, and the second would
// roll a minute up without the results the first is still writing.
func TestAFlushThatOverlapsASlowOneDoesNotRollAMinuteUpTwice(t *testing.T) {
	st, m := mock(t)
	m.MatchExpectationsInOrder(false)

	slow := &slowDB{DB: st.DB, entered: make(chan struct{}), release: make(chan struct{})}
	h := engine.NewHistory()
	w := &Writer{Store: &Store{DB: slow}, History: h}
	ctx := context.Background()

	for range 2 {
		m.ExpectExec("INSERT IGNORE INTO probes").WillReturnResult(sqlmock.NewResult(0, 1))
		m.ExpectExec("INSERT INTO rollups").WillReturnResult(sqlmock.NewResult(0, 1))
	}

	w.Add(result(7, at.Add(5*time.Second), probe.OK, time.Second))
	w.Add(result(7, at.Add(35*time.Second), probe.OK, time.Second))

	first := make(chan error)
	go func() { first <- w.Flush(ctx, at.Add(time.Minute)) }()

	<-slow.entered

	// A minute later the first flush is still waiting for MySQL.
	w.Add(result(7, at.Add(50*time.Second), probe.Timeout, 30*time.Second))

	if err := w.Flush(ctx, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	close(slow.release)

	if err := <-first; err != nil {
		t.Fatal(err)
	}

	if err := w.Flush(ctx, at.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 3 || b.OK != 2 {
		t.Errorf("minute: n=%d ok=%d, want all three results, two of them ok", b.N, b.OK)
	}

	if _, pending, _, _ := w.Status(); pending != 0 {
		t.Errorf("%d results left behind", pending)
	}
}

// A probe worker that did not see the answer to its batch posts it again. The
// raw row is written once (the primary key is monitor, time and region); the
// rollup must count the result once too, in one flush or across two.
func TestAResultDeliveredTwiceIsCountedOnce(t *testing.T) {
	h := engine.NewHistory()
	w := &Writer{History: h}
	ctx := context.Background()

	r := result(7, at.Add(5*time.Second), probe.OK, time.Second)
	other := r
	other.Region = "fra" // another region at the same instant is another result

	w.Add(r)
	w.Add(r)
	w.Add(other)

	if err := w.Flush(ctx, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 2 || b.OK != 2 {
		t.Fatalf("twice in one flush: n=%d ok=%d, want 2 and 2", b.N, b.OK)
	}

	w.Add(r)
	w.Add(result(7, at.Add(50*time.Second), probe.Timeout, 30*time.Second)) // a late result that is new

	if err := w.Flush(ctx, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 3 || b.OK != 2 {
		t.Errorf("again after the flush: n=%d ok=%d, want 3 and 2", b.N, b.OK)
	}
}

// After a restart the new writer knows nothing of what the last run counted.
// Primed with the raw rows boot reads back, a late result is added to its
// minute; without them it would replace the minute.
func TestAPrimedWriterAddsALateResultToWhatTheLastRunCounted(t *testing.T) {
	ctx := context.Background()
	now := at.Add(70 * time.Second)

	stored := []probe.Result{
		result(7, at.Add(5*time.Second), probe.OK, time.Second),
		result(7, at.Add(35*time.Second), probe.OK, time.Second),
		result(7, at.Add(-lateSpan-time.Minute), probe.OK, time.Second), // older than a late result can be
	}

	late := result(7, at.Add(20*time.Second), probe.ServerError, time.Second)
	late.Region = "fra"

	// Unprimed: this is what a restart used to do.
	h := engine.NewHistory()
	w := &Writer{History: h}
	w.Add(late)

	if err := w.Flush(ctx, now); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 1 {
		t.Fatalf("an unprimed writer counted n=%d", b.N)
	}

	h = engine.NewHistory()
	w = &Writer{History: h}
	w.Prime(stored, now)
	w.Add(late)
	w.Add(stored[0]) // the same row again is not a new result

	if err := w.Flush(ctx, now); err != nil {
		t.Fatal(err)
	}

	if b := minuteOf(t, h, 7, at); b.N != 3 || b.OK != 2 {
		t.Errorf("a primed writer counted n=%d ok=%d, want 3 and 2", b.N, b.OK)
	}

	// Priming alone writes nothing: only a minute a new result touches is
	// rolled up again.
	h = engine.NewHistory()
	w = &Writer{History: h}
	w.Prime(stored, now)

	if err := w.Flush(ctx, now); err != nil {
		t.Fatal(err)
	}

	if bs := h.Span(7, engine.Grain1m, at.Add(-time.Hour), now); len(bs) != 0 {
		t.Errorf("priming alone wrote %+v", bs)
	}

	w.mu.Lock()
	kept := len(w.flushed)
	w.mu.Unlock()

	if kept != 2 {
		t.Errorf("%d primed results kept, want the 2 inside the late span", kept)
	}
}

// The page counts go out with the minute's flush as additions to the day's
// row. A write that fails is owed: the next flush writes the same counts,
// with what was counted since, and a flush with nothing new writes nothing.
func TestFlushAddsThePageCountsAndRetriesAFailedWrite(t *testing.T) {
	st, m := mock(t)
	interest := engine.NewInterest()
	w := &Writer{Store: st, Interest: interest}
	ctx := context.Background()

	interest.Open(9, at)
	interest.Open(9, at)
	interest.Search(4, at)

	const add = "INSERT INTO service_interest \\(day, service_id, opens, searches\\) VALUES \\(\\?,\\?,\\?,\\?\\),\\(\\?,\\?,\\?,\\?\\) " +
		"AS new ON DUPLICATE KEY UPDATE opens = service_interest.opens \\+ new.opens, searches = service_interest.searches \\+ new.searches"

	m.ExpectExec(add).WithArgs("2026-10-04", uint32(4), uint32(0), uint32(1), "2026-10-04", uint32(9), uint32(2), uint32(0)).
		WillReturnError(errors.New("server has gone away"))

	if err := w.Flush(ctx, at.Add(time.Minute)); err == nil {
		t.Fatal("the failed write of the page counts must be reported")
	}

	interest.Open(9, at)

	m.ExpectExec(add).WithArgs("2026-10-04", uint32(4), uint32(0), uint32(1), "2026-10-04", uint32(9), uint32(3), uint32(0)).
		WillReturnResult(sqlmock.NewResult(0, 2))

	if err := w.Flush(ctx, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Nothing new: no statement.
	if err := w.Flush(ctx, at.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if got := interest.Week(9, at); got != (engine.InterestCount{Opens: 3}) {
		t.Errorf("memory counts %+v after a failed and a good write, want 3 opens", got)
	}
}

// Boot reads the week that ends today and nothing older, and the retention
// job deletes by day.
func TestInterestIsLoadedForAWeekAndPrunedByDay(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()

	m.ExpectQuery("SELECT DATE_FORMAT\\(day, '%Y-%m-%d'\\), service_id, opens, searches FROM service_interest WHERE day >= \\?").
		WithArgs("2026-09-28").
		WillReturnRows(sqlmock.NewRows([]string{"day", "service_id", "opens", "searches"}).
			AddRow("2026-09-28", 9, 4, 1).AddRow("2026-10-04", 9, 2, 0))

	interest := engine.NewInterest()
	if err := st.LoadInterest(ctx, interest, at); err != nil {
		t.Fatal(err)
	}

	if got := interest.Week(9, at); got != (engine.InterestCount{Opens: 6, Searches: 1}) {
		t.Errorf("loaded %+v, want 6 opens and 1 search", got)
	}

	if n := interest.Pending(); n != 0 {
		t.Errorf("%d loaded rows wait to be written again", n)
	}

	m.ExpectExec("DELETE FROM service_interest WHERE day < \\?").WithArgs("2026-09-20").WillReturnResult(sqlmock.NewResult(0, 3))

	if err := st.PruneInterest(ctx, at, 14); err != nil {
		t.Fatal(err)
	}
}

// The pages are given the figures the database is given. A status page is
// timed only when fetching it failed, and that is what tells the failure from
// a page that was read and reported a problem.
func TestFlushGivesThePagesTheFiguresItStores(t *testing.T) {
	st, m := mock(t)
	b := writerBundle(t)
	om := officialMonitor(t, b)
	h := engine.NewHistory()
	w := &Writer{Store: st, History: h, Catalog: func() *catalog.Catalog { return b.Catalog }}

	const measured = 7

	call := result(measured, at.Add(5*time.Second), probe.OK, time.Second)
	call.TTFT = 200 * time.Millisecond
	w.Add(call)
	w.Add(result(om.ID, at.Add(10*time.Second), probe.Network, 900*time.Millisecond))

	m.ExpectExec("INSERT IGNORE INTO probes").WillReturnResult(sqlmock.NewResult(0, 2))

	rows := [][]any{
		{uint32(measured), "1m", atSQL, uint32(1), uint32(1), uint32(200), uint32(200), uint32(1000), uint32(1000), uint32(1000)},
		{om.ID, "1m", atSQL, uint32(1), uint32(0), nil, nil, uint32(900), uint32(900), uint32(900)},
	}
	if om.ID < measured {
		rows[0], rows[1] = rows[1], rows[0]
	}

	var args []driver.Value

	for _, row := range rows {
		for _, v := range row {
			args = append(args, v)
		}
	}

	m.ExpectExec("INSERT INTO rollups").WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 2))

	if err := w.Flush(context.Background(), at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if got := minuteOf(t, h, measured, at); got.P95 != 200 || got.T95 != 1000 {
		t.Errorf("measured: %+v", got)
	}

	if got := minuteOf(t, h, om.ID, at); got.P95 != 0 || got.T95 != 900 {
		t.Errorf("status page: %+v", got)
	}
}
