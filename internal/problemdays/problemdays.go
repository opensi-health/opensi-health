// Package problemdays is a year of days on which a company's own status page
// had a notice open. The notices are in a file, one row each, read from
// each company's history page: this package adds nothing to them and
// decides nothing about a service's present status.
//
// It imports the standard library only.
package problemdays

import (
	"bytes"
	_ "embed"
	"encoding/csv"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Company is one status page the file was read from.
type Company struct {
	ID      string // in the file and in the page's address
	Name    string
	Covers  string // what its status page covers, in its own product names
	History string // the page every notice is on
	notice  string // a notice is this and its id
}

// Companies is every company the file covers, in the order the page shows
// them. One is added only when its whole year could be read: a gap must never
// look like a day with nothing posted.
var Companies = []Company{
	{"claude", "Claude", "claude.ai, Claude Code and the Claude API", "https://status.claude.com/history", "https://status.claude.com/incidents/"},
	{"openai", "OpenAI", "ChatGPT, Codex and the OpenAI API", "https://status.openai.com/history", "https://status.openai.com/incidents/"},
}

// Notice is one incident a company posted.
type Notice struct {
	Company Company
	ID      string
	Title   string // the company's own words
	Start   time.Time
	End     time.Time
	// Counts says the notice is about getting answers or getting in: the
	// chat, the API or the coding agent. The rule is on the page.
	Counts bool
}

// URL is the company's own page about it.
func (n Notice) URL() string { return n.Company.notice + n.ID }

// Mark is what a day shows for the companies looked at.
type Mark string

const (
	Unread Mark = "unread" // nobody has read the pages for this day yet
	Quiet  Mark = "quiet"  // nothing was posted
	Small  Mark = "small"  // only notices that do not count
	One    Mark = "one"    // one company posted a problem
	Both   Mark = "both"   // two or more did
)

// Day is one UTC day.
type Day struct {
	Date    time.Time
	Read    bool
	Notices []Notice // open at any time that day, in order of start
}

// Problems is the companies with a notice that counts, in page order.
func (d Day) Problems() []Company { return d.with(func(n Notice) bool { return n.Counts }) }

// Smaller is the companies that posted only notices that do not count.
func (d Day) Smaller() []Company {
	counted := d.Problems()

	return d.with(func(n Notice) bool { return !n.Counts && !slices.Contains(counted, n.Company) })
}

func (d Day) with(is func(Notice) bool) []Company {
	var out []Company

	for _, c := range Companies {
		if slices.ContainsFunc(d.Notices, func(n Notice) bool { return n.Company == c && is(n) }) {
			out = append(out, c)
		}
	}

	return out
}

// Mark is how the day is drawn.
func (d Day) Mark() Mark {
	switch p := d.Problems(); {
	case !d.Read:
		return Unread
	case len(p) > 1:
		return Both
	case len(p) == 1:
		return One
	case len(d.Notices) > 0:
		return Small
	}

	return Quiet
}

// ProblemCodes and SmallerCodes are the same two lists as ids, for a script.
func (d Day) ProblemCodes() string { return codes(d.Problems()) }

// SmallerCodes is the ids of Smaller.
func (d Day) SmallerCodes() string { return codes(d.Smaller()) }

func codes(cs []Company) string {
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.ID
	}

	return strings.Join(ids, " ")
}

// Says is the day in words: "17 March: Claude and OpenAI had a problem open".
func (d Day) Says() string {
	day := d.Date.Format("2 January")

	names := func(cs []Company) string {
		s := make([]string, len(cs))
		for i, c := range cs {
			s[i] = c.Name
		}

		return strings.Join(s, " and ")
	}

	switch d.Mark() {
	case Unread:
		return day + ": not read yet"
	case Quiet:
		return day + ": nothing posted"
	case Small:
		return day + ": only an uncounted notice"
	}

	return day + ": " + names(d.Problems()) + " had a problem open"
}

// Year is every day of one year.
type Year struct {
	Year    int
	Through time.Time // the last day read
	Days    []Day
	Notices []Notice
}

// Count is what the headline says. Each is by company, in page order.
type Count struct {
	Days, Any, Both int
	Each            []CompanyCount
}

// CompanyCount is the problem days and the notices of one company.
type CompanyCount struct {
	Company       Company
	Days, Notices int
}

// Count counts the days that were read, and no other.
func (y *Year) Count() Count {
	c := Count{Each: make([]CompanyCount, len(Companies))}
	for i, co := range Companies {
		c.Each[i].Company = co

		for _, n := range y.Notices {
			if n.Company == co {
				c.Each[i].Notices++
			}
		}
	}

	for _, d := range y.Days {
		if !d.Read {
			continue
		}

		c.Days++

		p := d.Problems()
		if len(p) > 0 {
			c.Any++
		}

		if len(p) == len(Companies) {
			c.Both++
		}

		for i, co := range Companies {
			if slices.Contains(p, co) {
				c.Each[i].Days++
			}
		}
	}

	return c
}

