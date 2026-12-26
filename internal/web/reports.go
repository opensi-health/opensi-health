package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"weak"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// ReportRow is one service in a monthly reliability report.
type ReportRow struct {
	Slug     string           `json:"slug"`
	Name     string           `json:"name"`
	Category catalog.Category `json:"category"`
	Kind     string           `json:"-"` // the word for what it is
	Uptime   float64          `json:"uptime"`
	Days     int              `json:"days"` // days with data
	// Few says the month holds fewer checks of ours than a figure needs
	// (engine.MinFigureCalls): the row then shows none.
	Few       bool          `json:"few,omitempty"`
	Incidents int           `json:"incidents"`
	Downtime  time.Duration `json:"downtime_ns"`
	// WorstDay is the day of the month that went worst, as "11 Dec", and
	// WorstWhat says why: "2 h 54 min in incident" or "3 failed checks"
	// (worstOf). A report stored before WorstWhat named the day with the
	// lowest uptime and gives no reason.
	WorstDay  string `json:"worst_day,omitempty"`
	WorstWhat string `json:"worst_what,omitempty"`
	// Source is where the row's figures come from: our own checks, or the
	// provider's official status page.
	Source string `json:"source,omitempty"`
	// Reach says that the row's figure comes only from checks that the API
	// server answers: no model was run. It is not an uptime figure, so the
	// report shows none, and the row's own monthly page names it for what
	// it is.
	Reach bool `json:"reach,omitempty"`
	// Called says that model calls of ours ran for the service on a day of
	// the month, directly or through a gateway: it is measured by us, as the
	// home page says (measuredByUs), whether or not those calls are frequent
	// enough to be its uptime figure. A report stored before the field
	// existed says it through its Source.
	Called bool `json:"called,omitempty"`
	// Since is the day the service was first read, as YYYY-MM-DD, when that
	// is after the report's From day: the row speaks for no earlier day.
	Since string `json:"since,omitempty"`
	// AlreadyOpen counts the incidents among Incidents that the official
	// page already reported at our first reading. They add nothing to
	// Downtime or the worst day, as we do not know how long they lasted in
	// the month. OpenSince is what the time cell says of them: "Open since 1
	// Mar 2026", or "Already open on 22 Dec" when the provider gives no start.
	AlreadyOpen int    `json:"already_open,omitempty"`
	OpenSince   string `json:"open_since,omitempty"`
	// Minor counts the incidents the vendor itself marks minor. They are
	// listed, and are in none of Incidents, Downtime or the worst day.
	Minor int `json:"minor,omitempty"`
	// LongRunning notes a long-running regional event of the month:
	// "Long-running regional event since 1 Mar 2026". It is no incident of
	// the row.
	LongRunning string `json:"long_running,omitempty"`
	// Earlier notes the incidents that began before the month and were open
	// in it: "1 older incident, open since 10 Nov 2026, not counted here".
	// Each counts in the month it began.
	Earlier string `json:"earlier,omitempty"`
	// Unread is how long in the month we had no reading of the service.
	Unread time.Duration `json:"unread_ns,omitempty"`
	// NoStatus says that the service had no status when the report of a
	// running month was made: the home page does not count it at that moment.
	NoStatus bool `json:"no_status,omitempty"`
	// Unjudged says that its status page monitors none of the parts it lists:
	// the row has what the provider posted, and may lack the rest.
	Unjudged bool `json:"unjudged,omitempty"`
}

// UnjudgedNote is the row's note of a page that monitors nothing, or "".
func (r ReportRow) UnjudgedNote() string {
	if !r.Unjudged {
		return ""
	}

	return "Its status page doesn’t monitor the parts it lists, so incidents may be missing"
}

// NoStatus is how many of the services had no status when the report of a
// running month was made.
func (r *Report) NoStatus() int {
	n := 0

	for _, row := range r.Rows {
		if row.NoStatus {
			n++
		}
	}

	return n
}

// WatchedLine is how many services the report is of, by the home page's count:
// "197 services watched", and "1 more without a status right now".
func (r *Report) WatchedLine() string {
	n := r.NoStatus()
	line := Count(len(r.Rows)-n, "service", "services") + " watched"

	if n > 0 {
		line += ", " + Num(n) + " more without a status right now"
	}

	return line
}

// WatchedFrom is the row's note of a first reading later than the report's
// first day: "Watched from 22 Dec", or "".
func (r ReportRow) WatchedFrom() string {
	at, err := time.Parse("2006-01-02", r.Since)
	if err != nil {
		return ""
	}

	return "Watched from " + at.Format("2 Jan")
}

// MinorNote is the row's note of incidents its figures leave out, or "".
func (r ReportRow) MinorNote() string {
	if r.Minor == 0 {
		return ""
	}

	return Count(r.Minor, "minor incident", "minor incidents") + ", not counted"
}

// MinorTotal is how many incidents the figures leave out as minor.
func (r *Report) MinorTotal() int {
	n := 0
	for _, row := range r.Rows {
		n += row.Minor
	}

	return n
}

// AnyMinor reports whether a row has incidents the figures leave out.
func (r *Report) AnyMinor() bool {
	for _, row := range r.Rows {
		if row.Minor > 0 {
			return true
		}
	}

	return false
}

// Timed reports whether the row has incidents with a time of ours to show.
func (r ReportRow) Timed() bool { return r.Incidents > r.AlreadyOpen }

