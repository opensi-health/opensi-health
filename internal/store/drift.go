package store

import (
	"context"
	"sort"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// EvalResult is one graded prompt of a drift run.
type EvalResult struct {
	Prompt     string
	Passed     bool
	Score      float64
	Latency    time.Duration
	AnswerHash string
}

// SaveEvalRun stores one drift run and its per-prompt results.
func (s *Store) SaveEvalRun(ctx context.Context, monitor uint32, started, finished time.Time, score float64, results []EvalResult) error {
	passed := 0

	for _, r := range results {
		if r.Passed {
			passed++
		}
	}

	res, err := s.DB.ExecContext(ctx, `
		INSERT INTO eval_runs (monitor_id, started_at, finished_at, score, n_prompts, n_passed) VALUES (?,?,?,?,?,?)`,
		monitor, T(started), NT(finished), score, len(results), passed)
	if err != nil {
		return err
	}

	if len(results) == 0 {
		return nil
	}

	id, err := res.LastInsertId()
	if err != nil {
		return err
	}

	args := make([]any, 0, len(results)*6)
	for _, r := range results {
		args = append(args, id, r.Prompt, r.Passed, r.Score, r.Latency.Milliseconds(), r.AnswerHash)
	}

	return s.bulk(ctx, `INSERT INTO eval_results (run_id, prompt_id, passed, score, latency_ms, answer_hash) VALUES`,
		`(?,?,?,?,?,?)`, ``, args, 6)
}

// LastEvalRun returns when a monitor was last evaluated, or the zero time.
func (s *Store) LastEvalRuns(ctx context.Context) (map[uint32]time.Time, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT monitor_id, MAX(started_at) FROM eval_runs GROUP BY monitor_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[uint32]time.Time{}

	for rows.Next() {
		var (
			id uint32
			at Time
		)

		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}

		out[id] = at.Time
	}

	return out, rows.Err()
}

// DriftScores turns the last 45 days of runs into one score per monitor: the
// latest run, the average of the 14 days before it, and the daily trend.
func (s *Store) DriftScores(ctx context.Context, now time.Time) (map[uint32]engine.DriftScore, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT monitor_id, started_at, score FROM eval_runs
		 WHERE started_at >= ? AND finished_at IS NOT NULL ORDER BY monitor_id, started_at`, T(now.Add(-45*24*time.Hour)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type run struct {
		at    time.Time
		score float64
	}

	by := map[uint32][]run{}

	for rows.Next() {
		var (
			id    uint32
			at    Time
			score float64
		)

		if err := rows.Scan(&id, &at, &score); err != nil {
			return nil, err
		}

		by[id] = append(by[id], run{at.Time, score})
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := map[uint32]engine.DriftScore{}

	for id, runs := range by {
		sort.Slice(runs, func(i, j int) bool { return runs[i].at.Before(runs[j].at) })

		last := runs[len(runs)-1]
		d := engine.DriftScore{Score: last.score, Avg14: last.score, At: last.at, First: runs[0].at}

		var (
			sum float64
			n   int
		)

		for _, r := range runs[:len(runs)-1] {
			if last.at.Sub(r.at) <= 14*24*time.Hour {
				sum += r.score
				n++
			}
		}

		if n > 0 {
			d.Avg14 = sum / float64(n)
		}

		d.Delta = d.Score - d.Avg14

		for _, r := range runs {
			d.Trend = append(d.Trend, r.score)
		}

		out[id] = d
	}

	return out, nil
}

// RecentProbes returns raw results since a time. It warms the engine's ring
// buffers after a restart, so the site does not start out blank.
func (s *Store) RecentProbes(ctx context.Context, since time.Time) ([]probe.Result, error) {
	var out []probe.Result

	err := s.EachProbe(ctx, since, func(r probe.Result) { out = append(out, r) })
	if err != nil {
		return nil, err
	}

	return out, nil
}

// EachProbe gives the raw results since a time one by one, oldest first. A
// day of them does not have to fit in memory at once.
func (s *Store) EachProbe(ctx context.Context, since time.Time, each func(probe.Result)) error {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT monitor_id, at, region, class, COALESCE(ttft_ms, 0), total_ms, http FROM probes WHERE at >= ? ORDER BY at`, T(since))
	if err != nil {
		return err
	}
	defer rows.Close()

	var region, last string

	for rows.Next() {
		var (
			r           probe.Result
			at          Time
			class       uint8
			ttft, total int64
		)

		if err := rows.Scan(&r.MonitorID, &at, &region, &class, &ttft, &total, &r.HTTP); err != nil {
			return err
		}

		// One string for all the rows of a region.
		if region != last {
			last = region
		}

		r.Region = last
		r.At, r.Class = at.Time, probe.ErrClass(class)
		r.TTFT, r.Total = time.Duration(ttft)*time.Millisecond, time.Duration(total)*time.Millisecond
		each(r)
	}

	return rows.Err()
}

// Seeded reports whether the database already holds history.
func (s *Store) Seeded(ctx context.Context) (bool, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM rollups WHERE grain = '1d'`).Scan(&n); err != nil {
		return false, err
	}

	return n > 0, nil
}

// AdminCounts returns the account numbers shown on /admin. It is the only
// query that reads across teams, and it returns counts only. An account that
// an agent opened counts once a person has taken it over.
func (s *Store) AdminCounts(ctx context.Context) (users int, byPlan map[string]int, err error) {
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE email NOT LIKE '%@`+AgentEmailDomain+`'`).Scan(&users); err != nil {
		return 0, nil, err
	}

	rows, err := s.DB.QueryContext(ctx, `SELECT plan, COUNT(*) FROM teams t WHERE owner_id IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = t.id AND a.claimed_at IS NULL) GROUP BY plan`)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()

	byPlan = map[string]int{}

	for rows.Next() {
		var (
			plan string
			n    int
		)

		if err := rows.Scan(&plan, &n); err != nil {
			return 0, nil, err
		}

		byPlan[plan] = n
	}

	return users, byPlan, rows.Err()
}

// ClearHistory empties everything the seed command writes. It is used by
// `opensi seed -force=true` so that a second seed does not sit on top of the
// first; it never touches accounts.
func (s *Store) ClearHistory(ctx context.Context) error {
	for _, t := range []string{"eval_results", "eval_runs", "incidents", "official_events", "crowd_reports", "rollups", "probes", "spend_daily", "unread"} {
		q := "DELETE FROM " + t
		if t == "probes" || t == "rollups" || t == "crowd_reports" {
			q = "TRUNCATE TABLE " + t
		}

		if _, err := s.DB.ExecContext(ctx, q); err != nil {
			return err
		}
	}

	return nil
}

// OpenOfficialEvents returns the vendor incidents that are still open, by
// service slug. Raw probe rows do not carry the vendor's state, so this is
// what lets a restart remember that a status page was reporting a problem.
func (s *Store) OpenOfficialEvents(ctx context.Context) (map[string]probe.OfficialState, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT service, state, title, started FROM official_events WHERE resolved IS NULL ORDER BY started`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]probe.OfficialState{}

	for rows.Next() {
		var (
			slug    string
			st      probe.OfficialState
			started Time
		)

		if err := rows.Scan(&slug, &st.State, &st.IncidentTitle, &started); err != nil {
			return nil, err
		}

		st.IncidentStarted, st.Description = started.Time, st.IncidentTitle
		out[slug] = st
	}

	return out, rows.Err()
}
