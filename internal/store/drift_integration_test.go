//go:build integration

package store

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
)

func TestITEvalRunsAndDriftScores(t *testing.T) {
	s, db := itStore(t)

	// Empty tables.
	if got, err := s.LastEvalRuns(itCtx); err != nil || len(got) != 0 {
		t.Fatalf("LastEvalRuns on an empty table = %v, %v", got, err)
	}

	if got, err := s.DriftScores(itCtx, at); err != nil || len(got) != 0 {
		t.Fatalf("DriftScores on an empty table = %v, %v", got, err)
	}

	day := 24 * time.Hour
	run := func(monitor uint32, ago time.Duration, score float64, finished bool, results ...EvalResult) {
		t.Helper()

		start := at.Add(-ago)

		var end time.Time
		if finished {
			end = start.Add(90 * time.Second)
		}

		if err := s.SaveEvalRun(itCtx, monitor, start, end, score, results); err != nil {
			t.Fatalf("SaveEvalRun: %v", err)
		}
	}

	// Monitor 7: runs at 50 days (too old), 20 days (in the trend, outside the
	// 14 days before the latest run), 10 and 3 days, then the latest, then one
	// that never finished.
	run(7, 50*day, 10, true)
	run(7, 20*day, 60, true)
	run(7, 10*day, 80, true)
	run(7, 3*day, 90, true)
	run(7, time.Hour, 87.456, true,
		EvalResult{Prompt: "math-01", Passed: true, Score: 100, Latency: 1234 * time.Millisecond, AnswerHash: strings.Repeat("a", 64)},
		EvalResult{Prompt: "json-02", Passed: false, Score: 33.335, Latency: 70 * time.Second},
		EvalResult{Prompt: "code-03", Passed: true, Score: 99.999, Latency: 0, AnswerHash: "short"},
	)
	run(7, time.Minute, 5, false)

	// Monitor 8: one run only.
	run(8, 2*day, 100, true)

	if n := itCount(t, db, `SELECT COUNT(*) FROM eval_runs`); n != 7 {
		t.Fatalf("%d runs stored", n)
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', score, n_prompts, n_passed, CAST(started_at AS CHAR), CAST(finished_at AS CHAR)) FROM eval_runs WHERE n_prompts > 0`); got != "87.46|3|2|2026-10-04 11:00:00.000|2026-10-04 11:01:30.000" {
		t.Fatalf("the run with results is stored as %s", got)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(CONCAT_WS('|', prompt_id, passed, score, latency_ms, answer_hash) ORDER BY prompt_id SEPARATOR ' ') FROM eval_results`); got != "code-03|1|100.00|0|short json-02|0|33.34|70000| math-01|1|100.00|1234|"+strings.Repeat("a", 64) {
		t.Fatalf("the results are stored as %s", got)
	}

	// LastEvalRuns counts a run that has not finished: it was started.
	last, err := s.LastEvalRuns(itCtx)
	if err != nil || len(last) != 2 || !last[7].Equal(at.Add(-time.Minute)) || !last[8].Equal(at.Add(-2*day)) || last[7].Location() != time.UTC {
		t.Fatalf("LastEvalRuns = %v, %v", last, err)
	}

	scores, err := s.DriftScores(itCtx, at)
	if err != nil || len(scores) != 2 {
		t.Fatalf("DriftScores = %+v, %v", scores, err)
	}

	d := scores[7]
	if d.Score != 87.46 || !d.At.Equal(at.Add(-time.Hour)) || math.Abs(d.Avg14-85) > 1e-9 || math.Abs(d.Delta-2.46) > 1e-9 {
		t.Errorf("monitor 7 = %+v; want score 87.46, average 85 (the runs 10 and 3 days ago), delta 2.46", d)
	}

	if len(d.Trend) != 4 || d.Trend[0] != 60 || d.Trend[3] != 87.46 {
		t.Errorf("monitor 7 trend = %v; want the four finished runs of the last 45 days, oldest first", d.Trend)
	}

	// One run: the average is the score, the delta zero.
	if d := scores[8]; d.Score != 100 || d.Avg14 != 100 || d.Delta != 0 || len(d.Trend) != 1 {
		t.Errorf("monitor 8 = %+v", d)
	}

	// Deleting a run takes its results with it.
	if _, err := db.Exec(`DELETE FROM eval_runs WHERE n_prompts > 0`); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM eval_results`); n != 0 {
		t.Fatalf("%d results outlived their run", n)
	}
}

