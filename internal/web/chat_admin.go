package web

import (
	"strconv"
	"strings"
	"time"
)

// ChatAdmin is the visitor chat as Admin shows it: numbers, and never a word
// of what was asked.
type ChatAdmin struct {
	// State is one line on whether it answers now, and Why the one under it.
	State, Why string
	Good       bool
	Model      string
	Budget     float64 // dollars a day
	Days       []ChatAdminDay
}

// ChatAdminDay is one UTC day of it.
type ChatAdminDay struct {
	Day                   string
	Asked, Free, Answered int
	USD, FreeUSD          float64
	Refused               []ChatRefused
}

// ChatRefused is how many questions were turned down for one reason.
type ChatRefused struct {
	Name string
	N    int
}

// Money is dollars with as many places as a small sum needs.
func (d ChatAdminDay) Money() string { return cents(d.USD) }

// FreeMoney is the part of it that questions without an account cost.
func (d ChatAdminDay) FreeMoney() string { return cents(d.FreeUSD) }

// Each is what one answer cost on average.
func (d ChatAdminDay) Each() string {
	if d.Answered == 0 {
		return ""
	}

	return "$" + strconv.FormatFloat(d.USD/float64(d.Answered), 'f', 5, 64)
}

// Turned is the refusals in words.
func (d ChatAdminDay) Turned() string {
	var out []string
	for _, r := range d.Refused {
		out = append(out, r.Name+" "+Num(r.N))
	}

	return strings.Join(out, " · ")
}

// Label is the day in words.
func (d ChatAdminDay) Label() string {
	t, err := time.Parse("2006-01-02", d.Day)
	if err != nil {
		return d.Day
	}

	return t.Format("Mon 2 Jan")
}

// Cap is the day's budget in words.
func (c ChatAdmin) Cap() string { return cents(c.Budget) }

func cents(usd float64) string {
	if usd > 0 && usd < .01 {
		return "under $0.01"
	}

	return "$" + strconv.FormatFloat(usd, 'f', 2, 64)
}
