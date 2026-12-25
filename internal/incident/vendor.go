package incident

import (
	"slices"
	"strings"
	"time"
)

// Vendor is what the vendor's own list of incidents says of one. The record
// itself, with every update, is kept once for every service it touched
// (package vendor); Key names it.
type Vendor struct {
	Key string `json:"key"`
	URL string `json:"url,omitempty"` // the incident at the vendor
	// Posted is the start the list gives, which a vendor may date back, and
	// First the time of its first post; zero when not known. Resolved is the
	// time of the post that closed it, zero while it is open.
	Posted   time.Time `json:"posted_at,omitzero"`
	First    time.Time `json:"first_post_at,omitzero"`
	Resolved time.Time `json:"resolved_at,omitzero"`
	// ImpactStart and ImpactEnd are when people were affected, only where the
	// vendor states it plainly; ImpactEnd is zero when only the start is.
	ImpactStart time.Time `json:"impact_start,omitzero"`
	ImpactEnd   time.Time `json:"impact_end,omitzero"`
	// Reopened is set when the vendor closed it and opened it again: its
	// first start and last end then hold time in which it was closed.
	Reopened bool `json:"reopened,omitempty"`
}

// same compares two of them by what they say.
func (v *Vendor) same(o *Vendor) bool {
	if v == nil || o == nil {
		return v == o
	}

	return v.Key == o.Key && v.URL == o.URL && v.Posted.Equal(o.Posted) && v.First.Equal(o.First) && v.Resolved.Equal(o.Resolved) &&
		v.ImpactStart.Equal(o.ImpactStart) && v.ImpactEnd.Equal(o.ImpactEnd) && v.Reopened == o.Reopened
}

// The times of an incident come from one place each, so that no page gives
// two. Began, Ended, ShownDuration and CountedSpans are the only readers.
//
//  1. An incident we measured has our times, and nothing else.
//  2. One that was already open when we started watching (I46), a
//     long-running event (I47) and one its page closed and opened again
//     (I103, I106) keep the times read with the status. The vendor's list
//     adds none.
//  3. For any other, the times the vendor states for the people affected come
//     first: the window its updates gave at the close (Detail.ImpactStart),
//     else the window, or the start alone, that its list states.
//  4. Then the start and the end of the page: those read with the status, and
//     from the list only what that reading did not give. No start is later
//     than the vendor's first post.
//  5. Then our own readings, which are called that.
//
// No start is taken that is after our own first reading of the incident.

// listed is what the vendor's list says of the incident's times, or nil where
// its times are not taken from there (rules 1 and 2).
func (i *Incident) listed() *Vendor {
	v := i.Detail.Vendor
	if v == nil || v.Reopened || !i.FromOfficial() || i.Detail.AlreadyOpen || i.Detail.LongRunning ||
		len(i.Detail.Periods) > 0 || !i.Detail.ReopenedAt.IsZero() {
		return nil
	}

	return v
}

// window is when people were affected, by the vendor's statement, for a
// closed incident (rule 3). One that cannot be the incident's own start and
// end is not used at all: the start, the end, the length and the time counted
// come from this one decision.
func (i *Incident) window() (from, to time.Time, ok bool) {
	if i.Open() || len(i.Detail.Periods) > 0 || i.Detail.AlreadyOpen || i.Detail.LongRunning {
		return time.Time{}, time.Time{}, false
	}

	if i.hasImpact() && !i.Detail.ImpactStart.After(i.StartedAt) {
		return i.Detail.ImpactStart, i.Detail.ImpactEnd, true
	}

	if v := i.listed(); v != nil && !v.ImpactStart.IsZero() && v.ImpactEnd.After(v.ImpactStart) && !v.ImpactStart.After(i.StartedAt) {
		return v.ImpactStart, v.ImpactEnd, true
	}

	return time.Time{}, time.Time{}, false
}

// Window is the time people were affected where the pages give it as the
// incident's own start and end.
func (i *Incident) Window() (from, to time.Time, ok bool) { return i.window() }

// startKind is whose word the start of an incident is.
type startKind uint8

const (
	startUnknown startKind = iota
	startOurs              // our own first reading
	startPage              // the page's, for the incident
	startStated            // the vendor's, for the people affected
)

