package sched

import (
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// Metrics is the part of GoFr's metrics manager the scheduler uses.
type Metrics interface {
	IncrementCounter(ctx context.Context, name string, labels ...string)
	RecordHistogram(ctx context.Context, name string, value float64, labels ...string)
	SetGauge(name string, value float64, labels ...string)
}

// Metric names. They are registered in main.
const (
	MetricProbes      = "opensi_probes_total"
	MetricProbeErrors = "opensi_probe_errors_total"
	MetricDispatchLag = "opensi_dispatch_lag_seconds"
	MetricSpend       = "opensi_spend_today_usd"
	MetricSnapshotAge = "opensi_snapshot_age_seconds"
)

// Simulator generates results without touching the network. ok is false for
// a monitor it does not cover, which then runs for real.
type Simulator interface {
	Covers(m *catalog.Monitor) bool
	Probe(m *catalog.Monitor, at time.Time, region string) probe.Result
	Regions() []string
}

// Options wire a scheduler.
type Options struct {
	Config   *config.Holder
	Probers  map[string]probe.Prober
	Sim      Simulator // nil when not simulating
	Sink     func(probe.Result)
	Guard    *Guard
	Adaptive *Adaptive
	Workers  int
	Region   string
	Getenv   func(string) string
	Now      func() time.Time
	Metrics  Metrics
	// Logf writes a line the operator must act on: a key that is refused.
	// Infof writes one that is good news: the key is accepted again. Both
	// name the setting and never its value. Nil writes nothing.
	Logf, Infof func(format string, args ...any)
	// Sleep waits for d or until ctx is done. Tests replace it.
	Sleep func(ctx context.Context, d time.Duration)
	// Jitter returns a value in [-3s, +3s]. Tests replace it.
	Jitter func() time.Duration
}

// Scheduler dispatches checks. Dispatch is called by a GoFr cron job once a
// minute.
type Scheduler struct {
	o Options

	sem       chan struct{}
	heartbeat atomic.Int64
	wg        sync.WaitGroup

	mu      sync.Mutex
	lastRun map[uint32]time.Time
	// ranEvery is the interval each monitor had when it last ran.
	ranEvery map[uint32]time.Duration
	lastLen  int
	// refused holds, per monitor, the run of answers that were about our
	// key and not about the provider. See Backoff.
	refused map[uint32]*refusal
	// retry holds, per monitor that runs rarely on purpose, where it
	// stands on the retry ladder after a failed call. See sparse.go.
	retry map[uint32]*retry
	// kept is how the checks of the last hour kept their time (late.go).
	kept [lateSpan]tally
}

// JitterSpan is how far a check may move from its slot, either way.
const JitterSpan = 3 * time.Second

// New builds a scheduler.
func New(o Options) *Scheduler {
	if o.Workers <= 0 {
		o.Workers = 32
	}

	if o.Now == nil {
		o.Now = time.Now
	}

	if o.Getenv == nil {
		o.Getenv = func(string) string { return "" }
	}

	if o.Guard == nil {
		o.Guard = NewGuard()
	}

	if o.Adaptive == nil {
		o.Adaptive = NewAdaptive()
	}

	if o.Sleep == nil {
		o.Sleep = func(ctx context.Context, d time.Duration) {
			t := time.NewTimer(d)
			defer t.Stop()

			select {
			case <-t.C:
			case <-ctx.Done():
			}
		}
	}

	if o.Jitter == nil {
		o.Jitter = func() time.Duration {
			return time.Duration(rand.Int64N(int64(2*JitterSpan))) - JitterSpan
		}
	}

	return &Scheduler{o: o, sem: make(chan struct{}, o.Workers), lastRun: map[uint32]time.Time{}, ranEvery: map[uint32]time.Duration{}, refused: map[uint32]*refusal{}, retry: map[uint32]*retry{}}
}

// Heartbeat is the time of the last dispatch, or zero.
func (s *Scheduler) Heartbeat() time.Time {
	if v := s.heartbeat.Load(); v != 0 {
		return time.Unix(0, v).UTC()
	}

	return time.Time{}
}

// Guard returns the cost guard.
func (s *Scheduler) Guard() *Guard { return s.o.Guard }

// Adaptive returns the burst tracker.
func (s *Scheduler) Adaptive() *Adaptive { return s.o.Adaptive }

// LastDispatched is how many checks the last dispatch started.
func (s *Scheduler) LastDispatched() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.lastLen
}

