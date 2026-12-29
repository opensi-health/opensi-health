package incident

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// levelSaid matches the line of ours that says an incident's level changed:
// "Status changed to partial outage.", "We now show it as a partial outage."
var levelSaid = regexp.MustCompile(`(?i)^(?:Status changed to|We now show it as) (?:an? )?(degraded|partial outage|major outage)\.$`)

// TellAgainAfter is how long after the first easing to a level was told the
// next easing to that level is held back. The wait doubles with each one told,
// up to tellDoublings times: 30 minutes, 1, 2, 4 and then 8 hours.
const TellAgainAfter = 30 * time.Minute

const tellDoublings = 4

// reopenedLine says that the provider lists an incident as open again.
const reopenedLine = "The official status page lists this incident as open again."

// LevelNews says whether whoever was told of the incident's levels is to hear
// of the level it is at now. A level worse than the last one told always is. A
// milder one is, unless an easing to it was told within the wait
// (TellAgainAfter) before: then the last one told stays. n counts how often the step (the worst
// level with the level now) has been told since the incident last opened, at
// least 1. Both come from what is stored, so they are the same after a restart,
// and on another server that read the same changes a moment apart.
func (i *Incident) LevelNews() (n int, news bool) {
	worst := i.openedLevel()
	// The opening alert said this one. NoData: not known, so that any level
	// is worse than it.
	told := worst

	var (
		eased [status.Major + 1]time.Time
		// times: how many easings to each level were told.
		times      [status.Major + 1]int
		reopenings int
		// before: it was opened again before the level of that was kept, and
		// no change has come since.
		before bool
		// changed: a line says that the level changed. Without one nothing
		// stored speaks for holding an alert back.
		changed bool
	)
	// Where the opening level was not kept, the worst at each line is not
	// known either: every line at this level counts, so that no key is used
	// twice.
	_, kept := levelNamed(i.Detail.OpenedLevel)

	count := func(level status.Status) {
		if (worst == i.Severity || !kept) && level == i.Current {
			n++
		}
	}

	for _, e := range i.Detail.Timeline {
		if e.Text == reopenedLine {
			level, known := levelNamed(i.Detail.ReopenedLevel)
			told, before, n = level, !known, 0
			worst = max(worst, level)
			clear(eased[:])
			clear(times[:])

			// Only the level of the last opening again is kept, so what an
			// earlier one said is not known, nor the worst since.
			if reopenings++; reopenings > 1 {
				kept = false
			}
			count(level)

			changed = true

			continue
		}

		level, ok := levelOf(e.Text)
		if !ok {
			continue
		}

		worst, changed = max(worst, level), true

		// The alert about that opening said some other level than this first
		// change, under a key with no number.
		if before && level != i.Current {
			n = 1
		}

		before = false

		switch {
		case slices.ContainsFunc(i.Detail.Unsent, e.At.Equal), level == told:
			continue
		case level < told:
			if n := times[level]; n > 0 && e.At.Sub(eased[level]) < TellAgainAfter<<min(n-1, tellDoublings) {
				continue
			}

			eased[level] = e.At
			times[level]++
		}

		told = level
		count(level)
	}

	return max(n, 1), !changed || i.Current >= told
}

// openedLevel is the level the incident opened at. One stored before that was
// kept opened at its worst where no line reaches it; else it is not known.
func (i *Incident) openedLevel() status.Status {
	if s, ok := levelNamed(i.Detail.OpenedLevel); ok {
		return s
	}

	for _, e := range i.Detail.Timeline {
		if s, ok := levelOf(e.Text); ok && s >= i.Severity {
			return status.NoData
		}
	}

	return i.Severity
}

// levelOf is the level a line of ours says the incident changed to.
func levelOf(text string) (status.Status, bool) {
	m := levelSaid.FindStringSubmatch(text)
	if m == nil {
		return status.NoData, false
	}

	for _, s := range []status.Status{status.Degraded, status.Partial, status.Major} {
		if strings.EqualFold(s.Label(), m[1]) {
			return s, true
		}
	}

	return status.NoData, false
}

// levelNamed is the level of a stored slug.
func levelNamed(slug string) (status.Status, bool) {
	for _, s := range []status.Status{status.Degraded, status.Partial, status.Major} {
		if s.Slug() == slug {
			return s, true
		}
	}

	return status.NoData, false
}

// KeepLevel is the detail of an incident as it is stored: with the level it is
// shown at now while it is open, so that a restart does not lose it.
func (i *Incident) KeepLevel() Detail {
	d := i.Detail
	d.LevelNow = ""

	if i.Open() && i.Current.Bad() {
		d.LevelNow = i.Current.Slug()
	}

	return d
}

// ReadLevel sets what a stored incident is shown as now. One stored before the
// level was kept says it in the last line of its timeline about a change. With
// no such line its level never changed, unless the provider opened it again:
// what it was then opened at is not known, and is not said.
func (i *Incident) ReadLevel() {
	if !i.Open() {
		i.Current, i.Detail.LevelNow = status.Operational, ""

		return
	}

	if s, ok := levelNamed(i.Detail.LevelNow); ok && s <= i.Severity {
		i.Current = s

		return
	}

	i.Detail.LevelNow = ""

	since := i.Detail.ReopenedAt

	for _, e := range slices.Backward(i.Detail.Timeline) {
		if e.At.Before(since) {
			continue
		}

		if s, ok := levelOf(e.Text); ok && s <= i.Severity {
			i.Current, i.Detail.LevelNow = s, s.Slug()

			return
		}
	}

	i.Current = i.Severity
	if !since.IsZero() && i.Severity > status.Degraded {
		i.Current = status.NoData
	}
}
