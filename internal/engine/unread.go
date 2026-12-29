package engine

import (
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// The gaps of the last day (see gaps) are written into a record, so that a
// month can still say how long we had no reading. The record is kept per
// service, and once for all of them together (AllServices): the stretches in
// which we read nothing at all.

// AllServices is the key of the record of the time in which no service was
// read.
const AllServices uint32 = 0

const (
	// unreadFresh is how much of the last GapSpan a new computation decides.
	// What is older stays as it was recorded: at the far edge of the history
	// held in memory a gap is cut off.
	unreadFresh = GapSpan - time.Hour
	// UnreadKept is how far back the record is held in memory: the days the
	// pages show, and a little more.
	UnreadKept = 92 * 24 * time.Hour
)

// Unread is the record of the time without a reading.
type Unread struct {
	// Since is where the record starts; nothing is known of the time before.
	Since time.Time
	// Gaps holds, by service ID or AllServices, the stretches without a
	// reading, oldest first.
	Gaps map[uint32][]incident.Period
}

// UnreadChange is one service's record to be written: all of its stretches,
// of which only those that end after After may differ from what was stored.
type UnreadChange struct {
	Service uint32
	After   time.Time
	Gaps    []incident.Period
}

// Reading is one stored minute of one monitor.
type Reading struct {
	Monitor uint32
	Bucket
}

// LoadUnread puts the stored record in place and starts recording. Until it is
// called nothing is recorded: before the history is read back everything looks
// like a gap.
//
// The minutes, from from on, cover what the history in memory does not: the
// time before the record began, or a stop longer than GapSpan. With a zero
// from there is nothing of that kind.
func (e *Engine) LoadUnread(u Unread, minutes []Reading, from, now time.Time) {
	c := e.o.Config.Get().Catalog

	e.mu.Lock()
	defer e.mu.Unlock()

	e.unread, e.unreadSince, e.unreadDirty = map[uint32][]incident.Period{}, u.Since, map[uint32]time.Time{}
	for id, gaps := range u.Gaps {
		e.unread[id] = gaps
	}

	if e.unreadSince.IsZero() {
		e.unreadSince = now

		for _, r := range minutes {
			if r.At.Before(e.unreadSince) {
				e.unreadSince = r.At
			}
		}
	}

	e.unreadAt, e.slowAt = time.Time{}, time.Time{}
	clear(e.proven)
	// A start that is not stored yet is written even when there is no gap.
	e.unreadNew = u.Since.IsZero()

	if from.IsZero() {
		return
	}

	if from.Before(e.unreadSince) {
		from = e.unreadSince
	}

	by := map[uint32][]Bucket{}
	for _, r := range minutes {
		by[r.Monitor] = append(by[r.Monitor], r.Bucket)
	}

	e.recordFrom(c, from, from, now, func(m *catalog.Monitor, f func(Bucket)) {
		for _, b := range by[m.ID] {
			f(b)
		}
	})
	e.reads, e.all = nil, nil // what was read at boot can be weeks
}

// MarkStop records, on every open incident that a stretch without a reading
// overlaps, that how bad it was all that time is not known
// (incident.MissedLevel), and returns them for the caller to save. It is for
// boot, after LoadIncidents and LoadUnread: no alert is sent for them.
func (e *Engine) MarkStop(now time.Time) []incident.Incident {
	c := e.o.Config.Get().Catalog

	e.mu.Lock()
	defer e.mu.Unlock()

	e.forgive()
	e.recordGaps(c, now)

	var changed []incident.Incident

	ids := map[uint64]bool{}

	for i, inc := range e.incidents {
		if inc.Detail.LevelGap || !incident.MissedLevel(inc, e.unread[AllServices], now) && !incident.MissedLevel(inc, e.unread[inc.ServiceID], now) {
			continue
		}

		// A new one: snapshots hold the old one.
		marked := *inc
		marked.Detail.LevelGap = true
		e.incidents[i] = &marked
		ids[marked.ID] = true

		changed = append(changed, marked)
	}

	e.o.Incidents.SetLevelGap(ids)
	e.slowAt = time.Time{}

	return changed
}

// recordGaps writes the gaps of the last day into the record, once a minute.
// e.mu held.
func (e *Engine) recordGaps(c *catalog.Catalog, now time.Time) {
	minute := now.Truncate(time.Minute)
	if e.unread == nil || minute.Equal(e.unreadAt) {
		return
	}

	e.unreadAt = minute

	from := now.Add(-GapSpan)
	if from.Before(e.unreadSince) {
		from = e.unreadSince
	}

	after := now.Add(-unreadFresh)
	if after.Before(from) {
		after = from
	}

	e.recordFrom(c, from, after, now, func(m *catalog.Monitor, f func(Bucket)) {
		e.o.History.eachMinute(m.ID, from, now, f)
	})
}

// recordFrom works out the gaps from from to now and records what of them lies
// after after. Where after is later than from, the time between them is where
// a gap is cut off by the edge of the window: it is at least as long as the
// shortest gap of the service, so that a gap that reaches past it is seen
// whole enough to count. e.mu held.
func (e *Engine) recordFrom(c *catalog.Catalog, from, after, now time.Time, history func(*catalog.Monitor, func(Bucket))) {
	var (
		all  = e.all[:0]
		read bool // whether any check runs here
	)

	for _, s := range c.Services {
		reads, every := e.readings(c, s, from, now, history)
		all = append(all, reads...)
		read = read || every > 0

		start := e.watchedFrom(c, s, from, reads)
		if every == 0 || start.IsZero() {
			continue
		}

		least := max(GapLeast, GapMissed*every)

		keep := after
		if after.After(from) {
			keep = later(keep, from.Add(least))
		}

		// Of the time before start nothing is decided: what is recorded of it
		// stays.
		e.put(s.ID, later(keep, start), now, gapsIn(reads, start, now, least))
	}

	e.all = all

	if read {
		e.put(AllServices, after, now, gapsIn(all, from, now, GapLeast))
	}
}

// later is the later of two moments.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}

	return a
}

