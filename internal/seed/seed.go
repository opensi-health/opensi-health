// Package seed fills an empty database with believable history so that every
// page looks complete with no API keys and no network.
//
// It does not invent rollups and incidents separately. It replays the
// simulator minute by minute through the real engine and the real incident
// state machine, and stores what they produce. The incidents on the pages
// therefore agree with the charts beside them, and the seed exercises the
// same code a live instance runs.
package seed

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/sim"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Options of a seed run.
type Options struct {
	Store  *store.Store
	Bundle *config.Bundle
	Region string
	Now    time.Time
	// Days of history to generate. Rollups cover all of it.
	Days int
	// ProbeDays of raw probe rows to store (they are large; the pages only
	// need rollups). Capped by Days.
	ProbeDays int
	Logf      func(format string, args ...any)
}

// Result summarises what was written.
type Result struct {
	Probes, Rollups, Incidents, CrowdRows, EvalRuns int
	Took                                            time.Duration
}

// Run generates and stores the history.
func Run(ctx context.Context, o Options) (Result, error) {
	var res Result

	began := time.Now()

	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}

	if o.Days <= 0 {
		o.Days = 30
	}

	if o.ProbeDays <= 0 || o.ProbeDays > o.Days {
		o.ProbeDays = min(2, o.Days)
	}

	b := o.Bundle
	end := o.Now.UTC().Truncate(time.Minute)
	start := end.Add(-time.Duration(o.Days) * 24 * time.Hour)
	probesFrom := end.Add(-time.Duration(o.ProbeDays) * 24 * time.Hour)

	if err := o.Store.SyncCatalog(ctx, b); err != nil {
		return res, fmt.Errorf("sync catalog: %w", err)
	}

	if _, err := o.Store.EnsurePartitions(ctx, probesFrom, end.Add(3*24*time.Hour)); err != nil {
		return res, fmt.Errorf("partitions: %w", err)
	}

	// Everything is simulated here, whatever keys are set: the seed never
	// makes a network call.
	gen := &sim.Sim{Catalog: func() *catalog.Catalog { return b.Catalog }, Getenv: func(string) string { return "" }}
	holder := config.Static(b)
	adaptive := sched.NewAdaptive()

	var events []incident.Event

	eng := engine.New(engine.Options{
		Config: holder, Region: o.Region, Simulated: func(*catalog.Monitor) bool { return true },
		OnTrigger:  func(svc uint32, name string, at time.Time) { adaptive.Trigger(svc, name, at, b.Cost.Adaptive) },
		OnIncident: func(ev incident.Event) { events = append(events, ev) },
	})

	var (
		pending []probe.Result
		ran     = map[uint32]bool{}
	)

	flush := func() error {
		rollups := store.MinuteRollups(pending)
		minutes := make([]engine.MonitorMinute, len(rollups))

		for i, r := range rollups {
			minutes[i] = engine.MonitorMinute{Monitor: r.Monitor, Bucket: r.Bucket}
		}

		eng.History().AddMinutes(minutes)

		var keep []probe.Result

		for _, r := range pending {
			if !r.At.Before(probesFrom) {
				keep = append(keep, r)
			}
		}

		pending = pending[:0]

		if len(keep) == 0 {
			return nil
		}

		res.Probes += len(keep)

		return o.Store.InsertProbes(ctx, keep)
	}

	for t := start; t.Before(end); t = t.Add(time.Minute) {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		minute := t.Unix() / 60

		for _, m := range b.Catalog.Monitors {
			burst := adaptive.Active(m.ServiceID, t, b.Cost.Adaptive)
			if !burst && m.Provider != "" {
				if p := b.Catalog.Service(m.Provider); p != nil {
					burst = adaptive.Active(p.ID, t, b.Cost.Adaptive)
				}
			}

			// As the scheduler does: a check that runs rarely on purpose is
			// never burst.
			if b.Sparse(m) {
				burst = false
			}

			every, ok := sched.Interval(m, b, sched.GuardNormal, burst)
			if !ok {
				continue
			}

			for _, off := range sched.Offsets(m.ID, every, minute, !ran[m.ID]) {
				r := gen.Probe(m, t.Add(off), o.Region)
				eng.Ingest(r)
				pending = append(pending, r)
				ran[m.ID] = true
			}
		}

		if minute%5 == 0 {
			for _, s := range b.Catalog.Services {
				if n := gen.Reports(s, t); n > 0 {
					eng.Crowd().Add(s.ID, n, t)
				}
			}
		}

		eng.Step(t.Add(59 * time.Second))

		if minute%60 == 0 {
			if err := flush(); err != nil {
				return res, fmt.Errorf("probes: %w", err)
			}

			// Latency is judged against the trailing 7 days, as in production.
			eng.SetBaselines(eng.History().Baselines(t))
		}
	}

	if err := flush(); err != nil {
		return res, fmt.Errorf("probes: %w", err)
	}

	// Rollups: what the in-memory history holds is exactly what a live
	// instance would have written over the same period.
	var rows []store.Rollup

	for _, grain := range []string{engine.Grain1m, engine.Grain1h, engine.Grain1d} {
		eng.History().Each(grain, func(id uint32, bk engine.Bucket) {
			rows = append(rows, store.Rollup{Monitor: id, Grain: grain, Bucket: bk})
		})
	}

	if err := o.Store.UpsertRollups(ctx, rows); err != nil {
		return res, fmt.Errorf("rollups: %w", err)
	}

	res.Rollups = len(rows)

	// Incidents: keep the last state of each.
	last := map[uint64]incident.Incident{}
	for _, ev := range events {
		last[ev.Incident.ID] = ev.Incident
	}

	for id := range last {
		inc := last[id]
		inc.Detail.Sample = true

		if err := o.Store.SaveIncident(ctx, &inc); err != nil {
			return res, fmt.Errorf("incidents: %w", err)
		}
	}

	res.Incidents = len(last)

	crowd := eng.Crowd().Drain(end)
	if err := o.Store.SaveCrowd(ctx, crowd); err != nil {
		return res, fmt.Errorf("crowd: %w", err)
	}

	res.CrowdRows = len(crowd)

	// Drift runs are daily; a month of them is what the leaderboard reads.
	driftFrom := start
	if from := end.Add(-30 * 24 * time.Hour); from.After(driftFrom) {
		driftFrom = from
	}

	n, err := drift(ctx, o, driftFrom, end)
	if err != nil {
		return res, fmt.Errorf("drift: %w", err)
	}

	res.EvalRuns = n
	res.Took = time.Since(began)

	return res, nil
}

