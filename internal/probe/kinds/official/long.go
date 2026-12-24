package official

import (
	"sort"
	"strconv"
	"time"

	incidents "github.com/opensi-health/opensi-health/internal/incident"
)

// LongRunningAfter is how long an event in named regions is open before it is
// set apart (see incident.LongRunningAfter).
const LongRunningAfter = incidents.LongRunningAfter

// MayBeLongRunning reports whether an event of a page in this format that
// began at started could be a long-running regional one. A stored event does
// not say which regions it was in, so a restart does not bring back one that
// could be: the next reading of the page says.
func MayBeLongRunning(format string, started, now time.Time) bool {
	return (format == "awshealth" || format == "gcloud") && isOld(started, now)
}

func isOld(started, now time.Time) bool {
	return !started.IsZero() && now.Sub(started) > LongRunningAfter
}

// longRegions is the places of the long-running events in words, the place of
// the oldest event first: "Bahrain", "Bahrain and UAE", "Bahrain, UAE and 2
// more regions".
func longRegions(places map[string]time.Time) string {
	names := make([]string, 0, len(places))
	for n := range places {
		names = append(names, n)
	}

	sort.Slice(names, func(i, j int) bool {
		a, b := places[names[i]], places[names[j]]
		if !a.Equal(b) {
			return a.Before(b)
		}

		return names[i] < names[j]
	})

	switch n := len(names); n {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	case 3:
		return names[0] + ", " + names[1] + " and 1 more region"
	default:
		return names[0] + ", " + names[1] + " and " + strconv.Itoa(n-2) + " more regions"
	}
}

// seen is the places of one event, all first seen at its start.
func seen(names []string, at time.Time) map[string]time.Time {
	out := map[string]time.Time{}
	for _, n := range names {
		seenAt(out, n, at)
	}

	return out
}

// seenAt keeps the earliest start seen for a place.
func seenAt(places map[string]time.Time, name string, at time.Time) {
	if old, ok := places[name]; !ok || at.Before(old) {
		places[name] = at
	}
}
