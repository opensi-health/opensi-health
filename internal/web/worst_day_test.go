package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// worstRow builds the December report of one service and returns its row.
func worstRow(t *testing.T, v *engine.Service, incs []*incident.Incident, month string, now time.Time) ReportRow {
	t.Helper()

	rep := Build(&engine.Snapshot{Services: []*engine.Service{v}, Incidents: incs}, month, now)
	if rep == nil || len(rep.Rows) != 1 {
		t.Fatalf("report = %+v", rep)
	}

	return rep.Rows[0]
}

// The worst day of a month is a day something went wrong: the day with the
// most time in incident for a service that had one, else the day with the
// most failed checks of ours. A day with the lowest rate and no failure is
// no worst day, and a quiet month has none.
func TestI37TheWorstDayIsTheDayWithTheMostTrouble(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.UTC) }
	day := func(d int) time.Time { return at(d, 0, 0) }
	inc := func(id uint64, from, to time.Time) *incident.Incident {
		return &incident.Incident{ID: id, ServiceID: 1, Severity: status.Partial, StartedAt: from, ResolvedAt: to}
	}

	official := func() *engine.Service {
		v := svc("openai", "OpenAI", "API", catalog.CatLLM, status.Operational)
		v.Def.ID, v.HasO = 1, true

		return v
	}

	// Two hours on 10 Dec and one on 11 Dec, then 1 h 54 min more on
	// 11 Dec: 11 Dec has the most time in incident, 2 h 54 min.
	row := worstRow(t, official(), []*incident.Incident{
		inc(1, at(10, 22, 0), at(11, 1, 0)),
		inc(2, at(11, 3, 0), at(11, 4, 54)),
	}, "2026-12", now)
	if row.WorstDay != "11 Dec" || row.WorstWhat != "2 h 54 min in incident" {
		t.Errorf("worst day %q · %q, want 11 Dec · 2 h 54 min in incident", row.WorstDay, row.WorstWhat)
	}

	// A tie goes to the most recent day.
	row = worstRow(t, official(), []*incident.Incident{
		inc(1, at(3, 5, 0), at(3, 5, 30)),
		inc(2, at(7, 5, 0), at(7, 5, 30)),
	}, "2026-12", now)
	if row.WorstDay != "7 Dec" || row.WorstWhat != "30 min in incident" {
		t.Errorf("tie: worst day %q · %q, want 7 Dec · 30 min in incident", row.WorstDay, row.WorstWhat)
	}

	// An open incident counts until now, and the part of an incident that
	// falls in the next month is not this month's.
	row = worstRow(t, official(), []*incident.Incident{
		{ID: 1, ServiceID: 1, Severity: status.Major, StartedAt: at(13, 9, 0)},
	}, "2026-12", now)
	if row.WorstDay != "13 Dec" || row.WorstWhat != "3 h in incident" {
		t.Errorf("open incident: worst day %q · %q, want 13 Dec · 3 h in incident", row.WorstDay, row.WorstWhat)
	}

	nov := time.Date(2026, 11, 30, 23, 50, 0, 0, time.UTC)
	row = worstRow(t, official(), []*incident.Incident{inc(1, nov, nov.Add(5*time.Hour))}, "2026-11", now)
	if row.WorstDay != "30 Nov" || row.WorstWhat != "10 min in incident" {
		t.Errorf("month end: worst day %q · %q, want 30 Nov · 10 min in incident", row.WorstDay, row.WorstWhat)
	}

	// A service with no incident and no checks of ours has no worst day.
	quiet := official()
	quiet.Days = []engine.Day{{Date: day(1), Status: status.Operational}}

	if row = worstRow(t, quiet, nil, "2026-12", now); row.WorstDay != "" || row.WorstWhat != "" {
		t.Errorf("quiet official row: worst day %q · %q, want none", row.WorstDay, row.WorstWhat)
	}

	// A service we measure, with no incident: the day with the most failed
	// checks, not the day with the lowest rate.
	measured := func(days ...engine.Day) *engine.Service {
		v := svc("groq", "Groq", "API", catalog.CatLLM, status.Operational)
		v.Def.ID, v.HasM, v.Measured = 1, true, status.Operational
		v.Models = []*engine.Model{{Slug: "m"}}
		for i := range days {
			days[i].Status = status.Operational
		}

		v.Days = days

		return v
	}

	row = worstRow(t, measured(
		engine.Day{Date: day(4), Measured: true, Uptime: 0.9, Failed: 2},  // 2 of 20
		engine.Day{Date: day(8), Measured: true, Uptime: 0.5, Failed: 1},  // 1 of 2: the lowest rate
		engine.Day{Date: day(9), Measured: true, Uptime: 0.99, Failed: 2}, // ties 4 Dec, more recent
	), nil, "2026-12", now)
	if row.Source != "Our calls" || row.WorstDay != "9 Dec" || row.WorstWhat != "2 failed checks" {
		t.Errorf("measured: %s, worst day %q · %q, want Our calls, 9 Dec · 2 failed checks", row.Source, row.WorstDay, row.WorstWhat)
	}

	row = worstRow(t, measured(engine.Day{Date: day(8), Measured: true, Uptime: 0.5, Failed: 1}), nil, "2026-12", now)
	if row.WorstDay != "8 Dec" || row.WorstWhat != "1 failed check" {
		t.Errorf("one failure: worst day %q · %q, want 8 Dec · 1 failed check", row.WorstDay, row.WorstWhat)
	}

	// Every check passed: no worst day, however the days compare.
	row = worstRow(t, measured(engine.Day{Date: day(8), Measured: true, Uptime: 1}, engine.Day{Date: day(9), Measured: true, Uptime: 1}), nil, "2026-12", now)
	if row.WorstDay != "" || row.WorstWhat != "" {
		t.Errorf("clean month: worst day %q · %q, want none", row.WorstDay, row.WorstWhat)
	}

	// A measured service with an incident is judged by its incident.
	v := measured(engine.Day{Date: day(4), Measured: true, Uptime: 0.5, Failed: 9})
	row = worstRow(t, v, []*incident.Incident{inc(1, at(6, 1, 0), at(6, 1, 20))}, "2026-12", now)
	if row.WorstDay != "6 Dec" || row.WorstWhat != "20 min in incident" {
		t.Errorf("measured with an incident: worst day %q · %q, want 6 Dec · 20 min in incident", row.WorstDay, row.WorstWhat)
	}
}

