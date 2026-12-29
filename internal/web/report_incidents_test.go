package web

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

func dec(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC)
}

// newYear is when the report of December is made: just after the month ended.
var newYear = time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC)

// readFrom is a service known through its official page alone, first read at since.
func readFrom(id uint32, slug, name string, since time.Time) *engine.Service {
	v := svc(slug, name, "", catalog.CatLLM, status.Operational)
	v.Def.ID, v.HasO, v.Since = id, true, since
	v.Def.Official = &catalog.OfficialSpec{Page: "https://status." + slug + ".example"}

	for d := since.Truncate(24 * time.Hour); d.Before(newYear); d = d.AddDate(0, 0, 1) {
		// As the engine has them: a day nothing was measured on has no data.
		v.Days = append(v.Days, engine.Day{Date: d, Status: status.NoData})
	}

	return v
}

// posted is an incident read from the page of service id, with the mark and
// the state the page gave.
func posted(id uint64, service uint32, title, mark string, sev status.Status, from, to time.Time) *incident.Incident {
	page := mark
	if mark == incident.ImpactUnmarked {
		page = ""
	}

	return &incident.Incident{
		ID: id, ServiceID: service, Severity: sev, StartedAt: from, ResolvedAt: to,
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: title, Impact: mark, PageMark: page, MinSuccess: 1},
	}
}

// decemberOf is a December we began reading on the 18th: five services, one
// of them from the 22nd.
func decemberOf(incs ...*incident.Incident) *engine.Snapshot {
	first := dec(18, 9, 0)

	return &engine.Snapshot{Incidents: incs, Services: []*engine.Service{
		readFrom(1, "alpha", "Alpha", first), readFrom(2, "beta", "Beta", first), readFrom(3, "gamma", "Gamma", first),
		readFrom(4, "delta", "Delta", first), readFrom(5, "echo", "Echo", dec(22, 9, 0)),
	}}
}

func december(t *testing.T, now time.Time, incs ...*incident.Incident) *Report {
	t.Helper()

	rep := Build(decemberOf(incs...), "2026-12", now)
	if rep == nil {
		t.Fatal("no report for December")
	}

	return rep
}

// The first sentence counts the services that posted an incident between the
// first and the last day we hold, and those that posted none. A service whose
// only incident was already open is in neither number.
func TestTheReportSaysHowManyServicesPostedAnIncident(t *testing.T) {
	t.Parallel()

	old := posted(3, 3, "Old trouble", probe.ImpactHigher, status.Partial, dec(18, 9, 1), time.Time{})
	old.Detail.AlreadyOpen, old.Detail.VendorStarted = true, time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	one := posted(1, 1, "Errors", probe.ImpactHigher, status.Partial, dec(19, 1, 0), dec(19, 2, 0))
	low := posted(2, 2, "Slow", probe.ImpactMinor, status.Degraded, dec(20, 1, 0), dec(20, 2, 0))
	more := posted(4, 1, "Errors again", probe.ImpactHigher, status.Major, dec(21, 1, 0), dec(21, 2, 0))

	for _, tc := range []struct {
		name string
		now  time.Time
		incs []*incident.Incident
		want string
	}{
		{"a whole month", newYear, []*incident.Incident{one, low, old, more}, "From 18 to 31 December, 2 of the 5 services we watch posted at least one incident, minor ones included. 2 posted none. 1 more had only an incident that was already open. 1 service was added in that time, and its row says when."},
		{"the month so far", dec(23, 12, 0), []*incident.Incident{one, low, more}, "From 18 to 23 December, 2 of the 5 services we watch posted at least one incident, minor ones included. 3 posted none. 1 service was added in that time, and its row says when."},
		{"its first day", dec(18, 12, 0), []*incident.Incident{old}, "On 18 December, none of the 4 services we watch posted an incident. 1 had an incident that was already open."},
		{"no incident", newYear, nil, "From 18 to 31 December, none of the 5 services we watch posted an incident. 1 service was added in that time, and its row says when."},
	} {
		s := decemberOf(tc.incs...)
		if tc.now.Before(dec(22, 0, 0)) {
			s.Services = s.Services[:4]
		}

		if got := Build(s, "2026-12", tc.now).Lede(); got != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", tc.name, got, tc.want)
		}
	}

	// An incident our own calls found was not posted by anybody.
	ours := &incident.Incident{ID: 9, ServiceID: 4, Severity: status.Major, StartedAt: dec(19, 1, 0), ResolvedAt: dec(19, 2, 0)}
	want := "From 18 to 31 December, 2 of the 5 services we watch had at least one incident. 3 had none that we recorded. 1 service was added in that time, and its row says when."

	if got := december(t, newYear, one, ours).Lede(); got != want {
		t.Errorf("with one of ours:\n%s\nwant\n%s", got, want)
	}

	// Nor was one whose page showed a problem and named none.
	if got := december(t, newYear, one, posted(9, 4, "", incident.ImpactUnmarked, status.Partial, dec(19, 1, 0), dec(19, 2, 0))).Lede(); got != want {
		t.Errorf("with one the page did not name:\n%s\nwant\n%s", got, want)
	}

	// A report stored without its incidents says nothing it cannot count.
	if got := (&Report{Month: "2026-07", Complete: true, Rows: []ReportRow{{Slug: "a", Incidents: 1}}}).Lede(); got != "" {
		t.Errorf("a report with no list says %q", got)
	}
}