// Report is the monthly reliability report.
type Report struct {
	Month     string    `json:"month"` // YYYY-MM
	Generated time.Time `json:"generated"`
	Complete  bool      `json:"complete"` // the month is over
	// Archived is set on a month that was closed and stored: its figures are
	// not worked out again.
	Archived bool `json:"-"`
	Sample   bool `json:"sample,omitempty"`
	// From is the first day of the month there is anything for, as
	// YYYY-MM-DD. A report stored before it was recorded has none.
	From      string      `json:"from,omitempty"`
	Rows      []ReportRow `json:"rows"`
	Incidents int         `json:"incidents"`
	LeadCount int         `json:"lead_count"`  // incidents we saw before the vendor's page
	LeadMed   int         `json:"lead_median"` // median lead, minutes
	// WorstByTrouble says that the rows' worst days follow worstOf: the most
	// time in incident, or the most failed checks. A report stored before
	// it named the day with the lowest uptime.
	WorstByTrouble bool `json:"worst_by_trouble,omitempty"`
	// Unread is how long in the month we had no reading of any service.
	// UnreadSince is the day the record of this starts, as YYYY-MM-DD, when
	// that is after the month began: nothing is known of earlier gaps.
	Unread      time.Duration `json:"unread_ns,omitempty"`
	UnreadSince string        `json:"unread_since,omitempty"`
	// List is the incidents of the month, and those open from before it, one
	// by one. It is nil in a report stored before it was kept, and empty for
	// a month with no incident.
	List []ReportIncident `json:"list"`
}

// unreadSince is the sentence on where the record starts, or "".
func unreadSince(day string) string {
	at, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}

	return " Our record of missed readings starts on " + at.Format("2 Jan") + "."
}

// UnreadNote is what the report says of the time we read nothing, or "" when
// the record holds none.
func (r *Report) UnreadNote() string {
	var note string

	if r.Unread >= time.Minute {
		note = r.inMonth("no readings of any service", r.Unread) + " An incident in that time may be missing."
	} else if !slices.ContainsFunc(r.Rows, func(row ReportRow) bool { return r.UnreadRow(row) != "" }) {
		return ""
	} else {
		note = "For some services we had no readings for a part of the month; their rows say how long."
	}

	return note + unreadSince(r.UnreadSince)
}

// UnreadRow is the row's note of time without a reading beyond what the
// report's own note says of every service, or "".
func (r *Report) UnreadRow(row ReportRow) string {
	if row.Unread-r.Unread < 10*time.Minute {
		return ""
	}

	return "No readings for " + incident.Human(row.Unread)
}

// UnreadNoteOf is what the row's own monthly page says, or "".
func (r *Report) UnreadNoteOf(row ReportRow, name string) string {
	if row.Unread < time.Minute {
		return ""
	}

	// The page has already said that the month is not over.
	return "We had no readings of " + name + " for " + incident.Human(row.Unread) + " in " + r.Label() + "." + unreadSince(r.UnreadSince)
}

// inMonth is "We had no readings of X for 8 h in September 2026.", or "So far
// in September 2026 we had …" while the month runs.
func (r *Report) inMonth(what string, d time.Duration) string {
	if !r.Complete {
		return "So far in " + r.Label() + " we had " + what + " for " + incident.Human(d) + "."
	}

	return "We had " + what + " for " + incident.Human(d) + " in " + r.Label() + "."
}

// Label is the month as a heading: "September 2026".
func (r *Report) Label() string {
	t, err := time.Parse("2006-01", r.Month)
	if err != nil {
		return r.Month
	}

	return t.Format("January 2006")
}

// FromDay is the day the report's data starts, as "18 December", or "" when
// that is the first of the month or was not recorded.
func (r *Report) FromDay() string {
	from, err := time.Parse(time.DateOnly, r.From)
	if err != nil || from.Day() == 1 {
		return ""
	}

	return from.Format("2 January")
}

// WorstNote says how the report chose each row's worst day.
func (r *Report) WorstNote() string {
	if r.WorstByTrouble {
		return "Worst day is the day with the most time in incident, or the most failed checks for services we measure."
	}

	return "Worst day is the day with the lowest uptime of ours."
}

// NoWorst is what a screen reader hears for a row with no worst day.
func (r ReportRow) NoWorst() string {
	if r.Incidents == 0 && r.Minor > 0 {
		return "Only minor incidents this month"
	}

	if r.Incidents == 0 {
		return "No incidents this month"
	}

	return "No worst day recorded"
}

// earlierBegun is whichever of two already open incidents began first; one
// with a start from the provider goes before one without.
func earlierBegun(a, b *incident.Incident) *incident.Incident {
	if a == nil {
		return b
	}

	at, known := a.Began()
	bt, bknown := b.Began()

	if bknown && (!known || bt.Before(at)) || (!known && !bknown && b.StartedAt.Before(a.StartedAt)) {
		return b
	}

	return a
}

// reportOpenSince is what a row says of an incident that was already open, and of
// its end when it ended in the month.
func reportOpenSince(inc *incident.Incident, end time.Time) string {
	if inc == nil {
		return ""
	}

	at, known := inc.Began()

	switch {
	case endedBy(inc, end) && known:
		return "Open " + fromTo(at, inc.Ended())
	case known:
		return "Open since " + at.UTC().Format("2 Jan 2006")
	case endedBy(inc, end):
		return "Already open on " + inc.StartedAt.UTC().Format("2 Jan") + ", resolved on " + inc.Ended().UTC().Format("2 Jan")
	}

	return "Already open on " + inc.StartedAt.UTC().Format("2 Jan")
}

// endedBy reports whether an incident was over before end, the end of the
// report's month.
func endedBy(inc *incident.Incident, end time.Time) bool {
	return !inc.Open() && inc.Ended().Before(end)
}

// fromTo is a span in days: "from 1 Mar 2026 to 23 Dec 2026".
func fromTo(from, to time.Time) string {
	return "from " + from.UTC().Format("2 Jan 2006") + " to " + to.UTC().Format("2 Jan 2006")
}

