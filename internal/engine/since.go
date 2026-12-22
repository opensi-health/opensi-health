package engine

import (
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// readers are the monitors whose results are readings of a service: its own
// and those that reach it through a gateway. A check of its website is none.
func readers(c *catalog.Catalog, s *catalog.Service) []*catalog.Monitor {
	var out []*catalog.Monitor

	for _, m := range s.Monitors {
		if m.Mode != catalog.ModeHTTP {
			out = append(out, m)
		}
	}

	return append(out, viaMonitors(c, s.Slug)...)
}

// bucketReads reports whether a rollup of m holds a reading. A status page we
// could not fetch is none. An official rollup counts as OK only a page that
// reported no problem, so one that was read and reported one is told from a
// failed fetch by its latencies: only a failed fetch is timed.
func bucketReads(m *catalog.Monitor, b Bucket) bool {
	if m.Mode != catalog.ModeOfficial {
		return b.N > 0
	}

	return b.OK > 0 || (b.N > 0 && b.T50 == 0 && b.T95 == 0 && b.T99 == 0)
}

// firstBucket is the first history bucket that holds a reading of s, as its
// start and end. Zero when history holds none.
func (e *Engine) firstBucket(c *catalog.Catalog, s *catalog.Service) (from, to time.Time) {
	for _, m := range readers(c, s) {
		f, t := e.o.History.Earliest(m.ID, func(b Bucket) bool { return bucketReads(m, b) })
		if !f.IsZero() && (from.IsZero() || f.Before(from)) {
			from, to = f, t
		}
	}

	return from, to
}

// firstRead is the first moment we read s: from history, from a result not
// yet rolled up, or from the start of one of its incidents, which is always a
// reading of ours. Zero when we never have. e.mu held.
func (e *Engine) firstRead(c *catalog.Catalog, s *catalog.Service) time.Time {
	if at, ok := e.since[s.ID]; ok {
		return at
	}

	first, _ := e.firstBucket(c, s)

	earlier := func(at time.Time) {
		if !at.IsZero() && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}

	for _, m := range readers(c, s) {
		for _, r := range e.rings[m.ID] {
			if m.Mode == catalog.ModeOfficial && r.Class != probe.OK || r.Class.Ours() {
				continue
			}

			earlier(r.At)

			break
		}
	}

	for _, inc := range e.incidents {
		if inc.ServiceID == s.ID {
			earlier(inc.StartedAt)
		}
	}

	// A first reading does not change: later results are all later.
	if !first.IsZero() {
		e.since[s.ID] = first
	}

	return first
}

// markAlreadyOpen puts right, at boot, the incidents stored before
// AlreadyOpen was recorded: read from the official page, begun in the first
// history bucket of their service, with a provider's start before it. It
// returns those it changed, so that they can be saved.
func (e *Engine) markAlreadyOpen(list []incident.Incident) []incident.Incident {
	c := e.o.Config.Get().Catalog
	now := time.Now().UTC()

	var changed []incident.Incident

	for i := range list {
		inc := &list[i]
		if !inc.FromOfficial() || inc.Detail.AlreadyOpen || inc.Detail.Sample || inc.OfficialStartedAt.IsZero() {
			continue
		}

		s := c.ServiceByID(inc.ServiceID)
		if s == nil {
			continue
		}

		from, to := e.firstBucket(c, s)
		if from.IsZero() || inc.StartedAt.Before(from) || !inc.StartedAt.Before(to.Add(incident.FirstReadWindow)) ||
			!inc.OfficialStartedAt.Before(from) {
			continue
		}

		incident.MarkAlreadyOpen(inc, inc.OfficialStartedAt, now)
		changed = append(changed, *inc)
	}

	return changed
}