// A month we hold no data for from its first day is said not to be a full one.
func TestTheReportSaysWhenAMonthIsNotWhole(t *testing.T) {
	t.Parallel()

	if got := december(t, newYear).PartialNote(); got != "We hold data from 18 December, so this is not a full month." {
		t.Errorf("a month with a gap at its start: %q", got)
	}

	s := decemberOf()
	s.Services[0] = readFrom(1, "alpha", "Alpha", dec(1, 0, 0))

	if got := Build(s, "2026-12", newYear).PartialNote(); got != "" {
		t.Errorf("a whole month: %q", got)
	}
}

// The longest incident is one whose length in the month is known: never one
// that was already open, whatever start its provider gives.
func TestTheLongestIsNeverAnIncidentThatWasAlreadyOpen(t *testing.T) {
	t.Parallel()

	old := posted(1, 1, "Since March", probe.ImpactHigher, status.Major, dec(18, 9, 1), dec(30, 9, 0))
	old.Detail.AlreadyOpen, old.Detail.VendorStarted = true, time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	short := posted(2, 2, "Two hours", probe.ImpactHigher, status.Partial, dec(19, 1, 0), dec(19, 3, 0))

	rep := december(t, newYear, old, short)
	if got := rep.Longest(); got == nil || got.Title != "Two hours" || got.Length != 2*time.Hour {
		t.Errorf("the longest is %+v", got)
	}

	if got := rep.LongestOutages(); len(got) != 1 || got[0].ID != 2 {
		t.Errorf("the longest outages are %+v", got)
	}

	if rep = december(t, newYear, old); rep.Longest() != nil {
		t.Errorf("with nothing else, the longest is %+v", rep.Longest())
	}

	// An open one runs until the report was made.
	open := posted(3, 3, "Still open", probe.ImpactHigher, status.Partial, dec(31, 0, 10), time.Time{})
	if got := december(t, newYear, short, open).Longest(); got.ID != 3 || got.Length != 24*time.Hour || !got.Open() {
		t.Errorf("an open incident: %+v", got)
	}
}

// The list of the longest outages follows one rule: we show it as partial or
// major, longest first, five at most, and the provider did not mark it minor.
// The level is ours and is never called the provider's: a page's "major" is a
// partial outage here.
func TestTheLongestOutagesFollowOneRule(t *testing.T) {
	t.Parallel()

	mk := func(id uint64, mark string, sev status.Status, hours int) *incident.Incident {
		return posted(id, 1, fmt.Sprintf("Number %d", id), mark, sev, dec(19, 0, 0), dec(19, hours, 0))
	}

	ours := &incident.Incident{ID: 5, ServiceID: 1, Severity: status.Major, StartedAt: dec(19, 0, 0), ResolvedAt: dec(19, 20, 0)}
	rep := december(t, newYear,
		mk(1, probe.ImpactHigher, status.Partial, 1), mk(2, probe.ImpactHigher, status.Major, 3), mk(3, incident.ImpactUnmarked, status.Partial, 2),
		mk(4, probe.ImpactMinor, status.Partial, 10), ours, mk(6, probe.ImpactHigher, status.Degraded, 13))

	var got []uint64
	for _, it := range rep.LongestOutages() {
		got = append(got, it.ID)
	}

	if fmt.Sprint(got) != "[5 2 3 1]" {
		t.Errorf("the list is %v, want 5, 2, 3, 1", got)
	}

	marks := map[uint64]string{1: "above minor", 3: "", 4: "minor", 5: "", 6: "above minor"}
	for _, it := range rep.List {
		if want, ok := marks[it.ID]; ok && it.PageMark != want {
			t.Errorf("number %d has the mark %q, want %q", it.ID, it.PageMark, want)
		}
	}

	// The column is what the page said, whatever our checks made of it; what
	// is counted as minor goes by Impact. One stored without the page's mark
	// says none.
	raised := mk(1, probe.ImpactHigher, status.Partial, 4)
	raised.Detail.PageMark = probe.ImpactMinor
	before := mk(2, probe.ImpactHigher, status.Partial, 2)
	before.Detail.PageMark = ""
	rep = december(t, newYear, raised, before)

	if got := rep.LongestOutages(); len(got) != 2 || got[0].PageMark != "minor" || got[0].Minor() || got[1].PageMark != "" {
		t.Errorf("the longest are %+v", got)
	}

	var many []*incident.Incident
	for i := range 8 {
		many = append(many, mk(uint64(i+1), probe.ImpactHigher, status.Partial, i+1))
	}

	if top := december(t, newYear, many...).LongestOutages(); len(top) != 5 || top[0].ID != 8 || top[4].ID != 4 {
		t.Errorf("of eight: %+v", top)
	}

	if none := december(t, newYear, mk(4, probe.ImpactMinor, status.Partial, 10)).LongestOutages(); len(none) != 0 {
		t.Errorf("with none that qualifies: %+v", none)
	}
}

