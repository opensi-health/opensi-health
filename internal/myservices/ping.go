package myservices

import (
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
)

// A service with no address reports to us: a scheduled job or a project that
// tells us it is alive. Nothing goes out for it, and a ping writes nothing to
// the database: it is late when none has come in its interval and a little
// longer. One late ping is a failure, and the next good one ends it.

// The intervals a ping may have.
const (
	MinPing = time.Minute
	MaxPing = 31 * 24 * time.Hour
)

// grace is how much longer than its interval a ping may take.
func grace(every time.Duration) time.Duration { return max(time.Minute, every/5) }

// jitter is how far from its moment a ping may come and still be the one that
// was due then.
func jitter(every time.Duration) time.Duration { return min(grace(every), 5*time.Minute) }

// expect says until when the next ping of a service is on time. Nobody is
// late before the first one.
//
// from and now are the time we were stopped, and equal where we were not. A
// ping that was due in it may have come with nobody there to take it, so the
// next one is counted from now, and that is stored (FirstFail, which a ping
// has no other use for): however often we stop after that, a job that no
// longer runs is still found. A ping that comes more often than once an hour
// is not stored each time, so after a crash an older one is all we have.
func (r *Runner) expect(e *entry, from, now time.Time) {
	l := &e.s.Live

	last := l.LastAt
	if l.FirstFail.After(last) {
		last = l.FirstFail
	}

	due := last.Add(e.every)

	switch {
	case State(l.State) == Waiting || last.IsZero():
		r.leave(e)
	case State(l.State) == NotAnswering:
		r.wait(e, now.Add(e.every))
	case from.Before(now) && (e.every < saveEvery || due.After(from.Add(-jitter(e.every)))) && due.Before(now.Add(jitter(e.every))):
		l.FirstFail, e.dirty = now, true
		r.enqueue(e, now)
		r.wait(e, now.Add(e.every+grace(e.every)))
	default:
		r.wait(e, later(due.Add(grace(e.every)), now.Add(time.Minute)))
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}

// expectAll does it for every service that pings, once all are read after a
// start: we were stopped since the last thing any of them saw.
func (r *Runner) expectAll(now time.Time) {
	var from time.Time

	for _, e := range r.entries {
		if e.s.Live.LastAt.After(from) {
			from = e.s.Live.LastAt
		}
	}

	for _, e := range r.entries {
		if e.site == nil && !e.idle() {
			r.expect(e, from, now)
		}
	}
}

// Ping records that a service reported to us, and with failed, that it said
// something went wrong. It says whether there is such a service.
func (r *Runner) Ping(id uint64, failed bool, at time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	e := r.entries[id]
	if e == nil || e.site != nil {
		return false
	}

	if e.idle() {
		// Not counted, but known: the plan may take it in again.
		e.s.Live.LastAt, e.dirty = at, true

		return true
	}

	v, why := netguard.OK, netguard.Answered
	if failed {
		v, why = netguard.Failed, SaidFailed
	}

	r.report(e, v, why, at)

	// Pings that are seldom are written as they come: after a crash the time
	// of the last one is what the next is expected from.
	if e.every >= saveEvery {
		r.enqueue(e, at)
	}

	return true
}

// missed records that a service's ping did not come. The time of the last one
// stays.
func (r *Runner) missed(e *entry, now time.Time) {
	last := e.s.Live.LastAt
	r.report(e, netguard.Failed, NoPing, now)
	e.s.Live.LastAt = last
}

func (r *Runner) report(e *entry, v netguard.Verdict, why netguard.Reason, at time.Time) {
	alert, urgent := r.count(e, v, why, netguard.Answer{}, 1, 1, at)
	if alert != nil {
		r.alerts = append(r.alerts, *alert)
	}

	if urgent {
		r.hurry = true
		r.poke()
	}
}
