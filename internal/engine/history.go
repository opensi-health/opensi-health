package engine

import (
	"math"
	"sort"
	"sync"
	"time"
)

// Bucket is the rollup of one monitor over one grain of time. It is the
// in-memory twin of a row in the rollups table.
type Bucket struct {
	At       time.Time
	N, OK    uint32
	P50, P95 uint32 // TTFT in ms; zero when the bucket has no streaming data
	// Total latency percentiles, kept so that the row can be written back.
	T50, T95, T99 uint32
}

// Grains kept in memory, and for how long. They match what the pages show:
// minutes for the last day, hours for the last 30 days, days for the last 90.
const (
	MinuteSlots = 24 * 60
	HourSlots   = 30 * 24
	DaySlots    = 90
)

// cell is a Bucket without its speed figures: 12 bytes in place of 56.
type cell struct{ at, n, ok uint32 }

// figures are the percentiles of a bucket: P50, P95, T50, T95 and T99.
type figures [5]uint32

// denseFrom says when the percentiles get an array of their own: once more
// than one slot in this many has any.
const denseFrom = 8

type series struct {
	grain time.Duration
	slots []cell
	// Percentiles are held only where there are any. A model that is called
	// has them in nearly every slot, and gets the array speed. A status page
	// has them only where a fetch of it failed, and few holds those. With
	// neither, the monitor takes 12 bytes a slot.
	speed []figures
	few   map[int]figures
}

func newSeries(grain time.Duration, n int) *series {
	return &series{grain: grain, slots: make([]cell, n)}
}

func (s *series) at(i int) Bucket {
	c := s.slots[i]
	if c.at == 0 {
		return Bucket{}
	}

	v := s.few[i]
	if s.speed != nil {
		v = s.speed[i]
	}

	return Bucket{At: time.Unix(int64(c.at), 0).UTC(), N: c.n, OK: c.ok, P50: v[0], P95: v[1], T50: v[2], T95: v[3], T99: v[4]}
}

func (s *series) put(i int, b Bucket) {
	s.slots[i] = cell{uint32(b.At.Unix()), b.N, b.OK}

	v := figures{b.P50, b.P95, b.T50, b.T95, b.T99}

	switch {
	case s.speed != nil:
		s.speed[i] = v
	case v == figures{}:
		delete(s.few, i)
	default:
		if s.few == nil {
			s.few = map[int]figures{}
		}

		s.few[i] = v

		if len(s.few) > len(s.slots)/denseFrom {
			s.speed = make([]figures, len(s.slots))
			for j, f := range s.few {
				s.speed[j] = f
			}

			s.few = nil
		}
	}
}

func (s *series) index(t time.Time) (int, time.Time) {
	b := t.UTC().Truncate(s.grain)
	i := int((b.Unix() / int64(s.grain/time.Second)) % int64(len(s.slots)))

	return i, b
}

func (s *series) get(t time.Time) (Bucket, bool) {
	i, b := s.index(t)
	if s.slots[i].at != 0 && int64(s.slots[i].at) == b.Unix() {
		return s.at(i), true
	}

	return Bucket{}, false
}

func (s *series) set(b Bucket) {
	i, at := s.index(b.At)
	b.At = at
	s.put(i, b)
}

// rebuild recomputes one coarse bucket from the finer buckets it contains.
// Counts add exactly. A percentile cannot be merged exactly, so the coarse
// value is the same percentile taken across the finer values, weighted by
// their counts: the p95 of an hour is the 95th percentile of its minutes'
// p95s, which keeps the slow tail a mean would average away.
func (s *series) rebuild(at time.Time, fine *series) {
	i, start := s.index(at)
	in := fine.span(start, start.Add(s.grain))

	out := Bucket{At: start}
	for _, b := range in {
		out.N += b.N
		out.OK += b.OK
	}

	ok := func(b Bucket) uint32 { return b.OK }
	all := func(b Bucket) uint32 { return b.N }

	out.P50 = quantileBy(in, 0.50, func(b Bucket) uint32 { return b.P50 }, ok)
	out.P95 = quantileBy(in, 0.95, func(b Bucket) uint32 { return b.P95 }, ok)
	out.T50 = quantileBy(in, 0.50, func(b Bucket) uint32 { return b.T50 }, all)
	out.T95 = quantileBy(in, 0.95, func(b Bucket) uint32 { return b.T95 }, all)
	out.T99 = quantileBy(in, 0.99, func(b Bucket) uint32 { return b.T99 }, all)
	s.put(i, out)
}