// One its provider closed and opened again says so beside its two times, as
// its length leaves out the time in between.
func TestAReopenedIncidentSaysThatItWasClosed(t *testing.T) {
	t.Parallel()

	inc := posted(1, 1, "Errors", probe.ImpactHigher, status.Partial, dec(19, 1, 0), dec(19, 9, 0))
	inc.Detail.Periods = []incident.Period{{From: dec(19, 1, 0), To: dec(19, 2, 0)}}
	inc.Detail.ReopenedAt = dec(19, 8, 0)

	got := december(t, newYear, inc).Longest()
	if got.Length != 2*time.Hour || got.When() != "19 Dec 01:00 to 09:00 UTC, closed and opened again in between" {
		t.Errorf("%s, %s", got.Length, got.When())
	}
}

// What was open before the report could count it is marked so and is in no
// length of it: one that was open at our first reading, one that began in an
// earlier month, and a long-running event. One that was over before the month
// is of no interest to it.
func TestWhatWasAlreadyOpenIsMarkedAndInNoLength(t *testing.T) {
	t.Parallel()

	march := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	old := posted(1, 1, "Since March", probe.ImpactHigher, status.Partial, dec(18, 9, 1), time.Time{})
	old.Detail.AlreadyOpen, old.Detail.VendorStarted = true, march

	event := posted(2, 2, "In one region", probe.ImpactHigher, status.Partial, dec(18, 9, 1), time.Time{})
	event.Detail.LongRunning, event.Detail.AlreadyOpen, event.Detail.VendorStarted = true, true, march.AddDate(0, 0, -5)

	s := decemberOf(old, posted(3, 1, "New", probe.ImpactHigher, status.Partial, dec(20, 0, 0), dec(20, 1, 0)))
	s.LongRunning = []*incident.Incident{event}

	before := func(rep *Report) string {
		var out []string

		for _, it := range rep.List {
			if !it.counted() {
				out = append(out, it.Title)
			}
		}

		return strings.Join(out, ", ")
	}

	rep := Build(s, "2026-12", newYear)
	if got := before(rep); got != "In one region, Since March" || rep.AlreadyOpen() != 1 || rep.Incidents != 2 {
		t.Errorf("open before: %q; %d already open of %d", got, rep.AlreadyOpen(), rep.Incidents)
	}

	if row := reportRowOf(t, rep, "alpha"); row.Downtime != time.Hour || rep.Longest().Title != "New" {
		t.Errorf("the row has %s in incident, the longest is %+v", row.Downtime, rep.Longest())
	}

	// The next month: one that ran into it, and one that did not.
	s = decemberOf(
		posted(4, 3, "Into January", probe.ImpactHigher, status.Partial, dec(30, 0, 0), time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)),
		posted(5, 4, "Over in December", probe.ImpactHigher, status.Partial, dec(30, 0, 0), dec(30, 5, 0)),
	)
	for _, v := range s.Services {
		v.Days = append(v.Days, engine.Day{Date: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Status: status.Operational})
	}

	rep = Build(s, "2027-01", time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC))
	if got := before(rep); len(rep.List) != 1 || got != "Into January" || rep.Incidents != 0 || rep.Longest() != nil {
		t.Errorf("January holds %+v", rep.List)
	}
}

