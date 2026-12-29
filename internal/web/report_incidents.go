package web

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// ReportIncident is one incident as a monthly report keeps it. The report
// holds its own copy: it is read long after the 90 days the site keeps an
// incident for.
type ReportIncident struct {
	ID      uint64 `json:"id"`
	Slug    string `json:"slug"`
	Service string `json:"service"`
	Title   string `json:"title"`
	// Posted says that Title is the provider's own, so a page quotes it.
	Posted bool `json:"posted,omitempty"`
	// Start and End are the times whose distance is Length. Start is zero
	// for one that was already open and has no start from the provider; End
	// is zero for one still open when the report was made.
	Start  time.Time     `json:"start,omitzero"`
	End    time.Time     `json:"end,omitzero"`
	Length time.Duration `json:"length_ns,omitempty"`
	// StartPosted and EndPosted say that the time is the provider's. One
	// that is not is our reading, of its page or of our own calls.
	StartPosted bool `json:"start_posted,omitempty"`
	EndPosted   bool `json:"end_posted,omitempty"`
	// Parts are the parts the provider named, or the model our calls failed on.
	Parts []string `json:"parts,omitempty"`
	// MoreParts is how many more it named than Parts holds, at the least.
	MoreParts int `json:"more_parts,omitempty"`
	// Mark is "minor" for one that is counted as minor (incident.Minor). Level
	// is what we show it as, at its worst. PageMark is the highest mark the
	// status page itself gave: "minor" or "above minor", and "" when we hold
	// none, as in a report stored before it was kept.
	Mark     string `json:"mark,omitempty"`
	Level    string `json:"level,omitempty"`
	PageMark string `json:"page_mark,omitempty"`
	// Eased says that it was not as bad as Level for all of its length, or
	// that the record doesn't say so.
	Eased bool `json:"eased,omitempty"`
	// Read says that Eased was looked up: a report made before it was holds
	// neither.
	Read bool `json:"level_read,omitempty"`
	// Reopened says that the provider closed it and opened it again: the
	// time in between is not in Length.
	Reopened bool `json:"reopened,omitempty"`
	// Source is the provider's status page, for an incident read from it.
	// One our own calls found has none: its source is its page on this site.
	Source string `json:"source,omitempty"`
	Ours   bool   `json:"ours,omitempty"`
	// Before says that it was open before the report could count it: at our
	// first reading of the service, or before the month began. LongRunning is
	// an event of named regions that runs for weeks, whenever it began. Neither
	// is in a total of the report.
	Before      bool `json:"before,omitempty"`
	LongRunning bool `json:"long_running,omitempty"`
}

// The marks that ReportIncident.Mark and PageMark hold.
const (
	markMinor = "minor"
	markAbove = "above minor"
)

// longestMax is how many incidents the report's list of the longest shows.
const longestMax = 5

// reportTitle is the provider's title of an incident, or ours for one it did
// not name: "Partial outage", as the service is named beside it.
func reportTitle(inc *incident.Incident) (title string, posted bool) {
	if t := inc.Detail.OfficialTitle; t != "" && inc.FromOfficial() {
		return t, true
	}

	t := strings.TrimSpace(strings.TrimPrefix(incident.Title(inc), inc.ServiceName))
	if t == "" {
		return incident.Title(inc), false
	}

	return strings.ToUpper(t[:1]) + t[1:], false
}

// reportIncident copies an incident for a report made at now. The times are
// the ones its own page counts the length from (incident.ShownDuration), so
// the two pages give one length.
func reportIncident(v *engine.Service, inc *incident.Incident, now time.Time) ReportIncident {
	d := inc.Detail
	out := ReportIncident{ID: inc.ID, Slug: v.Def.Slug, Service: v.Def.FullName(), Parts: slices.Clone(d.Parts), MoreParts: d.MoreParts, Level: strings.ToLower(inc.Severity.Label()), Reopened: len(d.Periods) > 0,
		Eased: !inc.OneLevel(), Read: true}
	out.Title, out.Posted = reportTitle(inc)

	if inc.Minor() {
		out.Mark = markMinor
	}

	if inc.FromOfficial() {
		switch d.PageMark {
		case probe.ImpactMinor:
			out.PageMark = markMinor
		case probe.ImpactHigher:
			out.PageMark = markAbove
		}
	}

	if inc.FromOfficial() {
		out.Source = v.Def.OfficialPage()
	} else {
		out.Ours = true
	}

	if len(out.Parts) == 0 && d.Model != "" {
		out.Parts = []string{d.Model}
	}

	// The start, the end and the length are the ones every other reader of the
	// incident gives, and whose each is follows from where it was taken.
	began, known := inc.Began()
	if known {
		out.Start = began.UTC()
		out.StartPosted = inc.FromOfficial() && !inc.StartRead()
		out.Length = inc.ShownDuration(now)
	}

	if !inc.Open() {
		out.End = inc.Ended().UTC()
		out.EndPosted = inc.FromOfficial() && !inc.EndIsOurs()
	}

	return out
}

