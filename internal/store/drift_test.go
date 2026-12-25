package store

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/opensi-health/opensi-health/internal/probe"
)

func TestSaveEvalRunStoresTheRunAndItsPrompts(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()

	results := []EvalResult{
		{Prompt: "arith-add", Passed: true, Score: 100, Latency: 420 * time.Millisecond, AnswerHash: "aa"},
		{Prompt: "fmt-json", Passed: false, Score: 50, Latency: 610 * time.Millisecond, AnswerHash: "bb"},
		{Prompt: "logic-odd", Passed: false, Score: 0, AnswerHash: "cc"},
	}

	m.ExpectExec("INSERT INTO eval_runs").
		WithArgs(uint32(7), atSQL, "2026-10-04 12:01:00.000", 50.0, 3, 1).WillReturnResult(sqlmock.NewResult(91, 1))
	m.ExpectExec(regexp.QuoteMeta("INSERT INTO eval_results (run_id, prompt_id, passed, score, latency_ms, answer_hash) VALUES (?,?,?,?,?,?),(?,?,?,?,?,?),(?,?,?,?,?,?)")).
		WithArgs(
			int64(91), "arith-add", true, 100.0, int64(420), "aa",
			int64(91), "fmt-json", false, 50.0, int64(610), "bb",
			int64(91), "logic-odd", false, 0.0, int64(0), "cc",
		).WillReturnResult(sqlmock.NewResult(0, 3))

	if err := st.SaveEvalRun(ctx, 7, at, at.Add(time.Minute), 50, results); err != nil {
		t.Fatal(err)
	}

	// A run without prompt rows, and one that never finished: only the run.
	m.ExpectExec("INSERT INTO eval_runs").WithArgs(uint32(7), atSQL, nil, 0.0, 0, 0).WillReturnResult(sqlmock.NewResult(92, 1))

	if err := st.SaveEvalRun(ctx, 7, at, time.Time{}, 0, nil); err != nil {
		t.Fatal(err)
	}

	m.ExpectExec("INSERT INTO eval_runs").WillReturnError(errDB)

	if err := st.SaveEvalRun(ctx, 7, at, at, 50, results); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectExec("INSERT INTO eval_runs").WillReturnResult(sqlmock.NewErrorResult(errDB))

	if err := st.SaveEvalRun(ctx, 7, at, at, 50, results); !errors.Is(err, errDB) {
		t.Errorf("without a run ID the prompt rows cannot be written: err = %v", err)
	}

	m.ExpectExec("INSERT INTO eval_runs").WillReturnResult(sqlmock.NewResult(93, 1))
	m.ExpectExec("INSERT INTO eval_results").WillReturnError(errDB)

	if err := st.SaveEvalRun(ctx, 7, at, at, 50, results); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}
}

func TestLastEvalRuns(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()
	q := "SELECT monitor_id, MAX\\(started_at\\) FROM eval_runs GROUP BY monitor_id"

	m.ExpectQuery(q).WillReturnRows(sqlmock.NewRows([]string{"monitor_id", "at"}).
		AddRow(7, "2026-10-03 12:00:00").AddRow(8, "2026-09-27 12:00:00.000"))

	got, err := st.LastEvalRuns(ctx)
	if err != nil || len(got) != 2 || !got[7].Equal(at.Add(-24*time.Hour)) || !got[8].Equal(at.Add(-7*24*time.Hour)) {
		t.Fatalf("last runs = %v, %v", got, err)
	}

	m.ExpectQuery(q).WillReturnRows(sqlmock.NewRows([]string{"monitor_id", "at"}))

	if got, err := st.LastEvalRuns(ctx); err != nil || got == nil || len(got) != 0 {
		t.Errorf("no runs yet = %v, %v; want an empty map, so every model is due", got, err)
	}

	m.ExpectQuery(q).WillReturnError(errDB)

	if _, err := st.LastEvalRuns(ctx); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery(q).WillReturnRows(sqlmock.NewRows([]string{"monitor_id", "at"}).AddRow("seven", "x"))

	if _, err := st.LastEvalRuns(ctx); err == nil {
		t.Error("a row that does not scan must be an error")
	}
}