// pageStart is the start the vendor's page gives, zero for none (rule 4).
func (i *Incident) pageStart() time.Time {
	at := i.Detail.VendorStarted

	v := i.listed()
	if v == nil {
		return at
	}

	if at.IsZero() {
		at = v.Posted
	}

	if i.canBegin(v.First) && (at.IsZero() || v.First.Before(at)) {
		at = v.First
	}

	return at
}

// canBegin reports whether a time the vendor's list gives can be the start:
// not after our first reading, and before the end that was read.
func (i *Incident) canBegin(at time.Time) bool {
	return !at.IsZero() && !at.After(i.StartedAt) && (i.Open() || at.Before(i.ResolvedAt))
}

// start is when the incident began, and whose word that is.
func (i *Incident) start() (time.Time, startKind) {
	if i.Detail.AlreadyOpen || i.Detail.LongRunning {
		switch at := i.Detail.VendorStarted; {
		case !at.IsZero():
			return at, startPage
		case i.Detail.AlreadyOpen:
			return time.Time{}, startUnknown
		}

		return i.StartedAt, startOurs
	}

	if !i.FromOfficial() {
		return i.StartedAt, startOurs
	}

	if from, _, ok := i.Window(); ok {
		return from, startStated
	}

	if v := i.listed(); v != nil && i.canBegin(v.ImpactStart) {
		return v.ImpactStart, startStated
	}

	if at := i.pageStart(); !at.IsZero() && !at.After(i.StartedAt) {
		return at, startPage
	}

	return i.StartedAt, startOurs
}

// StartByUs reports whether the start that is shown, of an open incident or a
// closed one, is our own reading.
func (i *Incident) StartByUs() bool {
	_, kind := i.start()

	return kind == startOurs
}

// end is when a closed incident ended. ours is set when that is our own
// reading and the page gave no end.
func (i *Incident) end() (at time.Time, ours bool) {
	if _, to, ok := i.Window(); ok {
		return to, false
	}

	if v := i.listed(); v != nil && i.Detail.OfficialResolvedAt.IsZero() && !i.hasImpact() {
		if from, _ := i.start(); v.Resolved.After(from) {
			return v.Resolved, false
		}
	}

	return i.ResolvedAt, i.FromOfficial() && i.Detail.DurationSource == DurationRead
}

// Ended is when a closed incident ended, as the pages give it, and zero while
// it is open.
func (i *Incident) Ended() time.Time {
	if i.Open() {
		return time.Time{}
	}

	at, _ := i.end()

	return at
}

// EndIsOurs reports whether the end shown for a closed incident read from the
// provider's page is our own reading.
func (i *Incident) EndIsOurs() bool {
	if i.Open() {
		return false
	}

	_, ours := i.end()

	return ours
}

// StartPosted reports whether the start the pages give is the time of the
// vendor's first post, which says nothing of when people were affected.
func (i *Incident) StartPosted() bool {
	at, kind := i.start()
	v := i.listed()

	return kind == startPage && v != nil && sameStarts(at, v.First)
}

// StartStated reports whether the start the pages give is the time the vendor
// says people were first affected.
func (i *Incident) StartStated() bool {
	_, kind := i.start()

	return kind == startStated
}

// StartRead reports whether the start the pages give for an incident of the
// provider's page is our own first reading of it.
func (i *Incident) StartRead() bool {
	_, kind := i.start()

	return kind == startOurs && i.FromOfficial()
}

// TimesListed reports whether a time the pages give comes from the vendor's
// list, and not from what was read with the status.
func (i *Incident) TimesListed() bool {
	if i.listed() == nil {
		return false
	}

	bare := *i
	bare.Detail.Vendor = nil

	a, _ := i.start()
	b, _ := bare.start()

	return !a.Equal(b) || !i.Ended().Equal(bare.Ended())
}

