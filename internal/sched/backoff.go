package sched

import (
	"math"
	"sort"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// A monitor whose key is refused cannot tell us anything: every answer is a
// 401, a 402 or a 429 about our own account. Calling it at the full rate
// spends requests for no evidence, and a burst makes it worse. So such a
// monitor is never burst, and after BackoffAfter refusals in a row its
// interval doubles with each further one, up to BackoffMax. The first answer
// that is not a refusal puts the normal interval back at once.
const (
	// BackoffAfter is how many refusals in a row start the back-off.
	BackoffAfter = 3
	// BackoffMax is the longest a refused monitor waits between calls.
	BackoffMax = time.Hour
)

// Backoff is the interval of a monitor that has been refused streak times in
// a row: every until BackoffAfter, then doubled per refusal up to BackoffMax.
// An interval that is already longer than BackoffMax is kept.
func Backoff(every time.Duration, streak int) time.Duration {
	if streak < BackoffAfter || every <= 0 || every >= BackoffMax {
		return every
	}

	for i := BackoffAfter; i <= streak && every < BackoffMax; i++ {
		every *= 2
	}

	if every > BackoffMax {
		every = BackoffMax
	}

	return every
}

// refusal is a run of answers that were about us, not about the provider.
type refusal struct {
	n     int
	since time.Time
	last  time.Time
	http  uint16
	class probe.ErrClass
}

// observe keeps the refusal streak of a monitor. A refusal extends it; a
// result that never reached the provider (a timeout, a connection error)
// leaves it alone, because it says nothing about the key; any other answer
// ends it. s.mu must not be held.
func (s *Scheduler) observe(m *catalog.Monitor, r probe.Result) {
	if !m.NeedsKey() {
		return
	}

	b := s.o.Config.Get()

	s.mu.Lock()
	defer s.mu.Unlock()

	s.ladder(m, r, b)

	switch {
	case r.Class.Ours():
		f := s.refused[m.ID]
		if f == nil {
			f = &refusal{since: r.At}
			s.refused[m.ID] = f

			// Once per run of refusals: the public pages show nothing for
			// a refused key, so this line is how an operator learns of it.
			if s.o.Logf != nil {
				s.o.Logf("key %s is refused: HTTP %d (%v) on the %s check of %s; its checks say nothing until it is accepted",
					m.KeyEnv, r.HTTP, r.Class, m.Mode, m.Service)
			}
		}

		f.n++
		f.last, f.http, f.class = r.At, r.HTTP, r.Class
	case r.Class == probe.Timeout || r.Class == probe.Network:
	default:
		if s.refused[m.ID] != nil && s.o.Infof != nil {
			s.o.Infof("key %s is accepted again on the %s check of %s", m.KeyEnv, m.Mode, m.Service)
		}

		delete(s.refused, m.ID)
	}
}

// effective is the interval a monitor runs at right now: the configured one
// after the burst, the cost guard and the refusal back-off. s.mu held.
func (s *Scheduler) effective(m *catalog.Monitor, b *config.Bundle, state GuardState, now time.Time) (time.Duration, bool) {
	// A check the operator switched off never runs.
	if m.Off() {
		return 0, false
	}

	streak := 0
	if f := s.refused[m.ID]; f != nil {
		streak = f.n
	}

	// A monitor that is being refused is not looked at more closely: a
	// faster call would only be refused faster.
	burst := streak == 0 && s.o.Adaptive.Active(m.ServiceID, now, b.Cost.Adaptive)
	if streak == 0 && !burst && m.Provider != "" {
		if p := b.Catalog.Service(m.Provider); p != nil {
			burst = s.o.Adaptive.Active(p.ID, now, b.Cost.Adaptive)
		}
	}

	// A check that runs rarely on purpose is never burst: see sparse.go.
	if sparse(m, b) {
		burst = false
	}

	paid := m.Mode == catalog.ModeInference && !s.simulated(m)

	// A model whose call is dearer than one call may be is never called.
	if paid && !Affordable(m, b.Cost) {
		return 0, false
	}

	// A closer look is paid from what the regular calls of the day leave. An
	// outage of some hours would otherwise use up the budget, and the calls
	// would stop when they are needed most.
	if burst && paid && !s.o.Guard.spare(Ceiling(m, b.Cost), s.toCome(b, now), b.Cost, now) {
		burst = false
	}

	every, ok := Interval(m, b, state, burst)
	if !ok {
		return 0, false
	}

	// A model whose call could pass the budget is not called. A simulated
	// call costs nothing.
	if paid && !s.o.Guard.Fits(Ceiling(m, b.Cost), b.Cost, now) {
		return 0, false
	}

	return Backoff(every, streak), true
}

// toCome is the most that the regular model calls between now and midnight UTC
// can cost, at their configured intervals.
func (s *Scheduler) toCome(b *config.Bundle, now time.Time) float64 {
	left := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour).Sub(now)
	usd := 0.0

	for _, m := range b.Catalog.Monitors {
		if m.Mode != catalog.ModeInference || m.Off() || !Affordable(m, b.Cost) || s.simulated(m) || !m.Keyed(s.o.Getenv) {
			continue
		}

		if every := b.Interval(m); every > 0 {
			usd += math.Ceil(float64(left)/float64(every)) * Ceiling(m, b.Cost)
		}
	}

	return usd
}

// Effective is how often a monitor runs right now, after bursts, the cost
// guard and the refusal back-off. ok is false when it does not run at all.
// The engine keeps a result for this long, and /admin shows it.
func (s *Scheduler) Effective(m *catalog.Monitor, now time.Time) (every time.Duration, ok bool) {
	b := s.o.Config.Get()
	state := s.o.Guard.State(b.Cost, now)

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.effective(m, b, state, now)
}

// KeyProblem is one key whose calls are being refused, for /admin. It names
// the environment variable, never its value.
type KeyProblem struct {
	KeyEnv   string
	HTTP     uint16         // the status of the latest refusal
	Class    probe.ErrClass // and its class
	Since    time.Time      // the first refusal of the oldest streak; in memory, so no earlier than the last restart
	Monitors int            // how many monitors it affects
	Every    time.Duration  // the longest interval the back-off has put a monitor on
	Backoff  bool           // whether any of them is past BackoffAfter
}

// KeyProblems lists the keys whose monitors are being refused right now,
// grouped by key and status, most monitors first.
func (s *Scheduler) KeyProblems(now time.Time) []KeyProblem {
	b := s.o.Config.Get()
	state := s.o.Guard.State(b.Cost, now)

	type key struct {
		env  string
		http uint16
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	by := map[key]*KeyProblem{}

	for _, m := range b.Catalog.Monitors {
		f := s.refused[m.ID]
		if f == nil {
			continue
		}

		k := key{m.KeyEnv, f.http}

		p := by[k]
		if p == nil {
			p = &KeyProblem{KeyEnv: m.KeyEnv, HTTP: f.http, Class: f.class, Since: f.since}
			by[k] = p
		}

		p.Monitors++
		p.Backoff = p.Backoff || f.n >= BackoffAfter

		if f.since.Before(p.Since) {
			p.Since = f.since
		}

		if every, ok := s.effective(m, b, state, now); ok && every > p.Every {
			p.Every = every
		}
	}

	out := make([]KeyProblem, 0, len(by))
	for _, p := range by {
		out = append(out, *p)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Monitors != out[j].Monitors {
			return out[i].Monitors > out[j].Monitors
		}

		if out[i].KeyEnv != out[j].KeyEnv {
			return out[i].KeyEnv < out[j].KeyEnv
		}

		return out[i].HTTP < out[j].HTTP
	})

	return out
}
