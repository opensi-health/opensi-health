package engine

import (
	"fmt"
	"testing"
	"time"
)

func rowsText(rows []InterestRow) string {
	out := ""
	for _, r := range rows {
		out += fmt.Sprintf("%s/%d=%d+%d ", r.Day.Format("01-02"), r.Service, r.Opens, r.Searches)
	}

	return out
}

// The counter is a number per service per day. A week is today and the six
// days before it; what is older is not counted and is forgotten.
func TestInterestCountsAWeekPerService(t *testing.T) {
	now := time.Date(2026, 10, 7, 15, 30, 0, 0, time.UTC)
	c := NewInterest()

	c.Open(1, now)
	c.Open(1, now.Add(-time.Hour))
	c.Search(1, now)
	c.Open(2, now)
	c.Open(1, now.Add(-6*24*time.Hour))
	c.Open(1, now.Add(-7*24*time.Hour)) // a day too old for the week

	if got := c.Week(1, now); got != (InterestCount{Opens: 3, Searches: 1}) {
		t.Errorf("week of service 1 = %+v, want 3 opens and 1 search", got)
	}

	if got := c.Week(2, now); got != (InterestCount{Opens: 1}) {
		t.Errorf("week of service 2 = %+v, want 1 open", got)
	}

	if got := c.Week(3, now); got != (InterestCount{}) {
		t.Errorf("week of a service nobody opened = %+v", got)
	}

	// A day later the oldest day has left the week.
	if got := c.Week(1, now.Add(24*time.Hour)); got != (InterestCount{Opens: 2, Searches: 1}) {
		t.Errorf("a day later the week of service 1 = %+v, want 2 opens and 1 search", got)
	}
}

// A drain hands over what was counted since the last one, as additions, in
// a fixed order. What is drained stays counted in memory.
func TestInterestDrainsAdditionsOnce(t *testing.T) {
	now := time.Date(2026, 10, 7, 0, 0, 30, 0, time.UTC)
	c := NewInterest()

	c.Open(2, now)
	c.Open(1, now)
	c.Search(1, now)
	c.Open(1, now.Add(-time.Minute)) // the day before

	if got, want := rowsText(c.Drain(now)), "10-06/1=1+0 10-07/1=1+1 10-07/2=1+0 "; got != want {
		t.Fatalf("drained %q, want %q", got, want)
	}

	if n := c.Pending(); n != 0 {
		t.Errorf("%d rows are pending after a drain", n)
	}

	if rows := c.Drain(now); len(rows) != 0 {
		t.Fatalf("a second drain hands over %q again", rowsText(rows))
	}

	c.Open(1, now)

	if got, want := rowsText(c.Drain(now)), "10-07/1=1+0 "; got != want {
		t.Fatalf("after one more open the drain is %q, want %q", got, want)
	}

	if got := c.Week(1, now); got != (InterestCount{Opens: 3, Searches: 1}) {
		t.Errorf("after the drains the week is %+v, want 3 opens and 1 search", got)
	}
}

// Rows that could not be written go back and are handed over again, together
// with what was counted in the meantime. They are not counted twice in memory.
func TestInterestRestoresWhatWasNotWritten(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	c := NewInterest()

	c.Open(1, now)
	c.Open(1, now)

	failed := c.Drain(now)
	c.Search(1, now)
	c.Restore(failed)

	if got, want := rowsText(c.Drain(now)), "10-07/1=2+1 "; got != want {
		t.Fatalf("drained %q after a restore, want %q", got, want)
	}

	if got := c.Week(1, now); got != (InterestCount{Opens: 2, Searches: 1}) {
		t.Errorf("the week is %+v after a restore, want 2 opens and 1 search", got)
	}
}

// A stored row is added to what memory holds and is not written again. Boot
// reads the table after the first requests may have been counted.
func TestInterestLoadAddsAndIsNotWrittenAgain(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	day := now.Truncate(24 * time.Hour)
	c := NewInterest()

	c.Open(1, now)
	c.Load(1, day, InterestCount{Opens: 40, Searches: 2})
	c.Load(1, day.Add(-3*24*time.Hour), InterestCount{Opens: 5})

	if got := c.Week(1, now); got != (InterestCount{Opens: 46, Searches: 2}) {
		t.Errorf("week = %+v, want 46 opens and 2 searches", got)
	}

	if got, want := rowsText(c.Drain(now)), "10-07/1=1+0 "; got != want {
		t.Fatalf("drained %q, want only the open counted here: %q", got, want)
	}
}

// A drain forgets the days that left the week, so memory does not grow.
func TestInterestForgetsOldDays(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	c := NewInterest()

	c.Open(1, now.Add(-10*24*time.Hour))
	c.Open(1, now)
	c.Drain(now)

	if n := len(c.days); n != 1 {
		t.Errorf("%d days are held after a drain, want 1", n)
	}
}

// A site without a counter counts nothing and ranks by nothing.
func TestANilInterestCountsNothing(t *testing.T) {
	var c *Interest

	c.Open(1, time.Now())
	c.Search(1, time.Now())

	if got := c.Week(1, time.Now()); got != (InterestCount{}) {
		t.Errorf("a nil counter says %+v", got)
	}
}