func wavg(a, na, b, nb uint32) uint32 {
	switch {
	case b == 0 || nb == 0:
		return a
	case a == 0 || na == 0:
		return b
	}

	return uint32((uint64(a)*uint64(na) + uint64(b)*uint64(nb)) / uint64(na+nb))
}

// span returns the buckets in [from, to), oldest first, skipping empty slots.
func (s *series) span(from, to time.Time) []Bucket {
	var out []Bucket

	s.each(from, to, func(b Bucket) { out = append(out, b) })

	return out
}

func (s *series) each(from, to time.Time, f func(Bucket)) {
	for t := from.UTC().Truncate(s.grain); t.Before(to); t = t.Add(s.grain) {
		if b, ok := s.get(t); ok && b.N > 0 {
			f(b)
		}
	}
}

type monitorHistory struct {
	minute, hour, day *series
}

// History keeps the rollups the pages need. It is filled from MySQL at boot
// and then kept current by the minute flush, so that a page never has to
// query the database.
type History struct {
	mu sync.RWMutex
	m  map[uint32]*monitorHistory
}

// NewHistory returns an empty history.
func NewHistory() *History { return &History{m: map[uint32]*monitorHistory{}} }

func (h *History) of(id uint32) *monitorHistory {
	mh := h.m[id]
	if mh == nil {
		mh = &monitorHistory{
			minute: newSeries(time.Minute, MinuteSlots),
			hour:   newSeries(time.Hour, HourSlots),
			day:    newSeries(24*time.Hour, DaySlots),
		}
		h.m[id] = mh
	}

	return mh
}

// Grain names, as stored in the rollups table.
const (
	Grain1m = "1m"
	Grain1h = "1h"
	Grain1d = "1d"
)

// Load puts a stored rollup row in place. It is used at boot.
func (h *History) Load(monitor uint32, grain string, b Bucket) {
	h.mu.Lock()
	defer h.mu.Unlock()

	mh := h.of(monitor)

	switch grain {
	case Grain1m:
		mh.minute.set(b)
	case Grain1h:
		mh.hour.set(b)
	case Grain1d:
		mh.day.set(b)
	}
}

// AddMinute records a freshly flushed minute and rebuilds the hour and the
// day that contain it.
func (h *History) AddMinute(monitor uint32, b Bucket) {
	h.mu.Lock()
	defer h.mu.Unlock()

	mh := h.of(monitor)
	mh.minute.set(b)
	mh.hour.rebuild(b.At, mh.minute)
	mh.day.rebuild(b.At, mh.hour)
}

// MonitorMinute is one monitor's minute, for AddMinutes.
type MonitorMinute struct {
	Monitor uint32
	Bucket  Bucket
}

// AddMinutes is AddMinute for many minutes at once, with the same result:
// each hour and day they touch is rebuilt once, after all its minutes are in,
// rather than once for every minute. The minutes must lie within what the
// minute series holds, so that none pushes another out before the rebuild.
func (h *History) AddMinutes(all []MonitorMinute) {
	h.mu.Lock()
	defer h.mu.Unlock()

	type touched struct {
		monitor uint32
		start   int64
	}

	hours, days := map[touched]bool{}, map[touched]bool{}

	for _, a := range all {
		h.of(a.Monitor).minute.set(a.Bucket)
		hours[touched{a.Monitor, a.Bucket.At.UTC().Truncate(time.Hour).Unix()}] = true
		days[touched{a.Monitor, a.Bucket.At.UTC().Truncate(24 * time.Hour).Unix()}] = true
	}

	for k := range hours {
		mh := h.m[k.monitor]
		mh.hour.rebuild(time.Unix(k.start, 0).UTC(), mh.minute)
	}

	for k := range days {
		mh := h.m[k.monitor]
		mh.day.rebuild(time.Unix(k.start, 0).UTC(), mh.hour)
	}
}

// Span returns one monitor's buckets of a grain in [from, to).
func (h *History) Span(monitor uint32, grain string, from, to time.Time) []Bucket {
	h.mu.RLock()
	defer h.mu.RUnlock()

	mh := h.m[monitor]
	if mh == nil {
		return nil
	}

	switch grain {
	case Grain1m:
		return mh.minute.span(from, to)
	case Grain1h:
		return mh.hour.span(from, to)
	}

	return mh.day.span(from, to)
}