func TestDriftScoresCompareTheLatestRunWithTheFourteenDaysBeforeIt(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()
	cols := []string{"monitor_id", "started_at", "score"}

	day := func(n int) string { return at.Add(time.Duration(n) * 24 * time.Hour).Format("2006-01-02 15:04:05") }

	// 45 days are read; only finished runs.
	m.ExpectQuery("FROM eval_runs\\s+WHERE started_at >= . AND finished_at IS NOT NULL").WithArgs("2026-08-20 12:00:00.000").
		WillReturnRows(sqlmock.NewRows(cols).
			AddRow(7, day(-30), 60.0). // older than 14 days before the latest: in the trend, not in the average
			AddRow(7, day(-14), 80.0). // exactly 14 days before the latest: in
			AddRow(7, day(-7), 90.0).
			AddRow(7, day(0), 70.0).
			AddRow(8, day(-1), 96.7). // one run only: nothing to compare with
			AddRow(9, day(-40), 50.0).
			AddRow(9, day(-2), 75.0)) // the earlier run is too old to be its baseline

	got, err := st.DriftScores(ctx, at)
	if err != nil || len(got) != 3 {
		t.Fatalf("scores = %+v, %v", got, err)
	}

	if d := got[7]; d.Score != 70 || d.Avg14 != 85 || d.Delta != -15 || len(d.Trend) != 4 || d.Trend[0] != 60 || d.Trend[3] != 70 || !d.At.Equal(at) {
		t.Errorf("monitor 7 = %+v, want 70 against an average of 85 over the two runs of the last 14 days", d)
	}

	// With no earlier run the average is the score itself: no movement.
	if d := got[8]; d.Score != 96.7 || d.Avg14 != 96.7 || d.Delta != 0 || len(d.Trend) != 1 {
		t.Errorf("monitor 8 = %+v", d)
	}

	if d := got[9]; d.Score != 75 || d.Avg14 != 75 || d.Delta != 0 || len(d.Trend) != 2 {
		t.Errorf("monitor 9 = %+v", d)
	}

	m.ExpectQuery("FROM eval_runs").WillReturnRows(sqlmock.NewRows(cols))

	if got, err := st.DriftScores(ctx, at); err != nil || len(got) != 0 {
		t.Errorf("no runs = %+v, %v", got, err)
	}

	m.ExpectQuery("FROM eval_runs").WillReturnError(errDB)

	if _, err := st.DriftScores(ctx, at); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM eval_runs").WillReturnRows(sqlmock.NewRows(cols).AddRow(7, day(0), "high"))

	if _, err := st.DriftScores(ctx, at); err == nil {
		t.Error("a score that is not a number must be an error")
	}

	m.ExpectQuery("FROM eval_runs").WillReturnRows(sqlmock.NewRows(cols).AddRow(7, day(0), 1.0).RowError(0, errDB))

	if _, err := st.DriftScores(ctx, at); !errors.Is(err, errDB) {
		t.Errorf("a broken result set: err = %v", err)
	}
}

