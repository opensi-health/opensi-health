package incident

import (
	"regexp"
	"slices"
	"strings"

	"github.com/opensi-health/opensi-health/internal/status"
)

// levelSaid matches the line of ours that says an incident's level changed:
// "Status changed to partial outage.", "We now show it as a partial outage."
var levelSaid = regexp.MustCompile(`(?i)^(?:Status changed to|We now show it as) (?:an? )?(degraded|partial outage|major outage)\.$`)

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

	for _, s := range []status.Status{status.Degraded, status.Partial, status.Major} {
		if s.Slug() == i.Detail.LevelNow && s <= i.Severity {
			i.Current = s

			return
		}
	}

	i.Detail.LevelNow = ""

	since := i.Detail.ReopenedAt

	for _, e := range slices.Backward(i.Detail.Timeline) {
		m := levelSaid.FindStringSubmatch(e.Text)
		if m == nil || e.At.Before(since) {
			continue
		}

		for _, s := range []status.Status{status.Degraded, status.Partial, status.Major} {
			if strings.EqualFold(s.Label(), m[1]) && s <= i.Severity {
				i.Current, i.Detail.LevelNow = s, s.Slug()

				return
			}
		}
	}

	i.Current = i.Severity
	if !since.IsZero() && i.Severity > status.Degraded {
		i.Current = status.NoData
	}
}