// The report's cell says the day and why; a row with none says a dash and,
// to a screen reader, that the month had no incident. The note under the
// table says how the day is chosen. A report stored before the rule keeps its
// day and is explained by the rule it was made with.
func TestI37TheReportSaysWhyADayIsTheWorst(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	w.Reports.Put(&Report{
		Month: "2026-07", Generated: time.Date(2026, 8, 1, 0, 10, 0, 0, time.UTC), Complete: true, Incidents: 1, WorstByTrouble: true,
		Rows: []ReportRow{
			{Slug: "groq", Name: "Groq", Category: "llm", Uptime: 0.9991, Days: 31, Incidents: 1, Downtime: 174 * time.Minute, WorstDay: "11 Jul", WorstWhat: "2 h 54 min in incident", Source: "Our calls"},
			{Slug: "anthropic", Name: "Anthropic", Category: "llm", Uptime: 1, Days: 31, Source: "Our calls"},
		},
	})
	w.Reports.Put(&Report{
		Month: "2026-06", Generated: time.Date(2026, 7, 1, 0, 10, 0, 0, time.UTC), Complete: true, Incidents: 1,
		Rows: []ReportRow{{Slug: "groq", Name: "Groq", Category: "llm", Uptime: 0.9991, Days: 30, Incidents: 1, Downtime: 12 * time.Minute, WorstDay: "9 Jun", Source: "Our calls"}},
	})

	body := page(t, w, "/reports/2026-07")
	_, rows := reportRows(t, body)

	if text := strings.Join(strings.Fields(visible(rows["groq"])), " "); !strings.Contains(text, "Worst day 11 Jul 2 h 54 min in incident") {
		t.Errorf("the groq row reads %q, want its worst day and why", text)
	}

	if r := rows["anthropic"]; !strings.Contains(r, `<span class="sr">No incidents this month</span>`) || !strings.Contains(r, "—") {
		t.Errorf("a quiet row's worst day is not a dash that says no incidents: %s", r)
	}

	text := strings.Join(strings.Fields(visible(body)), " ")
	if want := "Worst day is the day with the most time in incident, or the most failed checks for services we measure."; !strings.Contains(text, want) {
		t.Errorf("the report does not say %q", want)
	}

	// The stored June report named the day with the lowest uptime: it says so.
	body = page(t, w, "/reports/2026-06")
	_, rows = reportRows(t, body)

	if text := strings.Join(strings.Fields(visible(rows["groq"])), " "); !strings.Contains(text, "9 Jun") {
		t.Errorf("the stored groq row reads %q, want 9 Jun", text)
	}

	text = strings.Join(strings.Fields(visible(body)), " ")
	if strings.Contains(text, "most time in incident") || !strings.Contains(text, "Worst day is the day with the lowest uptime of ours.") {
		t.Errorf("the stored June report does not explain its worst day by the rule it was made with: %q", text)
	}
}
