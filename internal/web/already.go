package web

import (
	"slices"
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
	lateNote        = "already open when we first recorded it"

	fullDay     = "2 Jan 2006"
	stampLayout = "2 Jan 2006, 15:04 UTC"
)

// longDaysMin is how many days a regional event is open before it is long-running.
const longDaysMin = int(incident.LongRunningAfter / (24 * time.Hour))

// longRule is said over the long-running events of the incident list.
var longRule = "Open for more than " + strconv.Itoa(longDaysMin) +
	" days in part of a service’s regions. Not counted as down."

// apartStart reports whether the start of inc is not our own reading.
func apartStart(inc *incident.Incident) bool { return inc.Detail.AlreadyOpen || inc.Detail.LongRunning }

// late reports whether the record of inc was made a day or more after the
// provider's start.
func late(inc *incident.Incident) bool {
	at, known := inc.Began()

	return known && inc.StartedAt.Sub(at) >= 24*time.Hour
}

// lateLong is late for a long-running event of a service that we already
// watched: it was open before our record of it, but not before we watched.
func lateLong(inc *incident.Incident) bool {
	return inc.Detail.LongRunning && !inc.Detail.AlreadyOpen && late(inc)
}

// vendorStart follows a duration counted from the provider's start: "since"
// is for one still running.
func vendorStart(inc *incident.Incident) string {
	running, posted := inc.Open() && !inc.Recovering(), inc.StartPosted()

	switch {
	case running && posted:
		return "since the provider first posted it"
	case posted:
		return "from when the provider first posted it"
	case running:
		return "since the provider’s start time"
	}

	return "from the provider’s start time"
}

// openedText is a line of an incident's timeline as the page shows it. The
// one that says when we opened the record of an incident that began a day or
// more before must not read as if the incident began then.
func openedText(inc *incident.Incident, text string) string {
	if !late(inc) || !strings.HasPrefix(text, "Incident opened: ") {
		return text
	}

	return "We recorded it once the page had listed it on " + strconv.Itoa(incident.OpenAfter) + " readings in a row. It was already open."
}

// openLine is what the "is it down" page says of the open incident it links:
// "since 24 Dec, 03:30 UTC, 7 h 32 min so far", and of one with no problem at
// the last reading "that began 24 Dec, 03:30 UTC: no problem since 11:02 UTC".
func openLine(inc *incident.Incident, now time.Time) string {
	at, known := inc.Began()

	if inc.Recovering() {
		if !known {
			return "that was " + alreadyOpenNote + " on " + listDay(inc.StartedAt, now) + ": " + quietSince(inc)
		}

		return "that began " + listDay(at, now) + ", " + at.UTC().Format("15:04 UTC") + ": " + quietSince(inc)
	}

	line := "since before we started watching on " + listDay(inc.StartedAt, now)
	if known {
		line = "since " + listDay(at, now) + ", " + at.UTC().Format("15:04 UTC") + ", " + inc.DurationWords(now) + " so far"
	}

	return line
}

// quietSince says since when a recovering incident shows no problem.
func quietSince(inc *incident.Incident) string {
	what := "no problem since "
	if inc.Detail.VendorID != "" {
		what = "the official status page has not listed it as open since "
	}

	return what + inc.Detail.RecoveringSince.UTC().Format("15:04 UTC")
}

// listDay is a day in a list: with the year only when it is not this one.
func listDay(at, now time.Time) string {
	at = at.UTC()
	if at.Year() != now.UTC().Year() {
		return at.Format(fullDay)
	}

	return at.Format("2 Jan")
}

// rowStart is startNote as a list of now has it: a start on the day itself
// has its time.
func rowStart(inc *incident.Incident, now time.Time) string {
	_, known := inc.Began()

	return startNote(inc, func(t time.Time) string {
		day := listDay(t, now)
		if known && t.UTC().Format(fullDay) == now.UTC().Format(fullDay) {
			day += ", " + t.UTC().Format("15:04 UTC")
		}

		return day
	})
}

// startNote is what a list says of the start of an incident apartStart
// reports, its days written by day.
func startNote(inc *incident.Incident, day func(time.Time) string) string {
	at, known := inc.Began()

	switch {
	case !known:
		return "Already open when we started watching on " + day(inc.StartedAt)
	case lateLong(inc) && inc.Open():
		return "Open since " + day(at) + ", " + lateNote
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

	return rowStart(inc, now)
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
		// The summary above says that it was open before we watched.
		return "started " + at.UTC().Format(stampLayout)
	}

	// The time of the first post is called one: it says when the provider
	// wrote, not when people were affected.
	line := "started " + at.UTC().Format(stampLayout)
	if inc.StartPosted() {
		line = "posted " + at.UTC().Format(stampLayout)
	}

	if lateLong(inc) {
		return line + " · " + lateNote + " on " + inc.StartedAt.UTC().Format(fullDay)
	}

	// Where the page gave no start of its own, this one is ours, and is said
	// to be.
	if inc.StartRead() && !inc.Detail.LongRunning {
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
// provider's start time, and so is labelled as such. One counted from its
// first post to the post that closed it is labelled by those (AsPosted).
func fromVendor(inc *incident.Incident) bool {
	at, known := inc.Began()
	_, _, stated := inc.Window()

	return known && (apartStart(inc) || at.Before(inc.StartedAt)) && !stated && !(inc.AsPosted() && inc.StartPosted()) &&
		(inc.Open() || inc.Detail.DurationSource != incident.DurationImpact)
}

// LongEvent is one open long-running regional event as the pages list it.
type LongEvent struct {
	Service, Title, Since, URL string
}

// openLong is the open long-running events of a service, the one that began
// first ahead.
func openLong(v *engine.Service) []*incident.Incident {
	switch {
	case len(v.LongEvents) > 0:
		return v.LongEvents
	case v.LongRunning != nil:
		return []*incident.Incident{v.LongRunning}
	}

	return nil
}

// eventTitle is one event's title: its own, or else the page's live one.
func eventTitle(v *engine.Service, inc *incident.Incident) string {
	if inc.Detail.OfficialTitle != "" {
		return inc.Detail.OfficialTitle
	}

	return v.LongRunningMsg
}

// longRegionsOf says where the open long-running events of a service are:
// the places of all of them, each once.
func longRegionsOf(v *engine.Service) string {
	var places []string

	for _, inc := range openLong(v) {
		if r := inc.Detail.LongRegions; r != "" && !slices.Contains(places, r) {
			places = append(places, r)
		}
	}

	return joinAnd(places)
}

// longEventsOf is the open long-running events of a service, each by its own
// name and start.
func longEventsOf(v *engine.Service) []LongEvent {
	var out []LongEvent

	for _, inc := range openLong(v) {
		title := eventTitle(v, inc)
		if title == "" {
			title = incident.Title(inc)
		}

		out = append(out, LongEvent{Service: v.Def.FullName(), Title: strings.TrimRight(title, "."), Since: eventSince(inc), URL: incidentPath(inc)})
	}

	return out
}

// eventSince is what a long-running event says of its start: since when it
// has been open, by the provider's word.
func eventSince(inc *incident.Incident) string {
	if at, known := inc.Began(); known {
		return "Open since " + at.UTC().Format(fullDay)
	}

	return longSince(inc)
}

// longEvents is one row for each open long-running event.
func longEvents(s *engine.Snapshot) []LongEvent {
	var out []LongEvent

	for _, v := range s.Services {
		out = append(out, longEventsOf(v)...)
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