// drift writes one evaluation run a day per model. Most models hold steady;
// a few slip in the last days, so the leaderboard has something to show.
func drift(ctx context.Context, o Options, start, end time.Time) (int, error) {
	n := 0

	for _, m := range o.Bundle.Catalog.Monitors {
		if m.Mode != catalog.ModeInference || m.Provider != "" {
			continue
		}

		r := rand.New(rand.NewPCG(uint64(m.ID), 0xD1F7))
		base := 80 + r.Float64()*13

		if m.Tier == catalog.TierFlagship {
			base += 3
		}

		// One model in five drifts: down more often than up.
		shift := 0.0
		if k := r.Float64(); k < 0.14 {
			shift = -(2.2 + r.Float64()*2.6)
		} else if k < 0.2 {
			shift = 1.2 + r.Float64()*1.4
		}

		for day := start.Truncate(24 * time.Hour).Add(24 * time.Hour); day.Before(end); day = day.Add(24 * time.Hour) {
			at := day.Add(3*time.Hour + time.Duration(m.ID%50)*time.Minute)
			if !at.Before(end) {
				break
			}

			score := base + (r.Float64()-0.5)*1.6
			if end.Sub(at) < 4*24*time.Hour {
				score += shift
			}

			score = min(100, max(0, score))

			if err := o.Store.SaveEvalRun(ctx, m.ID, at, at.Add(40*time.Second), score, nil); err != nil {
				return n, err
			}

			n++
		}
	}

	return n, nil
}