// The file has one line per incident, each time in UTC with whose it is, and
// an empty cell for what we do not know.
func TestTheReportsFileHasOneLinePerIncident(t *testing.T) {
	t.Parallel()

	plain := posted(1, 1, `Errors, "high"`, probe.ImpactHigher, status.Partial, dec(19, 1, 0), dec(19, 2, 0))
	plain.Detail.Parts = []string{"API", "Console"}
	plain.Detail.OfficialResolvedAt = dec(19, 2, 0)

	stated := posted(2, 2, "Impact", probe.ImpactMinor, status.Degraded, dec(20, 1, 0), dec(20, 5, 0))
	stated.Detail.DurationSource, stated.Detail.ImpactStart, stated.Detail.ImpactEnd = incident.DurationImpact, dec(20, 0, 50), dec(20, 1, 30)

	unknown := posted(3, 3, "", incident.ImpactUnmarked, status.Major, dec(18, 9, 1), time.Time{})
	unknown.Detail.AlreadyOpen = true

	ours := &incident.Incident{ID: 4, ServiceID: 4, ServiceName: "Delta", Severity: status.Major, StartedAt: dec(21, 1, 0), ResolvedAt: dec(21, 2, 0)}
	formula := posted(5, 5, `=HYPERLINK("https://bad.example")`, probe.ImpactHigher, status.Major, dec(23, 1, 0), time.Time{})
	formula.Detail.Parts = []string{"@home", "API"}

	rep := december(t, newYear, plain, stated, unknown, ours, formula)

	body, err := rep.CSV("https://opensi.health")
	if err != nil {
		t.Fatal(err)
	}

	lines, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	if err != nil {
		t.Fatalf("%v in\n%s", err, body)
	}

	want := [][]string{
		{"service", "title", "start", "end", "minutes", "times_from", "parts", "provider_mark", "our_level", "already_open", "long_running", "reopened", "source", "parts_not_listed_at_least", "our_level_all_along"},
		{"Gamma", "Major outage", "", "", "", "", "", "", "major outage", "yes", "no", "no", "https://status.gamma.example", "", "no"},
		{"Alpha", `Errors, "high"`, "2026-12-19T01:00:00Z", "2026-12-19T02:00:00Z", "60", "start: our reading; end: provider", "API; Console", "above minor", "partial outage", "no", "no", "no", "https://status.alpha.example", "", "yes"},
		{"Beta", "Impact", "2026-12-20T00:50:00Z", "2026-12-20T01:30:00Z", "40", "provider", "", "minor", "degraded", "no", "no", "no", "https://status.beta.example", "", "yes"},
		{"Delta", "Major outage", "2026-12-21T01:00:00Z", "2026-12-21T02:00:00Z", "60", "our reading", "", "", "major outage", "no", "no", "no", "https://opensi.health/incidents/4", "", "yes"},
		{"Echo", `'=HYPERLINK("https://bad.example")`, "2026-12-23T01:00:00Z", "", "12910", "our reading", "'@home; API", "above minor", "major outage", "no", "no", "no", "https://status.echo.example", "", "no"},
	}

	if fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Errorf("the file is\n%q\nwant\n%q", lines, want)
	}

	// The length is that of the two times beside it.
	for _, it := range rep.List {
		if !it.Start.IsZero() && !it.Open() && it.Length != it.End.Sub(it.Start) {
			t.Errorf("%s: %s between %s and %s", it.Title, it.Length, it.Start, it.End)
		}
	}

	for in, want := range map[string]string{"=1": "'=1", "+1": "'+1", "-1": "'-1", "@a": "'@a", "\t=1": "'\t=1", "a=1": "a=1", "": ""} {
		if got := csvSafe(in); got != want {
			t.Errorf("%q is written %q, want %q", in, got, want)
		}
	}
}

// decemberSite is a site whose report of December is rep.
func decemberSite(t *testing.T, rep *Report) *Web {
	t.Helper()

	w, _ := site(t)
	w.Reports.Put(rep)

	return w
}

