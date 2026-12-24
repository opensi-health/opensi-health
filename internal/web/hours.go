package web

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// hoursShown is how many hours the hourly graph of a status page covers.
const hoursShown = 24

// problemHour is one hour of the hourly graph: how many of its minutes had an
// incident, and the worst status among them.
type problemHour struct {
	At      time.Time // the start of the hour, UTC
	Minutes int
	Worst   status.Status
	// NoData is set on an hour that was over before our first reading, and on
	// one with no problem of which we read less than half.
	NoData bool
	// Unread is how many of its minutes we have no reading of.
	Unread int
}

// unwatched marks the hours wholly before since, our first reading of the
// service (I45). A zero since marks none.
func unwatched(hours []problemHour, since time.Time) {
	for i := range hours {
		hours[i].NoData = !since.IsZero() && !hours[i].At.Add(time.Hour).After(since)
	}
}

// unread marks what we could not read ourselves: a gap says nothing of the
// service, so an hour that is mostly gap has no data, not "no problem".
func unread(hours []problemHour, gaps []incident.Period, now time.Time) {
	for i := range hours {
		h := &hours[i]
		if h.NoData {
			continue
		}

		to := h.At.Add(time.Hour)
		if to.After(now) {
			to = now
		}

		gap := incident.Covered(gaps, h.At, to)
		h.Unread = int(gap.Round(time.Minute) / time.Minute)
		h.NoData = h.Minutes == 0 && h.Unread > 0 && 2*gap >= to.Sub(h.At)
	}
}

// problemHours is the last hoursShown hours of one service, the hour of now
// last. An hour's minutes are those an incident covered; an open incident
// runs to now, and the hour that is not over yet is counted up to now. It is
// made of the incidents alone, so it reads the same for a provider we call
// and for one we know only from its status page.
func problemHours(incs []*incident.Incident, service uint32, now time.Time) []problemHour {
	now = now.UTC()
	last := now.Truncate(time.Hour)
	out := make([]problemHour, hoursShown)

	for i := range out {
		from := last.Add(-time.Duration(hoursShown-1-i) * time.Hour)

		to := from.Add(time.Hour)
		if to.After(now) {
			to = now
		}

		h := problemHour{At: from}

		var spans []incident.Period

		for _, inc := range incs {
			if inc.ServiceID != service {
				continue
			}

			if own := inc.CountedSpans(now); incident.Covered(own, from, to) > 0 {
				spans = append(spans, own...)
				h.Worst = status.Worst(h.Worst, inc.Severity)
			}
		}

		// Time two incidents share is one time.
		covered := incident.Covered(spans, from, to)

		if h.Minutes = int(covered.Round(time.Minute) / time.Minute); h.Minutes > 60 {
			h.Minutes = 60
		}

		out[i] = h
	}

	return out
}

// HourChart is the hourly graph: one bar for each hour, as tall as the part
// of it that had a problem.
type HourChart struct {
	Any   bool   // whether any hour had a problem
	Total string // all the problem minutes together, "" when there are none
	Bars  []HourBar
	Ticks []string // five labels under the graph, oldest first
	// NoData says from when there is data and how much of the time after
	// that we have no reading of, "" when there is a reading of all of it.
	// Quiet is the headline of a chart with no problem.
	NoData, Quiet string
}

// HourBar is one hour of the graph.
type HourBar struct {
	Height int           // percent of the hour
	Status status.Status // the worst of the hour; NoData before our first reading
	Tip    string        // "11:00 UTC · 10 min with a problem"
}

// hourChart lays the hours out. A bar has no height where there was no
// problem and reaches the top where a whole hour had one.
func hourChart(hours []problemHour) HourChart {
	var (
		c             HourChart
		total, unread int
	)

	n := len(hours)

	for _, hr := range hours {
		total += hr.Minutes
		unread += hr.Unread

		bar := HourBar{Height: int(math.Round(float64(hr.Minutes) / 60 * 100)), Status: status.Operational}
		say := "No problem"

		switch {
		case hr.NoData:
			bar.Height, bar.Status, say = 0, status.NoData, "No data"
		case hr.Minutes > 0:
			bar.Status, say = hr.Worst, fmt.Sprintf("%d min with a problem", hr.Minutes)
		case hr.Unread > 0:
			say = fmt.Sprintf("No problem recorded, no reading for %d min", hr.Unread)
		}

		bar.Tip = hr.At.Format("15:04 UTC") + " · " + say
		c.Bars = append(c.Bars, bar)
	}

	if n > 0 && hours[0].NoData {
		for _, hr := range hours {
			if !hr.NoData {
				c.NoData = "No data before " + hr.At.Format("2 Jan 15:04 UTC") + "."

				break
			}
		}
	}

	c.Quiet = "No problem in the last 24 hours"

	if unread > 0 {
		c.Quiet = "No problem recorded"
		c.NoData = strings.TrimSpace(c.NoData + " We have no reading for " + incident.Human(time.Duration(unread)*time.Minute) + " of this time.")
	}

	if total > 0 {
		c.Any, c.Total = true, incident.Human(time.Duration(total)*time.Minute)
	}

	for _, i := range []int{0, 6, 12, 18} {
		if i < n {
			c.Ticks = append(c.Ticks, hours[i].At.Format("15:04"))
		}
	}

	c.Ticks = append(c.Ticks, "Now")

	return c
}

// since words the headline of a quiet chart of a service first read under a
// day ago: it has not been watched for the last 24 hours.
func (c *HourChart) since(first, now time.Time) {
	if !first.IsZero() && now.Sub(first) < 24*time.Hour {
		c.Quiet = strings.TrimSuffix(c.Quiet, " in the last 24 hours") + " since we started watching at " + first.UTC().Format("15:04 UTC")
	}
}

// hoursOf is the hourly graph of a service's page, or nil for a service that
// has no status: with nothing known about it, a flat line would say "no
// problem", which nobody checked.
func hoursOf(s *engine.Snapshot, v *engine.Service, now time.Time) *HourChart {
	if !present(v) || v.Status == status.NoData {
		return nil
	}

	since := sinceFor(s, v)
	hours := problemHours(s.Incidents, v.Def.ID, now)
	unwatched(hours, since)
	unread(hours, v.Gaps, now)

	c := hourChart(hours)

	c.since(since, now)

	return &c
}