// longNote is the row's note of the long-running regional events that were
// open in the month while we watched: how many, where there is more than one,
// and when the first of them began.
func longNote(s *engine.Snapshot, v *engine.Service, start, end time.Time) string {
	var event *incident.Incident

	n := 0

	for _, inc := range s.LongRunning {
		if inc.ServiceID != v.Def.ID || !inc.StartedAt.Before(end) || (!inc.Open() && inc.Ended().Before(start)) {
			continue
		}

		event = earlierBegun(event, inc)
		n++
	}

	if event == nil {
		return ""
	}

	at, known := event.Began()
	if !known {
		at = event.StartedAt
	}

	what := "Long-running regional event "
	if n > 1 {
		what = fmt.Sprintf("%d long-running regional events, the first ", n)
	}

	if endedBy(event, end) {
		return what + fromTo(at, event.Ended())
	}

	return what + "since " + at.UTC().Format("2 Jan 2006")
}

// earlierNote is the row's note of the incidents that began before the month
// and were open in it: how many, and from when the first of them.
func earlierNote(s *engine.Snapshot, v *engine.Service, start, end time.Time) string {
	var first *incident.Incident

	n := 0

	for _, inc := range s.Incidents {
		if inc.ServiceID != v.Def.ID || !inc.CountStart().Before(start) || (!inc.Open() && !inc.Ended().After(start)) {
			continue
		}

		if first == nil || inc.LongSince().Before(first.LongSince()) {
			first = inc
		}

		n++
	}

	if n == 0 {
		return ""
	}

	note := Count(n, "older incident", "older incidents")
	if n > 1 {
		note += ", the first"
	}

	at, known := first.Began()

	switch {
	case !known && endedBy(first, end):
		return note + " already open on " + first.StartedAt.UTC().Format("2 Jan 2006") + ", resolved on " + first.Ended().UTC().Format("2 Jan 2006") + ", not counted here"
	case !known:
		return note + " already open on " + first.StartedAt.UTC().Format("2 Jan 2006") + ", not counted here"
	case endedBy(first, end):
		return note + " " + fromTo(at, first.Ended()) + ", not counted here"
	}

	return note + " open since " + at.UTC().Format("2 Jan 2006") + ", not counted here"
}

// ownSpans is the time an incident counts in the month it is counted in, which
// begins at start. A provider can post an impact that lies before the notice of
// it, also in the month before: no other month counts that time, so this one
// does. One that has run for weeks counts from the month on.
func ownSpans(inc *incident.Incident, start, now time.Time) []incident.Period {
	spans := slices.Clone(inc.CountedSpans(now))
	if !inc.Detail.LongRunning {
		return spans
	}

	for i := range spans {
		if spans[i].From.Before(start) {
			spans[i].From = start
		}
	}

	return spans
}

// FewCalls is the row's note of why a service we call shows no uptime, or "".
func (r ReportRow) FewCalls() string {
	if !r.Called || r.HasUptime() {
		return ""
	}

	return "Too few calls for an uptime figure"
}

// Quiet is the rows with no incident in the month. A phone folds them.
func (r *Report) Quiet() []ReportRow {
	var out []ReportRow

	for _, row := range r.Rows {
		if row.Incidents == 0 {
			out = append(out, row)
		}
	}

	return out
}

// worstOf picks the day of [start, end) that went worst for a service. With
// an incident in the month, it is the day with the most time in incident:
// each incident is split across the UTC days it covers, an open one running
// until now, and only its part inside the month counts. Without one, for a
// service whose figures are our own checks or calls, it is the day with the
// most failed checks, if any failed. A tie goes to the most recent day.
func worstOf(v *engine.Service, incs []*incident.Incident, ours bool, start, end, now time.Time) (day, what string) {
	if len(incs) > 0 {
		in := map[time.Time]time.Duration{}

		var spans []incident.Period

		for _, inc := range incs {
			// An incident is a candidate on the day it started, even when it
			// lasted under a minute.
			in[inc.CountStart().UTC().Truncate(24*time.Hour)] += 0

			spans = append(spans, inc.CountedSpans(now)...)
		}

		for _, p := range spans {
			from, to := p.From.UTC(), p.To.UTC()
			if from.Before(start) {
				from = start
			}

			if to.After(end) {
				to = end
			}

			for d := from.Truncate(24 * time.Hour); d.Before(to); d = d.Add(24 * time.Hour) {
				// Time two incidents share is one time.
				in[d] = incident.Covered(spans, latest(d, start), earliest(d.Add(24*time.Hour), end))
			}
		}

		var (
			best    time.Time
			longest time.Duration = -1
		)

		for d, dur := range in {
			if dur > longest || (dur == longest && d.After(best)) {
				best, longest = d, dur
			}
		}

		return best.Format("2 Jan"), incident.Human(longest) + " in incident"
	}

	if !ours {
		return "", ""
	}

	var (
		best time.Time
		most int
	)

	for _, d := range v.Days {
		if d.Date.Before(start) || !d.Date.Before(end) || !d.Measured || d.Failed < 1 {
			continue
		}

		if d.Failed > most || (d.Failed == most && d.Date.After(best)) {
			best, most = d.Date, d.Failed
		}
	}

	if most == 0 {
		return "", ""
	}

	return best.Format("2 Jan"), Count(most, "failed check", "failed checks")
}

// SourceTag is what a report row shows for its source: Short, two words that
// stay on one line. The note at the foot of the page says the rest. Tip is the
// clause in full, and the letters are the directory's: O for
// the official status page, M for a measurement.
type SourceTag struct{ Letter, Tip, Short string }

// SourceTag gives the tag of the row's source. A row with no source (a report
// stored before the column existed) has none.
func (r ReportRow) SourceTag() SourceTag {
	if r.Called {
		return SourceTag{"M", "Measured by us with real calls", "Our calls"}
	}

	switch r.Source {
	case "Official status page":
		return SourceTag{"O", "Official status page", "Status page"}
	case "Our calls":
		return SourceTag{"M", "Measured by us with real calls", "Our calls"}
	case "Our checks":
		// Not M: a check that the API server answers runs no model
		// (measuredByUs). A row stored before Reach existed is one too.
		return SourceTag{"A", reachTitle + ": no model is run", "Our check"}
	}

	return SourceTag{}
}

