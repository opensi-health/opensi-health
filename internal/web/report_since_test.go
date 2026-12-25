package web

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
)

func oct(day, hour int) time.Time { return time.Date(2026, 10, day, hour, 0, 0, 0, time.UTC) }

func reportRowOf(t *testing.T, rep *Report, slug string) *ReportRow {
	t.Helper()

	for i := range rep.Rows {
		if rep.Rows[i].Slug == slug {
			return &rep.Rows[i]
		}
	}

	return nil
}

// A report's row speaks from the service's own first reading: it says when
// that was, counts no time for an incident that was already open then, and
// notes a long-running regional event without counting it.
func TestI49AReportRowSpeaksFromTheFirstReading(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{unmeasured: []string{"openai"}})
	s := w.Engine.Snapshot().Public()

	aws, groq := s.Service("aws"), s.Service("groq")
	aws.Since, groq.Since = oct(3, 9), oct(1, 0)

	s.Incidents = []*incident.Incident{
		// Sets the report's own first day.
		{ID: 1, ServiceID: groq.Def.ID, StartedAt: oct(1, 1), ResolvedAt: oct(1, 2)},
		{ID: 2, ServiceID: aws.Def.ID, StartedAt: oct(3, 9), Detail: incident.Detail{
			Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		}},
	}
	s.LongRunning = []*incident.Incident{longEventIn("Bahrain and UAE", longTitle)}
	s.LongRunning[0].ServiceID, s.LongRunning[0].StartedAt = aws.Def.ID, oct(3, 9)

	rep := Build(s, "2026-10", now)
	a, g := reportRowOf(t, rep, "aws"), reportRowOf(t, rep, "groq")

	if a.Since != "2026-10-03" || g.Since != "" {
		t.Errorf("since: aws %q groq %q", a.Since, g.Since)
	}

	if a.Incidents != 1 || a.AlreadyOpen != 1 || a.Downtime != 0 || a.OpenSince != "Open since 1 Mar 2026" || a.WorstDay != "" {
		t.Errorf("aws row %+v", a)
	}

	if a.LongRunning != "Long-running regional event since 1 Mar 2026" {
		t.Errorf("long note %q", a.LongRunning)
	}

	if rep.Incidents != 2 {
		t.Errorf("%d incidents, want the two", rep.Incidents)
	}

	// Rows with incidents come first.
	seenQuiet := false

	for _, r := range rep.Rows {
		if r.Incidents == 0 {
			seenQuiet = true
		} else if seenQuiet {
			t.Errorf("%s has incidents and is below a row with none", r.Slug)
		}
	}

	w.Reports.Put(rep)
	body := page(t, w, "/reports/2026-10")
	_, rows := reportRows(t, body)
	text := squeeze(rows["aws"])
	mustHave(t, "the aws row", text, "Watched from 3 Oct", "Open since 1 Mar 2026", "Long-running regional event since 1 Mar 2026")

	if strings.Contains(text, "under a minute") || strings.Contains(text, "0 min") {
		t.Errorf("a time is given for what was already open: %s", text)
	}

	// With no start from the provider, the day we found it open.
	s.Incidents[1].Detail.VendorStarted = time.Time{}
	if got := reportRowOf(t, Build(s, "2026-10", now), "aws").OpenSince; got != "Already open on 3 Oct" {
		t.Errorf("open since %q", got)
	}

	// Resolved within the month: no longer "since".
	s.Incidents[1].ResolvedAt, s.LongRunning[0].ResolvedAt = oct(4, 9), oct(4, 9)

	if got := reportRowOf(t, Build(s, "2026-10", now), "aws"); got.OpenSince != "Already open on 3 Oct, resolved on 4 Oct" ||
		got.LongRunning != "Long-running regional event from 1 Mar 2026 to 4 Oct 2026" {
		t.Errorf("resolved: %q, %q", got.OpenSince, got.LongRunning)
	}

	s.Incidents[1].Detail.VendorStarted = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	if got := reportRowOf(t, Build(s, "2026-10", now), "aws").OpenSince; got != "Open from 1 Mar 2026 to 4 Oct 2026" {
		t.Errorf("resolved, with a start: %q", got)
	}

	// First read after the month ended: no row.
	aws.Since = time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
	if sep := Build(s, "2026-09", now); sep != nil && reportRowOf(t, sep, "aws") != nil {
		t.Error("September has a row for a service first read in October")
	}
}

// The month page of a service says what the report's row says.
func TestI49TheMonthPageSaysTheSame(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	w.Reports.Put(&Report{
		Month: "2026-07", Generated: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), Complete: true, Incidents: 1, From: "2026-07-01",
		Rows: []ReportRow{{
			Slug: "groq", Name: "Groq", Category: "llm-api", Uptime: 0.999, Days: 20, Incidents: 1, AlreadyOpen: 1,
			OpenSince: "Open since 1 Mar 2026", Since: "2026-07-12", LongRunning: "Long-running regional event since 1 Mar 2026", Source: "Our calls",
		}},
	})

	text := squeeze(page(t, w, "/uptime/groq/2026-07"))
	mustHave(t, "/uptime/groq/2026-07", text, "Watched from 12 Jul", "Open since 1 Mar 2026", "Long-running regional event since 1 Mar 2026")

	if strings.Contains(text, "affected") {
		t.Error("a time affected is given for what was already open")
	}
}

var foldSummary = regexp.MustCompile(`(?s)<details id="quiet-providers"[^>]*>\s*<summary[^>]*>(.*?)</summary>(.*?)</details>`)

// On a phone the rows with incidents are shown in full and the rest are
// folded, each said once; a wider screen keeps the one table.
func TestI49OnAPhoneTheQuietRowsAreFolded(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	month := now.Format("2006-01")

	check := func(rep *Report) {
		t.Helper()

		w.Reports.Put(rep)
		w.mu.Lock()
		w.cache = map[string]cached{}
		w.mu.Unlock()

		body := page(t, w, "/reports/"+month)
		_, rows := reportRows(t, body)

		m := foldSummary.FindStringSubmatch(body)
		if m == nil {
			t.Fatal("no fold")
		}

		quiet := 0

		for _, r := range rep.Rows {
			folded := strings.Contains(rows[r.Slug], `<tr class="quiet-row">`)
			if folded != (r.Incidents == 0) || folded != strings.Contains(m[2], `href="/status/`+r.Slug+`"`) {
				t.Errorf("%s with %d incidents: folded %v", r.Slug, r.Incidents, folded)
			}

			if r.Incidents == 0 {
				quiet++
			}
		}

		if got, want := strings.TrimSpace(strings.Trim(squeeze(m[1]), "+− ")), "Show "+Count(quiet, "service", "services")+" with no incidents"; got != want {
			t.Errorf("summary %q, want %q", got, want)
		}

		if none := strings.Contains(body, "No service had an incident this month."); none != (quiet == len(rep.Rows)) {
			t.Errorf("the no-incident line is shown: %v", none)
		}
	}

	rep := Build(s, month, now)
	check(rep)

	s.Incidents = nil
	check(Build(s, month, now))
}
