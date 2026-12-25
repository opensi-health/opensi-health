package web

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I39: a month is uptime only if model calls ran on most of its days. A
// report stored before calls and endpoint checks were told apart called a
// row "Our calls" whenever the service had models in the catalog; its
// figure was of the checks that the API server answers. Where the history
// still holds the month and shows no call on most of the row's days, the
// month's page and the report call it what it was.
func TestI39AStoredMonthWithoutCallsIsNotUptime(t *testing.T) {
	t.Parallel()

	w, _ := keyedSite(t, 0, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test"}, 12)
	s := w.Engine.Snapshot().Public()

	stored := &Report{
		Month: "2026-09", Generated: time.Date(2026, 10, 1, 0, 10, 0, 0, time.UTC), Complete: true,
		Rows: []ReportRow{{Slug: "anthropic", Name: "Anthropic", Category: "llm", Uptime: 1, Days: 8, Source: "Our calls"}},
	}
	w.Reports.Put(stored)

	row := w.Reports.Get(s, "2026-09", w.Now()).Rows[0]
	if row.HasUptime() || row.SourceTag().Letter == "M" {
		t.Errorf("a month with no model call keeps its uptime figure or its M tag: %+v", row)
	}

	if stored.Rows[0].Source != "Our calls" {
		t.Error("the stored report itself was changed")
	}

	up := squeeze(untied(page(t, w, "/uptime/anthropic/2026-09")))
	mustHave(t, "/uptime/anthropic/2026-09", up, "Anthropic API endpoint checks, September 2026", reachNote)
	mustLack(t, "/uptime/anthropic/2026-09", up, "Anthropic uptime", "Monthly uptime report")
}

// I39: a stored month in which model calls ran keeps its word.
func TestI39AStoredMonthOfCallsIsKept(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{real: true})
	s := w.Engine.Snapshot().Public()

	v := s.Service("anthropic")
	if v == nil || !v.Days[len(v.Days)-1].Calls {
		t.Fatal("the fixture ran no model call for Anthropic today: the test proves nothing")
	}

	w.Reports.Put(&Report{
		Month: now.Format("2006-01"), Generated: now, Complete: true,
		Rows: []ReportRow{{Slug: "anthropic", Name: "Anthropic", Category: "llm", Uptime: 1, Days: 1, Source: "Our calls"}},
	})

	if row := w.Reports.Get(s, now.Format("2006-01"), now).Rows[0]; !row.HasUptime() || row.Source != "Our calls" {
		t.Errorf("a month of model calls lost its word: %+v", row)
	}
}

// I40: the strip beside a figure starts where the figure does, so the bars
// and the "· N days" of the figure count the same days. A day before that
// with only an incident of the provider's page is in the incident list.
func TestI40TheStripAndTheFigureCountTheSameDays(t *testing.T) {
	t.Parallel()

	today := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	days := make([]engine.Day, engine.DaySlots)

	for i := range days {
		days[i] = engine.Day{Date: today.AddDate(0, 0, i-len(days)+1), Status: status.NoData}
	}

	first := len(days) - 67
	days[first-2].Status = status.Major // two days of incidents before our first figure
	days[first-1].Status = status.Degraded

	for i := first; i < len(days); i++ {
		days[i].Status, days[i].Measured, days[i].Uptime = status.Operational, true, 1
	}

	v := &engine.Service{Trend: engine.Trend{Days: days, Reach: true}}

	h := historyOf(&engine.Snapshot{}, v, today.Add(12*time.Hour))
	if h == nil {
		t.Fatal("no history card")
	}

	if len(h.Days) != FigureDays(days) || FigureDays(days) != 67 {
		t.Errorf("the strip shows %d days and the figure says %d, want 67 and 67", len(h.Days), FigureDays(days))
	}

	// The strip is coloured by each day's status, so it is titled as that;
	// the figure beside it says what was checked.
	if h.What != "Status by day" {
		t.Errorf("the strip of endpoint checks is called %q", h.What)
	}

	// The side-by-side page calls a figure what it is, and its strip starts
	// where the figure does.
	raw, err := fs.ReadFile(opensi.WebFS, "web/templates/compare.html")
	if err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"<dt>Uptime ·", "knownDays $v.Days"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("compare.html still has %q", bad)
		}
	}

	// A model's page counts its strip from its first figure too: on
	// opensi.health Claude Haiku 5.5 said "Uptime · 67 days" over a strip of
	// "69 days of uptime" that began with two days of official incidents.
	model, err := fs.ReadFile(opensi.WebFS, "web/templates/model.html")
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(model), "{{with knownDays $m.Days}}") || !strings.Contains(string(model), "figureStrip $m.Days") {
		t.Errorf("model.html's strip does not start where its figure does")
	}
}
