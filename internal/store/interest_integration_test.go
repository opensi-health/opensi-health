//go:build integration

package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
)

const interestRows = `SELECT COALESCE(GROUP_CONCAT(CONCAT_WS('|', DATE_FORMAT(day, '%Y-%m-%d'), service_id, opens, searches) ORDER BY day, service_id SEPARATOR ' '), '') FROM service_interest`

func interestRow(day time.Time, service, opens, searches uint32) engine.InterestRow {
	return engine.InterestRow{Day: day, Service: service, InterestCount: engine.InterestCount{Opens: opens, Searches: searches}}
}

// The table is a counter per day and service: its key is the pair, and it has
// no column that could hold who opened a page.
func TestITInterestTableHoldsOnlyCounts(t *testing.T) {
	_, db := itStore(t)

	got := itText(t, db, `SELECT GROUP_CONCAT(CONCAT_WS(' ', COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY) ORDER BY ORDINAL_POSITION SEPARATOR ', ')
		FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'service_interest'`)

	if want := "day date NO PRI, service_id int unsigned NO PRI, opens int unsigned NO , searches int unsigned NO "; got != want {
		t.Fatalf("service_interest is\n   %s\nwant\n   %s", got, want)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(COLUMN_NAME ORDER BY SEQ_IN_INDEX) FROM information_schema.STATISTICS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'service_interest' AND INDEX_NAME = 'PRIMARY'`); got != "day,service_id" {
		t.Fatalf("the primary key is (%s), want (day, service_id)", got)
	}
}

// A write is an addition: it adds to the row a day already has, whether this
// process wrote that row or another one did.
func TestITInterestUpsertAddsToTheDaysRow(t *testing.T) {
	s, db := itStore(t)
	day := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)

	// A row from before this process started.
	if _, err := db.Exec(`INSERT INTO service_interest (day, service_id, opens, searches) VALUES ('2026-10-07', 7, 100, 10)`); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveInterest(itCtx, []engine.InterestRow{interestRow(day, 7, 3, 1), interestRow(day, 8, 2, 0), interestRow(day.Add(-24*time.Hour), 7, 5, 0)}); err != nil {
		t.Fatal(err)
	}

	if got, want := itText(t, db, interestRows), "2026-10-06|7|5|0 2026-10-07|7|103|11 2026-10-07|8|2|0"; got != want {
		t.Fatalf("after one write the table holds\n   %s\nwant\n   %s", got, want)
	}

	if err := s.SaveInterest(itCtx, []engine.InterestRow{interestRow(day, 7, 1, 1)}); err != nil {
		t.Fatal(err)
	}

	if got, want := itText(t, db, interestRows), "2026-10-06|7|5|0 2026-10-07|7|104|12 2026-10-07|8|2|0"; got != want {
		t.Fatalf("after a second write the table holds\n   %s\nwant\n   %s", got, want)
	}

	// Nothing to write is no statement at all.
	if err := s.SaveInterest(itCtx, nil); err != nil {
		t.Fatalf("an empty write: %v", err)
	}
}

// Two flushes of the writer on the same day accumulate in one row, and a
// flush with nothing new changes nothing.
func TestITTwoFlushesOfADayAccumulate(t *testing.T) {
	s, db := itStore(t)
	now := time.Date(2026, 10, 7, 23, 58, 5, 0, time.UTC)
	interest := engine.NewInterest()
	w := &Writer{Store: s, Interest: interest}

	interest.Open(7, now)
	interest.Open(7, now)
	interest.Search(7, now)

	if err := w.Flush(itCtx, now); err != nil {
		t.Fatal(err)
	}

	if got, want := itText(t, db, interestRows), "2026-10-07|7|2|1"; got != want {
		t.Fatalf("after the first flush: %s, want %s", got, want)
	}

	interest.Open(7, now.Add(time.Minute))
	interest.Open(9, now.Add(time.Minute))

	for range 2 { // the second of these has nothing to write
		if err := w.Flush(itCtx, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}

	if got, want := itText(t, db, interestRows), "2026-10-07|7|3|1 2026-10-07|9|1|0"; got != want {
		t.Fatalf("after the second flush: %s, want %s", got, want)
	}

	// Past midnight the count goes to the new day's row.
	interest.Open(7, now.Add(3*time.Minute))

	if err := w.Flush(itCtx, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if got, want := itText(t, db, interestRows), "2026-10-07|7|3|1 2026-10-07|9|1|0 2026-10-08|7|1|0"; got != want {
		t.Fatalf("after midnight: %s, want %s", got, want)
	}
}

// A flush whose write fails keeps the counts and writes them with the next
// one, once.
func TestITAFailedInterestWriteIsWrittenByTheNextFlush(t *testing.T) {
	s, db := itStore(t)
	now := time.Date(2026, 10, 7, 12, 0, 5, 0, time.UTC)
	interest := engine.NewInterest()

	broken := &failingDB{DB: s.DB, fail: func(q string, _ int) error {
		if strings.Contains(q, "service_interest") {
			return errors.New("server has gone away")
		}

		return nil
	}}

	interest.Open(7, now)
	interest.Open(7, now)

	if err := (&Writer{Store: &Store{DB: broken}, Interest: interest}).Flush(itCtx, now); err == nil {
		t.Fatal("the failed write was not reported")
	}

	if got := itText(t, db, interestRows); got != "" {
		t.Fatalf("the failed write stored %s", got)
	}

	interest.Search(7, now)

	if err := (&Writer{Store: s, Interest: interest}).Flush(itCtx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if got, want := itText(t, db, interestRows), "2026-10-07|7|2|1"; got != want {
		t.Fatalf("after the retry: %s, want %s", got, want)
	}
}

// Counts survive a restart: boot reads the week back, in any time zone of the
// connection, and leaves out the days before it. What it read is not written
// again.
func TestITInterestSurvivesARestart(t *testing.T) {
	for _, zone := range []string{"UTC", "Asia/Kolkata", "America/Los_Angeles"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}

		db := itOpen(t, itCreate(t), loc)
		itMigrate(t, db)

		s := New(db)
		// Half past midnight UTC: the day differs between the three zones.
		now := time.Date(2026, 10, 7, 0, 30, 0, 0, time.UTC)
		day := 24 * time.Hour

		first := engine.NewInterest()
		w := &Writer{Store: s, Interest: first}

		first.Open(7, now)
		first.Search(7, now)
		first.Open(7, now.Add(-time.Hour)) // yesterday, UTC
		first.Open(8, now.Add(-6*day))     // the first day of the week
		first.Open(9, now.Add(-7*day))     // a day too old

		if err := w.Flush(itCtx, now); err != nil {
			t.Fatalf("%s: %v", zone, err)
		}

		if got, want := itText(t, db, interestRows), "2026-09-30|9|1|0 2026-10-01|8|1|0 2026-10-06|7|1|0 2026-10-07|7|1|1"; got != want {
			t.Fatalf("%s: the table holds\n   %s\nwant\n   %s", zone, got, want)
		}

		// The restart: a new counter, filled from the table.
		second := engine.NewInterest()
		if err := s.LoadInterest(itCtx, second, now); err != nil {
			t.Fatalf("%s: LoadInterest: %v", zone, err)
		}

		for svc, want := range map[uint32]engine.InterestCount{7: {Opens: 2, Searches: 1}, 8: {Opens: 1}, 9: {}} {
			if got := second.Week(svc, now); got != want {
				t.Errorf("%s: after the restart service %d has %+v, want %+v", zone, svc, got, want)
			}
		}

		// The old row was not read at all: it is not in a later week either.
		if got := second.Week(9, now.Add(-7*day)); got != (engine.InterestCount{}) {
			t.Errorf("%s: boot read a row from before the week: %+v", zone, got)
		}

		if rows := second.Drain(now); len(rows) != 0 {
			t.Errorf("%s: what boot read is written again: %+v", zone, rows)
		}
	}
}

// The retention job deletes the rows older than the days it was given, and
// keeps the day that is exactly that old.
func TestITInterestIsPrunedWithTheRawData(t *testing.T) {
	s, db := itStore(t)
	now := time.Date(2026, 10, 24, 0, 10, 0, 0, time.UTC)
	day := now.Truncate(24 * time.Hour)

	var rows []engine.InterestRow
	for d := 0; d <= 16; d++ {
		rows = append(rows, interestRow(day.Add(-time.Duration(d)*24*time.Hour), 7, 1, 0))
	}

	if err := s.SaveInterest(itCtx, rows); err != nil {
		t.Fatal(err)
	}

	if err := s.PruneInterest(itCtx, now, 14); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', COUNT(*), DATE_FORMAT(MIN(day), '%Y-%m-%d'), DATE_FORMAT(MAX(day), '%Y-%m-%d')) FROM service_interest`); got != "15|2026-10-10|2026-10-24" {
		t.Fatalf("after the prune: %s, want 15 rows from 2026-10-10 to 2026-10-24", got)
	}
}