// eachMinute gives f one monitor's minutes in [from, to), one after the
// other. The gaps in what we read are worked out from a day of them, for every
// service with every snapshot, so they are not copied for it. f must not use
// the history.
func (h *History) eachMinute(monitor uint32, from, to time.Time, f func(Bucket)) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	if mh := h.m[monitor]; mh != nil {
		mh.minute.each(from, to, f)
	}
}

// Sum adds up the buckets of several monitors, grain by grain, so that a
// service can be drawn as one line. Percentiles are count-weighted means.
func (h *History) Sum(monitors []uint32, grain string, from, to time.Time) []Bucket {
	h.mu.RLock()
	defer h.mu.RUnlock()

	var step time.Duration

	switch grain {
	case Grain1m:
		step = time.Minute
	case Grain1h:
		step = time.Hour
	default:
		step = 24 * time.Hour
	}

	var out []Bucket

	for t := from.UTC().Truncate(step); t.Before(to); t = t.Add(step) {
		acc := Bucket{At: t}

		for _, id := range monitors {
			mh := h.m[id]
			if mh == nil {
				continue
			}

			var (
				b  Bucket
				ok bool
			)

			switch grain {
			case Grain1m:
				b, ok = mh.minute.get(t)
			case Grain1h:
				b, ok = mh.hour.get(t)
			default:
				b, ok = mh.day.get(t)
			}

			if !ok || b.N == 0 {
				continue
			}

			acc.P50 = wavg(acc.P50, acc.OK, b.P50, b.OK)
			acc.P95 = wavg(acc.P95, acc.OK, b.P95, b.OK)
			acc.N += b.N
			acc.OK += b.OK
		}

		if acc.N > 0 {
			out = append(out, acc)
		}
	}

	return out
}

// Earliest is the start and the end of the first bucket of one monitor that
// counts, at the finest grain that still holds it: a minute, an hour or a
// day. Both are zero when no bucket counts.
func (h *History) Earliest(monitor uint32, counts func(Bucket) bool) (from, to time.Time) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	mh := h.m[monitor]
	if mh == nil {
		return from, to
	}

	for _, s := range []*series{mh.day, mh.hour, mh.minute} {
		var first time.Time

		for i := range s.slots {
			b := s.at(i)
			if b.N > 0 && counts(b) && (first.IsZero() || b.At.Before(first)) {
				first = b.At
			}
		}

		// A finer bucket within, or before, the coarser one says more
		// exactly when.
		if !first.IsZero() && (from.IsZero() || first.Before(to)) {
			from, to = first, first.Add(s.grain)
		}
	}

	return from, to
}

// Ratio is OK/N over a set of buckets; ok is false when there is no data.
func Ratio(bs []Bucket) (ratio float64, ok bool) {
	var n, good uint64

	for _, b := range bs {
		n += uint64(b.N)
		good += uint64(b.OK)
	}

	if n == 0 {
		return 0, false
	}

	return float64(good) / float64(n), true
}

// MinFigureCalls is the fewest calls of ours a window must hold before any
// page, the API, a badge image, a report or the MCP server shows an uptime
// figure for it, and before an answer may say a service "is working".
const MinFigureCalls = 100

// calls is how many judged calls the buckets hold.
func calls(bs []Bucket) int {
	n := 0
	for _, b := range bs {
		n += int(b.N)
	}

	return n
}

// TooFewCalls reports whether the measured days hold fewer calls, together,
// than a figure needs (MinFigureCalls).
func TooFewCalls(days []Day) bool {
	n, few := 0, false

	for _, d := range days {
		if d.Measured {
			n, few = n+d.Checks, few || d.Few
		}
	}

	// With no day short of the minimum, the sum cannot be either.
	return few && n < MinFigureCalls
}

// FigureStrip is the days from the first one with a figure of ours
// (Day.Measured) to today: the days a long-run figure covers (I33, I40).
func FigureStrip(days []Day) []Day {
	for i, d := range days {
		if d.Measured {
			return days[i:]
		}
	}

	return nil
}

// FigureDays is the number of days a long-run figure covers.
func FigureDays(days []Day) int { return len(FigureStrip(days)) }

// MinSpeedCalls is how many answered calls a window needs before any page
// shows a speed figure for it. Below it every page says there is not enough
// data, so a model page and its provider's page never disagree.
const MinSpeedCalls = 5

// Answered is how many calls in bs were answered.
func Answered(bs []Bucket) int {
	n := 0
	for _, b := range bs {
		n += int(b.OK)
	}

	return n
}