// AlsoChecked reports whether a row that stands on the official page is also
// one whose API we check answers (OpenRouter): it shows the A tag beside
// the O, so the report does not read as if we only read the official page.
func (r ReportRow) AlsoChecked() bool {
	return r.Reach && r.Source == "Official status page" && !r.Called
}

// HasUptime reports whether the row carries an uptime figure of ours: days of
// model calls, not of checks that the API server answers.
func (r ReportRow) HasUptime() bool {
	return r.Days > 0 && !r.Few && !r.Reach && r.Source != "Our checks"
}

// Measured is how many rows are measured by us: our model calls ran for
// them in the month, whether or not they are frequent enough to be an uptime
// figure (HasUptime).
func (r *Report) Measured() int {
	n := 0

	for _, row := range r.Rows {
		if row.Called || row.Source == "Our calls" {
			n++
		}
	}

	return n
}

// AnyReach reports whether a row's source is checks that the API server
// answers, so that the legend explains the tag only when it is there.
func (r *Report) AnyReach() bool {
	for _, row := range r.Rows {
		if row.SourceTag().Letter == "A" || row.AlsoChecked() {
			return true
		}
	}

	return false
}

// Reports keeps finished reports in memory. A report for a month still
// inside the 90-day history is computed from the snapshot; older ones were
// stored when their month ended.
type Reports struct {
	mu     sync.Mutex
	stored map[string]*Report

	// built is what Build made of one snapshot, by month, at builtAt. Nearly
	// every page asks which months have a report, and most ask for the rows of
	// one: working a month out again for each took half of the processor time
	// of the site.
	buildMu sync.Mutex
	builtOf weak.Pointer[engine.Snapshot] // weak: it keeps no old snapshot in memory
	builtAt time.Time
	built   map[string]*Report
}

// builtFor is how long a report worked out from a snapshot stands for that
// snapshot: its lengths of time run on with the clock. It is what a page of
// the cache stands for.
const builtFor = CacheTTL

// build is Build, done once for a snapshot. The report is shared: no caller
// changes it.
func (r *Reports) build(s *engine.Snapshot, month string, now time.Time) *Report {
	r.buildMu.Lock()
	defer r.buildMu.Unlock()

	if age := now.Sub(r.builtAt); r.builtOf != weak.Make(s) || age < 0 || age >= builtFor {
		r.builtOf, r.builtAt, r.built = weak.Make(s), now, map[string]*Report{}
	}

	rep, ok := r.built[month]
	if !ok {
		rep = Build(s, month, now)

		// A month comes from the address of a page: one that has no report is
		// kept only where Months asks for it at each page, so that made-up
		// months cannot fill the map.
		recent := false
		for i := range 4 {
			recent = recent || month == now.UTC().AddDate(0, -i, 0).Format("2006-01")
		}

		if rep != nil || recent {
			r.built[month] = rep
		}
	}

	return rep
}

// NewReports returns an empty book.
func NewReports() *Reports { return &Reports{stored: map[string]*Report{}} }

// Put stores a finished report.
func (r *Reports) Put(rep *Report) {
	r.mu.Lock()
	defer r.mu.Unlock()

	rep.Archived = true
	r.stored[rep.Month] = rep
}

// reported is the services a month's report has a row for: those we watch now,
// and those whose page cannot be read at this moment but that we have read, or
// hold an incident of. A page that is out of reach when the report is made
// takes nothing back. One whose page monitors none of its parts, with no
// incident held, has no row: a row would say that it had none.
func reported(s *engine.Snapshot, held map[uint32][]*incident.Incident) []*engine.Service {
	var out []*engine.Service

	for _, v := range s.Services {
		if noSource(v) {
			continue
		}

		if rated(v) || len(held[v.Def.ID]) > 0 || (v.HasO && !v.Since.IsZero() && !unjudged(v)) {
			out = append(out, v)
		}
	}

	return out
}

// unjudged is Blind that a page out of reach at this moment does not undo: it
// goes by the last reading of the page.
func unjudged(v *engine.Service) bool {
	return Blind(v) || (v.HasO && v.LastUnmonitored && v.Official == status.NoData && v.Measured == status.NoData && len(KnownDays(v.Days)) == 0)
}