// reportHeld is the incidents a month's report says something of, by service:
// those that began in [start, end), and those of an earlier month that were
// still open in it. They are sorted out once, as every page builds reports to
// know which months there are.
func reportHeld(s *engine.Snapshot, start, end time.Time) map[uint32][]*incident.Incident {
	out := map[uint32][]*incident.Incident{}

	for _, list := range [][]*incident.Incident{s.Incidents, s.LongRunning} {
		for _, inc := range list {
			over := !inc.Open() && !inc.Ended().After(start)
			if at := inc.CountStart(); at.Before(end) && (!at.Before(start) || !over) {
				out[inc.ServiceID] = append(out[inc.ServiceID], inc)
			}
		}
	}

	return out
}

// reportList is every incident of a service that a month's report says
// something of. One that began in the month is counted; one that was open
// before is marked Before.
func reportList(v *engine.Service, held []*incident.Incident, start, now time.Time) []ReportIncident {
	out := make([]ReportIncident, 0, len(held))

	for _, inc := range held {
		it := reportIncident(v, inc, now)
		// A long-running regional event is in no total of the report,
		// whenever it began: its row has a note of it.
		it.LongRunning = inc.Detail.LongRunning
		it.Before = inc.Detail.AlreadyOpen || inc.CountStart().Before(start)

		out = append(out, it)
	}

	return out
}

// AlreadyOpen is how many of the report's incidents were open at our first
// reading of their service.
func (r *Report) AlreadyOpen() int {
	n := 0
	for _, row := range r.Rows {
		n += row.AlreadyOpen
	}

	return n
}

// days are the first and the last day the report speaks for.
func (r *Report) days() (first, last time.Time) {
	start, err := time.Parse("2006-01", r.Month)
	if err != nil {
		return time.Time{}, time.Time{}
	}

	first, last = start, start.AddDate(0, 1, -1)
	if from, err := time.Parse(time.DateOnly, r.From); err == nil {
		first = from
	}

	if today := r.Generated.UTC().Truncate(24 * time.Hour); !r.Complete && today.Before(last) {
		last = today
	}

	return first, last
}

// span is the report's days in words: "from 18 to 31 December", or "on 18
// December" for one day. layout is that of the last day.
func (r *Report) span(layout string) string {
	first, last := r.days()
	if !first.Before(last) {
		return "on " + first.Format(layout)
	}

	return "from " + first.Format("2") + " to " + last.Format(layout)
}

// Lede is how many of the services had an incident between the report's
// first and last day, and how many had none. A service whose only incident
// was already open is in neither number. It is "" for a report stored without
// its incidents.
func (r *Report) Lede() string {
	if r.List == nil || len(r.Rows) == 0 {
		return ""
	}

	began, before := map[string]bool{}, map[string]bool{}

	for _, it := range r.List {
		if !it.counted() {
			before[it.Slug] = true
		} else {
			began[it.Slug] = true
		}
	}

	only, what := 0, "an incident that was already open"

	for slug := range before {
		if !began[slug] {
			only++
		}
	}

	for _, it := range r.List {
		if it.LongRunning && !began[it.Slug] {
			what = "an incident that was already open, or a long-running regional event"
		}
	}

	all, some, none := len(r.Rows), len(began), len(r.Rows)-len(began)-only

	// The word is the companies' while they posted every one there is: not one
	// that we measured, nor one whose page showed a problem and named none.
	had, hadNone := "posted", "posted none"
	if slices.ContainsFunc(r.List, func(i ReportIncident) bool { return i.Ours || !i.Posted }) {
		had, hadNone = "had", "had none that we recorded"
	}

	minor := ""
	if r.AnyMinor() {
		minor = ", minor ones included"
	}

	out := r.span("2 January") + ", "
	out = strings.ToUpper(out[:1]) + out[1:]
	services := Count(all, "service", "services") + " we watch "

	// Beside "3 services watched, 1 more without a status" the sum is of the rows.
	if r.NoStatus() > 0 {
		services = Count(all, "service", "services") + " in this report "
	}

	if some == 0 {
		out += "none of the " + services + had + " an incident."
		if only > 0 {
			out += " " + Num(only) + " had " + what + "."
		}

		return out + r.laterNote()
	}

	out += Num(some) + " of the " + services + had + " at least one incident" + minor + "."
	if none > 0 {
		out += " " + Num(none) + " " + hadNone + "."
	}

	switch {
	case only > 0 && none > 0:
		out += " " + Num(only) + " more had only " + what + "."
	case only > 0:
		out += " The other " + Num(only) + " had only " + what + "."
	}

	return out + r.laterNote()
}

