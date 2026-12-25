package problemdays

import (
	"strings"
	"testing"
	"time"
)

const head = "# through 2026-01-05\ncompany,start,end,id,counts,title\n"

func year(t *testing.T, rows string) *Year {
	t.Helper()

	y, err := Parse([]byte(head + rows))
	if err != nil {
		t.Fatal(err)
	}

	return y
}

func marks(y *Year, n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = string(y.Days[i].Mark())
	}

	return strings.Join(out, " ")
}

// A day nobody has read is never drawn, or counted, as a day with nothing
// posted.
func TestI120AnUnreadDayIsNeverAQuietDay(t *testing.T) {
	y := year(t, "claude,2026-01-02T10:00Z,2026-01-02T11:00Z,a1,1,Errors\nclaude,2026-01-05T10:00Z,2026-01-09T11:00Z,a2,1,Errors\n")

	if got := marks(y, 7); got != "quiet one quiet quiet one unread unread" {
		t.Errorf("marks = %s", got)
	}

	if c := y.Count(); c.Days != 5 || c.Any != 2 {
		t.Errorf("counted %d of %d days, want 2 of 5", c.Any, c.Days)
	}

	if len(y.Days) != 365 {
		t.Errorf("%d days", len(y.Days))
	}
}

func TestANoticeCountsOnEachUTCDayItWasOpen(t *testing.T) {
	y := year(t, `claude,2026-01-01T23:50Z,2026-01-02T00:10Z,a1,1,Over midnight
openai,2026-01-03T22:00Z,2026-01-04T00:00Z,b1,1,Closed at midnight
openai,2026-01-02T05:00Z,2026-01-02T06:00Z,b2,0,Billing
claude,2026-01-05T00:00Z,2026-01-05T00:00Z,a2,0,One post
`)

	if got := marks(y, 5); got != "one one one quiet small" {
		t.Errorf("marks = %s", got)
	}

	d := y.Days[1]
	if d.ProblemCodes() != "claude" || d.SmallerCodes() != "openai" {
		t.Errorf("2 January: %v, %v", d.Problems(), d.Smaller())
	}

	if d.Says() != "2 January: Claude had a problem open" {
		t.Error(d.Says())
	}
}

func TestAFaultInTheFileIsAnError(t *testing.T) {
	ok := "claude,2026-01-02T10:00Z,2026-01-02T11:00Z,a1,1,Errors\n"

	for name, file := range map[string]string{
		"no last day":     strings.TrimPrefix(head, "# through 2026-01-05\n") + ok,
		"company":         head + strings.Replace(ok, "claude", "other", 1),
		"twice":           head + ok + ok,
		"end first":       head + "claude,2026-01-02T10:00Z,2026-01-02T09:00Z,a1,1,Errors\n",
		"id with a slash": head + strings.Replace(ok, "a1", "../a1", 1),
		"counts":          head + strings.Replace(ok, ",1,", ",yes,", 1),
		"no title":        head + strings.Replace(ok, "Errors", " ", 1),
		"another year":    head + strings.ReplaceAll(ok, "2026-", "2025-"),
	} {
		if _, err := Parse([]byte(file)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// The file the site ships.
func TestI120TheEmbeddedYearIsWhole(t *testing.T) {
	y, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	c := y.Count()

	if y.Year != 2026 || c.Days < 355 || c.Both > c.Any || c.Any > c.Days {
		t.Errorf("%d: %+v", y.Year, c)
	}

	// A company with no notice in a month is a month that was not read, until
	// somebody has looked.
	for _, co := range c.Each {
		months := map[time.Month]bool{}

		for _, n := range y.Notices {
			if n.Company == co.Company {
				months[n.Start.Month()] = true
			}
		}

		if len(months) != 12 {
			t.Errorf("%s has notices in %d months", co.Company.Name, len(months))
		}
	}

	// 1 January 2026 was a Thursday and 1 February a Sunday; a week starts on
	// Monday.
	m := y.Months()
	if len(m) != 12 || len(m[0].Pad) != 3 || len(m[1].Pad) != 6 || len(m[1].Days) != 28 {
		t.Errorf("the months do not start in the right column")
	}
}