// Build computes the report of a month from the snapshot.
//
// A row is a provider the site watches: every service with a status, as the
// home board counts them, so a quiet month is a row and not a gap. A
// provider is one service, so it is one row, named like its tile. What had
// trouble comes first, the longest time in incident first; then what we
// measure; then the rest as the catalog lists it. A month the snapshot holds
// no day of data and no incident for has no report.
func Build(s *engine.Snapshot, month string, now time.Time) *Report {
	start, err := time.Parse("2006-01", month)
	if err != nil || start.After(now) {
		return nil
	}

	end := start.AddDate(0, 1, 0)
	rep := &Report{Month: month, Generated: now.UTC(), Complete: !now.Before(end), Sample: s.Sample, WorstByTrouble: true, List: []ReportIncident{}}
	rep.Unread = incident.Covered(s.Unread, start, end)

	if s.UnreadSince.After(start) && s.UnreadSince.Before(end) {
		rep.UnreadSince = s.UnreadSince.UTC().Format("2006-01-02")
	}

	days := func(v *engine.Service) (n int, mean float64, few bool) {
		sum := 0.0

		var measured []engine.Day

		for _, d := range v.Days {
			// Only a day we measured has an uptime: see engine.Day.Measured.
			if d.Date.Before(start) || !d.Date.Before(end) || !d.Measured {
				continue
			}

			n++
			sum += d.Uptime
			measured = append(measured, d)
		}

		if n == 0 {
			return 0, 0, false
		}

		return n, sum / float64(n), engine.TooFewCalls(measured)
	}

	var (
		leads []int
		from  time.Time
	)

	// first notes the earliest moment of the month there is anything for.
	first := func(at time.Time) {
		if from.IsZero() || at.Before(from) {
			from = at
		}
	}

	// The first reading of each row's service, set beside From once it is known.
	since := map[string]time.Time{}
	held := reportHeld(s, start, end)

	for _, v := range reported(s, held) {
		// A service we first read after the month ended has nothing to say of
		// it. A first reading older than the history we keep is only the
		// oldest one still held, and says nothing of the month.
		read := time.Time{}
		if young(v.Since, now) {
			read = v.Since.UTC()
		}

		if !read.Before(end) {
			continue
		}

		since[v.Def.Slug] = read

		// A service known through its official page has no day of data until
		// something happens on it. We read it all the same, from its first
		// reading, or from before the history we keep. The days a snapshot has
		// reach to its own: a month after them is not one we read.
		reaches := len(v.Days) > 0 && !v.Days[len(v.Days)-1].Date.Before(start)

		switch oldest := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-engine.DaySlots); {
		case !v.HasO || v.Since.IsZero() || !reaches:
		case read.After(start):
			first(read)
		case !read.IsZero() || !start.Before(oldest):
			first(start)
		}

		for _, d := range v.Days {
			if !d.Date.Before(start) && d.Date.Before(end) && d.Status != status.NoData {
				first(d.Date)

				break
			}
		}

		row := ReportRow{Slug: v.Def.Slug, Name: v.Def.FullName(), Category: v.Def.Category, Kind: v.Def.KindLabel(), Source: "Official status page"}

		for _, d := range v.Days {
			if d.Calls && !d.Date.Before(start) && d.Date.Before(end) {
				row.Called = true

				break
			}
		}

		if n, mean, few := days(v); n > 0 {
			row.Days, row.Uptime, row.Few = n, mean, few

			// The engine knows what the days are made of (reachOnly).
			switch {
			case !reachOnly(v):
				row.Source = "Our calls"
			case v.HasO:
				// The figure is of checks that the server answers, and is
				// not shown: the row stands on the official page.
				row.Source, row.Reach = "Official status page", true
			default:
				row.Source, row.Reach = "Our checks", true
			}
		}

		// Two incidents of a service may run side by side: each is counted,
		// and the time they share once.
		var spans []incident.Period

		var (
			counted []*incident.Incident
			open    *incident.Incident // the already open one that began first
		)

		for _, inc := range s.Incidents {
			if at := inc.CountStart(); inc.ServiceID != v.Def.ID || at.Before(start) || !at.Before(end) {
				continue
			}

			// The provider may date it from before we read its page: the
			// report has data from our own reading.
			if inc.StartedAt.Before(end) {
				first(inc.StartedAt)
			}

			if inc.Minor() {
				row.Minor++
				continue
			}

			row.Incidents++

			if inc.Detail.AlreadyOpen {
				row.AlreadyOpen++
				open = earlierBegun(open, inc)

				continue
			}

			counted = append(counted, inc)
			spans = append(spans, ownSpans(inc, start, now)...)
			// Cut at the end of the month: what goes on after it is said by
			// the next month's earlierNote.
			row.Downtime = incident.Covered(spans, time.Time{}, end)

			if m := LeadMinutes(inc); m > 0 {
				leads = append(leads, m)
			}
		}

		row.NoStatus, row.Unjudged = !rated(v) && !rep.Complete, unjudged(v)
		row.OpenSince = reportOpenSince(open, end)
		row.LongRunning = longNote(s, v, start, end)
		row.Earlier = earlierNote(s, v, start, end)
		row.Unread = incident.Covered(v.Unread, start, end)
		rep.List = append(rep.List, reportList(v, held[v.Def.ID], start, now)...)

		ours := row.Source == "Our calls" || row.Source == "Our checks"
		row.WorstDay, row.WorstWhat = worstOf(v, counted, ours, start, end, now)

		rep.Incidents += row.Incidents
		rep.Rows = append(rep.Rows, row)
	}

	// Nothing was held for this month: we were not watching yet.
	if len(rep.Rows) == 0 || from.IsZero() {
		return nil
	}

	rep.From = from.UTC().Format("2006-01-02")

	for i := range rep.Rows {
		if day := since[rep.Rows[i].Slug]; !day.IsZero() && day.Format("2006-01-02") > rep.From {
			rep.Rows[i].Since = day.Format("2006-01-02")
		}
	}

	// In the order they began, for the file. One with no known start is first.
	sort.SliceStable(rep.List, func(i, j int) bool {
		a, b := rep.List[i], rep.List[j]
		if !a.Start.Equal(b.Start) {
			return a.Start.Before(b.Start)
		}

		return a.ID < b.ID
	})

	troubled := func(r ReportRow) bool { return r.Incidents > 0 || (r.HasUptime() && r.Uptime < 0.99995) }

	// rank is the part of the table a row is in: trouble, then what we
	// measure, then the rest.
	rank := func(r ReportRow) int {
		switch {
		case troubled(r):
			return 0
		case r.HasUptime():
			return 1
		}

		return 2
	}

	figure := func(r ReportRow) float64 {
		if !r.HasUptime() {
			return 1
		}

		return r.Uptime
	}

	// The sort is stable: rows that tie stay in catalog order.
	sort.SliceStable(rep.Rows, func(i, j int) bool {
		a, b := rep.Rows[i], rep.Rows[j]

		switch {
		case rank(a) != rank(b):
			return rank(a) < rank(b)
		case rank(a) != 0:
			return false
		case (a.Incidents > 0) != (b.Incidents > 0):
			// Rows with incidents first: the others fold on a phone.
			return a.Incidents > 0
		case a.Downtime != b.Downtime:
			return a.Downtime > b.Downtime
		}

		return figure(a) < figure(b)
	})

	if len(leads) > 0 {
		sort.Ints(leads)
		rep.LeadCount, rep.LeadMed = len(leads), leads[len(leads)/2]
	}

	return rep
}