// SpeedP95 is WeightedP95, or zero when the window holds fewer than
// MinSpeedCalls answered calls.
func SpeedP95(bs []Bucket) time.Duration {
	if Answered(bs) < MinSpeedCalls {
		return 0
	}

	return WeightedP95(bs)
}

// WeightedP95 is the p95 first-token time over a set of buckets: the 95th
// percentile of the buckets' own p95 values, each weighted by its number of
// successful calls. A mean would hide the slow tail the figure exists to show.
func WeightedP95(bs []Bucket) time.Duration {
	return time.Duration(quantile(bs, 0.95, func(b Bucket) uint32 { return b.P95 })) * time.Millisecond
}

// quantile is a weighted nearest-rank quantile of one field across buckets.
func quantile(bs []Bucket, q float64, field func(Bucket) uint32) uint32 {
	return quantileBy(bs, q, field, func(b Bucket) uint32 { return b.OK })
}

func quantileBy(bs []Bucket, q float64, field, weight func(Bucket) uint32) uint32 {
	type wv struct {
		v, w uint32
	}

	var (
		vals  []wv
		total uint64
	)

	for _, b := range bs {
		if v, w := field(b), weight(b); v > 0 && w > 0 {
			vals = append(vals, wv{v, w})
			total += uint64(w)
		}
	}

	if total == 0 {
		return 0
	}

	sort.Slice(vals, func(i, j int) bool { return vals[i].v < vals[j].v })

	target := uint64(math.Ceil(q * float64(total)))

	var seen uint64

	for _, x := range vals {
		seen += uint64(x.w)
		if seen >= target {
			return x.v
		}
	}

	return vals[len(vals)-1].v
}

// Each calls fn for every stored bucket of a grain. The seed command uses it
// to write the history it built in memory.
func (h *History) Each(grain string, fn func(monitor uint32, b Bucket)) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	for id, mh := range h.m {
		s := mh.day

		switch grain {
		case Grain1m:
			s = mh.minute
		case Grain1h:
			s = mh.hour
		}

		for i := range s.slots {
			b := s.at(i)
			if b.N > 0 {
				fn(id, b)
			}
		}
	}
}

// MinBaselineCalls and MinBaselineHours are how much history a monitor needs
// before it has a latency baseline. A "normal" taken from a handful of calls
// is noise, and one slow call after it would read as a slowdown.
const (
	MinBaselineCalls = 30
	MinBaselineHours = 6
)

// Baselines returns each monitor's p95 TTFT over the 7 days before now. It
// is what "twice the baseline" in the status rules is measured against. A
// monitor with too little history has no baseline, so it is not judged on
// latency yet.
func (h *History) Baselines(now time.Time) map[uint32]time.Duration {
	h.mu.RLock()
	defer h.mu.RUnlock()

	out := map[uint32]time.Duration{}

	for id, mh := range h.m {
		hours := mh.hour.span(now.Add(-7*24*time.Hour), now)

		var calls uint32
		for _, b := range hours {
			calls += b.N
		}

		if len(hours) < MinBaselineHours || calls < MinBaselineCalls {
			continue
		}

		if p := WeightedP95(hours); p > 0 {
			out[id] = p
		}
	}

	return out
}

// Since returns the buckets of a grain at or after a time, for every monitor.
// The rollup cron writes them to MySQL, so that the hourly and daily rows are
// exactly what the pages show.
func (h *History) Since(grain string, from time.Time, fn func(monitor uint32, b Bucket)) {
	h.Each(grain, func(id uint32, b Bucket) {
		if !b.At.Before(from) {
			fn(id, b)
		}
	})
}

// Reconcile rebuilds the hours and days that the loaded minutes cover. The
// hourly and daily rows in MySQL are written once an hour, so after a
// restart the current hour and day would otherwise show what they held at
// the last write, not what the minutes say. Hours older than 23 hours are
// left alone: their minutes are partly gone.
func (h *History) Reconcile(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()

	oldest := now.Add(-23 * time.Hour)

	for _, mh := range h.m {
		hours, days := map[int64]time.Time{}, map[int64]time.Time{}

		for i := range mh.minute.slots {
			b := mh.minute.at(i)
			if b.N == 0 || b.At.Before(oldest) {
				continue
			}

			at := b.At.UTC().Truncate(time.Hour)
			hours[at.Unix()] = at
			days[at.Truncate(24*time.Hour).Unix()] = at
		}

		for _, at := range hours {
			mh.hour.rebuild(at, mh.minute)
		}

		for _, at := range days {
			mh.day.rebuild(at, mh.hour)
		}
	}
}
