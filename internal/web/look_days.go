package web

import (
	"slices"
	"strings"
	"time"
)

// dayRows is the incidents of one day of the incident list, under the day.
type dayRows struct {
	Label string // "Monday, 21 Dec"
	Rows  []incidentRow

	day time.Time // the zero time: the provider gives no start
}

// byDay groups a list of incidents by the UTC day each began on, the newest
// day first; within a day the list's order stays. The day of an incident we
// did not see begin is the provider's, never that of our own reading (I46);
// those with no start given are the last group.
func byDay(rows []incidentRow, now time.Time) []dayRows {
	var out []dayRows

	for _, row := range rows {
		label, day := strings.ToUpper(alreadyOpenNote[:1])+alreadyOpenNote[1:], time.Time{}

		if at, known := row.I.Began(); known {
			at = at.UTC()
			day = at.Truncate(24 * time.Hour)
			label = at.Format("Monday, ") + listDay(at, now)
		}

		i := slices.IndexFunc(out, func(g dayRows) bool { return g.day.Equal(day) })
		if i < 0 {
			out = append(out, dayRows{Label: label, day: day})
			i = len(out) - 1
		}

		out[i].Rows = append(out[i].Rows, row)
	}

	slices.SortStableFunc(out, func(a, b dayRows) int { return b.day.Compare(a.day) })

	return out
}
