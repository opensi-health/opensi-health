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

// periodStart is when the incident's latest period began, by what was read
// with the status: the readings that end it or open it again are compared to it.
func (i *Incident) periodStart() time.Time {
	if !i.Detail.ReopenedAt.IsZero() {
		return i.Detail.ReopenedAt
	}

	if at := i.Detail.VendorStarted; i.Detail.AlreadyOpen || i.Detail.LongRunning || i.FromOfficial() && at.Before(i.StartedAt) {
		if !at.IsZero() {
			return at
		}
	}

	return i.StartedAt
}

// latestStart is periodStart as the pages give it: for an incident of one
// period, when it began (Began).
func (i *Incident) latestStart() time.Time {
	if at, known := i.Began(); known && len(i.Detail.Periods) == 0 && i.Detail.ReopenedAt.IsZero() {
		return at
	}

	return i.periodStart()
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

// ClosedOn is when a closed incident was written to be over: the time of its
// closing line, or else ResolvedAt. It is zero while it is open.
func (i *Incident) ClosedOn() time.Time {
	if i.Open() {
		return time.Time{}
	}

	for _, e := range slices.Backward(i.Detail.Timeline) {
		if e.Tone == ToneOK && !e.At.Before(i.ResolvedAt) {
			return e.At
		}
	}

	return i.ResolvedAt
}

// ReopenedOn is when an incident that was closed was last taken up again: the
// time of the line that says so, or else ReopenedAt. It is zero for one that
// never was.
func (i *Incident) ReopenedOn() time.Time {
	if i.Detail.ReopenedAt.IsZero() {
		return time.Time{}
	}

	for _, e := range slices.Backward(i.Detail.Timeline) {
		if e.Text == reopenedLine {
			return e.At
		}
	}

	return i.Detail.ReopenedAt
}

// LongSince orders long-running events: when the provider says one began, or
// else when we first read it.
func (i *Incident) LongSince() time.Time {
	if at, known := i.Began(); known {
		return at
	}

	return i.StartedAt
}

// countedEnd is when the time an incident counts ends: its end, or now for an
// open one. One that is recovering has no problem since RecoveringSince, and
// closes with that as its end: the wait to be sure is never part of it.
func (i *Incident) countedEnd(now time.Time) time.Time {
	switch {
	case !i.Open():
		return i.Ended()
	case i.Recovering():
		return i.Detail.RecoveringSince
	}

	return now
}

// toTheMinute cuts the ends of a span to the minutes that the pages show, so
// that a length is the difference of the two. A span inside one minute stays.
func toTheMinute(p Period) Period {
	if a, b := p.From.Truncate(time.Minute), p.To.Truncate(time.Minute); b.After(a) {
		return Period{a, b}
	}

	return p
}

// CountedSpans is the time an incident counts, in uptime figures, day tips
// and report totals: the same span its page shows, except that nothing from
// before our first reading is counted for one that was already open then. An
// open one runs to countedEnd.
func (i *Incident) CountedSpans(now time.Time) []Period {
	if from, to, ok := i.window(); ok {
		return []Period{{from, to}}
	}

	out := append(slices.Clone(i.Detail.Periods), Period{i.latestStart(), i.countedEnd(now)})

	if i.Detail.AlreadyOpen {
		for j := range out {
			if out[j].From.Before(i.StartedAt) {
				out[j].From = i.StartedAt
			}
		}

		out = slices.DeleteFunc(out, func(p Period) bool { return !p.To.After(p.From) })
	}

	for j := range out {
		out[j] = toTheMinute(out[j])
	}

	return out
}

func total(spans []Period) time.Duration {
	var d time.Duration

	for _, p := range spans {
		if p.To.After(p.From) {
			p = toTheMinute(p)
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