// laterNote says that some of the services were first read after the report's
// first day, so that nothing is said of them before it: " 12 services were
// added in that time, and their rows say when.", or "".
func (r *Report) laterNote() string {
	n := 0

	for _, row := range r.Rows {
		if row.WatchedFrom() != "" {
			n++
		}
	}

	switch n {
	case 0:
		return ""
	case 1:
		return " 1 service was added in that time, and its row says when."
	}

	return " " + Num(n) + " services were added in that time, and their rows say when."
}

// Longest is the longest incident of the month, or nil when none has a
// length. One that was open before the report could count it is never it: how
// long it lasted in the month is not known.
func (r *Report) Longest() *ReportIncident {
	var out *ReportIncident

	for i := range r.List {
		if it := &r.List[i]; it.counted() && it.Length > 0 && (out == nil || it.Length > out.Length) {
			out = it
		}
	}

	return out
}

// LongestOutages is the list of the longest partial and major outages, by the
// one rule the page states: the level we show, longest first, five at most.
// One that the provider marked minor is not on it.
func (r *Report) LongestOutages() []ReportIncident {
	var out []ReportIncident

	partial, major := strings.ToLower(status.Partial.Label()), strings.ToLower(status.Major.Label())

	for _, it := range r.List {
		if it.counted() && !it.Minor() && it.Length > 0 && (it.Level == partial || it.Level == major) {
			out = append(out, it)
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Length > out[j].Length })

	return out[:min(len(out), longestMax)]
}

// PartialNote says that the report does not cover its whole month, "" when it
// does.
func (r *Report) PartialNote() string {
	if first, _ := r.days(); !first.IsZero() && first.Day() != 1 {
		return "We hold data from " + first.Format("2 January") + ", so this is not a full month."
	}

	return ""
}

// counted reports whether the incident is one of the month's own.
func (i ReportIncident) counted() bool { return !i.Before && !i.LongRunning }

// Open reports whether the incident was still open when the report was made.
func (i ReportIncident) Open() bool { return i.End.IsZero() }

// Minor reports whether the provider marked the incident minor.
func (i ReportIncident) Minor() bool { return i.Mark == markMinor }

// Han reports whether the title is Chinese, so that the page marks its
// language.
func (i ReportIncident) Han() bool { return hasHan(i.Title) }

// LevelLine is the level at the start of a line.
func (i ReportIncident) LevelLine() string {
	if i.Level == "" {
		return ""
	}

	line := strings.ToUpper(i.Level[:1]) + i.Level[1:]
	if i.Eased {
		line += " at its worst"
	}

	return line
}

// When is the start and the end of an incident with both known, or its start
// alone while it is open: "19 Dec 22:10 to 20 Dec 01:40 UTC".
func (i ReportIncident) When() string {
	const day, clock = "2 Jan", "15:04"

	from, to := i.Start.UTC(), i.End.UTC()
	line := from.Format(day+" "+clock) + " to " + to.Format(day+" "+clock) + " UTC"

	switch {
	case i.Open():
		line = "From " + from.Format(day+" "+clock) + " UTC, still open when this report was made"
	case from.Format(time.DateOnly) == to.Format(time.DateOnly):
		line = from.Format(day+" "+clock) + " to " + to.Format(clock) + " UTC"
	}

	if i.Reopened {
		line += ", closed and opened again in between"
	}

	return line
}

// allAlong is the file's word on whether an incident was at Level all along.
func (i ReportIncident) allAlong() string {
	if !i.Read {
		return ""
	}

	return yesNo(!i.Eased)
}

