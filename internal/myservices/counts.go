package myservices

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// hour is one UTC hour's checks. Its number is the hours since 1970.
type hour struct {
	n                           int64
	checks, answered, noReading int
}

// hourly are the last 24 hours of a service, the one in progress included,
// oldest first.
type hourly []hour

const dayHours = 24

func hourOf(t time.Time) int64 { return t.Unix() / 3600 }

func (h hourly) trim(now time.Time) hourly {
	first := hourOf(now) - dayHours + 1

	return slices.DeleteFunc(h, func(x hour) bool { return x.n < first })
}

func (h hourly) add(now time.Time, answered, noReading bool) hourly {
	h = h.trim(now)

	if n := hourOf(now); len(h) == 0 || h[len(h)-1].n < n {
		h = append(h, hour{n: n})
	}

	x := &h[len(h)-1]
	x.checks++

	switch {
	case answered:
		x.answered++
	case noReading:
		x.noReading++
	}

	return h
}

// encode writes the hours into the text column: "496000:12:12:0 ...". 24 of
// them, at 60 checks an hour, are under 400 characters.
func (h hourly) encode() string {
	var b strings.Builder

	for i, x := range h {
		if i > 0 {
			b.WriteByte(' ')
		}

		b.WriteString(strconv.FormatInt(x.n, 10))

		for _, v := range []int{x.checks, x.answered, x.noReading} {
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(v))
		}
	}

	return b.String()
}

func parseHours(s string) hourly {
	var out hourly

	for _, f := range strings.Fields(s) {
		p := strings.Split(f, ":")
		if len(p) != 4 {
			continue
		}

		var (
			v  [4]int64
			ok = true
		)

		for i := range p {
			n, err := strconv.ParseInt(p[i], 10, 64)
			v[i], ok = n, ok && err == nil
		}

		if ok {
			out = append(out, hour{n: v[0], checks: int(v[1]), answered: int(v[2]), noReading: int(v[3])})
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
		c.Checks += x.checks
		c.Answered += x.answered
		c.NoReading += x.noReading
	}

	return c
}

// today is the UTC day in progress. ms are the answer times; there is one for
// each answer.
type today struct {
	day                         time.Time
	checks, answered, noReading int
	ms                          []int32
}

func dayOf(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

func (d *today) add(answered, noReading bool, ms int) {
	d.checks++

	switch {
	case answered:
		d.answered++
		d.ms = append(d.ms, int32(ms))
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
