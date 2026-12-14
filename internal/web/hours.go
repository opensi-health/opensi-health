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

		var covered time.Duration

		for _, inc := range incs {
			if inc.ServiceID != service {
				continue
			}

			a, b := inc.StartedAt, inc.ResolvedAt
			if inc.Open() {
				b = now
			}

			if a.Before(from) {
				a = from
			}

			if b.After(to) {
				b = to
			}

			if b.After(a) {
				covered += b.Sub(a)
				h.Worst = status.Worst(h.Worst, inc.Severity)
			}
		}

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
}

const hourColour = "#B7791F"

// hourChart lays the hours out. The line sits on the base line where there
// was no problem and reaches the top where a whole hour had one.
func hourChart(hours []problemHour, now time.Time) HourChart {
	var (
		c     HourChart
		line  strings.Builder
		total int
	)

	h := hover{Y: make([][]float64, 1), Value: make([][]string, 1), Name: []string{"problem"}, Colour: []string{hourColour}}
	n := len(hours)

	for i, hr := range hours {
		x := 800 * float64(i) / float64(n-1)
		y := 159 - float64(hr.Minutes)/60*150

		fmt.Fprintf(&line, "%.0f,%.1f ", x, y)

		total += hr.Minutes

		say := "No problem"
		if hr.Minutes > 0 {
			say = fmt.Sprintf("%d min with a problem", hr.Minutes)
		}

		h.X = append(h.X, round(float64(i)/float64(n-1)))
		h.Y[0] = append(h.Y[0], round(y/160))
		h.Label = append(h.Label, hr.At.Format("15:04 UTC"))
		h.Value[0] = append(h.Value[0], say)
	}

	c.Line = strings.TrimSpace(line.String())
	c.Area = "0,159 " + c.Line + " 800,159"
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

// hoursOf is the hourly graph of a service's page, or nil for a service that
// has no status: with nothing known about it, a flat line would say "no
// problem", which nobody checked.
func hoursOf(s *engine.Snapshot, v *engine.Service, now time.Time) *HourChart {
	if !present(v) || v.Status == status.NoData {
		return nil
	}

	c := hourChart(problemHours(s.Incidents, v.Def.ID, now), now)

	return &c
}
