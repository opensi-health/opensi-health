package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

func TestMS(t *testing.T) {
	t.Parallel()

	for d, want := range map[time.Duration]string{
		0: "—", -time.Second: "—", time.Millisecond: "1 ms", 410 * time.Millisecond: "410 ms",
		9999 * time.Millisecond: "9999 ms", 10 * time.Second: "10 s", 12500 * time.Millisecond: "12 s", 500 * time.Microsecond: "0 ms",
	} {
		if got := MS(d); got != want {
			t.Errorf("MS(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestAgo(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)

	if got := Ago(time.Time{}, now); got != "never" {
		t.Errorf("Ago(zero) = %q", got)
	}

	for d, want := range map[time.Duration]string{
		-time.Minute: "just now", // a clock a little ahead of ours
		0:            "just now", 1999 * time.Millisecond: "just now", 2 * time.Second: "2 seconds ago",
		89 * time.Second: "89 seconds ago", 90 * time.Second: "2 min ago", 23 * time.Minute: "23 min ago",
		89 * time.Minute: "89 min ago", 90 * time.Minute: "2 hours ago", 35 * time.Hour: "35 hours ago",
		36 * time.Hour: "2 days ago", 90 * 24 * time.Hour: "90 days ago",
	} {
		if got := Ago(now.Add(-d), now); got != want {
			t.Errorf("Ago(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestEvery(t *testing.T) {
	t.Parallel()

	for d, want := range map[time.Duration]string{
		30 * time.Second: "every 30 s", time.Minute: "every 60 s", 119 * time.Second: "every 119 s",
		2 * time.Minute: "every 2 min", 15 * time.Minute: "every 15 min",
	} {
		if got := Every(d); got != want {
			t.Errorf("Every(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestNiceCeil(t *testing.T) {
	t.Parallel()

	for v, want := range map[float64]float64{
		0: 100, -5: 100, 1: 1, 1.5: 2, 3: 4, 4.5: 5, 7: 8, 9: 10, 10: 10, 410: 500, 801: 1000, 1000: 1000, 12000: 20000, 0.3: 0.4,
	} {
		if got := niceCeil(v); got != want {
			t.Errorf("niceCeil(%v) = %v, want %v", v, got, want)
		}

		if v > 0 && niceCeil(v) < v {
			t.Errorf("niceCeil(%v) is below its input", v)
		}
	}
}

func TestPlural(t *testing.T) {
	t.Parallel()

	if plural(1, "report", "reports") != "report" || plural(0, "report", "reports") != "reports" || plural(2, "report", "reports") != "reports" {
		t.Error("plural")
	}
}

// Structured data sits inside a script element: nothing in it may be able to
// close that element.
func TestJSONLDCannotCloseItsScriptElement(t *testing.T) {
	t.Parallel()

	got := string(JSONLD(map[string]any{"name": `</script><script>alert(1)</script>`, "amp": "a&b"}))

	if !strings.HasPrefix(got, `<script type="application/ld+json">`) || !strings.HasSuffix(got, `</script>`) {
		t.Fatalf("JSONLD = %s", got)
	}

	inner := strings.TrimSuffix(strings.TrimPrefix(got, `<script type="application/ld+json">`), `</script>`)
	if strings.Contains(inner, "<") || strings.Contains(inner, ">") || strings.Contains(inner, "&") {
		t.Fatalf("the payload carries markup: %s", inner)
	}

	var back map[string]string
	if err := json.Unmarshal([]byte(inner), &back); err != nil || back["name"] != `</script><script>alert(1)</script>` || back["amp"] != "a&b" {
		t.Fatalf("the payload does not read back: %v %v", back, err)
	}

	// A value JSON cannot hold gives nothing, not a broken tag.
	if got := JSONLD(map[string]any{"f": func() {}}); got != "" {
		t.Errorf("JSONLD of an unmarshalable value = %q", got)
	}

	// It is data, so the page's script policy does not see it as a script.
	if n := len(inlineScripts([]byte(got))); n != 0 {
		t.Errorf("JSON-LD counted as %d executable scripts", n)
	}
}

func TestIncidentLines(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	now := start.Add(3 * time.Hour)

	tests := []struct {
		name     string
		inc      incident.Incident
		lead     int
		leadNote string
		meta     string
	}{
		{"open, the vendor silent", incident.Incident{StartedAt: start},
			0, "Not on official page", "ongoing · 3 h so far"},
		{"resolved, seen 12 minutes before the vendor", incident.Incident{StartedAt: start, ResolvedAt: start.Add(90 * time.Minute), OfficialStartedAt: start.Add(12 * time.Minute)},
			12, "12 min before official", "resolved in 1 h 30 min"},
		{"the vendor was first", incident.Incident{StartedAt: start, ResolvedAt: start.Add(20 * time.Minute), OfficialStartedAt: start.Add(-5 * time.Minute)},
			0, "Official page was first", "resolved in 20 min"},
		{"the vendor at the same instant", incident.Incident{StartedAt: start, ResolvedAt: start.Add(20 * time.Second), OfficialStartedAt: start},
			0, "Official page was first", "resolved in under a minute"},
		// A lead under half a minute rounds to nothing and is not claimed.
		{"a lead of 20 seconds", incident.Incident{StartedAt: start, ResolvedAt: start.Add(time.Hour), OfficialStartedAt: start.Add(20 * time.Second)},
			0, "Same minute as official page", "resolved in 1 h"},
		// Opened from the provider's page: there is no "first" to claim, and
		// with no window of impact its duration is as posted (I36).
		{"learned from the official page", incident.Incident{StartedAt: start, ResolvedAt: start.Add(time.Hour), OfficialStartedAt: start, Detail: incident.Detail{Source: incident.SourceOfficial, VendorStarted: start}},
			0, "From the official page", "resolved in 1 h (as posted)"},
		{"with no start of the provider's", incident.Incident{StartedAt: start, ResolvedAt: start.Add(time.Hour), OfficialStartedAt: start, Detail: incident.Detail{Source: incident.SourceOfficial}},
			0, "From the official page", "resolved in 1 h (from our first reading)"},
		{"sample data, one region", incident.Incident{StartedAt: start, Detail: incident.Detail{Sample: true, Regions: []string{"bom"}}},
			0, "Not on official page", "Sample · 1 region · ongoing · 3 h so far"},
		{"three regions", incident.Incident{StartedAt: start, ResolvedAt: start.Add(26 * time.Hour), Detail: incident.Detail{Regions: []string{"bom", "fra", "iad"}}},
			0, "Not on official page", "3 regions · resolved in 1 d 2 h"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := LeadMinutes(&tc.inc); got != tc.lead {
				t.Errorf("LeadMinutes = %d, want %d", got, tc.lead)
			}

			if got := LeadNote(&tc.inc); got != tc.leadNote {
				t.Errorf("LeadNote = %q, want %q", got, tc.leadNote)
			}

			if got := IncidentMeta(&tc.inc, now); got != tc.meta {
				t.Errorf("IncidentMeta = %q, want %q", got, tc.meta)
			}
		})
	}
}

func TestSourceNote(t *testing.T) {
	t.Parallel()

	for want, v := range map[string]engine.Service{
		"Measured by our own calls":     {Source: engine.SourceMeasured},
		"Measured through OpenRouter":   {Source: engine.SourceMeasured, MeasuredVia: "OpenRouter"},
		"From the official status page": {Source: engine.SourceOfficial, MeasuredVia: "ignored"},
		EndpointOnlyNote:                {Source: engine.SourceMeasured, EndpointOnly: true, MeasuredVia: "ignored"},
		"":                              {Source: engine.SourceNone},
	} {
		if got := SourceNote(&v); got != want {
			t.Errorf("SourceNote(%s, via %q) = %q, want %q", v.Source, v.MeasuredVia, got, want)
		}
	}
}

func TestReportLabel(t *testing.T) {
	t.Parallel()

	for month, want := range map[string]string{"2026-09": "September 2026", "2026-12": "December 2026", "soon": "soon", "": ""} {
		if got := (&Report{Month: month}).Label(); got != want {
			t.Errorf("Label(%q) = %q, want %q", month, got, want)
		}
	}
}

func TestBuildReportFromTheSnapshot(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	rep := Build(s, "2026-10", now)
	if rep == nil || rep.Month != "2026-10" || rep.Complete || !rep.Sample || !rep.Generated.Equal(now) {
		t.Fatalf("this month's report = %+v", rep)
	}

	// A row for every service with a status. An uptime figure only where a
	// day of data of ours stands behind it.
	watched, withData := 0, map[string]bool{}

	for _, v := range s.Services {
		if !present(v) || v.Status == status.NoData {
			continue
		}

		watched++

		for _, d := range v.Days {
			if d.Date.Month() == time.October && d.Date.Year() == 2026 && d.Status.Slug() != "no-data" {
				withData[v.Def.Slug] = true

				break
			}
		}
	}

	if len(rep.Rows) != watched || rep.Measured() != len(withData) || len(withData) == 0 || len(withData) == watched {
		t.Fatalf("%d rows, %d of them measured, for %d services with a status and %d with data this month",
			len(rep.Rows), rep.Measured(), watched, len(withData))
	}

	total := 0

	for i, row := range rep.Rows {
		// What had trouble is on top: no row below a clean one has an
		// incident or an uptime under 100%.
		clean := func(r ReportRow) bool { return r.Incidents == 0 && (r.Days == 0 || r.Uptime >= 0.99995) }
		if i > 0 && clean(rep.Rows[i-1]) && !clean(row) {
			t.Errorf("row %d (%s, %v, %d incidents) is below a clean one", i, row.Slug, row.Uptime, row.Incidents)
		}

		// Then what we measure, then the rest.
		if i > 0 && clean(row) && rep.Rows[i-1].Days == 0 && clean(rep.Rows[i-1]) && row.Days > 0 {
			t.Errorf("row %d (%s) is measured by us and sits below a quiet row with no figure", i, row.Slug)
		}

		if withData[row.Slug] != (row.Days >= 1) || row.Uptime < 0 || row.Uptime > 1 || (row.Days == 0 && row.Uptime != 0) {
			t.Errorf("%s: uptime %v over %d days; data of ours this month: %v", row.Slug, row.Uptime, row.Days, withData[row.Slug])
		}

		// A month with no incident and no failed check has no worst day to
		// name, and a worst day always says why.
		if row.Incidents == 0 && row.Uptime >= 1 && row.WorstDay != "" {
			t.Errorf("%s: worst day %q with uptime %v and no incident", row.Slug, row.WorstDay, row.Uptime)
		}

		if (row.WorstDay == "") != (row.WorstWhat == "") || (row.Incidents > 0 && !strings.HasSuffix(row.WorstWhat, " in incident")) {
			t.Errorf("%s: worst day %q · %q with %d incidents", row.Slug, row.WorstDay, row.WorstWhat, row.Incidents)
		}

		total += row.Incidents
	}

	// The forced episode is in it, counted once, under its service.
	inMonth := 0
	for _, inc := range s.Incidents {
		if inc.StartedAt.Format("2006-01") == "2026-10" {
			inMonth++
		}
	}

	if rep.Incidents != inMonth || total != inMonth || inMonth == 0 {
		t.Errorf("the report counts %d incidents (%d across its rows); the snapshot has %d this month", rep.Incidents, total, inMonth)
	}

	// The month over: the same figures, marked complete.
	later := Build(s, "2026-10", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if later == nil || !later.Complete {
		t.Errorf("a finished month is not marked complete")
	}

	for _, month := range []string{"2026-09", "2026-11", "nope", ""} {
		if Build(s, month, now) != nil {
			t.Errorf("Build(%q) gave a report with no data behind it", month)
		}
	}
}

func TestReportsAreArchivedOnceAndReadBackAtBoot(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()
	ctx := context.Background()

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	book := NewReports()

	// In October there is nothing to archive: September has no data.
	if err := book.Archive(ctx, db, s, time.Date(2026, 10, 20, 0, 10, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	// On 1 November, October is over and is stored.
	nov := time.Date(2026, 11, 1, 0, 10, 0, 0, time.UTC)

	var stored string

	mock.ExpectExec("INSERT IGNORE INTO reports").
		WithArgs("2026-10", store.T(nov), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	// Capture what would be written, to feed Load below.
	want := Build(s, "2026-10", nov)
	b, _ := json.Marshal(want)
	stored = string(b)

	if err := book.Archive(ctx, db, s, nov); err != nil {
		t.Fatal(err)
	}

	// The next night it is already there: no second statement.
	if err := book.Archive(ctx, db, s, nov.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	got := book.Get(s, "2026-10", nov)
	if got == nil || !got.Complete || len(got.Rows) != len(want.Rows) || got.Incidents != want.Incidents {
		t.Fatalf("the archived report = %+v", got)
	}

	// A failed write is reported and nothing is remembered, so the next night
	// tries again.
	fresh := NewReports()

	mock.ExpectExec("INSERT IGNORE INTO reports").WillReturnError(errors.New("mysql is away"))

	if err := fresh.Archive(ctx, db, s, nov); err == nil {
		t.Fatal("a failed write was not reported")
	}

	mock.ExpectExec("INSERT IGNORE INTO reports").WillReturnResult(sqlmock.NewResult(1, 1))

	if err := fresh.Archive(ctx, db, s, nov); err != nil {
		t.Fatalf("the retry: %v", err)
	}

	// Boot: stored reports come back; a row that is not a report, or sits
	// under the wrong month, is skipped.
	mock.ExpectQuery("SELECT month, body FROM reports").WillReturnRows(sqlmock.NewRows([]string{"month", "body"}).
		AddRow("2026-10", stored).AddRow("2026-08", "{not json").AddRow("2026-07", stored))

	booted := NewReports()
	if err := booted.Load(ctx, db); err != nil {
		t.Fatal(err)
	}

	empty := engine.New(engine.Options{Config: w.Config, Region: "bom"})
	empty.Build(nov)

	// The engine no longer has October; the stored report still answers.
	old := booted.Get(empty.Snapshot().Public(), "2026-10", nov.AddDate(1, 0, 0))
	if old == nil || old.Month != "2026-10" || len(old.Rows) != len(want.Rows) {
		t.Fatalf("a stored report was not loaded: %+v", old)
	}

	if months := booted.Months(empty.Snapshot().Public(), nov.AddDate(1, 0, 0)); len(months) != 1 || months[0] != "2026-10" {
		t.Errorf("months = %v, want only the stored October", months)
	}

	mock.ExpectQuery("SELECT month, body FROM reports").WillReturnError(errors.New("mysql is away"))

	if err := NewReports().Load(ctx, db); err == nil {
		t.Error("a failed read at boot was not reported")
	}

	mock.ExpectQuery("SELECT month, body FROM reports").WillReturnRows(sqlmock.NewRows([]string{"month"}).AddRow("2026-10"))

	if err := NewReports().Load(ctx, db); err == nil {
		t.Error("a row of the wrong shape was not reported")
	}
}

func TestMonthsAreNewestFirst(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	book := NewReports()
	book.Put(&Report{Month: "2026-03", Rows: []ReportRow{{Slug: "openai"}}})
	book.Put(&Report{Month: "2025-12", Rows: []ReportRow{{Slug: "openai"}}})

	got := book.Months(s, now)
	if strings.Join(got, " ") != "2026-10 2026-03 2025-12" {
		t.Fatalf("months = %v", got)
	}
}

// The admin page with everything behind it: a scheduler that has dispatched,
// a writer, a database with spend rows, and a burst.
func TestAdminShowsTheRunningInstance(t *testing.T) {
	t.Parallel()

	w, now := site(t)

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	c := w.Config.Get().Catalog
	openai := c.Service("openai")

	guard := sched.NewGuard()
	adaptive := sched.NewAdaptive()
	adaptive.Trigger(openai.ID, w.Config.Get().Cost.Adaptive.Triggers[0], now.Add(-time.Minute), w.Config.Get().Cost.Adaptive)

	root, cancel := context.WithCancel(context.Background())
	cancel()

	w.Sched = sched.New(sched.Options{
		Config: w.Config, Guard: guard, Adaptive: adaptive, Region: "bom", Now: func() time.Time { return now },
		Sleep: func(context.Context, time.Duration) {}, Sink: func(probe.Result) {},
		Sim: simAll{},
	})
	started := w.Sched.Dispatch(root)
	w.Sched.Wait()

	w.Writer = &store.Writer{}
	w.Writer.Add(probe.Result{MonitorID: openai.Monitors[1].ID, At: now, Region: "bom", Class: probe.OK})
	w.Store = store.New(db)
	w.Simulated = true
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }
	w.Admin = func(*gofr.Context) (int, float64, map[string]int, error) {
		return 42, 1234, map[string]int{"pro": 7, "team": 2}, nil
	}

	mock.ExpectQuery("FROM spend_daily").WillReturnRows(sqlmock.NewRows([]string{"day", "service_id", "kind", "calls", "usd"}).
		AddRow("2026-10-04", openai.ID, "llm.openai", 120, 0.42).
		AddRow("2026-10-04", uint32(999), "llm.gemini", 10, 0.08).
		AddRow("2026-10-03", openai.ID, "llm.openai", 300, 1.5))

	pages := map[string][]string{
		"/admin": {
			"On time", ">42<", "$1234", "7 on Pro", "2 on Team", "waiting to be saved</dt><dd>1<",
			"Checks in the last minute", ">" + itoa(started) + "<",
			// The burst started above is listed under its service.
			"Checked more often for now", "<p>OpenAI had a problem",
		},
		"/admin/spend": {
			"Today", "3 Oct", "OpenAI", "#999", // a service that left the catalog keeps its spend row
			// Seven columns, a day with nothing spent among them.
			"By day", "<small>Today</small>", "<small>28 Sep</small>", `<i style="height:0%">`,
		},
		"/admin/config": {"The new config counts from the next minute.", "Checks without a key are made up"},
	}

	for _, url := range []string{"/admin", "/admin/spend", "/admin/config"} {
		page := do(t, w.admin, in{url: url, query: map[string]string{"reloaded": "ok"}})
		if page.code != 200 {
			t.Fatalf("%s: %d %.300s", url, page.code, page.body)
		}

		for _, want := range pages[url] {
			if !strings.Contains(page.body, want) {
				t.Errorf("%s does not show %q", url, want)
			}
		}

		if s := leaks(page.body); s != "" {
			t.Errorf("%s shows %q", url, s)
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("only /admin/spend reads MySQL: %v", err)
	}

	// The spend table being unreadable costs that table, not the page.
	mock.ExpectQuery("FROM spend_daily").WillReturnError(errors.New("mysql is away"))

	page := do(t, w.admin, in{url: "/admin/spend"})
	if page.code != 200 || !strings.Contains(page.body, "Nothing spent") || leaks(page.body) != "" {
		t.Errorf("admin with the database away: %d", page.code)
	}
}

type simAll struct{}

func (simAll) Covers(*catalog.Monitor) bool { return true }
func (simAll) Regions() []string            { return nil }
func (simAll) Probe(m *catalog.Monitor, at time.Time, region string) probe.Result {
	return probe.Result{MonitorID: m.ID, At: at, Region: region, Class: probe.OK}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)

	return string(b)
}

// A signed-out visitor sent to sign in from an admin page is brought back
// to that page.
func TestAdminSignInComesBack(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{} }

	for _, path := range []string{"/admin", "/admin/spend", "/admin/config"} {
		page := do(t, w.admin, in{url: path})
		if want := "/signin?next=" + url.QueryEscape(path); page.location != want {
			t.Errorf("%s signed out: sent to %q, want %q", path, page.location, want)
		}
	}
}