// The page of a month we began in the middle of, whole: what it says, in
// which order, and what it leaves out.
func TestTheReportPageOfDecember(t *testing.T) {
	t.Parallel()

	old := posted(3, 3, "Old trouble", probe.ImpactHigher, status.Partial, dec(18, 9, 1), time.Time{})
	old.Detail.AlreadyOpen, old.Detail.VendorStarted = true, time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	long := posted(1, 1, "Errors on the AI <b>API</b>", probe.ImpactHigher, status.Partial, dec(19, 22, 0), dec(20, 1, 30))
	long.Detail.Parts = []string{"AI Gateway", "Console"}

	rep := december(t, newYear, long, old,
		posted(2, 2, "接口异常", probe.ImpactHigher, status.Major, dec(20, 1, 0), dec(20, 2, 0)),
		posted(4, 5, "Slow", probe.ImpactMinor, status.Degraded, dec(23, 1, 0), dec(23, 2, 0)))

	w := decemberSite(t, rep)
	body := page(t, w, "/reports/2026-12")
	text := squeeze(untied(body))

	if got := h1(untied(body)); got != "December 2026" {
		t.Errorf("the heading is %q", got)
	}

	mustHave(t, "the top", text, "Reliability report December 2026 5 services watched · 3 incidents · from 18 December About this data")
	mustHave(t, "the first sentences", squeeze(section(body, `id="report-lede"`)),
		"From 18 to 31 December, 3 of the 5 services we watch posted at least one incident, minor ones included. 1 posted none. 1 more had only an incident that was already open. 1 service was added in that time, and its row says when.",
		"The longest was Alpha: Errors on the AI <b>API</b> , 3 h 30 min. We hold data from 18 December, so this is not a full month.")
	mustHave(t, "the longest", squeeze(section(body, `id="longest"`)),
		"The longest outages Alpha : Errors on the AI <b>API</b> Partial outage · 19 Dec 22:00 to 20 Dec 01:30 UTC 3 h 30 min Official status page",
		"Major outage · 20 Dec 01:00 to 02:00 UTC 1 h")
	mustHave(t, "the longest", section(body, `id="longest"`), `href="https://status.alpha.example" rel="noopener nofollow"`, `<span lang="zh"><q class="vendor-quote">接口异常</q></span>`)
	mustHave(t, "about this data", squeeze(section(body, `id="about-data"`)),
		"1 incident that its company marked minor is not counted in the table. 1 incident was already open at our first reading: counted, with no time in incident.",
		"Status page: we count the incidents on the official status page.", "The longest outages are those we show as partial or major, five at most",
		"A company that posts more incidents is not always less reliable.", "The CSV file has one line per incident")
	mustLack(t, "/reports/2026-12", text, "so far", "\u2013", "Uptime is", "measured by us")

	// The dashes are the table's mark of a row with no worst day.
	if n := strings.Count(text, "—"); n != 3 {
		t.Errorf("%d dashes on the page, want the table's three", n)
	}

	// The site no longer holds these incidents: none links to a page of ours.
	mustLack(t, "/reports/2026-12", body, `href="/incidents/`, ">Uptime</th>", "<b>API</b>")

	if !hrefs(body)["/reports/2026-12.csv"] {
		t.Error("the page does not link its file")
	}

	for _, s := range wording.Slips(shown(t, "/reports/2026-12", body), thirdParty(w)...) {
		t.Errorf("the page shows %q", s)
	}

	// The sections are in the order the page is read in.
	last := 0

	for _, id := range []string{"longest", "quiet-providers", "about-data", "report-lede", "report-legend", "report-email"} {
		at := strings.Index(body, `id="`+id+`"`)
		if at < last {
			t.Errorf("%s is at %d, before what should come first", id, at)
		}

		last = at
	}

	title, desc := meta(body, `<title>([^<]*)</title>`), meta(body, `<meta name="description" content="([^"]*)">`)
	if title != "Outage & reliability report, December 2026 · OpenSI Health" {
		t.Errorf("the title is %q", title)
	}

	if desc != "The incidents we recorded at 5 Super Intelligence (AI) services from 18 to 31 December 2026, by service, with their lengths and the longest." {
		t.Errorf("the description is %q", desc)
	}

	data := ld(t, "/reports/2026-12", body)["Dataset"]
	if data["temporalCoverage"] != "2026-12-18/2026-12-31" {
		t.Errorf("the data covers %v", data["temporalCoverage"])
	}

	files, _ := json.Marshal(data["distribution"])
	if string(files) != `[{"@type":"DataDownload","contentUrl":"https://opensi.health/reports/2026-12.csv","encodingFormat":"text/csv"}]` {
		t.Errorf("the data is at %s", files)
	}
}

// With no incident that qualifies and none already open, the page has neither
// section, and a month with no incident has no table.
func TestTheReportLeavesOutASectionWithNothingInIt(t *testing.T) {
	t.Parallel()

	low := posted(1, 1, "Slow", probe.ImpactMinor, status.Degraded, dec(23, 1, 0), dec(23, 2, 0))
	body := page(t, decemberSite(t, december(t, newYear, low)), "/reports/2026-12")

	mustLack(t, "/reports/2026-12", body, `id="longest"`)
	mustHave(t, "/reports/2026-12", squeeze(body), "The longest was Alpha: Slow , 1 h, marked minor by the company.", "No service had an incident this month above a minor one.",
		"Show 5 services with no incidents above minor", "0 incidents · from 18 December")
}

