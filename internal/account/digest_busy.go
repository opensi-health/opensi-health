package account

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A week with many incidents. A line on each is a mail nobody reads: it tells
// the few that were worst, one short line per service for the rest, and links
// the list on the site that has them all.

const (
	// digestWorst is how many incidents a mail tells in full. A week with no
	// more than these is told whole.
	digestWorst = 3
	// digestRest is how many services get a line of their own for the rest;
	// further ones are named in one line.
	digestRest = 8
	// incidentList is the site's page with every incident.
	incidentList = "/incidents"
)

// busy is what both parts of the mail say of such a week.
type busy struct {
	subject, intro        string
	worstTitle, restTitle string
	worst, rest           []mailtpl.Row
}

// Join adds another service to an incident of a page they share, one with the
// same start and end (SameFacts). Where the two are not shown alike, it says
// how each is; the line's own level is the worse one's.
func (i *DigestIncident) Join(o DigestIncident) {
	if i.Shown != o.Shown {
		if !i.apart {
			i.Shown, i.apart = i.Services()+": "+i.Shown, true
		}

		i.Shown += " " + o.Service + ": " + o.Shown
	}

	i.Also = append(i.Also, o.Service)
	i.Level, i.InWeek, i.Minor = max(i.Level, o.Level), max(i.InWeek, o.InWeek), i.Minor && o.Minor
}

// SameFacts reports whether one line can speak for both: what it says of the
// times, and of the limits of what is known, is true of each. A line that
// told one's duration or start for the other would be wrong for it.
func (i *DigestIncident) SameFacts(o DigestIncident) bool {
	return i.Started.Equal(o.Started) && i.Open == o.Open && i.Recovering == o.Recovering && i.Lasted == o.Lasted &&
		i.Earlier == o.Earlier && i.AlreadyOpen == o.AlreadyOpen && i.StartRead == o.StartRead && i.EndRead == o.EndRead &&
		i.Model == o.Model && i.ByPage == o.ByPage &&
		(!i.AlreadyOpen || i.FirstSeen.UTC().Truncate(24*time.Hour).Equal(o.FirstSeen.UTC().Truncate(24*time.Hour)))
}

// badness is how bad an incident counts here. One the provider marks as minor
// comes after every other.
func badness(i DigestIncident) int {
	if i.Minor {
		return -1
	}

	return int(i.Level)
}

// worse orders two incidents: the worse, then the longer in the week, then the
// newer.
func worse(a, b DigestIncident) int {
	switch {
	case badness(a) != badness(b):
		return badness(b) - badness(a)
	case a.InWeek != b.InWeek:
		if a.InWeek > b.InWeek {
			return -1
		}

		return 1
	}

	return b.Started.Compare(a.Started)
}

// busyWeek is the short account of a week with more incidents than a mail
// tells in full, or nil for a week it can tell whole.
func busyWeek(f DigestFacts) *busy {
	if len(f.Incidents) <= digestWorst {
		return nil
	}

	sorted := slices.Clone(f.Incidents)
	slices.SortStableFunc(sorted, worse)

	var (
		b       = &busy{worstTitle: "The worst, one for each service", restTitle: "The rest, by service"}
		all     = map[string]bool{}
		in      = map[string]bool{} // services with a line among the worst
		left    []DigestIncident
		earlier int
		unknown bool
	)

	for _, inc := range sorted {
		names, told := append([]string{inc.Service}, inc.Also...), false
		for _, s := range names {
			all[s], told = true, told || in[s]
		}

		if inc.Earlier {
			earlier++
			unknown = unknown || (inc.AlreadyOpen && inc.Started.IsZero() && !inc.FirstSeen.Before(f.From))
		}

		// One per service, so that one bad week of one does not hide the others.
		if len(b.worst) < digestWorst && !told {
			for _, s := range names {
				in[s] = true
			}

			b.worst = append(b.worst, incidentRow(inc, f.To))

			continue
		}

		left = append(left, inc)
	}

	n, where := plural(len(sorted), "incident", "incidents"), plural(len(all), "service", "services")
	// Those that began earlier are not of these 7 days, as in a shorter week.
	began := "that began earlier"
	if unknown {
		began = "already open"
	}

	b.subject = weekCount(len(sorted)-earlier, earlier, began)

	// Of two that are as bad and were open as long, neither is the worst.
	tied := slices.ContainsFunc(sorted[1:], func(o DigestIncident) bool {
		return badness(o) == badness(sorted[0]) && o.InWeek == sorted[0].InWeek && o.Services() != sorted[0].Services()
	})
	if !tied {
		b.subject += ", worst at " + sorted[0].Services()
	}

	b.intro = n + " at " + where + "."

	switch {
	case unknown:
		b.intro += " " + strconv.Itoa(earlier) + " began earlier, or before we started watching."
	case earlier > 0:
		b.intro += " " + strconv.Itoa(earlier) + " began earlier."
	}

	b.rest = restRows(left)

	return b
}