// put replaces what the record of one service says of the time after after.
// e.mu held.
func (e *Engine) put(id uint32, after, now time.Time, gaps []incident.Period) {
	old := e.unread[id]
	out := make([]incident.Period, 0, len(old)+len(gaps))

	add := func(p incident.Period) {
		if !p.To.After(p.From) || p.To.Before(now.Add(-UnreadKept)) {
			return
		}

		if n := len(out); n > 0 && !p.From.After(out[n-1].To) {
			if p.To.After(out[n-1].To) {
				out[n-1].To = p.To
			}

			return
		}

		out = append(out, p)
	}

	for _, p := range old {
		if p.To.After(after) {
			p.To = after
		}

		add(p)
	}

	for _, p := range gaps {
		if p.From.Before(after) {
			p.From = after
		}

		add(p)
	}

	if slices.EqualFunc(old, out, func(a, b incident.Period) bool { return a.From.Equal(b.From) && a.To.Equal(b.To) }) {
		return
	}

	// A new slice each time: snapshots hold the old one.
	e.unread[id] = out

	if at, ok := e.unreadDirty[id]; !ok || after.Before(at) {
		e.unreadDirty[id] = after
	}
}

// DrainUnread returns the records that changed since it was last called, and
// where the record starts, which is zero when there is nothing to write.
func (e *Engine) DrainUnread() (since time.Time, out []UnreadChange) {
	e.mu.Lock()
	defer e.mu.Unlock()

	for id, after := range e.unreadDirty {
		out = append(out, UnreadChange{Service: id, After: after, Gaps: e.unread[id]})
	}

	if len(out) == 0 && !e.unreadNew {
		return time.Time{}, nil
	}

	clear(e.unreadDirty)
	e.unreadNew = false

	return e.unreadSince, out
}

// RestoreUnread takes back changes that could not be written.
func (e *Engine) RestoreUnread(changes []UnreadChange) {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Written only where none is stored yet, so it is safe to write again.
	e.unreadNew = true

	for _, ch := range changes {
		if at, ok := e.unreadDirty[ch.Service]; !ok || ch.After.Before(at) {
			e.unreadDirty[ch.Service] = ch.After
		}
	}
}

// UnreadNote is what a day's tooltip adds when we had no reading for part of
// it, "" when we read all of it.
func UnreadNote(gaps []incident.Period, day time.Time) string {
	d := incident.Covered(gaps, day, day.Add(24*time.Hour))
	if d < time.Minute {
		return ""
	}

	if d >= 24*time.Hour {
		return "no readings all day"
	}

	return "no readings for " + incident.Human(d)
}

// ofCalls says in the days of one model that its checks are calls.
func ofCalls(days []Day) {
	for i := range days {
		days[i].Tip = strings.NewReplacer("no failed check", "no failed call", " checks failed", " calls failed").Replace(days[i].Tip)
	}
}

// noteUnread adds UnreadNote to the days of a strip.
func noteUnread(days []Day, gaps []incident.Period) {
	if len(gaps) == 0 {
		return
	}

	for i := range days {
		if note := UnreadNote(gaps, days[i].Date); note != "" {
			// "No data" over a day without a reading says it already.
			if none := days[i].Date.Format("2 Jan") + " · No data"; days[i].Tip == none {
				days[i].Tip = days[i].Date.Format("2 Jan") + " · N" + note[1:]
				continue
			}

			days[i].Tip += " · " + note
		}
	}
}
