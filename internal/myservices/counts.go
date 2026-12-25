package myservices

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// hour is one UTC hour's checks. Its number is the hours since 1970.
type hour struct {
	n                           int32
	checks, answered, noReading uint16
}

// hourly are the last 24 hours of a service, the one in progress included,
// oldest first.
type hourly []hour

const dayHours = 24

func hourOf(t time.Time) int32 { return int32(t.Unix() / 3600) }

func (h hourly) trim(now time.Time) hourly {
	first := hourOf(now) - dayHours + 1

	return slices.DeleteFunc(h, func(x hour) bool { return x.n < first })
}

func (h *hourly) add(now time.Time, answered, noReading bool) {
	n := hourOf(now)

	if len(*h) == 0 || (*h)[len(*h)-1].n < n {
		if *h == nil {
			*h = make(hourly, 0, dayHours)
		}

		*h = append(h.trim(now), hour{n: n})
	}

	x := &(*h)[len(*h)-1]
	if x.checks == math.MaxUint16 {
		return
	}

	x.checks++

	switch {
	case answered:
		x.answered++
	case noReading:
		x.noReading++
	}
}

// encode writes the hours into the text column: "496000:12:12:0*23" is 23
// hours from that one on with 12 checks each, all answered. A quiet day is
// one or two such groups; 24 different hours are under 500 characters.
func (h hourly) encode(now time.Time) string {
	var b []byte

	h = slices.Clone(h).trim(now)

	for i := 0; i < len(h); {
		x, same := h[i], 1
		for i+same < len(h) && h[i+same] == (hour{x.n + int32(same), x.checks, x.answered, x.noReading}) {
			same++
		}

		if i > 0 {
			b = append(b, ' ')
		}

		b = strconv.AppendInt(b, int64(x.n), 10)

		for _, v := range []uint16{x.checks, x.answered, x.noReading} {
			b = strconv.AppendUint(append(b, ':'), uint64(v), 10)
		}

		if same > 1 {
			b = strconv.AppendInt(append(b, '*'), int64(same), 10)
		}

		i += same
	}

	return string(b)
}

func parseHours(s string) hourly {
	if s == "" {
		return nil
	}

	out := make(hourly, 0, dayHours)

	for f := range strings.FieldsSeq(s) {
		f, times, many := strings.Cut(f, "*")

		same, err := 1, error(nil)
		if many {
			same, err = strconv.Atoi(times)
		}

		p := strings.Split(f, ":")
		if len(p) != 4 || err != nil || same < 1 || same > dayHours {
			continue
		}

		n, bad := strconv.ParseInt(p[0], 10, 32)

		var v [3]uint16

		for i := range v {
			c, err := strconv.ParseUint(p[i+1], 10, 16)
			v[i], bad = uint16(c), cmp.Or(bad, err)
		}

		if bad != nil {
			continue
		}

		for i := range same {
			out = append(out, hour{int32(n) + int32(i), v[0], v[1], v[2]})
		}
	}

	return out
}

// Counts is a number of checks and what they saw.
type Counts struct {
	Checks, Answered, NoReading int
}

// Last24 sums the last 24 hours, to the hour.
func Last24(hours string, now time.Time) Counts {
	var c Counts

	for _, x := range parseHours(hours).trim(now) {
		c.Checks += int(x.checks)
		c.Answered += int(x.answered)
		c.NoReading += int(x.noReading)
	}

	return c
}

// today is the UTC day in progress. ms are the answer times, one for each
// answer whose time is known.
type today struct {
	day                         time.Time
	checks, answered, noReading int
	ms                          []uint16
}

func dayOf(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

func (d *today) add(answered, noReading bool, ms int) {
	d.checks++

	switch {
	case answered:
		d.answered++
		d.ms = append(d.ms, uint16(min(max(ms, 0), math.MaxUint16)))
	case noReading:
		d.noReading++
	}
}

func (d *today) median() int {
	if len(d.ms) == 0 {
		return 0
	}

	s := slices.Clone(d.ms)
	slices.Sort(s)

	return int(s[len(s)/2])
}

// resume takes up the day in progress where the last process left it: from
// its row, or after a crash from the hours, which are written more often. Of
// the answer times only the median was kept, which stands for those it was
// made of; those after it are not known, and are left out.
func resume(d store.ServiceDay, h hourly, now time.Time) today {
	t := today{day: dayOf(now), checks: d.Checks, answered: d.Answered, noReading: d.NoReading}

	first, c := hourOf(t.day), Counts{}

	for _, x := range h {
		if x.n >= first {
			c.Checks += int(x.checks)
			c.Answered += int(x.answered)
			c.NoReading += int(x.noReading)
		}
	}

	if c.Checks > t.checks {
		t.checks, t.answered, t.noReading = c.Checks, c.Answered, c.NoReading
	}

	if d.Answered > 0 {
		t.ms = slices.Grow(t.ms, d.Answered+16)
		for range d.Answered {
			t.ms = append(t.ms, uint16(min(d.MedianMS, math.MaxUint16)))
		}
	}

	return t
}
