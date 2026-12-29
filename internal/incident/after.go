package incident

import (
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// An incident of the provider's page can end while our calls still fail. This
// file holds what happens then: when it is closed, and what the incident our
// calls then open takes over from it.

// handOverFor is how long what was taken over waits for that incident to open,
// counted from the first reading at which only our calls failed.
const handOverFor = 30 * time.Minute

// restartedFor is that wait for what was taken over again after a restart.
// That our calls recovered before the restart is not stored, so it is short.
const restartedFor = 5 * time.Minute

// lapsed reports whether what the lane took over has waited too long.
func (s *state) lapsed(now time.Time) bool {
	if s.restored {
		return now.Sub(s.firstBad) > restartedFor
	}

	return now.Sub(s.firstBad) > handOverFor
}

// onlyCalls keeps the first reading at which only our calls failed, and reports
// whether it changed. A reading of nothing changes nothing.
func (i *Incident) onlyCalls(o Observation, now time.Time) bool {
	switch {
	case !i.FromOfficial() || o.Status == status.NoData:
	case !callsOnly(o):
		if !i.Detail.CallsFrom.IsZero() {
			i.Detail.CallsFrom = time.Time{}
			return true
		}
	case i.Detail.CallsFrom.IsZero():
		i.Detail.CallsFrom = now
		return true
	}

	return false
}

// over reports whether a page's incident with no problem on the page, and our
// calls failing, is closed now: after ResolveAfter, whether or not the page
// could be read again; and before that once the page has said so twice and our
// calls show something worse than the incident does.
func (s *state) over(o Observation, now time.Time) bool {
	return now.Sub(s.counted) >= ResolveAfter || s.healthy >= 2 && o.Status > s.open.Level()
}

// takeOver readies the lane for the incident our calls open after one of the
// page's: it starts when only they began to fail, so that no time is lost, and
// no lead over the page is claimed for it, which had the problem first. It
// reports whether it did.
//
// The start of the incident closed last stands: what was taken over from one
// closed before lies inside the time this one was open.
func (s *state) takeOver(inc *Incident) bool {
	at := inc.Detail.CallsFrom
	if s.open != nil || inc.Detail.StillBy != StillCalls || at.IsZero() {
		return false
	}

	s.bad, s.firstBad, s.ack, s.pageFirst = 1, at, time.Time{}, true

	return true
}

// follows takes over from a page's incident closed just now, and opens ours at
// once where our calls had failed before this reading too: waiting for another
// would leave their time in no incident should they recover at it. m.mu held.
func (m *Manager) follows(s *state, inc *Incident, o Observation, now time.Time) []Event {
	pt := point(o, now)
	if !s.takeOver(inc) || !callsOnly(o) || !s.firstBad.Before(now) || pt == nil {
		return nil
	}

	s.pre, s.worst = []Point{*pt}, []float64{o.worst()}

	return []Event{m.open(s, o, now)}
}

// listedBefore reports whether the page's list was read with a problem before
// this lane's began, though too few times to open an incident of it. m.mu held.
func (m *Manager) listedBefore(s *state, o Observation) bool {
	set := m.sets[setKey{service: o.ServiceID, other: o.Other != "", long: o.LongRunning}]
	if set == nil {
		return false
	}

	for _, p := range set.pending {
		if p.firstBad.Before(s.firstBad) {
			return true
		}
	}

	return false
}

// forget drops what a lane held of a problem that is over.
func (s *state) forget() {
	s.bad, s.firstBad, s.ack, s.pageFirst, s.restored = 0, time.Time{}, time.Time{}, false, false
}

// pageHeld drops what a lane took over once the page shows a problem of one of
// its incidents again: what only our calls saw before is no start of theirs.
// m.mu held.
func (m *Manager) pageHeld(o Observation) {
	if base := m.lane(o.Other, o.LongRunning)[o.ServiceID]; base != nil && base.open == nil {
		base.forget()
	}
}

// handedOn takes over again, after a restart, from a closed incident of a list
// where the one of our calls was still to open: it closed at the first reading
// at which only our calls failed, so that another reading was wanted. One that
// closed later had ours opened at once (see follows). m.mu held.
func (m *Manager) handedOn(list []Incident) {
	for i := range list {
		inc := &list[i]
		lines := inc.Detail.Timeline
		if inc.Open() || inc.Detail.StillBy != StillCalls || inc.Detail.CallsFrom.IsZero() ||
			len(lines) == 0 || !lines[len(lines)-1].At.Equal(inc.Detail.CallsFrom) {
			continue
		}

		opened := slices.ContainsFunc(list, func(x Incident) bool {
			return x.ID != inc.ID && x.ServiceID == inc.ServiceID && x.Detail.Other == "" && !x.StartedAt.Before(inc.Detail.CallsFrom)
		})
		if opened {
			continue
		}

		lane := m.lane(inc.Detail.Other, inc.Detail.LongRunning)

		s := lane[inc.ServiceID]
		if s == nil {
			s = &state{seenOK: true}
			lane[inc.ServiceID] = s
		}

		if !s.pageFirst || inc.Detail.CallsFrom.After(s.firstBad) {
			s.restored = s.takeOver(inc) || s.restored
		}
	}
}

// unlisted follows the open incidents of a list while the list could not be
// read. Nothing is read of the page, so what our calls show is all there is:
// an incident that had no problem is closed where they have failed long enough
// (see over), and one still open is raised to what they show. m.mu held.
func (m *Manager) unlisted(set *noticeSet, o Observation, pt *Point, now time.Time) []Event {
	var events []Event

	for _, t := range slices.Clone(set.tracks) {
		inc := t.open
		changed := inc.onlyCalls(o, now)

		waiting := callsOnly(o) && inc.Recovering() && !t.okSince.IsZero()
		if waiting {
			t.good(now)
		}

		if waiting && t.over(o, now) {
			others := slices.ContainsFunc(set.tracks, func(x *state) bool { return x != t && !x.open.Recovering() })
			events = append(events, m.gone(set, t, o, others, pt, now)...)

			continue
		}

		series(inc, o, pt)

		if changed {
			inc.Summary = Summarise(inc, now)
			events = append(events, Event{Kind: Noted, At: now, Incident: clone(inc)})
		}
	}

	if callsOnly(o) {
		events = append(events, raise(set, o.Status, now)...)
	}

	return events
}

// raise gives the worst open incident of a list, of those that have a problem,
// a level worse than any of them shows.
func raise(set *noticeSet, level status.Status, now time.Time) []Event {
	var top *Incident

	for _, t := range set.tracks {
		if !t.open.Recovering() && (top == nil || t.open.Level() > top.Level()) {
			top = t.open
		}
	}

	if top == nil || level <= top.Level() {
		return nil
	}

	if level > top.Severity {
		top.Severity, top.Detail.Untold = level, false
	}

	top.Current = level
	top.Detail.Timeline = append(top.Detail.Timeline, Entry{At: now, Text: "We now show it as " + level.Shown() + ".", Tone: ToneBad})
	top.Summary = Summarise(top, now)

	return []Event{{Kind: Updated, At: now, Incident: clone(top)}}
}