// Get returns the report of a month, or nil when there is no data for it.
func (r *Reports) Get(s *engine.Snapshot, month string, now time.Time) *Report {
	r.mu.Lock()
	rep := r.stored[month]
	r.mu.Unlock()

	if rep != nil {
		return checkedCalls(s, rep)
	}

	// With the services that have no status now: the page counts them apart.
	return r.build(s.Full(), month, now)
}

// checkedCalls is a stored report whose "Our calls" rows say so only where
// the days we still hold show it (I39). A report stored before calls and
// endpoint checks were told apart called a row "Our calls" when the service
// had models in the catalog, whether or not a call ran; its figure was then
// of the checks that the API server answers. Where the history still holds
// the month and model calls ran on fewer than half of the row's days, the
// row is what its figure is: endpoint checks, under the official page when
// the service has one, as Build says it. A month older than the history is
// shown as stored. The stored report itself is not changed.
func checkedCalls(s *engine.Snapshot, rep *Report) *Report {
	start, err := time.Parse("2006-01", rep.Month)
	if err != nil {
		return rep
	}

	end := start.AddDate(0, 1, 0)

	var out *Report

	for i, row := range rep.Rows {
		if row.Source != "Our calls" || row.Days == 0 {
			continue
		}

		v := s.Service(row.Slug)
		if v == nil || len(v.Days) == 0 || v.Days[0].Date.After(start) {
			continue
		}

		calls := 0

		for _, d := range v.Days {
			if !d.Date.Before(start) && d.Date.Before(end) && d.Calls {
				calls++
			}
		}

		if 2*calls >= row.Days {
			continue
		}

		if out == nil {
			c := *rep
			c.Rows = append([]ReportRow(nil), rep.Rows...)
			out = &c
		}

		out.Rows[i].Source, out.Rows[i].Reach = "Our checks", true
		if v.HasO {
			out.Rows[i].Source = "Official status page"
		}
	}

	if out == nil {
		return rep
	}

	return out
}

// Months lists the months that have a report, newest first.
func (r *Reports) Months(s *engine.Snapshot, now time.Time) []string {
	seen := map[string]bool{}

	r.mu.Lock()
	for m := range r.stored {
		seen[m] = true
	}
	r.mu.Unlock()

	for i := range 4 {
		m := now.UTC().AddDate(0, -i, 0).Format("2006-01")
		if !seen[m] && r.build(s.Full(), m, now) != nil {
			seen[m] = true
		}
	}

	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}

	sort.Sort(sort.Reverse(sort.StringSlice(out)))

	return out
}

