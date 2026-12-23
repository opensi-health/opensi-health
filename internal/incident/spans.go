package incident

import (
	"fmt"
	"slices"
	"time"
)

// Period is one stretch of time. An incident its provider opened again after
// closing it has more than one (Detail.Periods).
type Period struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// periodStart is when the incident's latest period began.
func (i *Incident) periodStart() time.Time {
	if !i.Detail.ReopenedAt.IsZero() {
		return i.Detail.ReopenedAt
	}

	if at, known := i.Began(); known {
		return at
	}

	return i.StartedAt
}

// CountStart is the start an incident is listed, ordered and counted by:
// Began, except for one that was already open when we started watching or
// has run for weeks, which counts from our own reading of it.
func (i *Incident) CountStart() time.Time {
	if at, known := i.Began(); known && !i.Detail.AlreadyOpen && !i.Detail.LongRunning {
		return at
	}

	return i.StartedAt
}

// LongSince orders long-running events: when the provider says one began, or
// else when we first read it.
func (i *Incident) LongSince() time.Time {
	if at, known := i.Began(); known {
		return at
	}

	return i.StartedAt
}

// CountedSpans is the time an incident counts, in uptime figures, day tips
// and report totals: the same span its page shows, except that nothing from
// before our first reading is counted for one that was already open then. An
// open one runs to now.
func (i *Incident) CountedSpans(now time.Time) []Period {
	end := i.ResolvedAt
	if i.Open() {
		end = now
	}

	if !i.Open() && i.hasImpact() && len(i.Detail.Periods) == 0 && !i.Detail.AlreadyOpen {
		return []Period{{i.Detail.ImpactStart, i.Detail.ImpactEnd}}
	}

	out := append(slices.Clone(i.Detail.Periods), Period{i.periodStart(), end})

	if i.Detail.AlreadyOpen {
		for j := range out {
			if out[j].From.Before(i.StartedAt) {
				out[j].From = i.StartedAt
			}
		}

		out = slices.DeleteFunc(out, func(p Period) bool { return !p.To.After(p.From) })
	}

	return out
}

func total(spans []Period) time.Duration {
	var d time.Duration

	for _, p := range spans {
		if p.To.After(p.From) {
			d += p.To.Sub(p.From)
		}
	}

	return d
}

// Covered is how much of [from, to) the spans cover, a moment that two of
// them share counted once. Two incidents of a service may run side by side.
func Covered(spans []Period, from, to time.Time) time.Duration {
	sorted := slices.Clone(spans)
	slices.SortFunc(sorted, func(a, b Period) int { return a.From.Compare(b.From) })

	var (
		d    time.Duration
		upTo = from
	)

	for _, p := range sorted {
		a, b := p.From, p.To
		if a.Before(upTo) {
			a = upTo
		}

		if b.After(to) {
			b = to
		}

		if b.After(a) {
			d += b.Sub(a)
			upTo = b
		}
	}

	return d
}

// CoveredAll is Covered over all the time the spans reach.
func CoveredAll(spans []Period) time.Duration {
	return Covered(spans, time.Time{}, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))
}

// DurationWords is the duration the pages show, without any label: "25 min",
// or for one opened again "2 periods, 2 h 25 min in all".
func (i *Incident) DurationWords(now time.Time) string {
	d := Human(i.ShownDuration(now))
	if n := len(i.Detail.Periods); n > 0 {
		return fmt.Sprintf("%d periods, %s in all", n+1, d)
	}

	return d
}