// SetVendor puts what the vendor's list says on the incident, and reports
// whether that changed anything; one with no key takes it off. Our own
// readings stay as they are: the start and the end we saw, and the timeline.
// The summary is written again only where a time in it is another one now.
func (i *Incident) SetVendor(v Vendor, now time.Time) bool {
	next := &v
	if v.Key == "" {
		next = nil
	}

	// A time ahead of our clock has not been.
	if latest := now.Add(endSlack); v.Resolved.After(latest) || v.ImpactEnd.After(latest) {
		v.Resolved, v.ImpactStart, v.ImpactEnd = time.Time{}, time.Time{}, time.Time{}
	}

	if i.Detail.Vendor.same(next) {
		return false
	}

	was := Summarise(i, now)
	i.Detail.Vendor = next

	if s := Summarise(i, now); s != was {
		i.Summary = s
	}

	return true
}

// SetVendor is Incident.SetVendor for an incident the manager holds. ok is
// true for an open one, which it returns a copy of.
func (m *Manager) SetVendor(id uint64, v Vendor, now time.Time) (inc Incident, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, lane := range []map[uint32]*state{m.st, m.other, m.long} {
		for _, s := range lane {
			for _, inc := range append([]*Incident{s.open}, s.parked...) {
				if inc != nil && inc.ID == id {
					inc.SetVendor(v, now)

					return clone(inc), true
				}
			}
		}
	}

	for _, set := range m.sets {
		for _, t := range set.tracks {
			if t.open.ID == id {
				t.open.SetVendor(v, now)

				return clone(t.open), true
			}
		}

		// A closed one may be opened again, and keeps its record then.
		for _, inc := range set.closed {
			if inc.ID == id {
				inc.SetVendor(v, now)
			}
		}
	}

	return Incident{}, false
}

// Rewindow gives a stored incident the times people were affected that the
// record held for it gives now, both zero where none is held: a window kept
// from an earlier reading is not shown. It reports whether that changed
// anything.
func (i *Incident) Rewindow(from, to time.Time) bool {
	was, changed := Summarise(i, i.ResolvedAt), false

	if d := &i.Detail; d.DurationSource == DurationImpact || !d.ImpactStart.IsZero() {
		start, end, source := from, to, DurationImpact
		if !to.After(from) || len(d.Periods) > 0 {
			start, end, source = time.Time{}, time.Time{}, DurationPosted

			switch {
			case d.DurationSource != DurationImpact:
				source = d.DurationSource
			case d.OfficialResolvedAt.IsZero():
				source = DurationRead
			}
		}

		changed = !d.ImpactStart.Equal(start) || !d.ImpactEnd.Equal(end) || d.DurationSource != source
		d.ImpactStart, d.ImpactEnd, d.DurationSource = start, end, source
	}

	if v := i.Detail.Vendor; v != nil && (!v.ImpactStart.Equal(from) || !v.ImpactEnd.Equal(to)) {
		next := *v
		next.ImpactStart, next.ImpactEnd = from, to
		i.Detail.Vendor, changed = &next, true
	}

	// The summary is written again only where a time in it is another one.
	if s := Summarise(i, i.ResolvedAt); s != was {
		i.Summary = s
	}

	return changed
}

// impactLine opens the line of the timeline that gives the window.
const impactLine = "The provider’s update puts the impact from "

// windowLine is that line for a window.
func windowLine(from, to time.Time) string {
	return impactLine + from.UTC().Format("15:04") + " to " + to.UTC().Format("15:04") + " UTC."
}

// sayWindow adds the line to the timeline of an incident that has just closed,
// where the pages give the window its updates state.
func (i *Incident) sayWindow(now time.Time) {
	from, to, ok := i.Window()
	if ok && from.Equal(i.Detail.ImpactStart) && to.Equal(i.Detail.ImpactEnd) {
		i.Detail.Timeline = append(i.Detail.Timeline, Entry{At: now, Text: windowLine(from, to), Tone: ToneOfficial})
	}
}

// ShownTimeline is the timeline the pages show: a stored line that gives
// another window than the incident's is left out.
func (i *Incident) ShownTimeline() []Entry {
	from, to, ok := i.Window()

	return slices.DeleteFunc(slices.Clone(i.Detail.Timeline), func(e Entry) bool {
		return strings.HasPrefix(e.Text, impactLine) && (!ok || e.Text != windowLine(from, to))
	})
}
