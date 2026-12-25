package sites

import (
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// State is what we last knew of a site. Our own check has its own words: a
// website that responds is not a product that works, so no state of ours is
// called "Operational" or "up".
type State uint8

// The states. The first group is our own check's, the second what the site's
// own status page says. The numbers are stored.
const (
	Unknown      State = 0
	Answering    State = 1
	NotAnswering State = 2
	TurnedAway   State = 3

	PageOperational State = 11
	PageDegraded    State = 12
	PagePartial     State = 13
	PageMajor       State = 14
	PageMaintenance State = 15
	PageUnread      State = 16
)

// AnswersError is NotAnswering in the words for a site that does answer, with
// an error. Pages show it; it is never stored, and its slug is the same.
const AnswersError State = 4

// shown is the state of a site as its page says it. The lock is held.
func (st *site) shown() State {
	if st.h.State == NotAnswering && strings.HasPrefix(st.why, httpReason) {
		return AnswersError
	}

	return st.h.State
}

// Label is the state in words.
func (s State) Label() string {
	switch s {
	case Answering:
		return "Answering"
	case NotAnswering:
		return "Not answering"
	case AnswersError:
		return "Answers with an error"
	case TurnedAway:
		return "No reading"
	case PageOperational:
		return "Operational"
	case PageDegraded:
		return "Degraded"
	case PagePartial:
		return "Partial outage"
	case PageMajor:
		return "Major outage"
	case PageMaintenance:
		return "Maintenance"
	case PageUnread:
		return "Could not be read"
	}

	return "Not checked yet"
}

// Slug is the state as the data API gives it.
func (s State) Slug() string {
	switch s {
	case Answering:
		return "answering"
	case NotAnswering, AnswersError:
		return "not_answering"
	case TurnedAway:
		return "no_reading"
	case PageOperational:
		return "operational"
	case PageDegraded:
		return "degraded"
	case PagePartial:
		return "partial_outage"
	case PageMajor:
		return "major_outage"
	case PageMaintenance:
		return "maintenance"
	case PageUnread:
		return "unread"
	}

	return "unknown"
}

// Colour is the slug of the status whose colour the state is shown in. A
// state that says nothing of the site has that of no data.
func (s State) Colour() string {
	switch s {
	case Answering, PageOperational:
		return "operational"
	case PageDegraded:
		return "degraded"
	case PagePartial:
		return "partial-outage"
	case NotAnswering, AnswersError, PageMajor:
		return "major-outage"
	}

	return "no-data"
}

// Bad reports whether the state is one people asked to be told about.
func (s State) Bad() bool {
	return s == NotAnswering || s == AnswersError || s == PageDegraded || s == PagePartial || s == PageMajor
}

// pageState reads a status page's state.
func pageState(s string) State {
	switch s {
	case probe.OfficialOperational:
		return PageOperational
	case probe.OfficialDegraded:
		return PageDegraded
	case probe.OfficialPartial:
		return PagePartial
	case probe.OfficialMajor:
		return PageMajor
	case probe.OfficialMaintenance:
		return PageMaintenance
	}

	return PageUnread
}

// Reading is what one check says.
type Reading uint8

// The readings.
const (
	NoReading Reading = iota
	DidAnswer
	DidFail
)

// The rules of a change of state.
const (
	failsNeeded   = 3
	answersNeeded = 2
	refusalsMore  = 3
	unreadsNeeded = 3

	firstRetry  = 30 * time.Second
	secondRetry = 60 * time.Second
	// alertAfter is the least time between the first failure and an alert.
	alertAfter = 60 * time.Second

	longFail     = time.Hour
	veryLongFail = 24 * time.Hour
	// giveUp is how long a site may fail, or go unopened, before its checks
	// stop.
	giveUp = 30 * 24 * time.Hour
	// goneAfter is how long a stopped site keeps its page.
	goneAfter = 30 * 24 * time.Hour
	// unreadAfter is how long a status page may be unreadable before our own
	// check takes its place.
	unreadAfter = 7 * 24 * time.Hour
)

// Change is what a check changed.
type Change uint8

// The changes.
const (
	NoChange    Change = iota
	Moved              // the state is another one; nobody is told
	Began              // a time of trouble began
	Worsened           // it goes on, and is worse than it was at any time before
	Ended              // it ended
	EndedUnseen        // it can no longer be seen whether it goes on
)

// health is the state of one site and the row of checks that may change it.
type health struct {
	State State
	Since time.Time
	// worst is the worst state of the time of trouble that goes on.
	worst State

	fails, oks, nos     int
	firstFail, firstRow time.Time // of the row of failures, and of answers or refusals
}

// see applies one reading of our own check. While our own connection is in
// doubt (trusted is false) nothing changes state and nothing is counted. When
// a time of trouble began or ended is the time returned.
func (h *health) see(r Reading, at time.Time, trusted bool) (Change, time.Time) {
	if !trusted {
		return NoChange, time.Time{}
	}

	switch r {
	case DidFail:
		h.oks, h.nos = 0, 0

		if h.fails == 0 {
			h.firstFail = at
		}

		h.fails++

		if h.State == NotAnswering || h.fails < failsNeeded || at.Sub(h.firstFail) < alertAfter {
			return NoChange, time.Time{}
		}

		h.State, h.Since, h.worst = NotAnswering, h.firstFail, NotAnswering

		return Began, h.firstFail
	case DidAnswer:
		h.fails, h.nos = 0, 0

		if h.State == Answering {
			return NoChange, time.Time{}
		}

		if h.oks == 0 {
			h.firstRow = at
		}

		h.oks++

		if h.State != NotAnswering {
			h.State, h.Since, h.oks = Answering, at, 0

			return Moved, at
		}

		if h.oks < answersNeeded {
			return NoChange, time.Time{}
		}

		h.State, h.Since, h.oks = Answering, h.firstRow, 0

		return Ended, h.firstRow
	}

	h.fails, h.oks = 0, 0

	if h.State == TurnedAway {
		return NoChange, time.Time{}
	}

	if h.nos == 0 {
		h.firstRow = at
	}

	h.nos++

	// The first answer of all is taken as it is.
	if h.nos < refusalsMore && h.State != Unknown {
		return NoChange, time.Time{}
	}

	was := h.State
	h.State, h.Since, h.nos = TurnedAway, h.firstRow, 0

	if was == NotAnswering {
		return EndedUnseen, h.firstRow
	}

	return Moved, h.firstRow
}

// hear applies one reading of a status page. PageUnread is a page that could
// not be read.
func (h *health) hear(s State, at time.Time, trusted bool) (Change, time.Time) {
	was := h.State

	if s == PageUnread {
		if !trusted || was == PageUnread {
			return NoChange, time.Time{}
		}

		if h.nos == 0 {
			h.firstRow = at
		}

		h.nos++

		if h.nos < unreadsNeeded && was != Unknown {
			return NoChange, time.Time{}
		}

		h.State, h.Since, h.nos = PageUnread, h.firstRow, 0

		if was.Bad() {
			return EndedUnseen, h.firstRow
		}

		return Moved, h.firstRow
	}

	h.nos = 0

	if s == was {
		return NoChange, time.Time{}
	}

	h.State, h.Since = s, at

	switch {
	case s.Bad() && !was.Bad():
		h.worst = s

		return Began, at
	case s.Bad() && s > h.worst:
		h.worst = s

		return Worsened, at
	case was.Bad() && !s.Bad():
		return Ended, at
	}

	return Moved, at
}

// wait is how long until the next check, given the usual interval.
func (h *health) wait(every time.Duration, now time.Time) time.Duration {
	if h.State != NotAnswering {
		switch h.fails {
		case 0:
			return every
		case 1:
			return firstRetry
		case 2:
			return secondRetry
		}

		return every
	}

	// An answer after a failure is checked soon: two in a row end it.
	if h.oks > 0 {
		return secondRetry
	}

	switch down := now.Sub(h.Since); {
	case down >= veryLongFail:
		return max(every, time.Hour)
	case down >= longFail:
		return max(every, 15*time.Minute)
	}

	return every
}

// States are the states a site can be in, the one before its first check last.
var States = []State{Answering, NotAnswering, TurnedAway, PageOperational, PageDegraded, PagePartial, PageMajor, PageMaintenance, PageUnread, Unknown}

// StateOf reads a state back from its slug.
func StateOf(slug string) State {
	for _, s := range States {
		if s.Slug() == slug {
			return s
		}
	}

	return Unknown
}