// The file is served as text a spreadsheet opens, kept out of search, and
// there only for a month whose incidents we hold.
func TestTheReportsFileIsServed(t *testing.T) {
	t.Parallel()

	w := decemberSite(t, december(t, newYear, posted(1, 1, "Errors", probe.ImpactHigher, status.Partial, dec(19, 1, 0), dec(19, 2, 0))))
	w.Reports.Put(&Report{Month: "2026-07", Complete: true, Rows: []ReportRow{{Slug: "groq", Name: "Groq", Incidents: 1, Downtime: time.Hour}}, Incidents: 1})

	get := func(month string) out { return do(t, w.reportCSV, in{path: map[string]string{"month": month}}) }

	res := get("2026-12")
	if res.code != 200 || !strings.HasPrefix(res.body, "service,title,start,end,") || strings.Count(res.body, "\n") != 2 {
		t.Fatalf("the file: %d\n%s", res.code, res.body)
	}

	for k, want := range map[string]string{
		"X-Robots-Tag": "noindex", "Cache-Control": "public, max-age=60", "Content-Disposition": `inline; filename="opensi-incidents-2026-12.csv"`,
	} {
		if got := res.ex.ResponseHeader(k); got != want {
			t.Errorf("%s is %q, want %q", k, got, want)
		}
	}

	// No report, no month, and a report stored without its incidents.
	for _, month := range []string{"2026-11", "2026-13", "latest", "", `2026-12"`, "2026-07"} {
		if res := get(month); res.code != 404 {
			t.Errorf("%q: %d, want 404", month, res.code)
		}
	}

	// The stored month's page is still there, and offers no file.
	body := page(t, w, "/reports/2026-07")
	mustLack(t, "/reports/2026-07", body, ".csv", `id="report-lede"`, `id="longest"`)
	mustHave(t, "/reports/2026-07", squeeze(body), "1 service watched · 1 incident")

	if data := ld(t, "/reports/2026-07", body)["Dataset"]; data == nil || data["distribution"] != nil {
		t.Errorf("the stored month's data: %v", data)
	}
}

// A report survives being stored: what it says is the same once read back.
func TestAStoredReportKeepsItsIncidents(t *testing.T) {
	t.Parallel()

	old := posted(2, 3, "Old", probe.ImpactHigher, status.Partial, dec(18, 9, 1), time.Time{})
	old.Detail.AlreadyOpen = true

	rep := december(t, newYear, old, posted(1, 1, "Errors", probe.ImpactHigher, status.Partial, dec(19, 1, 0), dec(19, 2, 0)))

	body, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}

	back := &Report{}
	if err := json.Unmarshal(body, back); err != nil {
		t.Fatal(err)
	}

	a, _ := rep.CSV("")
	b, _ := back.CSV("")

	if string(a) != string(b) || back.Lede() != rep.Lede() || back.PartialNote() != rep.PartialNote() {
		t.Errorf("read back:\n%s\n%s\nwant\n%s\n%s", back.Lede(), b, rep.Lede(), a)
	}

	// A quiet month is kept as one, not as a month with no list.
	quiet, _ := json.Marshal(december(t, newYear))
	back = &Report{}

	if err := json.Unmarshal(quiet, back); err != nil || back.List == nil {
		t.Errorf("a quiet month read back has no list: %v", err)
	}
}

// Every month's title and description fit a search result, for any number of
// services, and the description says the term once.
func TestAReportsDescriptionFitsInEveryMonth(t *testing.T) {
	t.Parallel()

	for m := 1; m <= 12; m++ {
		for _, source := range []string{"Official status page", "Our calls"} {
			start := time.Date(2026, time.Month(m), 1, 0, 0, 0, 0, time.UTC)
			rep := &Report{Month: start.Format("2006-01"), Complete: true, From: start.AddDate(0, 0, 11).Format(time.DateOnly), Rows: make([]ReportRow, 1234), List: []ReportIncident{}}

			for i := range rep.Rows {
				rep.Rows[i].Source = source
			}

			desc := reportDesc(rep)
			if n := utf8.RuneCountInString(desc); n > 160 || strings.Count(desc, "Super Intelligence (AI)") != 1 || !regexp.MustCompile(`\.$`).MatchString(desc) {
				t.Errorf("%d characters: %s", n, desc)
			}

			if n := utf8.RuneCountInString(titled("Outage & reliability report, " + rep.Label())); n > TitleGuide {
				t.Errorf("the title of %s is %d characters", rep.Label(), n)
			}
		}
	}
}