// Load reads the stored reports at boot.
func (r *Reports) Load(ctx context.Context, db store.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT month, body FROM reports`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			month string
			body  []byte
		)

		if err := rows.Scan(&month, &body); err != nil {
			return err
		}

		rep := &Report{}
		if json.Unmarshal(body, rep) == nil && rep.Month == month {
			r.Put(rep)
		}
	}

	return rows.Err()
}

// Archive stores last month's report once the month is over. It is called by
// a daily cron and does nothing when the report is already stored.
func (r *Reports) Archive(ctx context.Context, db store.DB, s *engine.Snapshot, now time.Time) error {
	month := now.UTC().AddDate(0, -1, 0).Format("2006-01")

	r.mu.Lock()
	_, have := r.stored[month]
	r.mu.Unlock()

	if have {
		return nil
	}

	rep := Build(s, month, now)
	if rep == nil || !rep.Complete {
		return nil
	}

	body, err := json.Marshal(rep)
	if err != nil {
		return err
	}

	if _, err := db.ExecContext(ctx, `INSERT IGNORE INTO reports (month, generated_at, body) VALUES (?,?,?)`,
		month, store.T(rep.Generated), string(body)); err != nil {
		return err
	}

	r.Put(rep)

	return nil
}

func (w *Web) report(ctx *gofr.Context) (any, error) {
	month := ctx.PathParam("month")

	if month == "" || month == "latest" {
		months := w.Reports.Months(w.Engine.Snapshot().Public(), w.Now())
		if len(months) == 0 {
			return w.fail(ctx, httpx.NotFound("There is no report yet. The first one appears once we have a day of data."))
		}

		return response.Redirect{URL: "/reports/" + months[0]}, nil
	}

	return w.public(ctx, "report|"+month, func() (string, *Page, error) {
		p := w.page("", "", "/reports/"+month)

		rep := w.Reports.Get(p.S, month, p.Now)
		if rep == nil {
			msg := "There is no report for that month."
			if months := w.Reports.Months(p.S, p.Now); len(months) > 0 {
				msg = "There is no report for that month. The latest one is " + (&Report{Month: months[0]}).Label() + "."
			}

			return "", nil, httpx.NotFound(msg)
		}

		p.Title = titled("Outage & reliability report, " + rep.Label())
		p.Desc = reportDesc(rep)
		p.Nav = "reports"

		// The newest report is where "Reports" goes: it has nothing above it.
		trail := []Crumb{{"Reports", p.ReportsHref}, {rep.Label(), ""}}
		if p.ReportsHref == "/reports/"+month {
			trail = trail[:1]
		}

		p.crumbs(trail...)

		from, to := rep.days()
		data := map[string]any{
			"@context": "https://schema.org", "@type": "Dataset",
			"name":        "Super Intelligence service incidents, " + rep.Label(),
			"description": p.Desc, "url": p.Canonical, "temporalCoverage": from.Format(time.DateOnly) + "/" + to.Format(time.DateOnly),
			"creator":             creator(w.BaseURL),
			"variableMeasured":    reportVariables(rep),
			"isAccessibleForFree": true,
		}

		// An incident the site no longer holds has no page to link to.
		held, file := map[uint64]bool{}, ""
		for _, it := range rep.List {
			held[it.ID] = p.S.Incident(it.ID) != nil
		}

		if rep.List != nil {
			file = reportCSVPath(rep.Month)
			data["distribution"] = []map[string]any{{
				"@type": "DataDownload", "encodingFormat": "text/csv", "contentUrl": w.BaseURL + file,
			}}
		}

		p.JSONLD = append(p.JSONLD, JSONLD(data))
		p.D = map[string]any{
			"R": rep, "Months": w.Reports.Months(p.S, p.Now), "Monthly": w.monthlyLinks(p.S, rep), "Held": held, "File": file,
		}

		return "report", p, nil
	})
}

// --- admin -------------------------------------------------------------------

type adminSpend struct {
	Service string
	Kind    string
	Calls   uint32
	USD     float64
}

// adminKey is one key whose calls are being refused. It carries the name of
// the environment variable and never its value: the page is for operators,
// but a key on a page is a key in a screenshot.
type adminKey struct {
	Who      []string // the services whose calls it makes
	Key      string   // the environment variable
	HTTP     uint16
	What, Do string // what is wrong, and what helps
	Since    time.Time
	Monitors int
	Every    time.Duration
	Backoff  bool
}

// adminKeys words the scheduler's refused keys for the admin page.
func adminKeys(ps []sched.KeyProblem, c *catalog.Catalog) []adminKey {
	out := make([]adminKey, 0, len(ps))

	for _, p := range ps {
		k := adminKey{Key: p.KeyEnv, HTTP: p.HTTP, Since: p.Since, Monitors: p.Monitors, Every: p.Every, Backoff: p.Backoff}

		for _, m := range c.Monitors {
			if m.KeyEnv != p.KeyEnv {
				continue
			}

			if s := c.ServiceByID(m.ServiceID); s != nil && !slices.Contains(k.Who, s.Name) {
				k.Who = append(k.Who, s.Name)
			}
		}

		switch {
		case p.HTTP == 402:
			k.What, k.Do = "The account there has no credit.", "Add credit to it."
		case p.HTTP == 401 || p.HTTP == 403:
			k.What, k.Do = "The key is not accepted.", "Make a new one and put it in the settings."
		case p.Class == probe.RateLimited:
			k.What, k.Do = "We are over the limit of the account.", "Raise it, or wait."
		case p.Class == probe.AuthError:
			k.What, k.Do = "The key or its account is refused.", "Look at the account there."
		default:
			k.What, k.Do = "The call itself is refused.", "The model may be gone or renamed."
		}

		out = append(out, k)
	}

	return out
}

type adminDay struct {
	Day   string
	Rows  []adminSpend
	Total float64
	// Free counts the rows that cost nothing (a status page, a sample): they
	// are not listed, so a phone shows what was paid for.
	Free int
}

// spendDays is how many days /admin/spend covers, today included.
const spendDays = 7

// spendBar is one day of the columns on /admin/spend.
type spendBar struct {
	Label   string
	Total   float64
	Percent int // of the daily budget, at most 100
}

// spendBars are the last days, oldest first, each against the daily budget; a
// day with nothing spent is there too. No budget or no spend, no columns.
func spendBars(days []adminDay, budget float64, now time.Time) []spendBar {
	if budget <= 0 || len(days) == 0 {
		return nil
	}

	total := map[string]float64{}
	for _, d := range days {
		total[d.Day] = d.Total
	}

	out := make([]spendBar, 0, spendDays)

	for i := spendDays - 1; i >= 0; i-- {
		day := now.UTC().AddDate(0, 0, -i)
		sum := total[day.Format(time.DateOnly)]
		b := spendBar{Label: day.Format("2 Jan"), Total: sum, Percent: int(min(1, sum/budget)*100 + 0.5)}

		if i == 0 {
			b.Label = "Today"
		}

		out = append(out, b)
	}

	return out
}

// burst is a service being probed faster, as /admin lists it.
type burst struct {
	Service, Reason string
	Since           time.Time
}

func (w *Web) adminViewer(ctx *gofr.Context) (Viewer, any, error) {
	var v Viewer
	if w.Viewer != nil {
		v = w.Viewer(ctx)
	}

	// The sign-in brings the visitor back to the admin page they asked for.
	if !v.SignedIn {
		to := "/signin"
		// Only a page is returned to: a form posted while signed out is
		// not sent again.
		if ex := httpx.From(ctx); (ex.Method == "" || ex.Method == http.MethodGet) &&
			(ex.Path == "/admin" || strings.HasPrefix(ex.Path, "/admin/")) {
			to += "?next=" + url.QueryEscape(ex.Path)
		}

		return v, response.Redirect{URL: to}, nil
	}

	// A signed-in visitor who is not on the allow list is told the page does
	// not exist rather than that it is forbidden.
	if !v.Admin {
		page, err := w.fail(ctx, httpx.NotFound("There is nothing here."))

		return v, page, err
	}

	return v, nil, nil
}

func (w *Web) admin(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	// /admin, /admin/spend and /admin/config are three pages of one view.
	path := httpx.From(ctx).Path

	section, title := "admin", "Operations"

	switch path {
	case "/admin/spend":
		section, title = "admin-spend", "Spend"
	case "/admin/config":
		section, title = "admin-config", "Config"
	}

	p := w.page(titled("Admin: "+title), "Operators' view of OpenSI Health: checks, spend, sign-ups and billing.", path)
	p.Viewer, p.Nav, p.Section = v, "admin", section

	b := w.Config.Get()
	now := p.Now

	data := map[string]any{
		"ProfileName": b.Cost.Cost.Profile, "Profile": b.Cost.Active(), "Budget": b.Cost.Cost.DailyBudgetUSD,
		"Loaded": b.LoadedAt, "Source": b.Source, "Flags": b.Cost.Flags, "Adaptive": b.Cost.Adaptive,
		"Services": len(b.Catalog.Services), "Monitors": len(b.Catalog.Monitors), "Simulated": w.Simulated,
		"Reloaded": httpx.From(ctx).Query.Get("reloaded"), "Region": w.Region,
		// What an instance without a scheduler, a writer or account numbers
		// still has to give the template.
		"SpendToday": 0.0, "Used": 0.0, "Guard": "off", "Dispatched": 0, "Pending": 0, "Users": 0, "MRR": 0.0, "LeftOut": 0, "Week": 0.0,
	}

	if at, rerr := w.Config.LastReload(); !at.IsZero() {
		data["LastReload"] = at

		if rerr != nil {
			data["ReloadErr"] = rerr.Error()
		}
	}

	name := func(id uint32) string {
		if s := b.Catalog.ServiceByID(id); s != nil {
			return s.Name
		}

		return fmt.Sprintf("#%d", id)
	}

	if w.Sched != nil {
		hb := w.Sched.Heartbeat()
		total, rows := w.Sched.Guard().Today(now)
		state := w.Sched.Guard().State(b.Cost, now)

		var (
			today  []adminSpend
			byKind = map[string]uint32{}
		)

		for _, r := range rows {
			today = append(today, adminSpend{Service: name(r.Service), Kind: r.Kind, Calls: r.Calls, USD: r.USD})
			byKind[r.Kind] += r.Calls
		}

		var bursts []burst
		for _, x := range w.Sched.Adaptive().Bursts(now, b.Cost.Adaptive) {
			bursts = append(bursts, burst{name(x.Service), x.Reason, x.Since})
		}

		kinds := sortedKeys(byKind)
		calls := make([]adminSpend, 0, len(kinds))

		for _, k := range kinds {
			calls = append(calls, adminSpend{Kind: k, Calls: byKind[k]})
		}

		used := 0.0
		if b.Cost.Cost.DailyBudgetUSD > 0 {
			used = total / b.Cost.Cost.DailyBudgetUSD
		}

		data["Heartbeat"], data["HeartbeatOK"] = hb, !hb.IsZero() && now.Sub(hb) <= engine.HeartbeatLimit
		data["SpendToday"], data["SpendRows"], data["Guard"], data["Used"] = total, today, state.String(), used
		data["GuardBad"] = state != sched.GuardNormal
		data["Calls"], data["Bursts"], data["Dispatched"] = calls, bursts, w.Sched.LastDispatched()
		data["KeyProblems"] = adminKeys(w.Sched.KeyProblems(now), b.Catalog)
	}

	// What this instance can do and who is waiting for what it cannot do yet.
	if w.Launch != nil {
		if switches, waiting, lerr := w.Launch(ctx); lerr == nil {
			data["Switches"] = switches
			data["On"], data["Off"] = switchesOf(switches)
			// A feature that is open and has nobody waiting is no news.
			data["Waitlist"] = slices.DeleteFunc(waiting, func(c WaitCount) bool { return c.Live && c.Waiting == 0 && c.Stuck == 0 })
		} else {
			ctx.Logger.Errorf("admin: capabilities and waitlist: %v", lerr)
		}
	}

	if w.PrivateChecks != nil {
		data["PrivateChecks"] = fmt.Sprintf("%.0f of %d a minute", w.PrivateChecks(), myservices.MaxPerMinute)
	}

	if w.Writer != nil {
		last, pending, dropped, werr := w.Writer.Status()
		data["FlushAt"], data["Pending"], data["Dropped"] = last, pending, dropped

		if werr != nil {
			data["FlushErr"] = werr.Error()
		}
	}

	if w.Busy != nil {
		data["Busy"] = w.Busy()
	}

	if w.Store != nil && section == "admin-spend" {
		// /admin/spend is the one page that reads MySQL on request: it is
		// private, rare, and wants the persisted truth rather than the
		// snapshot.
		if rows, serr := w.Store.Spend(ctx, now.AddDate(0, 0, 1-spendDays)); serr == nil {
			var days []adminDay

			for _, r := range rows {
				if len(days) == 0 || days[len(days)-1].Day != r.Day {
					days = append(days, adminDay{Day: r.Day})
				}

				d := &days[len(days)-1]
				d.Total += r.USD

				if r.USD <= 0 {
					d.Free++

					continue
				}

				d.Rows = append(d.Rows, adminSpend{Service: name(r.Service), Kind: r.Kind, Calls: r.Calls, USD: r.USD})
			}

			week := 0.0
			for _, d := range days {
				week += d.Total
			}

			data["Days"], data["Week"], data["ByProvider"] = days, week, byProvider(days)
			data["Bars"] = spendBars(days, b.Cost.Cost.DailyBudgetUSD, now)
		}
	}

	if w.Admin != nil {
		if users, mrr, byPlan, aerr := w.Admin(ctx); aerr == nil {
			data["Users"], data["MRR"], data["ByPlan"], data["PlanNames"] = users, mrr, byPlan, sortedKeys(byPlan)
			if data["LeftOut"] = 0; w.LeftOut != nil {
				data["LeftOut"] = w.LeftOut(ctx)
			}
		}
	}

	if section == "admin" {
		w.operations(ctx, p, data)
	}

	p.D = data

	if section == "admin-config" {
		ex := httpx.From(ctx)
		data["Addresses"], data["AddressUsed"], data["AddressAmiss"] = ex.AddressReadings(), ex.IP, ex.AddressAmiss()
		// The page shows the operator's own address, so nothing that could
		// record the page is loaded.
		p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
	}

	return w.private(ctx, "admin", p)
}

func (w *Web) adminReload(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	ex := httpx.From(ctx)
	if v.CSRF == "" || !httpx.Equal(ex.Form.Get("csrf"), v.CSRF) {
		return w.fail(ctx, httpx.Forbidden("This form has expired. Go back, refresh and try again."))
	}

	// The scheduler picks the new intervals up at the next minute; a config
	// that does not validate is refused and the running one is kept.
	if err := w.Config.Reload(); err != nil {
		ctx.Logger.Errorf("config reload refused, keeping the running config: %v", err)

		return response.Redirect{URL: "/admin/config?reloaded=failed"}, nil
	}

	w.Engine.Invalidate()

	return response.Redirect{URL: "/admin/config?reloaded=ok"}, nil
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}

	return b
}
