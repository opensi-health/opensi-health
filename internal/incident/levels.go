package incident

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// An incident gets worse and eases while it goes on. How bad it was at its
// worst is its record; how long it was that bad is another thing, and is said
// only where the record holds it. This file reads that from the timeline.

// badLevels are the levels an incident can have, the mildest first.
var badLevels = []status.Status{status.Degraded, status.Partial, status.Major}

// openedAs finds the level in the first line of an incident read from the
// provider's page: "The official status page lists an incident: “…”. We show it
// as a partial outage."
var openedAs = regexp.MustCompile(` [Ww]e show it as (?:a )?(degraded|partial outage|major outage)\.$`)

// startSlack is how long before our first reading the provider may date the
// start for the first level we read to stand for that time too.
const startSlack = 10 * time.Minute

// calmLines are the beginnings of the lines that say that no problem showed at
// a reading. What followed, when the incident went on, is not in the record.
var calmLines = []string{
	"The official status page shows no problem now", "The official status page reports no problem",
	"The official status page no longer lists this incident", "Success rate recovering", serverBack,
}

// takenSlack is how long before it opened one that follows the page's incident
// may be dated for the level it opened at to stand for that time too.
const takenSlack = 2 * time.Minute

// openedPrefix starts the timeline line written when an incident opens.
const openedPrefix = "Incident opened: "

// levelSpan is one stretch of an incident at one level.
type levelSpan struct {
	Period
	Level status.Status
}

// turn is a change of level.
type turn struct {
	at    time.Time
	level status.Status
}

// lastOf is the level after the last of the turns, first with none.
func lastOf(turns []turn, first status.Status) status.Status {
	if len(turns) == 0 {
		return first
	}

	return turns[len(turns)-1].level
}

func levelCalled(word string) status.Status {
	for _, s := range badLevels {
		if strings.EqualFold(s.Label(), word) || s.Slug() == word {
			return s
		}
	}

	return status.NoData
}

// levels is the time an incident counts (CountedSpans), cut where its level
// changed. known is false where the record doesn't say what it was all along:
// nothing may then be said of how long a level lasted.
// gaps is the time without readings.
func (i *Incident) levels(now time.Time, gaps []Period) (out []levelSpan, known bool) {
	spans := i.CountedSpans(now)

	var turns []turn

	for _, e := range i.Detail.Timeline {
		if m := levelSaid.FindStringSubmatch(e.Text); m != nil {
			turns = append(turns, turn{e.At, levelCalled(m[1])})
		}

		// The problem went away and the incident did not end there.
		if slices.ContainsFunc(calmLines, func(s string) bool { return strings.HasPrefix(e.Text, s) }) &&
			slices.ContainsFunc(spans, func(p Period) bool { return p.To.Sub(e.At) > time.Minute }) {
			return nil, false
		}
	}

	// Of one the page opened again only the last level it was opened at is
	// kept, and nothing of when the levels before it ended.
	if again := !i.Detail.ReopenedAt.IsZero() || len(i.Detail.Periods) > 0; again && (len(turns) > 0 || i.Severity > status.Degraded) {
		return nil, false
	}

	first, worst := i.firstLevel(), status.NoData
	for _, t := range turns {
		worst = max(worst, t.level)
	}

	switch {
	case i.LevelUnknown() && i.Severity > status.Degraded:
		return nil, false
	case i.Open() && i.Current.Bad() && i.Current != lastOf(turns, i.Severity):
		// It is at another level than its lines lead to: one is missing.
		return nil, false
	case first == status.NoData && worst < i.Severity:
		// No change took it to its worst: it opened there.
		first = i.Severity
	}

	if first == status.NoData || max(first, worst) != i.Severity {
		return nil, false
	}

	// Degraded is the mildest there is, so all of it was at least that.
	if i.Severity > status.Degraded && len(spans) > 0 && i.StartedAt.Sub(spans[0].From) > startSlack {
		return nil, false
	}

	// Read again after a time without a reading of it (Detail.LevelGap).
	if i.Severity > status.Degraded && i.Detail.LevelGap {
		return nil, false
	}

	// One dated back from when it was opened: how bad it was until then is not
	// recorded. Ours that follows the page's incident is dated from what only
	// our calls saw while that one was closing; any other opens within a few
	// readings of its start, unless it had to wait.
	held := startSlack
	if i.Detail.PageFirst {
		held = takenSlack
	}

	if i.Severity > status.Degraded && slices.ContainsFunc(i.Detail.Timeline, func(e Entry) bool {
		return strings.HasPrefix(e.Text, openedPrefix) && e.At.Sub(i.StartedAt) > held
	}) {
		return nil, false
	}

	// A change that we read after a time without readings came at some moment
	// of that time.
	for _, t := range turns {
		if slices.ContainsFunc(gaps, func(g Period) bool {
			return g.To.Sub(g.From) > startSlack && g.From.Before(t.at) && !g.To.Before(t.at.Add(-startSlack))
		}) {
			return nil, false
		}
	}

	for _, p := range spans {
		from, level := p.From, first

		for _, t := range turns {
			if !t.at.Before(p.To) {
				break
			}

			if t.at.After(from) {
				out = append(out, levelSpan{Period{from, t.at}, level})
				from = t.at
			}

			level = t.level
		}

		out = append(out, levelSpan{Period{from, p.To}, level})
	}

	return out, true
}

