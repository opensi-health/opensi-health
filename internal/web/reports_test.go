package web

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

var reportRow = regexp.MustCompile(`(?s)<tr(?: class="quiet-row")?>\s*<td><a href="/status/([a-z0-9-]+)".*?</tr>`)

// reportRows is the rows of a rendered report, by the slug each one links.
func reportRows(t *testing.T, body string) (order []string, rows map[string]string) {
	t.Helper()

	table := meta(body, `(?s)<tbody>(.*?)</tbody>`)
	if table == "" {
		t.Fatal("the report has no table")
	}

	rows = map[string]string{}

	for _, m := range reportRow.FindAllStringSubmatch(table, -1) {
		order = append(order, m[1])
		rows[m[1]] = m[0]
	}

	if len(order) == 0 || len(order) != strings.Count(table, "<tr") {
		t.Fatalf("%d rows read of %d in the table", len(order), strings.Count(table, "<tr"))
	}

	return order, rows
}

// One number: this month's report lists the providers the home board counts,
// on the same snapshot. A provider with a quiet month is a row like any
// other, so the report never shows fewer providers than the board says.
func TestThisMonthsReportListsEveryProviderTheBoardCounts(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{unmeasured: []string{"openai"}})
	s := w.Engine.Snapshot().Public()

	board := w.board(s.AI(), now)

	var onBoard []string
	for _, tl := range boardOf(s.AI(), now, nil) {
		onBoard = append(onBoard, tl.V.Def.Slug)
	}

	rep := w.Reports.Get(s, now.Format("2006-01"), now)
	if rep == nil {
		t.Fatal("no report for this month")
	}

	if board.All < 10 || len(rep.Rows) != board.All || len(onBoard) != board.All {
		t.Fatalf("the report has %d rows, the board counts %d providers on %d tiles", len(rep.Rows), board.All, len(onBoard))
	}

	// Each of the two sources is in the fixture, with a quiet month.
	quiet := map[string]string{}

	for _, row := range rep.Rows {
		if row.Incidents == 0 {
			quiet[row.SourceTag().Letter] = row.Slug
		}
	}

	if quiet["O"] == "" || quiet["M"] == "" || len(quiet) != 2 || rep.Incidents == 0 || rep.Measured() == 0 || rep.Measured() == len(rep.Rows) {
		t.Fatalf("quiet rows by source %v, %d incidents, %d of %d measured: the test proves nothing", quiet, rep.Incidents, rep.Measured(), len(rep.Rows))
	}

	body := page(t, w, "/reports/"+rep.Month)
	order, rows := reportRows(t, body)

	listed := append([]string(nil), order...)
	sort.Strings(listed)
	sort.Strings(onBoard)

	if strings.Join(listed, " ") != strings.Join(onBoard, " ") {
		t.Errorf("the report lists\n%v\nthe board counts\n%v", listed, onBoard)
	}

	// The page says the number the home page says.
	text := strings.Join(strings.Fields(visible(body)), " ")
	home := strings.Join(strings.Fields(visible(do(t, w.home, in{}).body)), " ")

	summary := fmt.Sprintf("%d services watched · %s", board.All, Count(rep.Incidents, "incident", "incidents"))
	if !strings.Contains(text, summary) {
		t.Errorf("the report does not say %q", summary)
	}

	if want := Count(rep.Measured(), "service", "services") + " measured by us with real calls."; !strings.Contains(text, want) {
		t.Errorf("the report does not say %q", want)
	}

	if !regexp.MustCompile(fmt.Sprintf(`\b%d SI services\b`, board.All)).MatchString(home) {
		t.Fatalf("the home page does not count %d services", board.All)
	}

	if !strings.Contains(body, `<h2>Reliability by service</h2>`) || strings.Contains(text, "Uptime by service") {
		t.Errorf("the table is not headed Reliability by service")
	}

	for _, col := range []string{"Service", "Category", "Source", "Uptime", "Incidents", "Time in incident", "Worst day"} {
		if !regexp.MustCompile(`<th scope="col"[^>]*>` + col + `</th>`).MatchString(body) {
			t.Errorf("the table has no %q column", col)
		}
	}

	// A quiet provider we know through its official page: its tag, a dash
	// where an uptime figure would be, no incident, no time in incident.
	row := rows[quiet["O"]]
	cells := regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`).FindAllStringSubmatch(row, -1)

	if len(cells) != 7 {
		t.Fatalf("the row of %s has %d cells, want 7: %s", quiet["O"], len(cells), row)
	}

	cell := func(i int) string { return strings.Join(strings.Fields(visible(cells[i][1])), " ") }

	if !strings.Contains(cells[2][1], `<span aria-hidden="true">O</span>`) || cell(3) != "— No uptime figure of ours" || cell(4) != "0 incidents" || cell(5) != "None" || cell(6) != "— No incidents this month" {
		t.Errorf("the quiet row of %s reads %q | %q | %q | %q | %q", quiet["O"], cell(2), cell(3), cell(4), cell(5), cell(6))
	}

	// Only a figure of ours is an uptime figure: no row without one shows a
	// percentage, and every row with one does.
	for _, r := range rep.Rows {
		if has := strings.Contains(visible(rows[r.Slug]), "%"); has != (r.Days > 0) {
			t.Errorf("%s: %d days of data of ours, a percentage on the row: %v", r.Slug, r.Days, has)
		}
	}
}

// The rows are read from the top: what had trouble, then what we measure,
// then the rest as the catalog lists it.
func TestReportOrderIsTroubleThenMeasuredThenTheCatalog(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{unmeasured: []string{"openai"}})
	s := w.Engine.Snapshot().Public()

	rep := Build(s, now.Format("2006-01"), now)
	if rep == nil {
		t.Fatal("no report")
	}

	at := map[string]int{}
	for i, v := range s.Services {
		at[v.Def.Slug] = i
	}

	group := func(r ReportRow) int {
		switch {
		case r.Incidents > 0 || (r.Days > 0 && r.Uptime < 0.99995):
			return 0
		case r.Days > 0:
			return 1
		}

		return 2
	}

	seen := map[int]int{}

	for i, row := range rep.Rows {
		seen[group(row)]++

		if i == 0 {
			continue
		}

		prev := rep.Rows[i-1]

		switch {
		case group(prev) > group(row):
			t.Errorf("row %d (%s, group %d) is below %s (group %d)", i, row.Slug, group(row), prev.Slug, group(prev))
		case group(row) == 0 && group(prev) == 0 && prev.Downtime < row.Downtime:
			t.Errorf("%s (%s in incident) is below %s (%s)", row.Slug, row.Downtime, prev.Slug, prev.Downtime)
		case group(row) == 2 && group(prev) == 2 && at[prev.Slug] > at[row.Slug]:
			t.Errorf("%s is below %s, against the catalog's order", row.Slug, prev.Slug)
		}
	}

	if seen[0] == 0 || seen[1] == 0 || seen[2] < 2 {
		t.Fatalf("rows by group %v: the test needs trouble, a measured quiet row and two unmeasured ones", seen)
	}
}

// A row without an uptime figure of ours never gets an uptime-by-month page
// or a link to one. A provider with enough days of our own data keeps both.
func TestAQuietRowHasNoUptimeMonthPage(t *testing.T) {
	t.Parallel()

	w, now := seoSiteFrom(t, fixture{unmeasured: []string{"openai"}})
	s := w.Engine.Snapshot().Public()

	rep := w.Reports.Get(s, "2026-09", now)
	if rep == nil {
		t.Fatal("no report for September")
	}

	links := w.monthlyLinks(s, rep)
	body := page(t, w, "/reports/2026-09")
	_, rows := reportRows(t, body)

	without, with := 0, 0

	for _, row := range rep.Rows {
		path := "/uptime/" + row.Slug + "/2026-09"

		if row.Days == 0 {
			without++

			if links[row.Slug] != "" || strings.Contains(rows[row.Slug], "/uptime/") {
				t.Errorf("%s has no uptime figure of ours and is linked to %s", row.Slug, path)
			}

			if _, r := w.monthRow(s, s.Service(row.Slug), "2026-09", now); r != nil {
				t.Errorf("%s has no uptime figure of ours and has a month row", row.Slug)
			}

			gone(t, w, path)

			continue
		}

		if row.Days >= uptimeMinDays {
			with++

			if links[row.Slug] != path || !strings.Contains(rows[row.Slug], `href="`+path+`"`) {
				t.Errorf("%s has %d days of data and no link to %s", row.Slug, row.Days, path)
			}
		}
	}

	if without < 2 || with < 5 {
		t.Fatalf("%d rows without a figure and %d with one: the test proves nothing", without, with)
	}

	// The provider we do not measure had incidents in September: it is on
	// the report, and still has no page of uptime.
	var openai *ReportRow

	for i := range rep.Rows {
		if rep.Rows[i].Slug == "openai" {
			openai = &rep.Rows[i]
		}
	}

	if openai == nil || openai.Incidents != 2 || openai.Days != 0 {
		t.Fatalf("the September row of the unmeasured OpenAI is %+v", openai)
	}

	for _, p := range w.SitemapPaths(s) {
		if strings.HasPrefix(p, "/uptime/openai/") {
			t.Errorf("the sitemap lists %s", p)
		}
	}

	page(t, w, "/uptime/groq/2026-09")
}

// A finished month that was stored is shown as it was stored: its rows are
// not redrawn from today's board. One provider and one incident are said in
// the singular.
func TestAStoredReportIsKeptAsStored(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	w.Reports.Put(&Report{
		Month: "2026-07", Generated: time.Date(2026, 8, 1, 0, 10, 0, 0, time.UTC), Complete: true, Incidents: 1,
		Rows: []ReportRow{{Slug: "groq", Name: "Groq", Category: "llm", Uptime: 0.9991, Days: 31, Incidents: 1, Downtime: 12 * time.Minute, WorstDay: "9 Jul", Source: "Our calls"}},
	})

	rep := w.Reports.Get(s, "2026-07", now)
	if n := len(boardOf(s, now, nil)); rep == nil || len(rep.Rows) != 1 || n < 10 {
		t.Fatalf("the stored report has %+v rows; the board counts %d", rep, n)
	}

	body := page(t, w, "/reports/2026-07")
	if order, _ := reportRows(t, body); len(order) != 1 || order[0] != "groq" {
		t.Errorf("the stored month shows the rows %v, want the one it was stored with", order)
	}

	text := strings.Join(strings.Fields(visible(body)), " ")
	if want := "1 service watched · 1 incident"; !strings.Contains(text, want) {
		t.Errorf("the stored month does not say %q", want)
	}
}

// A provider with no status is not on the board, and so not on the report.
func TestReportLeavesOutWhatHasNoStatus(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"openai"}})
	s := w.Engine.Snapshot().AI()

	if v := s.Service("openai"); v == nil || v.Status != status.NoData {
		t.Fatalf("the fixture's silent OpenAI has the status %v", v)
	}

	rep := Build(s, now.Format("2006-01"), now)
	if rep == nil || len(rep.Rows) != len(boardOf(s, now, nil)) {
		t.Fatalf("the report has %+v rows, the board %d", rep, len(boardOf(s, now, nil)))
	}

	for _, row := range rep.Rows {
		if row.Slug == "openai" {
			t.Errorf("a provider with no status is on the report")
		}
	}
}
