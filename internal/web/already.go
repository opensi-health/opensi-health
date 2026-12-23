package web

import (
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// What the pages say of the start of an incident we did not see begin: one
// that was already open when we started watching (I46), and a long-running
// regional event (I47). Its start is the provider's, never our own reading.

const (
	alreadyOpenNote = "already open when we started watching"
	sinceVendor     = "since the provider’s start time"

	fullDay     = "2 Jan 2006"
	stampLayout = "2 Jan 2006, 15:04 UTC"
)

// longRule is said over the long-running events of the home board.
var longRule = "Open for more than " + strconv.Itoa(int(incident.LongRunningAfter/(24*time.Hour))) +
	" days in part of a provider’s regions. Not counted as down."

// apartStart reports whether the start of inc is not our own reading.
func apartStart(inc *incident.Incident) bool { return inc.Detail.AlreadyOpen || inc.Detail.LongRunning }

// listDay is a day in a list: with the year only when it is not this one.
func listDay(at, now time.Time) string {
	at = at.UTC()
	if at.Year() != now.UTC().Year() {
		return at.Format(fullDay)
	}

	return at.Format("2 Jan")
}

// startNote is what a list says of the start of an incident apartStart
// reports, its days written by day.
func startNote(inc *incident.Incident, day func(time.Time) string) string {
	at, known := inc.Began()

	switch {
	case !known:
		return "Already open when we started watching on " + day(inc.StartedAt)
	case !inc.Detail.AlreadyOpen && inc.Open():
		return "Open since " + day(at)
	case !inc.Detail.AlreadyOpen:
		return "Started " + day(at)
	case inc.Open():
		return "Open since " + day(at) + ", " + alreadyOpenNote
	}

	return "Started " + day(at) + ", " + alreadyOpenNote
}

// openSince is the line of an open incident in the admin's list.
func openSince(inc *incident.Incident, now time.Time) string {
	if !apartStart(inc) {
		return "Open since " + inc.CountStart().UTC().Format(stampLayout)
	}

	return startNote(inc, func(t time.Time) string { return listDay(t, now) })
}

// longSince is startNote with every day in full, as a notice says it.
func longSince(inc *incident.Incident) string {
	return startNote(inc, func(t time.Time) string { return t.UTC().Format(fullDay) })
}

// startedLine is what an incident's page says of its start.
func startedLine(inc *incident.Incident) string {
	at, known := inc.Began()
	watched := alreadyOpenNote + " on " + inc.StartedAt.UTC().Format(fullDay)

	switch {
	case !known:
		return watched
	case inc.Detail.AlreadyOpen:
		return "started " + at.UTC().Format(stampLayout) + " · " + watched
	}

	line := "started " + at.UTC().Format(stampLayout)
	// Where the page gave no start of its own, this one is ours, and is said
	// to be.
	if inc.FromOfficial() && !inc.Detail.LongRunning &&
		(inc.Detail.VendorStarted.IsZero() || inc.Detail.VendorStarted.After(inc.StartedAt)) {
		line += " (our first reading of it)"
	}

	// The provider's start, and beside it when we first saw it.
	if inc.StartedAt.Sub(at) >= time.Minute && !inc.Detail.LongRunning {
		layout := "15:04 UTC"
		if at.UTC().Format(fullDay) != inc.StartedAt.UTC().Format(fullDay) {
			layout = stampLayout
		}

		line += " · we first read it at " + inc.StartedAt.UTC().Format(layout)
	}

	return line
}

// fromVendor reports whether the duration shown for inc is counted from the
// provider's start time, and so is labelled as such.
func fromVendor(inc *incident.Incident) bool {
	at, known := inc.Began()

	return known && (apartStart(inc) || at.Before(inc.StartedAt)) &&
		(inc.Open() || inc.Detail.DurationSource != incident.DurationImpact)
}

// LongEvent is one open long-running regional event as the pages list it.
type LongEvent struct {
	Service, Title, Since, URL string
}

// longEventOf is the open long-running event of a service, or nil.
func longEventOf(v *engine.Service) *LongEvent {
	inc := v.LongRunning
	if inc == nil {
		return nil
	}

	title := v.LongRunningMsg
	if title == "" {
		title = inc.Detail.OfficialTitle
	}

	if title == "" {
		title = incident.Title(inc)
	}

	return &LongEvent{Service: v.Def.FullName(), Title: strings.TrimRight(title, "."), Since: eventSince(inc), URL: incidentPath(inc)}
}

// eventSince is what a long-running event says of its start: since when it
// has been open, by the provider's word.
func eventSince(inc *incident.Incident) string {
	if at, known := inc.Began(); known {
		return "Open since " + at.UTC().Format(fullDay)
	}

	return longSince(inc)
}

// longEvents is one row for each service with an open long-running event.
func longEvents(s *engine.Snapshot) []LongEvent {
	var out []LongEvent

	for _, v := range s.Services {
		if e := longEventOf(v); e != nil {
			out = append(out, *e)
		}
	}

	return out
}

// longOf is the long-running events of a service that the snapshot lists,
// open or resolved.
func longOf(s *engine.Snapshot, v *engine.Service) []*incident.Incident {
	var out []*incident.Incident

	for _, inc := range s.LongRunning {
		if inc.ServiceID == v.Def.ID {
			out = append(out, inc)
		}
	}

	return out
}

// otherIncidents makes a sentence that says there was no incident true of a
// service with a long-running event: there was no other one.
func otherIncidents(sentence string, long bool) string {
	if !long {
		return sentence
	}

	return strings.NewReplacer(
		"No incidents", "No other incidents",
		"No incident ", "No other incident ",
		"none in the", "no other in the",
		"None in the", "No other in the",
		"reported none", "reported no other",
		"recorded none", "recorded no other",
		"no incident reported", "no other incident reported",
		"no incident recorded", "no other incident recorded",
	).Replace(sentence)
}

// markLongDays says "no other incident" on the days of a status-by-day card
// that a long-running event covered.
func markLongDays(days []dayBar, long []*incident.Incident, now time.Time) []dayBar {
	for i, d := range days {
		for _, inc := range long {
			from, known := inc.Began()
			if !known {
				from = inc.StartedAt
			}

			end := inc.ResolvedAt
			if inc.Open() {
				end = now
			}

			if from.Before(d.Date.Add(24*time.Hour)) && end.After(d.Date) {
				days[i].Tip = otherIncidents(d.Tip, true)

				break
			}
		}
	}

	return days
}