func TestRecentProbesReadsBackWhatInsertProbesWrote(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()
	cols := []string{"monitor_id", "at", "region", "class", "ttft_ms", "total_ms", "http"}

	m.ExpectQuery("FROM probes WHERE at >= . ORDER BY at").WithArgs("2026-10-03 12:00:00.000").
		WillReturnRows(sqlmock.NewRows(cols).
			AddRow(7, "2026-10-04 11:59:01.500", "bom", uint8(probe.OK), 320, 410, 200).
			AddRow(8, "2026-10-04 11:59:30.000", "fra", uint8(probe.Timeout), 0, 30000, 0))

	got, err := st.RecentProbes(ctx, at.Add(-24*time.Hour))
	if err != nil || len(got) != 2 {
		t.Fatalf("probes = %+v, %v", got, err)
	}

	want := probe.Result{MonitorID: 7, At: time.Date(2026, 10, 4, 11, 59, 1, 500e6, time.UTC), Region: "bom", Class: probe.OK,
		TTFT: 320 * time.Millisecond, Total: 410 * time.Millisecond, HTTP: 200}
	if got[0] != want {
		t.Errorf("first = %+v, want %+v", got[0], want)
	}

	// The row of a status page does not carry what the page said, and a
	// timeout has no first-token time.
	if r := got[1]; r.Class != probe.Timeout || r.TTFT != 0 || r.Total != 30*time.Second || r.Official != nil || r.TokensIn != 0 {
		t.Errorf("second = %+v", r)
	}

	m.ExpectQuery("FROM probes").WillReturnError(errDB)

	if _, err := st.RecentProbes(ctx, at); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM probes").WillReturnRows(sqlmock.NewRows(cols[:1]).AddRow(7))

	if _, err := st.RecentProbes(ctx, at); err == nil {
		t.Error("a row with the wrong shape must be an error")
	}
}

func TestSeededAdminCountsAndClearHistory(t *testing.T) {
	st, m := mock(t)
	ctx := context.Background()

	for n, want := range map[int]bool{0: false, 90: true} {
		m.ExpectQuery("SELECT COUNT\\(\\*\\) FROM rollups WHERE grain = '1d'").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(n))

		if got, err := st.Seeded(ctx); err != nil || got != want {
			t.Errorf("Seeded with %d daily rows = %v, %v", n, got, err)
		}
	}

	m.ExpectQuery("FROM rollups").WillReturnError(errDB)

	if got, err := st.Seeded(ctx); !errors.Is(err, errDB) || got {
		t.Errorf("Seeded on an error = %v, %v", got, err)
	}

	m.ExpectQuery("SELECT COUNT\\(\\*\\) FROM users").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(12))
	m.ExpectQuery("SELECT plan, COUNT\\(\\*\\) FROM teams WHERE owner_id IS NOT NULL GROUP BY plan").
		WillReturnRows(sqlmock.NewRows([]string{"plan", "n"}).AddRow("free", 9).AddRow("pro", 3))

	users, plans, err := st.AdminCounts(ctx)
	if err != nil || users != 12 || len(plans) != 2 || plans["free"] != 9 || plans["pro"] != 3 {
		t.Fatalf("counts = %d %v, %v", users, plans, err)
	}

	m.ExpectQuery("FROM users").WillReturnError(errDB)

	if _, _, err := st.AdminCounts(ctx); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM users").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	m.ExpectQuery("FROM teams").WillReturnError(errDB)

	if _, _, err := st.AdminCounts(ctx); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}

	m.ExpectQuery("FROM users").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	m.ExpectQuery("FROM teams").WillReturnRows(sqlmock.NewRows([]string{"plan", "n"}).AddRow("free", "many"))

	if _, _, err := st.AdminCounts(ctx); err == nil {
		t.Error("a count that is not a number must be an error")
	}

	// A second seed clears what the first wrote and nothing else: any other
	// statement would not match these, in this order.
	for _, table := range []string{"eval_results", "eval_runs", "incidents", "official_events", "crowd_reports", "rollups", "probes", "spend_daily", "unread"} {
		verb := "DELETE FROM "
		if table == "probes" || table == "rollups" || table == "crowd_reports" {
			verb = "TRUNCATE TABLE "
		}

		m.ExpectExec("^" + verb + table + "$").WillReturnResult(sqlmock.NewResult(0, 0))
	}

	if err := st.ClearHistory(ctx); err != nil {
		t.Fatal(err)
	}

	m.ExpectExec("DELETE FROM eval_results").WillReturnError(errDB)

	if err := st.ClearHistory(ctx); !errors.Is(err, errDB) {
		t.Errorf("err = %v", err)
	}
}
