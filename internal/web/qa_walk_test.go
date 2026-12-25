package web

import (
	"strings"
	"testing"
)

// A model row measures real calls to the model, even on a provider whose
// own figure is only that its API endpoint answers: the row and the model
// page say Uptime, and the day strip's text says what its heading says.
func TestModelFiguresAreNamedForTheModelCalls(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	// Prod has such a provider; the fixture marks one: its service figure
	// comes from endpoint checks, its model rows from model calls.
	w.Engine.Snapshot().Public().Service("openai").Reach = true

	found := false

	for _, v := range w.Engine.Snapshot().Public().Services {
		if !v.Reach || len(v.Models) == 0 {
			continue
		}

		found = true
		body := page(t, w, "/status/"+v.Def.Slug)
		models := meta(body, `(?s)(<h2>Models we call</h2>.*?</table>)`)

		if !strings.Contains(models, "Uptime · 24 h") || strings.Contains(models, reachTitle) {
			t.Errorf("%s: the model rows are not labelled Uptime: %q", v.Def.Slug, visible(models))
		}

		m := v.Models[0]
		mp := page(t, w, "/status/"+v.Def.Slug+"/"+m.Slug)

		if strings.Contains(mp, reachTitle+" · ") {
			t.Errorf("%s/%s: a model figure is labelled %q", v.Def.Slug, m.Slug, reachTitle)
		}

		if strip := meta(mp, `(?s)(<h2>Status by day · [^<]*</h2>.*?role="img" aria-label="[^"]*")`); !strings.Contains(strip, `aria-label="Status, day by day`) {
			t.Errorf("%s/%s: the day strip's heading and text disagree: %q", v.Def.Slug, m.Slug, strip)
		}
	}

	if !found {
		t.Fatal("the fixture has no provider measured by its endpoint that also has model calls")
	}
}

// The privacy subtitle is true: analytics services receive the address,
// so it says the address is kept out of our database, not that it is
// never stored anywhere.
func TestPrivacySubtitleIsTrue(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	body := page(t, w, "/privacy")

	if strings.Contains(body, "never stores (your IP address)") {
		t.Error("/privacy still says the site never stores the IP address")
	}

	if !strings.Contains(body, "We never write your IP address to our database") {
		t.Error("/privacy does not say the address is kept out of our database")
	}
}

// The licence and its contact are links on /about and /contribute.
func TestLicenceAndItsContactAreLinks(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	for _, path := range []string{"/about", "/contribute"} {
		body := page(t, w, path)

		if !strings.Contains(body, `<a href="`+licenceURL+`" rel="noopener">PolyForm Noncommercial 1.0.0</a>`) {
			t.Errorf("%s: the licence name is not a link to the licence", path)
		}

		if !strings.Contains(body, `<a href="mailto:`+licenceContact+`">`+licenceContact+`</a>`) {
			t.Errorf("%s: the licence contact is not a mailto link", path)
		}
	}
}

// The report's table is a list on a phone, as "Models we call" is: every
// cell names its column, so Incidents, Time in incident and Worst day stay
// on screen.
func TestReportTableStacksOnAPhone(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)
	months := w.Reports.Months(w.Engine.Snapshot().Public(), now)

	body := page(t, w, "/reports/"+months[0])
	table := meta(body, `(?s)(<table class="table fold report">.*?</table>)`)

	if table == "" {
		t.Fatal("the report's table is not a table that folds")
	}

	for _, label := range []string{"Category", "Source", "Incidents", "Time in incident", "Worst day"} {
		if !strings.Contains(table, `data-l="`+label+`"`) {
			t.Errorf("no cell is labelled %q", label)
		}
	}

	// The first cell of a row is the service's name, which needs no label.
	if cells, labelled := strings.Count(table, "<td")-strings.Count(table, "<td><a href="), strings.Count(table, "<td data-l="); cells != labelled || labelled == 0 {
		t.Errorf("%d of %d cells have no label", cells-labelled, cells)
	}
}

// The month picker is there only when there is more than one month to pick.
func TestReportMonthPickerNeedsTwoMonths(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)
	months := w.Reports.Months(w.Engine.Snapshot().Public(), now)

	picker := func(n int) bool {
		d := map[string]any{"Months": months[:n], "Month": months[0]}
		var b strings.Builder

		if err := w.sets["report"].ExecuteTemplate(&b, "report-months", d); err != nil {
			t.Fatal(err)
		}

		return strings.Contains(b.String(), `class="tab"`)
	}

	if len(months) < 2 {
		t.Fatalf("the fixture has %d months, want two or more", len(months))
	}

	if picker(1) {
		t.Error("one month shows a picker")
	}

	if !picker(2) {
		t.Error("two months show no picker")
	}
}

// A provider we call, with too few calls for an uptime figure, says so in
// its Uptime cell; one we do not call says the figure is not ours.
func TestReportUptimeCellSaysWhyItIsEmpty(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	cell := func(row ReportRow) string {
		var b strings.Builder
		if err := w.sets["report"].ExecuteTemplate(&b, "report-uptime", map[string]any{"Row": row, "Link": ""}); err != nil {
			t.Fatal(err)
		}

		return b.String()
	}

	if got := cell(ReportRow{Slug: "anthropic", Called: true}); !strings.Contains(got, `data-tip="Too few calls for an uptime figure"`) || strings.Contains(got, "No uptime figure of ours") {
		t.Errorf("a provider we call with too few calls: %q", got)
	}

	// On a phone, where the tooltip cannot be read, the cell says it in
	// words; on a wider screen it is the dash with its tooltip.
	if got := cell(ReportRow{Slug: "anthropic", Called: true}); !strings.Contains(got, `<span class="on-stack">Too few calls</span>`) ||
		!strings.Contains(got, `class="off-stack" data-tip="`) {
		t.Errorf("a provider we call with too few calls has no words for a phone: %q", got)
	}

	if css := lookCSS(t); !strings.Contains(css, "@media (max-width: 759px) { .on-stack { display: inline; } .off-stack { display: none; }") || !strings.Contains(css, " .on-stack { display: none; }") {
		t.Error("look.css does not swap the dash for the words on a phone")
	}

	if got := cell(ReportRow{Slug: "cursor"}); !strings.Contains(got, "No uptime figure of ours") || strings.Contains(got, "Not enough calls") || strings.Contains(got, "Too few calls") {
		t.Errorf("a provider we do not call: %q", got)
	}

	if got := cell(ReportRow{Slug: "groq", Days: 10, Uptime: 0.999}); !strings.Contains(got, "99.90%") {
		t.Errorf("a provider with a figure: %q", got)
	}
}

// Free email alerts are a daily digest, so the home page promises that we tell
// the visitor, and not that an email comes at once; the is-it-down page says the official page has no open
// incident, not that it never had one.
func TestAlertAndOpenIncidentWording(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	home := page(t, w, "/")
	if strings.Contains(home, "Get an email when a provider goes down") || !strings.Contains(home, "We tell you when one breaks.") || !strings.Contains(home, "Email, Slack, Discord or Google Chat.") {
		t.Error("the home page does not promise an alert")
	}

	down := visible(page(t, w, "/is-claude-down"))
	if !strings.Contains(down, "No open incidents") {
		t.Errorf("/is-claude-down does not say No open incidents")
	}
}