// restRows is one short line for each service: the worst first, then the one
// with the most. left is sorted by worse.
func restRows(left []DigestIncident) []mailtpl.Row {
	var (
		order []string
		by    = map[string][]DigestIncident{}
	)

	for _, inc := range left {
		name := inc.Services()
		if by[name] == nil {
			order = append(order, name)
		}

		by[name] = append(by[name], inc)
	}

	slices.SortStableFunc(order, func(x, y string) int {
		if a, b := badness(by[x][0]), badness(by[y][0]); a != b {
			return b - a
		}

		return len(by[y]) - len(by[x])
	})

	shown := order
	// A last line that names one service is no shorter than its own.
	if len(order) > digestRest+1 {
		shown = order[:digestRest]
	}

	rows := make([]mailtpl.Row, 0, len(shown)+1)
	for _, name := range shown {
		rows = append(rows, mailtpl.Row{Lead: name, Text: restLine(by[name])})
	}

	if more := order[len(shown):]; len(more) > 0 {
		names := make([]string, 0, len(more))

		for _, name := range more {
			var notes []string
			if n := len(by[name]); n > 1 {
				notes = append(notes, strconv.Itoa(n))
			}

			model, page := reach(by[name])
			if model != "" {
				notes = append(notes, model)
			}

			if page != "" {
				notes = append(notes, page)
			}

			if len(notes) > 0 {
				name += " (" + strings.Join(notes, "; ") + ")"
			}

			names = append(names, name)
		}

		rows = append(rows, mailtpl.Row{Lead: strconv.Itoa(len(more)) + " more", Text: strings.Join(names, "; ")})
	}

	return rows
}

// reach says what the full line of an incident would say of how far it is
// known to reach, for a service's incidents told together: that they were on
// one model only, and that the product is not known (I42).
func reach(incs []DigestIncident) (model, page string) {
	var (
		one, shared int
		names       = map[string]bool{}
	)

	for _, i := range incs {
		if i.Model != "" {
			one++
			names[i.Model] = true
		}

		if i.ByPage {
			shared++
		}
	}

	switch {
	case one == 0:
	case one == len(incs) && len(names) == 1:
		model = incs[0].Model + " only"
	case one == len(incs):
		model = "each on one model only"
	default:
		model = strconv.Itoa(one) + " on one model only"
	}

	const byPage = "from the provider's shared status page; product not known"

	switch {
	case shared == 0:
	case shared == len(incs):
		page = byPage
	default:
		page = strconv.Itoa(shared) + " " + byPage
	}

	return model, page
}

// restLine says how many incidents a service had and how bad they were, as the
// site shows them: "4 incidents, a partial outage at worst, 1 still open".
func restLine(incs []DigestIncident) string {
	var (
		worst       status.Status
		minor, open int
	)

	for _, i := range incs {
		if i.Minor {
			minor++
		} else {
			worst = max(worst, i.Level)
		}

		if i.Open {
			open++
		}
	}

	line := plural(len(incs), "incident", "incidents")

	// The one model they were all on goes beside the count, as in a full line.
	model, page := reach(incs)
	if strings.HasSuffix(model, " only") && !strings.Contains(model, "one model only") {
		line += " (" + model + ")"
		model = ""
	}

	switch {
	case minor == len(incs):
		line += ", marked minor by the provider"
	case len(incs) == 1:
		line += ", " + worst.Shown()
	default:
		line += ", " + worst.Shown() + " at worst"
	}

	if minor > 0 && minor < len(incs) {
		line += ", " + strconv.Itoa(minor) + " marked minor by the provider"
	}

	switch {
	case open > 0 && len(incs) == 1:
		line += ", still open"
	case open > 0:
		line += ", " + strconv.Itoa(open) + " still open"
	}

	for _, note := range []string{model, page} {
		if note != "" {
			line += ", " + note
		}
	}

	return line
}