// The quiet days of a service we only read are days we watched it: the report
// speaks for them, and not from the day something first went wrong.
func TestTheReportStartsWhenWeBeganReadingNotAtTheFirstIncident(t *testing.T) {
	t.Parallel()

	jan := func(d, h int) time.Time { return time.Date(2027, 1, d, h, 0, 0, 0, time.UTC) }
	after := time.Date(2027, 2, 1, 0, 10, 0, 0, time.UTC)

	rep := Build(decemberOf(posted(1, 1, "Errors", probe.ImpactHigher, status.Partial, jan(3, 1), jan(3, 2))), "2027-01", after)
	if rep.From != "2027-01-01" || rep.PartialNote() != "" || !strings.HasPrefix(rep.Lede(), "From 1 to 31 January, 1 of the 5 services") {
		t.Errorf("from %q, note %q, lede %q", rep.From, rep.PartialNote(), rep.Lede())
	}

	// Nor for a month before the first reading, or one that has not come.
	for _, month := range []string{"2026-11", "2027-03"} {
		if got := Build(decemberOf(), month, after); got != nil {
			t.Errorf("%s has a report from %s", month, got.From)
		}
	}
}

// A long-running regional event is in no count, whenever it began.
func TestALongRunningEventIsNoIncidentOfTheMonth(t *testing.T) {
	t.Parallel()

	event := posted(7, 2, "Trouble in one region", probe.ImpactHigher, status.Major, dec(19, 1, 0), time.Time{})
	event.Detail.LongRunning = true

	s := decemberOf(posted(1, 1, "Errors", probe.ImpactHigher, status.Partial, dec(20, 1, 0), dec(20, 2, 0)))
	s.LongRunning = []*incident.Incident{event}

	rep := Build(s, "2026-12", newYear)
	if got := rep.Lede(); got != "From 18 to 31 December, 1 of the 5 services we watch posted at least one incident. 3 posted none. 1 more had only an incident that was already open, or a long-running regional event. 1 service was added in that time, and its row says when." {
		t.Errorf("the lede counts the event: %q", got)
	}

	if got := rep.Longest(); got == nil || got.ID != 1 {
		t.Errorf("the longest is %+v", got)
	}

	for _, it := range rep.List {
		if it.ID == 7 && (it.counted() || it.Before) {
			t.Error("the event is listed as an incident of the month")
		}
	}
}

// A page that cannot be read when the report is made takes nothing back.
func TestAServiceOutOfReachKeepsItsIncidents(t *testing.T) {
	t.Parallel()

	s := decemberOf(posted(1, 1, "Errors", probe.ImpactHigher, status.Major, dec(19, 1, 0), dec(19, 9, 0)))
	s.Services[0].Status, s.Services[1].Status = status.NoData, status.NoData
	// Pages leave out what has no data and no recent incident.
	s.Services[0].Recent = s.Incidents

	rep := Build(s, "2026-12", newYear)
	if len(rep.Rows) != 5 || rep.Incidents != 1 || len(rep.List) != 1 {
		t.Errorf("%d rows, %d incidents, %d listed", len(rep.Rows), rep.Incidents, len(rep.List))
	}
}

// The totals of a report and its list go by one start: the provider's, where
// its page gives one before our first reading of it.
func TestTheReportsListAndTotalsGoByOneStart(t *testing.T) {
	t.Parallel()

	inc := posted(1, 1, "Errors", probe.ImpactHigher, status.Major, time.Date(2027, 1, 1, 0, 5, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC))
	inc.Detail.VendorStarted = dec(31, 23, 40)

	after := time.Date(2027, 2, 1, 0, 10, 0, 0, time.UTC)

	for month, want := range map[string]int{"2026-12": 1, "2027-01": 0} {
		rep := Build(decemberOf(inc), month, after)

		counted := 0

		for _, it := range rep.List {
			if !it.StartPosted || !it.Start.Equal(inc.Detail.VendorStarted) {
				t.Errorf("%s: the start is not said to be the provider's: %+v", month, it)
			}

			if it.counted() {
				counted++
			}
		}

		if rep.Incidents != want || counted != want {
			t.Errorf("%s: %d in the totals, %d in the list, want %d", month, rep.Incidents, counted, want)
		}
	}
}

// A service whose page monitors none of its parts has no row that says it had
// no incident, also while the page is out of reach. With an incident the
// provider posted, it has a row that says what it lacks.
func TestAServiceWeCannotJudgeIsNotSaidToHaveHadNone(t *testing.T) {
	t.Parallel()

	blind := func(incs ...*incident.Incident) *engine.Snapshot {
		s := decemberOf(incs...)
		v := s.Services[1]
		v.Status, v.Official, v.Unmonitored, v.LastUnmonitored = status.NoData, status.NoData, true, true

		return s
	}

	inReach, outOfReach := blind(), blind()
	outOfReach.Services[1].Unmonitored = false

	for what, s := range map[string]*engine.Snapshot{"read now": inReach, "out of reach": outOfReach} {
		rep := Build(s, "2026-12", newYear)
		if len(rep.Rows) != 4 || !strings.Contains(rep.Lede(), "none of the 4 services we watch") {
			t.Errorf("%s: %d rows, %q", what, len(rep.Rows), rep.Lede())
		}
	}

	rep := Build(blind(posted(1, 2, "Errors", probe.ImpactHigher, status.Partial, dec(20, 1, 0), dec(20, 2, 0))), "2026-12", newYear)
	if row := reportRowOf(t, rep, "beta"); len(rep.Rows) != 5 || row.Incidents != 1 || row.UnjudgedNote() == "" {
		t.Errorf("%d rows, beta %+v", len(rep.Rows), row)
	}

	if row := reportRowOf(t, rep, "alpha"); row.UnjudgedNote() != "" {
		t.Errorf("alpha says %q", row.UnjudgedNote())
	}
}