// Wait blocks until every running check has finished. Used on shutdown and
// in tests.
func (s *Scheduler) Wait() { s.wg.Wait() }

// Slot is the second of the minute at which a monitor normally runs. It is
// derived from the monitor ID so that calls are spread evenly and never
// burst at the top of the minute.
func Slot(id uint32) time.Duration { return time.Duration(id%60) * time.Second }

// Interval is how often a monitor runs right now, after bursts and the cost
// guard. ok is false when it should not run at all.
func Interval(m *catalog.Monitor, b *config.Bundle, state GuardState, burst bool) (every time.Duration, ok bool) {
	every = b.Interval(m)

	if m.Mode != catalog.ModeInference {
		return every, true
	}

	if state == GuardLivenessOnly {
		return 0, false
	}

	if burst {
		if be := b.Cost.Adaptive.BurstEvery.D(); be > 0 && be < every {
			every = be
		}
	}

	if state == GuardThrottled {
		every *= 2
	}

	return every, true
}

// Whole is an interval as the schedule keeps it: one of a minute or more runs
// in whole minutes, rounded up.
func Whole(every time.Duration) time.Duration {
	if every <= time.Minute {
		return every
	}

	return (every + time.Minute - 1) / time.Minute * time.Minute
}

// Offsets returns where in the minute a monitor runs, or nil if it is not due.
// minute is the Unix minute being dispatched.
//
//   - An interval of a minute or more runs once, in its slot, in the minutes
//     where minute ≡ id (mod interval-in-minutes); the phase keeps monitors
//     with the same interval from all landing in the same minute.
//   - An interval under a minute runs several times in the minute.
//   - A monitor that has never run is due immediately, so that a fresh key
//     shows data within a minute.
func Offsets(id uint32, every time.Duration, minute int64, never bool) []time.Duration {
	if every <= 0 {
		return nil
	}

	slot := Slot(id)

	if every < time.Minute {
		var out []time.Duration

		for o := slot % every; o < time.Minute; o += every {
			out = append(out, o)
		}

		return out
	}

	k := int64(Whole(every) / time.Minute)
	if never || minute%k == int64(id)%k {
		return []time.Duration{slot}
	}

	return nil
}

func (s *Scheduler) simulated(m *catalog.Monitor) bool {
	return s.o.Sim != nil && s.o.Sim.Covers(m)
}

// CheapestModel is the model check with the lowest ceiling among those this
// instance would really call, whatever today's spend; nil where it calls none.
func (s *Scheduler) CheapestModel() *catalog.Monitor {
	b := s.o.Config.Get()

	var cheapest *catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		if m.Mode != catalog.ModeInference || m.Off() || s.simulated(m) || !m.Keyed(s.o.Getenv) {
			continue
		}

		if cheapest == nil || Ceiling(m, b.Cost) < Ceiling(cheapest, b.Cost) {
			cheapest = m
		}
	}

	return cheapest
}

type job struct {
	m      *catalog.Monitor
	offset time.Duration
	sim    bool
}

// Plan lists the checks to start for the minute beginning at now.
func (s *Scheduler) Plan(now time.Time) []job {
	b := s.o.Config.Get()
	state := s.o.Guard.State(b.Cost, now)
	minute := now.Unix() / 60

	s.mu.Lock()
	defer s.mu.Unlock()

	var jobs []job

	for _, m := range b.Catalog.Monitors {
		sim := s.simulated(m)

		// A missing key is not an error: the monitor is simply not run and
		// shows as "Not monitored".
		if !sim && !m.Keyed(s.o.Getenv) {
			continue
		}

		if !sim && s.o.Probers[m.Kind] == nil {
			continue
		}

		every, ok := s.effective(m, b, state, now)
		if !ok {
			continue
		}

		last, ran := s.lastRun[m.ID]

		offs := Offsets(m.ID, every, minute, !ran)

		// The phase alone would make a monitor whose minute was missed (a
		// skipped tick, a machine that slept) wait a whole interval more.
		// One that is overdue runs now, in its slot. An interval that has
		// just changed is not a missed run: the new phase comes within one
		// interval by itself.
		if was, known := s.ranEvery[m.ID]; len(offs) == 0 && ran && now.Sub(last) > every && (!known || was == every) {
			offs = []time.Duration{Slot(m.ID)}
		}

		// A check that runs rarely and failed is tried again on its ladder.
		if len(offs) == 0 && s.retryDue(m.ID, now) {
			offs = []time.Duration{Slot(m.ID)}
		}

		for _, off := range offs {
			jobs = append(jobs, job{m: m, offset: off, sim: sim})
		}

		if len(jobs) > 0 && jobs[len(jobs)-1].m == m {
			s.lastRun[m.ID] = now
			s.ranEvery[m.ID] = every
		}
	}

	s.lastLen = len(jobs)

	return jobs
}