// csvHeader names the columns of a report's file.
var csvHeader = []string{"service", "title", "start", "end", "minutes", "times_from", "parts", "provider_mark", "our_level", "already_open", "long_running", "reopened", "source", "parts_not_listed_at_least", "our_level_all_along"}

// timesFrom says whose the start and the end are. A time we do not hold has
// no source.
func (i ReportIncident) timesFrom() string {
	whose := func(at time.Time, posted bool) string {
		switch {
		case at.IsZero():
			return ""
		case posted:
			return "provider"
		}

		return "our reading"
	}

	start, end := whose(i.Start, i.StartPosted), whose(i.End, i.EndPosted)

	switch {
	case start == end || end == "":
		return start
	case start == "":
		return end
	}

	return "start: " + start + "; end: " + end
}

// csvSafe is a value as a spreadsheet may open it: one that would be read as a
// formula gets a leading apostrophe. The titles and the parts are other
// people's text.
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}

	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}

	return "no"
}

// csvTime is a time as the file writes it, "" for one we do not know.
func csvTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}

	return at.UTC().Format(time.RFC3339)
}

// CSV is the report's incidents as a file, one to a line. base is the site's
// address, which the source of an incident our own calls found is on.
func (r *Report) CSV(base string) ([]byte, error) {
	var buf bytes.Buffer

	out := csv.NewWriter(&buf)
	if err := out.Write(csvHeader); err != nil {
		return nil, err
	}

	for _, it := range r.List {
		source := it.Source
		if it.Ours {
			source = fmt.Sprintf("%s/incidents/%d", base, it.ID)
		}

		// An incident with no known start has no length.
		minutes := ""
		if !it.Start.IsZero() {
			minutes = strconv.Itoa(int(it.Length / time.Minute))
		}

		more := ""
		if it.MoreParts > 0 {
			more = strconv.Itoa(it.MoreParts)
		}

		line := []string{it.Service, it.Title, csvTime(it.Start), csvTime(it.End), minutes, it.timesFrom(), strings.Join(it.Parts, "; "), it.PageMark, it.Level, yesNo(it.Before), yesNo(it.LongRunning), yesNo(it.Reopened), source, more, it.allAlong()}
		for i := range line {
			line[i] = csvSafe(line[i])
		}

		if err := out.Write(line); err != nil {
			return nil, err
		}
	}

	out.Flush()

	return buf.Bytes(), out.Error()
}

// reportCSVPath is the address of a month's file.
func reportCSVPath(month string) string { return "/reports/" + month + ".csv" }

// reportCSV serves a month's incidents as a file. It is data for a program or
// a spreadsheet and no search result: the page is.
func (w *Web) reportCSV(ctx *gofr.Context) (any, error) {
	rep := w.Reports.Get(w.Engine.Snapshot().Public(), ctx.PathParam("month"), w.Now().UTC())
	if rep == nil || rep.List == nil {
		return w.fail(ctx, httpx.NotFound("There is no file for that month."))
	}

	body, err := rep.CSV(w.BaseURL)
	if err != nil {
		return w.fail(ctx, err)
	}

	// The numbers of a demo are not to be taken for recorded ones.
	name := "opensi-incidents-"
	if rep.Sample {
		name = "opensi-sample-data-"
	}

	ex := httpx.From(ctx)
	ex.SetHeader("Cache-Control", "public, max-age=60")
	ex.SetHeader("X-Robots-Tag", "noindex")
	// The month is one a report exists for, so it is digits and a dash.
	ex.SetHeader("Content-Disposition", `inline; filename="`+name+rep.Month+`.csv"`)

	return httpx.Bytes("text/csv; charset=utf-8", body), nil
}

// reportVariables is what the report's data holds: an uptime figure and a lead
// over the official page only when there is one.
func reportVariables(r *Report) []string {
	out := []string{"incident count", "time in incident"}
	if slices.ContainsFunc(r.Rows, ReportRow.HasUptime) {
		out = append(out, "uptime")
	}

	if r.LeadCount > 0 {
		out = append(out, "detection lead time")
	}

	return out
}

// reportDesc is the report's description for a search result, within descMax
// in every month and for any number of services.
func reportDesc(r *Report) string {
	who := Count(len(r.Rows), "Super Intelligence (AI) service", "Super Intelligence (AI) services")
	if r.List == nil {
		return "Incidents of " + who + " in " + r.Label() + ", by service, with the time in incident and the worst day."
	}

	return "The incidents we recorded at " + who + " " + r.span("2 January 2006") + ", by service, with their lengths and the longest."
}