// While the month runs, the number of services is the home page's, and one
// that has no status at this moment is counted beside it.
func TestTheNumberOfServicesIsTheHomePages(t *testing.T) {
	t.Parallel()

	s := decemberOf()
	s.Services[1].Status = status.NoData
	// Pages leave out what has no data and no recent incident.
	s.Services[2].Status, s.Services[2].Recent = status.NoData, []*incident.Incident{posted(1, 3, "Errors", probe.ImpactHigher, status.Partial, dec(20, 1, 0), dec(20, 2, 0))}
	s.Incidents = s.Services[2].Recent

	now := dec(25, 12, 0)

	// As the page has it: of the snapshot without the services that have no data.
	rep := NewReports().Get(s.Public(), "2026-12", now)
	if want := "3 services watched, 2 more without a status right now"; len(boardOf(s, now, nil)) != 3 || rep.WatchedLine() != want {
		t.Errorf("the board has %d, the report says %q, want %q", len(boardOf(s, now, nil)), rep.WatchedLine(), want)
	}

	if got := rep.Lede(); !strings.Contains(got, "1 of the 5 services in this report") {
		t.Errorf("the lede is %q", got)
	}

	// Of a month that is over, what has a status at this moment says nothing.
	if got := Build(s, "2026-12", newYear).WatchedLine(); got != "5 services watched" {
		t.Errorf("a finished month says %q", got)
	}
}

// The file says why an incident's minutes are not the time between its two
// times, and marks an event that began in the month as no older one.
func TestTheReportsFileMarksEachKindOfIncident(t *testing.T) {
	t.Parallel()

	again := posted(1, 1, "Again", probe.ImpactHigher, status.Partial, dec(19, 1, 0), dec(19, 9, 0))
	again.Detail.Periods = []incident.Period{{From: dec(19, 1, 0), To: dec(19, 2, 0)}}
	again.Detail.ReopenedAt = dec(19, 8, 0)

	event := posted(2, 2, "Event", probe.ImpactHigher, status.Partial, dec(20, 1, 0), time.Time{})
	event.Detail.LongRunning = true

	s := decemberOf(again, posted(3, 3, "Moment", probe.ImpactHigher, status.Partial, dec(21, 1, 0), dec(21, 1, 0)))
	s.LongRunning = []*incident.Incident{event}

	body, err := Build(s, "2026-12", newYear).CSV("")
	if err != nil {
		t.Fatal(err)
	}

	lines, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, l := range lines[1:] {
		got[l[1]] = l[4] + " " + strings.Join(l[9:12], " ")
	}

	want := map[string]string{"Again": "120 no no yes", "Event": "17230 no yes no", "Moment": "0 no no no"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("minutes, already open, long-running, reopened: %v, want %v", got, want)
	}
}

// A service that has nothing to show now has a row and no page, so its row
// links to none.
func TestARowLinksOnlyToAPageThatAnswers(t *testing.T) {
	t.Parallel()

	s := decemberOf(posted(1, 1, "Errors", probe.ImpactHigher, status.Partial, dec(20, 1, 0), dec(20, 2, 0)))
	s.Services[1].Status = status.NoData

	rep := NewReports().Get(s.Public(), "2026-12", dec(25, 12, 0))
	if len(rep.Rows) != 5 || rep.NoStatus() != 1 {
		t.Fatalf("%d rows, %d without a status", len(rep.Rows), rep.NoStatus())
	}

	// None of these made-up services is on the site; OpenAI is.
	rep.Rows = append(rep.Rows, ReportRow{Slug: "openai", Name: "OpenAI", Uptime: -1})
	body := page(t, decemberSite(t, rep), "/reports/2026-12")

	if strings.Contains(body, `href="/status/beta"`) || !strings.Contains(body, `<span>Beta</span>`) {
		t.Error("the row of a service with no page links to one")
	}

	if !strings.Contains(body, `<a href="/status/openai">OpenAI</a>`) {
		t.Error("the row of a service with a page has no link")
	}
}
