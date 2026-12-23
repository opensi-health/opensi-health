package web

import (
	"fmt"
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
	// NoData is set on an hour that was over before our first reading.
	NoData bool
}

// unwatched marks the hours wholly before since, our first reading of the
// service (I45). A zero since marks none.
func unwatched(hours []problemHour, since time.Time) {
	for i := range hours {
		hours[i].NoData = !since.IsZero() && !hours[i].At.Add(time.Hour).After(since)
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

// HourChart is the hourly graph, laid out in an 800x160 box: a line with the
// area under it, and what the hover script says for each hour.
type HourChart struct {
	Any   bool   // whether any hour had a problem
	Total string // all the problem minutes together, "" when there are none
	Line  string
	Area  string
	Hover string
	Ticks []string // five labels under the graph, oldest first
	// NoData says from when there is data, "" when every hour has it. Quiet
	// is the headline of a chart with no problem.
	NoData, Quiet string
}

const hourColour = "#B7791F"

// hourChart lays the hours out. The line sits on the base line where there
// was no problem and reaches the top where a whole hour had one.
func hourChart(hours []problemHour, now time.Time) HourChart {
	var (
		c     HourChart
		line  strings.Builder
		total int
		first = -1.0 // the x of the first hour with data
	)

	h := hover{Y: make([][]float64, 1), Value: make([][]string, 1), Name: []string{"problem"}, Colour: []string{hourColour}}
	n := len(hours)

	for i, hr := range hours {
		x := 800 * float64(i) / float64(n-1)
		y := 159 - float64(hr.Minutes)/60*150

		total += hr.Minutes

		say := "No problem"
		if hr.Minutes > 0 {
			say = fmt.Sprintf("%d min with a problem", hr.Minutes)
		}

		at := round(y / 160)

		if hr.NoData {
			// No line and no dot: there is nothing to draw.
			say, at = "No data", -1
		} else {
			if first < 0 {
				first = x
			}

			// One hour alone is no line: it is drawn as a short stroke.
			if first == x && i == n-1 {
				fmt.Fprintf(&line, "%.0f,%.1f ", x-8, y)
			}

			fmt.Fprintf(&line, "%.0f,%.1f ", x, y)
		}

		h.X = append(h.X, round(float64(i)/float64(n-1)))
		h.Y[0] = append(h.Y[0], at)
		h.Label = append(h.Label, hr.At.Format("15:04 UTC"))
		h.Value[0] = append(h.Value[0], say)
	}

	c.Line = strings.TrimSpace(line.String())
	start := "0"
	if len(hours) > 0 && hours[0].NoData && c.Line != "" {
		start = strings.SplitN(c.Line, ",", 2)[0]

		for _, hr := range hours {
			if !hr.NoData {
				c.NoData = "No data before " + hr.At.Format("2 Jan 15:04 UTC") + "."

				break
			}
		}
	}

	c.Area = start + ",159 " + c.Line + " 800,159"
	c.Quiet = "No problem in the last 24 hours"
	c.Hover = h.String()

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
		c.Quiet = "No problem since we started watching at " + first.UTC().Format("15:04 UTC")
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

	c := hourChart(hours, now)

	c.since(since, now)

	return &c
}