// firstLevel is the level an incident opened at, NoData where it isn't
// recorded. The first line of one already open when we started watching may
// have been written later, from its worst.
func (i *Incident) firstLevel() status.Status {
	if s, ok := levelNamed(i.Detail.OpenedLevel); ok {
		return s
	}

	if len(i.Detail.Timeline) > 0 && !i.Detail.AlreadyOpen {
		if m := openedAs.FindStringSubmatch(i.Detail.Timeline[0].Text); m != nil {
			return levelCalled(m[1])
		}
	}

	return status.NoData
}

// OneLevel reports whether an incident was as bad as at its worst for all of
// its time, as far as the record says. Of any other its worst level is said "at
// its worst", and the level of one that goes on "now".
func (i *Incident) OneLevel() bool {
	// Of one that goes on, the record runs to its last line.
	last := i.StartedAt
	for _, e := range i.Detail.Timeline {
		if e.At.After(last) {
			last = e.At
		}
	}

	// Its length may be given from a start that we didn't see.
	if at, known := i.Began(); i.Severity > status.Degraded && (!known || i.StartedAt.Sub(at) > startSlack) {
		return false
	}

	spans, known := i.levels(i.countedEnd(last.Add(2*time.Minute)), nil)

	return known && !slices.ContainsFunc(spans, func(s levelSpan) bool { return s.Level != i.Severity })
}

// Share is how long a level lasted.
type Share struct {
	Level status.Status
	Time  time.Duration
}

// Levels says how bad the incidents of a service were in a stretch of time.
type Levels struct {
	// Worst is the worst level in the stretch; where Known is false, the worst
	// of the incidents that reach into it.
	Worst status.Status
	// Total is the time with an incident open, one that two of them share
	// counted once.
	Total time.Duration
	// Shares are the levels, the worst first, with the time of each, which add
	// up to Total. They are empty where Known is false.
	Shares []Share
	Known  bool
}

// LevelsIn is how bad incs were in [from, to). At a moment that two of them
// share the worse one counts. gaps is the time without readings: when the level
// changed in one is not known.
func LevelsIn(incs []*Incident, from, to, now time.Time, gaps []Period) Levels {
	out := Levels{Worst: status.NoData, Known: true}

	var (
		all []Period
		at  = map[status.Status][]Period{}
	)

	for _, inc := range incs {
		own := inc.CountedSpans(now)
		if !slices.ContainsFunc(own, func(p Period) bool { return p.From.Before(to) && p.To.After(from) }) {
			continue
		}

		all = append(all, own...)

		spans, known := inc.levels(now, gaps)
		if !known {
			out.Known, out.Worst = false, max(out.Worst, inc.Severity)

			continue
		}

		for _, s := range spans {
			if s.From.Before(to) && s.To.After(from) {
				out.Worst = max(out.Worst, s.Level)
				// Cut to the minute, so that the shares add up to the total.
				at[s.Level] = append(at[s.Level], Period{s.From.Truncate(time.Minute), s.To.Truncate(time.Minute)})
			}
		}
	}

	out.Total = Covered(all, from, to)
	if !out.Known {
		return out
	}

	var (
		upTo []Period
		said time.Duration
	)

	for _, l := range slices.Backward(badLevels) {
		upTo = append(upTo, at[l]...)

		if d := Covered(upTo, from, to) - said; d > 0 || l == out.Worst {
			out.Shares = append(out.Shares, Share{l, d})
			said += d
		}
	}

	return out
}

// Word is the level alone, at the start of a line, where no time can be said:
// "Partial outage", or "Major outage at its worst" of more than one level.
func (l Levels) Word() string {
	if !l.Known || len(l.Shares) > 1 {
		return l.Worst.Label() + " at its worst"
	}

	return l.Worst.Label()
}

// Short says it in a few words at the start of a line: "Partial outage, 2 h",
// "Major outage 3 h 25 min, partial outage 11 h 10 min".
func (l Levels) Short() string {
	switch {
	case !l.Known:
		return "Incident open " + Human(l.Total) + ", " + l.Worst.Shown() + " at its worst"
	case len(l.Shares) == 1:
		return l.Worst.Label() + ", " + Human(l.Total)
	}

	said := make([]string, 0, len(l.Shares))

	for i, s := range l.Shares {
		name := s.Level.Label()
		if i > 0 {
			name = strings.ToLower(name)
		}

		said = append(said, name+" "+Human(s.Time))
	}

	return strings.Join(said, ", ")
}

// Words says it inside a sentence: "partial outage for 2 h", "major outage for
// 3 h 25 min and partial outage for 11 h 10 min", and where the record doesn't
// hold how long each lasted "an incident open for 14 h 35 min, a major outage
// at its worst".
func (l Levels) Words() string {
	long := func(d time.Duration) string {
		if d >= 24*time.Hour {
			return "all day"
		}

		return "for " + Human(d)
	}

	if !l.Known {
		return "an incident open " + long(l.Total) + ", " + l.Worst.Shown() + " at its worst"
	}

	said := make([]string, 0, len(l.Shares))
	for _, s := range l.Shares {
		said = append(said, strings.ToLower(s.Level.Label())+" "+long(s.Time))
	}

	return list(said)
}