func TestITRecentProbesOrderAndBounds(t *testing.T) {
	s, _ := itStore(t)

	if got, err := s.RecentProbes(itCtx, at.Add(-time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("RecentProbes on an empty table = %v, %v", got, err)
	}

	in := []probe.Result{
		{MonitorID: 3, At: at.Add(2 * time.Second), Region: "fra", Class: probe.OK, Total: itMS(1)},
		{MonitorID: 1, At: at, Region: "bom", Class: probe.OK, TTFT: itMS(250), Total: itMS(400), HTTP: 200},
		{MonitorID: 2, At: at.Add(time.Second), Region: "bom", Class: probe.Timeout, Total: 30 * time.Second},
		{MonitorID: 4, At: at.Add(-time.Millisecond), Region: "bom", Class: probe.OK, Total: itMS(1)},
	}

	if err := s.InsertProbes(itCtx, in); err != nil {
		t.Fatal(err)
	}

	// since is inclusive; rows come oldest first.
	got, err := s.RecentProbes(itCtx, at)
	if err != nil || len(got) != 3 {
		t.Fatalf("RecentProbes = %+v, %v", got, err)
	}

	if got[0].MonitorID != 1 || got[1].MonitorID != 2 || got[2].MonitorID != 3 {
		t.Fatalf("order = %d, %d, %d", got[0].MonitorID, got[1].MonitorID, got[2].MonitorID)
	}

	if r := got[0]; r.TTFT != itMS(250) || r.Total != itMS(400) || r.HTTP != 200 || r.Region != "bom" || r.Class != probe.OK || r.Official != nil {
		t.Fatalf("the first row reads back as %+v", r)
	}

	if r := got[1]; r.Class != probe.Timeout || r.TTFT != 0 || r.Total != 30*time.Second {
		t.Fatalf("the timeout reads back as %+v", r)
	}
}

func TestITAdminCounts(t *testing.T) {
	s, _ := itStore(t)

	users, plans, err := s.AdminCounts(itCtx)
	if err != nil || users != 0 || plans == nil || len(plans) != 0 {
		t.Fatalf("AdminCounts on an empty table = %d, %v, %v", users, plans, err)
	}

	itTeam(t, s, "a@example.test", "")
	itTeam(t, s, "b@example.test", "")
	itTeam(t, s, "c@example.test", "pro")
	_, team := itTeam(t, s, "d@example.test", "enterprise")

	// A second team of one user is a team, not a user.
	owner, _, _ := s.UserByEmail(itCtx, "a@example.test")
	if _, err := s.CreateTeam(itCtx, "second", owner.ID, at); err != nil {
		t.Fatal(err)
	}

	users, plans, err = s.AdminCounts(itCtx)
	if err != nil || users != 4 || len(plans) != 3 || plans["free"] != 3 || plans["pro"] != 1 || plans["enterprise"] != 1 {
		t.Fatalf("AdminCounts = %d users, %v, %v", users, plans, err)
	}

	// A plan MySQL does not know is refused, not stored as an empty string.
	if err := s.SetTeamPlan(itCtx, team, "platinum"); err == nil {
		t.Fatal("SetTeamPlan accepted a plan that is not in the ENUM")
	}

	if tm, _, _ := s.TeamByID(itCtx, team); tm.Plan != "enterprise" {
		t.Fatalf("the refused plan changed the team to %q", tm.Plan)
	}
}

// ClearHistory empties what the seed command writes and nothing else.
func TestITClearHistory(t *testing.T) {
	s, db := itStore(t)
	b := itBundle(t)

	if err := s.SyncCatalog(itCtx, b); err != nil {
		t.Fatal(err)
	}

	if _, err := s.EnsurePartitions(itCtx, at, at.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	user, team := itTeam(t, s, "keep@example.test", "pro")

	if ok, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: team, UserID: user, ServiceID: 7, Kind: RuleStatus, MinSeverity: 2}, at); err != nil || !ok {
		t.Fatal(ok, err)
	}

	if err := s.InsertProbes(itCtx, []probe.Result{{MonitorID: 1, At: at, Region: "bom", Total: itMS(1)}}); err != nil {
		t.Fatal(err)
	}

	if err := s.UpsertRollups(itCtx, []Rollup{{Monitor: 1, Grain: engine.Grain1d, Bucket: engine.Bucket{At: at.Truncate(24 * time.Hour), N: 1, OK: 1}}}); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveEvalRun(itCtx, 1, at, at.Add(time.Minute), 90, []EvalResult{{Prompt: "p", Passed: true, Score: 90}}); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveOfficialEvent(itCtx, "acme", probe.OfficialMajor, "Outage", at, time.Time{}); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveCrowd(itCtx, []engine.CrowdRow{{Service: 1, Bucket: at, N: 1}}); err != nil {
		t.Fatal(err)
	}

	if err := s.SaveSpend(itCtx, []sched.Spend{{Day: "2026-10-04", Service: 1, Kind: "k", Calls: 1, USD: 1}}); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO incidents (id, service_id, severity, started_at, summary, affected) VALUES (1, 1, 3, ?, 's', '{}')`, T(at)); err != nil {
		t.Fatal(err)
	}

	if err := s.ClearHistory(itCtx); err != nil {
		t.Fatalf("ClearHistory: %v", err)
	}

	for _, table := range []string{"eval_results", "eval_runs", "incidents", "official_events", "crowd_reports", "rollups", "probes", "spend_daily"} {
		if n := itCount(t, db, "SELECT COUNT(*) FROM "+table); n != 0 {
			t.Errorf("%s still has %d rows", table, n)
		}
	}

	if ok, _ := s.Seeded(itCtx); ok {
		t.Error("Seeded is still true")
	}

	// Accounts, the catalog and the day partitions are untouched.
	for table, want := range map[string]int{"users": 1, "teams": 1, "team_members": 1, "alert_rules": 1, "services": len(b.Catalog.Services), "monitors": len(b.Catalog.Monitors)} {
		if n := itCount(t, db, "SELECT COUNT(*) FROM "+table); n != want {
			t.Errorf("%s has %d rows after ClearHistory, want %d", table, n, want)
		}
	}

	if got := itParts(t, s); got != "1004,1005" {
		t.Errorf("partitions after TRUNCATE: %s", got)
	}
}
