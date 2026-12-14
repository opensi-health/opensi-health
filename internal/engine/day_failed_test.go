package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// A day of the strip says how many of our checks failed on it, so that a
// report can name the day with the most failures and not only the day with
// the lowest rate.
func TestADayCountsItsFailedChecks(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("acme", catalog.ModeInference, "small")
	today := f.now.UTC().Truncate(24 * time.Hour)

	// Yesterday: 3 failures out of 10; today: none out of 4.
	for i := range 10 {
		b := Bucket{At: today.Add(-24*time.Hour + time.Duration(i)*time.Minute), N: 1, OK: 1}
		if i < 3 {
			b.OK = 0
		}

		f.eng.History().AddMinute(m.ID, b)
	}

	for i := range 4 {
		f.eng.History().AddMinute(m.ID, Bucket{At: today.Add(time.Duration(i) * time.Minute), N: 1, OK: 1})
	}

	v := f.eng.Build(f.now).Service("acme")
	got := map[string]int{}

	for _, d := range v.Days {
		if d.Measured {
			got[d.Date.Format("2006-01-02")] = d.Failed
		}
	}

	y, td := today.Add(-24*time.Hour).Format("2006-01-02"), today.Format("2006-01-02")
	if len(got) != 2 || got[y] != 3 || got[td] != 0 {
		t.Fatalf("failed checks by day = %v, want %s: 3 and %s: 0", got, y, td)
	}
}
