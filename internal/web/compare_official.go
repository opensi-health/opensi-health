package web

import (
	"fmt"
	"sort"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// A comparison where we hold no figures of our own for one of the two sets
// what their official status pages reported side by side: the incidents, and
// the time with one open, over the same days for both. It shows no uptime and
// no speed, because we have none that may be compared.

const (
	// officialWindow is the most the page looks back. The snapshot holds the
	// incidents that started in the last 90 days, so one that began earlier
	// and ended inside the window would be missing from a longer one.
	officialWindow = 60 * 24 * time.Hour
	// officialLeast is how long both pages must have been read.
	officialLeast = 24 * time.Hour
	// bootIncidents is how many stored incidents are loaded at start, newest
	// first. With that many, older ones may be missing.
	bootIncidents = 2000
	// officialListed is how many incidents of each side the page lists.
	officialListed = 5
)

// OfficialRow is one incident in a side's list.
type OfficialRow struct {
	URL, Title, Day string
	Open, Minor     bool
}

// OfficialSide is what one provider's official status page reported.
type OfficialSide struct {
	V            *engine.Service
	Count, Minor int
	// Ours is how many of them our own checks opened before the page named
	// them: their time is ours.
	Ours int
	Open bool
	// Time is the time with at least one of them open; "" when there is none.
	Time   string
	Latest []OfficialRow
	More   int
}

// officialRead reports whether we read a service's official status page.
func officialRead(v *engine.Service) bool {
	return present(v) && !noSource(v) && !v.Def.HideComparisons && v.Def.Official != nil && v.HasO
}

// officialFrom is where the common window of a and b starts. ok is false when
// one of the two has no official page we read, or we have read both for too
// short a time.
func officialFrom(s *engine.Snapshot, a, b *engine.Service, now time.Time) (time.Time, bool) {
	if !officialRead(a) || !officialRead(b) {
		return time.Time{}, false
	}

	from := now.Add(-officialWindow)

	for _, v := range []*engine.Service{a, b} {
		since := sinceFor(s, v)
		if since.IsZero() {
			return time.Time{}, false
		}

		if since.After(from) {
			from = since
		}
	}

	if len(s.Incidents)+len(s.Others)+len(s.LongRunning) >= bootIncidents {
		oldest := now
		for _, inc := range s.Incidents {
			if inc.StartedAt.Before(oldest) {
				oldest = inc.StartedAt
			}
		}

		if oldest.After(from) {
			from = oldest
		}
	}

	return from, now.Sub(from) >= officialLeast
}

// officialSpan is when an incident the official page reported was open. ok is
// false for one the page did not report.
func officialSpan(inc *incident.Incident, now time.Time) (start, end time.Time, ours, ok bool) {
	ours = !inc.FromOfficial()
	if ours && inc.OfficialStartedAt.IsZero() {
		return start, end, false, false
	}

	if ours {
		start = inc.OfficialStartedAt
	} else if at, known := inc.Began(); known {
		start = at
	} else {
		start = inc.StartedAt
	}

	switch {
	case inc.Recovering():
		end = inc.Detail.RecoveringSince
	case inc.Open():
		end = now
	case inc.Detail.DurationSource == incident.DurationImpact && inc.Detail.ImpactEnd.After(inc.Detail.ImpactStart) && !inc.Detail.ImpactStart.IsZero():
		start, end = inc.Detail.ImpactStart, inc.Detail.ImpactEnd
	default:
		end = inc.ResolvedAt
	}

	return start, end, ours, true
}

func officialSide(s *engine.Snapshot, v *engine.Service, from, now time.Time) OfficialSide {
	side := OfficialSide{V: v}

	type span struct{ start, end time.Time }

	var spans []span

	// s.Incidents holds neither another product's incidents nor long-running
	// regional events, and is newest first.
	for _, inc := range s.Incidents {
		if inc.ServiceID != v.Def.ID {
			continue
		}

		start, end, ours, ok := officialSpan(inc, now)
		if !ok || (!inc.Open() && !end.After(from)) {
			continue
		}

		side.Count++

		if ours {
			side.Ours++
		}

		if inc.Minor() {
			side.Minor++
		}

		side.Open = side.Open || inc.Open()

		if start.Before(from) {
			start = from
		}

		if end.After(start) {
			spans = append(spans, span{start, end})
		}

		if len(side.Latest) == officialListed {
			side.More++

			continue
		}

		title := inc.Detail.OfficialTitle
		if title == "" {
			title = inc.SeverityWord()
		}

		day := startNote(inc, func(t time.Time) string { return t.UTC().Format(fullDay) })
		if !apartStart(inc) {
			day = inc.StartedAt.UTC().Format(fullDay)
		}

		side.Latest = append(side.Latest, OfficialRow{URL: incidentPath(inc), Title: title, Day: day, Open: inc.Open(), Minor: inc.Minor()})
	}

	// Two incidents open at once are one stretch of time.
	sort.Slice(spans, func(i, j int) bool { return spans[i].start.Before(spans[j].start) })

	var total time.Duration

	var last time.Time

	for _, p := range spans {
		if p.start.Before(last) {
			p.start = last
		}

		if p.end.After(p.start) {
			total += p.end.Sub(p.start)
			last = p.end
		}
	}

	if total > 0 {
		side.Time = incident.Human(total)
	}

	return side
}

// officialListedPair reports whether the incident comparison of a and b is
// worth leading a reader to: it exists, and at least one of them has an
// incident on it.
func officialListedPair(s *engine.Snapshot, a, b *engine.Service, now time.Time) bool {
	from, ok := officialFrom(s, a, b, now)

	return ok && (officialSide(s, a, from, now).Count > 0 || officialSide(s, b, from, now).Count > 0)
}

// comparePair reports whether a comparison of a and b is linked and listed.
func (w *Web) comparePair(s *engine.Snapshot, a, b *engine.Service, now time.Time) bool {
	return (w.ranked(a) && w.ranked(b)) || officialListedPair(s, a, b, now)
}

// compareOfficial is the comparison page of two services from their official
// status pages.
func (w *Web) compareOfficial(p *Page, a, b *engine.Service) (string, *Page, bool) {
	from, ok := officialFrom(p.S, a, b, p.Now)
	if !ok {
		return "", nil, false
	}

	since := from.UTC().Format("2 Jan 2006")
	path := compareURL(p.S, a, b)

	p.Canonical = w.BaseURL + path
	p.Title = titled(a.Def.Name+" vs "+b.Def.Name+": official incidents", a.Def.Name+" vs "+b.Def.Name)
	p.Desc = fmt.Sprintf("%s vs %s: the incidents each official status page reported since %s, and the time with one open. Super Intelligence (AI) services side by side.",
		a.Def.Name, b.Def.Name, since)
	p.Nav, p.Live, p.LiveURL = "tools", true, path
	p.crumbs(Crumb{"Super Intelligence services", "/tools"}, Crumb{a.Def.Name + " vs " + b.Def.Name, ""})
	p.D = map[string]any{
		"OfficialOnly": true, "A": a, "B": b, "Since": since,
		"Sides": []OfficialSide{officialSide(p.S, a, from, p.Now), officialSide(p.S, b, from, p.Now)},
	}

	return "compare", p, true
}