// Dispatch records the heartbeat and starts this minute's checks. It returns
// at once; the checks run on their own goroutines, each waiting for its slot
// and then for a worker.
func (s *Scheduler) Dispatch(ctx context.Context) int {
	now := s.o.Now().UTC()
	s.heartbeat.Store(now.UnixNano())

	if s.o.Metrics != nil {
		// Lag is how far into the minute the cron actually fired.
		s.o.Metrics.RecordHistogram(ctx, MetricDispatchLag, now.Sub(now.Truncate(time.Minute)).Seconds())
	}

	jobs := s.Plan(now.Truncate(time.Minute))
	into := now.Sub(now.Truncate(time.Minute))

	for _, j := range jobs {
		wait := j.offset + s.o.Jitter() - into
		// A tick that came late made the check late too.
		due := now.Add(wait)

		if wait < 0 {
			wait = 0
		}

		s.wg.Add(1)

		go func(j job, wait time.Duration) {
			defer s.wg.Done()

			s.o.Sleep(ctx, wait)

			if ctx.Err() != nil {
				return
			}

			select {
			case s.sem <- struct{}{}:
			case <-ctx.Done():
				return
			}

			defer func() { <-s.sem }()

			s.started(due)
			s.run(ctx, j)
		}(j, wait)
	}

	return len(jobs)
}

func (s *Scheduler) run(ctx context.Context, j job) {
	b := s.o.Config.Get()

	if j.sim {
		at := s.o.Now().UTC()

		regions := []string{s.o.Region}
		if j.m.Mode == catalog.ModeInference && len(s.o.Sim.Regions()) > 0 {
			regions = s.o.Sim.Regions()
		}

		for _, region := range regions {
			r := s.o.Sim.Probe(j.m, at, region)
			r.Region = region
			s.emit(ctx, j.m, r, b, false)
		}

		return
	}

	p := s.o.Probers[j.m.Kind]
	if p == nil {
		return
	}

	// The plan looked at the budget once for the whole minute. Here each call
	// takes its own share before it starts, so that calls running side by
	// side cannot pass the budget together.
	if j.m.Mode == catalog.ModeInference {
		release, ok := s.o.Guard.Reserve(Ceiling(j.m, b.Cost), b.Cost, s.o.Now().UTC())
		if !ok {
			return
		}

		defer release()
	}

	r := p.Probe(ctx, j.m)
	r.MonitorID = j.m.ID
	r.Region = s.o.Region

	if r.At.IsZero() {
		r.At = s.o.Now().UTC()
	}

	s.emit(ctx, j.m, r, b, true)
}

func (s *Scheduler) emit(ctx context.Context, m *catalog.Monitor, r probe.Result, b *config.Bundle, real bool) {
	s.observe(m, r)

	if real {
		s.o.Guard.Record(m, r, b.Cost)
	}

	if s.o.Metrics != nil {
		s.o.Metrics.IncrementCounter(ctx, MetricProbes, "kind", m.Kind)

		if r.Class != probe.OK {
			s.o.Metrics.IncrementCounter(ctx, MetricProbeErrors, "kind", m.Kind, "class", r.Class.String())
		}
	}

	if s.o.Sink != nil {
		s.o.Sink(r)
	}
}

// MarkRun records that these monitors have run before, at t. A monitor that
// has never run is due immediately; after a restart that would probe every
// model again at once, and pay for it.
func (s *Scheduler) MarkRun(ids []uint32, t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, id := range ids {
		if _, ok := s.lastRun[id]; !ok {
			s.lastRun[id] = t
		}
	}
}
