package sched

import (
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// A check whose interval is an hour or more is one that somebody set low on
// purpose, because each call costs money: "one call a day". Two rules keep it
// that way and still make its answer worth having.
//
// It is never burst. A burst starts when the provider has an incident, and a
// call a minute for half an hour would spend a month of calls at once.
//
// When a call fails, it is tried again on a fixed ladder: after 5 minutes,
// then 15, then 60. One failed call must not be the answer for a day, because
// the provider may have been down for a minute. After the last step it waits
// for its next regular call, so a day costs at most one call and three
// retries. A good answer ends the ladder. A refused key starts none: the
// back-off in backoff.go owns that case.
//
// An answer that is ours but not about the key does start one: a 429, or a
// reply cut off by our token limit before any word. Neither is stored, so
// when the one call of the day gets one, the day would hold no result at all.

// SparseFrom is the interval from which a check is treated this way.
const SparseFrom = config.SparseFrom

// RetryAfter is the ladder: how long to wait after each failed call.
var RetryAfter = []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour}

// retry is where one check stands on the ladder.
type retry struct {
	n  int       // retries already made
	at time.Time // when the last call failed
}

// sparse reports whether a check is one that runs rarely on purpose.
func sparse(m *catalog.Monitor, b *config.Bundle) bool {
	return b.Sparse(m)
}

// ladder moves a sparse check along the retry ladder after a result. s.mu held.
func (s *Scheduler) ladder(m *catalog.Monitor, r probe.Result, b *config.Bundle) {
	if !sparse(m, b) || r.Class == probe.OK || r.Class == probe.AuthError {
		delete(s.retry, m.ID)

		return
	}

	rt := s.retry[m.ID]
	if rt == nil {
		s.retry[m.ID] = &retry{at: r.At}

		return
	}

	rt.n, rt.at = rt.n+1, r.At
	if rt.n >= len(RetryAfter) {
		delete(s.retry, m.ID)
	}
}

// retryDue reports whether a check's next step on the ladder has come. s.mu held.
func (s *Scheduler) retryDue(id uint32, now time.Time) bool {
	rt := s.retry[id]

	return rt != nil && !now.Before(rt.at.Add(RetryAfter[rt.n]))
}

// retrying reports whether a check is on the ladder.
func (s *Scheduler) retrying(id uint32) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.retry[id] != nil
}
