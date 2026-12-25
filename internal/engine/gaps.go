package engine

import (
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// GapSpan is how far back the pages say what happened hour by hour.
const GapSpan = 24 * time.Hour

// GapLeast is the shortest stretch without a reading that counts as a gap. A
// result reaches the history within two minutes, and one or two readings can
// fail without the service having gone unwatched.
const GapLeast = 10 * time.Minute

// GapMissed is how many readings in a row have to be missing.
const GapMissed = 3

// gaps are the stretches of the last GapSpan in which we have no reading of s,
// oldest first: this site was down, or the provider's status page could not be
// read and we had no other check. Nothing is known of such a stretch, so no
// page may say that it had no problem. The time before the first reading we
// can show is no gap (watchedFrom). e.mu held.
func (e *Engine) gaps(c *catalog.Catalog, s *catalog.Service, now time.Time) []incident.Period {
	from := now.Add(-GapSpan)

	reads, every := e.readings(c, s, from, now, func(m *catalog.Monitor, f func(Bucket)) {
		e.o.History.eachMinute(m.ID, from, now, f)
	})
	start := e.watchedFrom(c, s, from, reads)
	if every == 0 || start.IsZero() {
		return nil
	}

	return gapsIn(reads, start, now, max(GapLeast, GapMissed*every))
}

// readings are when we read s between from and now, and how often the most
// frequent of its checks that run here reads it; every is zero when none does.
// history gives the minute rollups of a monitor. What it returns is good until
// it is called again. e.mu held.
func (e *Engine) readings(c *catalog.Catalog, s *catalog.Service, from, now time.Time,
	history func(*catalog.Monitor, func(Bucket)),
) (reads []time.Time, every time.Duration) {
	reads = e.reads[:0]

	for _, m := range readers(c, s) {
		n := len(reads)

		history(m, func(b Bucket) {
			if !b.At.Before(from) && b.At.Before(now) && bucketReads(m, b) {
				reads = append(reads, b.At)
			}
		})

		// What is not yet in the history.
		for _, r := range e.rings[m.ID] {
			if r.At.Before(from) || r.At.After(now) || r.Class.Ours() || m.Mode == catalog.ModeOfficial && r.Class != probe.OK {
				continue
			}

			reads = append(reads, r.At)
		}

		// A check that does not run here, for want of a key, says nothing of
		// how often the service is read. One that has run before and can run
		// now does, though it has no reading here: else a long silence would
		// be no gap.
		runs := len(reads) > n || m.Mode == catalog.ModeOfficial ||
			!e.provenBy(m).IsZero() && m.Keyed(e.o.Getenv) && !e.silent(m)

		if d := e.every(m); runs && d > 0 && (every == 0 || d < every) {
			every = d
		}
	}

	e.reads = reads

	return reads, every
}

// gapsIn are the stretches of [from, now] of at least least without one of
// reads, which it sorts.
func gapsIn(reads []time.Time, from, now time.Time, least time.Duration) []incident.Period {
	slices.SortFunc(reads, time.Time.Compare)

	var out []incident.Period

	last := from
	for _, at := range append(reads, now) {
		if at.Sub(last) >= least {
			out = append(out, incident.Period{From: last, To: at})
		}

		if at.After(last) {
			last = at
		}
	}

	return out
}
