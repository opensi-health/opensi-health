package web

import (
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// dayBar is one bar of a history card: a day, its status, and what the bar
// says under the pointer. It holds no uptime: the bar of a provider we do
// not measure carries a status, not a number.
type dayBar struct {
	Date   time.Time
	Status status.Status
	Tip    string
}

// history is the card of a status page that shows one bar per day.
type history struct {
	ID   string // the section's id, which the in-page nav links to
	What string // what the bars are: "Uptime", "API endpoint answered" or "Status by day"
	Days []dayBar
}

// sinceFor is the first day we watched one service: its own first day with
// data, or the site's when we hold no data of its own.
func sinceFor(s *engine.Snapshot, v *engine.Service) time.Time {
	if days := KnownDays(v.Days); len(days) > 0 {
		return days[0].Date
	}

	return watchedSince(s)
}

// unmeasured reports whether a service has a status and no day of data of
// ours behind it: what we know of its past is its incidents.
func unmeasured(v *engine.Service) bool {
	return present(v) && v.Status != status.NoData && len(KnownDays(v.Days)) == 0
}

// historyOf is the history card of a service, or nil when it has no status
// and no day of data. What we measure shows our own days. A provider known
// through its official status page shows a status for each day we watched.
func historyOf(s *engine.Snapshot, v *engine.Service, now time.Time) *history {
	// The strip starts where the figures do (I40): a day before that has
	// only an incident of the provider's page, which the incident list shows.
	days := FigureStrip(v.Days)
	if len(days) == 0 {
		days = KnownDays(v.Days)
	}

	if len(days) > 0 {
		h := &history{ID: "uptime", What: figureTitle(v), Days: make([]dayBar, 0, len(days))}

		for _, d := range days {
			h.Days = append(h.Days, dayBar{Date: d.Date, Status: d.Status, Tip: d.Tip})
		}

		return h
	}

	if !unmeasured(v) {
		return nil
	}

	return &history{ID: "status-by-day", What: "Status by day", Days: statusDays(v, s.Incidents, sinceFor(s, v), now)}
}

// statusDays is one bar for each day from since to today, at most the days
// the site keeps, for a service we hold no day of data for. A day is as bad
// as the worst incident that touched it; an open incident runs to now. A day
// without an incident is operational.
func statusDays(v *engine.Service, incs []*incident.Incident, since, now time.Time) []dayBar {
	today := now.UTC().Truncate(24 * time.Hour)
	first := today.AddDate(0, 0, -(engine.DaySlots - 1))

	if day := since.UTC().Truncate(24 * time.Hour); !since.IsZero() && day.After(first) {
		first = day
	}

	if since.IsZero() || first.After(today) {
		first = today
	}

	// The bar says whose word it is: the provider's page, unless the status
	// is ours and the day's data has not arrived yet.
	from, none := ", from the official status page", "no incident reported by the official status page"
	if v.Source == engine.SourceMeasured {
		from, none = ", from our checks", "no incident recorded by our checks"
	}

	var out []dayBar

	for d := first; !d.After(today); d = d.Add(24 * time.Hour) {
		next := d.Add(24 * time.Hour)

		var (
			worst status.Status
			total time.Duration
		)

		for _, inc := range incs {
			if inc.ServiceID != v.Def.ID {
				continue
			}

			start, end := inc.StartedAt, inc.ResolvedAt
			if inc.Open() {
				end = now
			}

			if !start.Before(next) || !end.After(d) {
				continue
			}

			// Only the part of the incident inside this day is the day's.
			if start.Before(d) {
				start = d
			}

			if end.After(next) {
				end = next
			}

			worst = status.Worst(worst, inc.Severity)
			total += end.Sub(start)
		}

		bar := dayBar{Date: d, Status: status.Operational, Tip: d.Format("2 Jan") + ": " + none}

		if worst.Bad() {
			long := "for " + incident.Human(total)
			if total >= 24*time.Hour {
				long = "all day"
			}

			bar.Status = worst
			bar.Tip = d.Format("2 Jan") + ": " + strings.ToLower(worst.Label()) + " " + long + from
		}

		out = append(out, bar)
	}

	return out
}