// Month is one month of the calendar. Pad is the empty cells before the 1st,
// in a week that starts on Monday.
type Month struct {
	Name string
	Pad  []struct{}
	Days []Day
	// Any is the days of it with a problem, and Read the days read.
	Any, Read int
}

// Months splits the year.
func (y *Year) Months() []Month {
	out := make([]Month, 0, 12)

	for _, d := range y.Days {
		if d.Date.Day() == 1 {
			out = append(out, Month{Name: d.Date.Format("January"), Pad: make([]struct{}, (int(d.Date.Weekday())+6)%7)})
		}

		m := &out[len(out)-1]
		m.Days = append(m.Days, d)

		if d.Read {
			m.Read++
		}

		if len(d.Problems()) > 0 && d.Read {
			m.Any++
		}
	}

	return out
}

const (
	stamp   = "2006-01-02T15:04Z"
	through = "# through "
)

var header = []string{"company", "start", "end", "id", "counts", "title"}

// Parse reads a file. Its first line is "# through YYYY-MM-DD", the last day
// read to its end; a day after it is unread, whatever rows say. Every fault
// is an error: a file with one must not be shown.
func Parse(b []byte) (*Year, error) {
	first, rest, _ := bytes.Cut(b, []byte("\n"))

	last, err := time.Parse(through+time.DateOnly, strings.TrimSpace(string(first)))
	if err != nil {
		return nil, fmt.Errorf("the first line must say %qYYYY-MM-DD: %w", through, err)
	}

	r := csv.NewReader(bytes.NewReader(rest))
	r.FieldsPerRecord = len(header)

	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}

	if len(rows) < 2 || !slices.Equal(rows[0], header) {
		return nil, errors.New("the columns must be " + strings.Join(header, ","))
	}

	y := &Year{Year: last.Year(), Through: last}
	seen := map[string]bool{}

	for i, row := range rows[1:] {
		n, err := notice(row)
		if err == nil && seen[n.URL()] {
			err = errors.New("listed twice")
		}

		if err == nil && (n.End.Year() < y.Year || n.Start.Year() > y.Year) {
			err = errors.New("not of this year")
		}

		if err != nil {
			return nil, fmt.Errorf("row %d (%s): %w", i+1, row[3], err)
		}

		seen[n.URL()] = true
		y.Notices = append(y.Notices, n)
	}

	slices.SortStableFunc(y.Notices, func(a, b Notice) int { return a.Start.Compare(b.Start) })

	for d := time.Date(y.Year, 1, 1, 0, 0, 0, 0, time.UTC); d.Year() == y.Year; d = d.AddDate(0, 0, 1) {
		day := Day{Date: d, Read: !d.After(last)}

		if day.Read {
			for _, n := range y.Notices {
				if n.on(d) {
					day.Notices = append(day.Notices, n)
				}
			}
		}

		y.Days = append(y.Days, day)
	}

	return y, nil
}

func notice(row []string) (Notice, error) {
	i := slices.IndexFunc(Companies, func(c Company) bool { return c.ID == row[0] })
	if i < 0 {
		return Notice{}, fmt.Errorf("no company %q", row[0])
	}

	start, err := time.Parse(stamp, row[1])
	if err != nil {
		return Notice{}, err
	}

	end, err := time.Parse(stamp, row[2])
	if err != nil {
		return Notice{}, err
	}

	switch {
	case end.Before(start):
		return Notice{}, errors.New("ends before it starts")
	case row[3] == "" || strings.Trim(strings.ToLower(row[3]), "abcdefghijklmnopqrstuvwxyz0123456789") != "":
		return Notice{}, errors.New("the id is not letters and digits")
	case row[4] != "0" && row[4] != "1":
		return Notice{}, errors.New("counts is 0 or 1")
	case strings.TrimSpace(row[5]) == "":
		return Notice{}, errors.New("no title")
	}

	return Notice{Company: Companies[i], ID: row[3], Title: row[5], Start: start, End: end, Counts: row[4] == "1"}, nil
}

// on reports whether the notice was open at any time of the UTC day. One that
// closed at midnight was not open on the day that began then.
func (n Notice) on(day time.Time) bool {
	next := day.AddDate(0, 0, 1)
	if n.Start.Equal(n.End) {
		return !n.Start.Before(day) && n.Start.Before(next)
	}

	return n.Start.Before(next) && n.End.After(day)
}

//go:embed 2026.csv
var file2026 []byte

// Load is the embedded year. A fault in the file stops the tests, and the
// page then answers with an error, never with a wrong day.
var Load = sync.OnceValues(func() (*Year, error) { return Parse(file2026) })
