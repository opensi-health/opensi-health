package official

import (
	"regexp"
	"strconv"
	"time"

	"github.com/opensi-health/opensi-health/internal/vendor"
)

// impactRE finds the window of impact a provider states in its own words:
// "between 00:26 and 00:48 UTC", "From 14:05 to 14:40 UTC". The first UTC
// may be left out; the last may not, since a time in no stated zone could be
// anyone's.
var impactRE = regexp.MustCompile(`(?i)(?:between|from)\s+(\d{1,2}:\d{2})\s*(?:UTC)?\s+(?:and|to)\s+(\d{1,2}:\d{2})\s*UTC`)

// impactSlack is how far after the provider marked an incident resolved its
// stated impact may end. Both times are typed by people.
const impactSlack = 5 * time.Minute

// impactSpan is the window of impact the provider stated for an incident.
// It is zero when the provider stated none we can believe.
type impactSpan struct{ from, to time.Time }

// impactWindow reads the first window of impact in a provider's update that
// can be true of the incident it posted at posted and marked resolved at
// resolved. The times carry no date: the start is put on the posted day or
// the day either side, whichever brings it nearest the posted time, so a
// window is never placed more than half a day from it; the end is the next
// time of its clock after the start, on the next day for a window that
// crosses midnight. A window that ends after the provider marked the
// incident resolved is not believed, and neither is one of no length.
func impactWindow(text string, posted, resolved time.Time) (from, to time.Time, ok bool) {
	if posted.IsZero() {
		return time.Time{}, time.Time{}, false
	}

	posted = posted.UTC()
	day := time.Date(posted.Year(), posted.Month(), posted.Day(), 0, 0, 0, 0, time.UTC)

	for _, m := range impactRE.FindAllStringSubmatch(text, -1) {
		start, okA := clock(m[1])
		end, okB := clock(m[2])

		if !okA || !okB || start == end {
			continue
		}

		from = day.Add(start)
		for _, d := range []int{-1, 1} {
			if alt := day.AddDate(0, 0, d).Add(start); absDur(alt.Sub(posted)) < absDur(from.Sub(posted)) {
				from = alt
			}
		}

		to = from.Add(end - start)
		if end < start {
			to = to.Add(24 * time.Hour)
		}

		if !resolved.IsZero() && to.After(resolved.Add(impactSlack)) {
			continue
		}

		// "Yesterday", another day or another zone beside it.
		if !vendor.Plainly(text, m[0], from, to) {
			continue
		}

		return from, to, true
	}

	return time.Time{}, time.Time{}, false
}

// clock reads "hh:mm" as the time since midnight; false for a time no clock
// shows.
func clock(s string) (time.Duration, bool) {
	if len(s) < 4 {
		return 0, false
	}

	h, errH := strconv.Atoi(s[:len(s)-3])
	m, errM := strconv.Atoi(s[len(s)-2:])

	if errH != nil || errM != nil || h > 23 || m > 59 {
		return 0, false
	}

	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute, true
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}

	return d
}
