package engine

import (
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
)

// A monitor whose key is refused cannot be judged. Every answer it gets is a
// 401, a 402 or a 429 about our own account, so it can never record a
// success, and the only results left to count are the calls that did not get
// an answer at all. A success rate made of those reads "0 of N" for a
// provider that may be perfectly well: on a live deployment a gateway key
// without credit showed every provider behind it at 0.00% uptime.
//
// So once a monitor's answers have been about us RefusedAfter times in a
// row, it stops being a measurement until an answer about the provider
// arrives: its timeouts and connection errors are excused like the ones of
// our own outage (see blind), it starts no burst, and its history represents
// neither its model nor its service. The service is then shown on the
// signals it still has.
const RefusedAfter = 3

// refusal is a run of answers that were about our key or account.
type refusal struct {
	n     int
	since time.Time
}

// judge keeps the refusal state of a monitor. An answer that is ours extends
// the run; a call that got no answer says nothing about the key and leaves
// it alone; any other answer ends it. e.mu held.
func (e *Engine) judge(id uint32, r probe.Result) {
	switch {
	case r.Class.Ours():
		f := e.refused[id]
		if f == nil {
			f = &refusal{since: r.At}
			e.refused[id] = f
		}

		f.n++
	case unreachable(r.Class):
	default:
		delete(e.refused, id)
	}
}

// refusedNow reports whether a monitor is currently not a measurement.
// e.mu held.
func (e *Engine) refusedNow(id uint32) bool {
	f := e.refused[id]

	return f != nil && f.n >= RefusedAfter
}

// silent reports whether a model is not a measurement: its key is refused, or
// the daily budget can never hold one call to it, so that the scheduler never
// makes one. What its history holds is then from a time that cannot come back
// by itself. e.mu held.
func (e *Engine) silent(m *catalog.Monitor) bool {
	if e.refusedNow(m.ID) {
		return true
	}

	return m.Mode == catalog.ModeInference && !e.o.Simulated(m) && !sched.Affordable(m, e.o.Config.Get().Cost)
}

// refusedAt reports whether a call made at t belongs to the monitor's
// current run of refusals. e.mu held.
func (e *Engine) refusedAt(id uint32, t time.Time) bool {
	f := e.refused[id]

	return f != nil && f.n >= RefusedAfter && !t.Before(f.since)
}

// Excused reports whether a result is left out of success rates although it
// is a failure: a connection failure from a moment when our own uplink was
// down (Blind), or one on a monitor whose key is being refused. The batch
// writer asks, so that stored success rates leave out what the live status
// leaves out.
func (e *Engine) Excused(r probe.Result) bool {
	if !unreachable(r.Class) {
		return false
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	return e.refusedAt(r.MonitorID, r.At) || e.blind(r.At, r.At.Add(r.Total), r.Region)
}

// every is the interval a monitor runs at right now. The scheduler knows it
// (bursts, the cost guard, the refusal back-off); without one it is the
// configured interval. e.mu may be held: Options.Every must not call back
// into the engine.
func (e *Engine) every(m *catalog.Monitor) time.Duration {
	if e.o.Every != nil {
		if d := e.o.Every(m); d > 0 {
			return d
		}
	}

	return e.o.Config.Get().Interval(m)
}
