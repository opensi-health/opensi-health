package web

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I22 in docs/INVARIANTS.md: a row of an incident list says what the
// incident was (the provider's title, or our summary), when it started in
// UTC, how long it lasted, how bad it was and that it is over. The official
// incident here states no window of impact, so its duration is as posted
// (I36).
func TestI22AnIncidentRowSaysWhatWhenHowLongAndHowBad(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 12, 7, 7, 30, 0, 0, time.UTC)

	closed := &incident.Incident{ServiceName: "Fireworks AI", Severity: status.Partial, StartedAt: start, ResolvedAt: start.Add(49 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Elevated errors for multiple models", VendorStarted: start}}

	if got := RowLine(closed, now); got.Title != "Elevated errors for multiple models" || got.Facts != "7 Dec 07:30 UTC · 49 min (as posted) · Partial outage · Resolved" {
		t.Errorf("row = %+v", got)
	}

	// An open incident is not resolved, and a long title is cut.
	long := &incident.Incident{ServiceName: "Anthropic", Severity: status.Degraded, Current: status.Degraded, StartedAt: now.Add(-27 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: strings.Repeat("Claude for Microsoft 365 add-in ", 5)}}

	got := RowLine(long, now)
	if r := []rune(got.Title); len(r) > rowTitleMax || !strings.HasSuffix(got.Title, "…") {
		t.Errorf("title = %q (%d characters), want at most %d ending in an ellipsis", got.Title, len(r), rowTitleMax)
	}

	if got.Facts != "First seen 12 Dec 11:33 UTC · 27 min · Degraded" {
		t.Errorf("facts = %q", got.Facts)
	}

	// An incident we measured is told by its summary's first clause.
	measured := &incident.Incident{ServiceName: "Anthropic", Severity: status.Partial, StartedAt: start, ResolvedAt: start.Add(time.Hour),
		Summary: "About half of requests to Claude Opus 5.5 failed at the worst point; the incident lasted 1 h."}

	if got := RowLine(measured, now); got.Title != "About half of requests to Claude Opus 5.5 failed at the worst point" {
		t.Errorf("measured title = %q", got.Title)
	}

	// A year that is not this one is said.
	old := *closed
	old.StartedAt, old.ResolvedAt = start.AddDate(-1, 0, 0), start.AddDate(-1, 0, 0).Add(time.Hour)
	old.Detail.VendorStarted = old.StartedAt

	if got := RowLine(&old, now); !strings.HasPrefix(got.Facts, "7 Dec 2025 07:30 UTC") {
		t.Errorf("facts = %q", got.Facts)
	}

	// One model's incident names the model, once.
	model := *closed
	model.Detail.Model, model.Detail.OfficialTitle = "DeepSeek V4.1 Flash", "Service Degradation for DeepSeek V4.1 Flash"

	if got := RowLine(&model, now); strings.Contains(got.Facts, "DeepSeek") || !strings.Contains(got.Title, "DeepSeek V4.1 Flash") {
		t.Errorf("row = %+v", got)
	}

	model.Detail.OfficialTitle = ""
	if got := RowLine(&model, now); !strings.Contains(got.Facts, "Partial outage on DeepSeek V4.1 Flash") {
		t.Errorf("facts = %q, want the model named", got.Facts)
	}
}

// Every list of incidents renders its rows that way: the incident list
// and a service's own list. A row of the home page is TestARowOfProblemsNow.
func TestI22EveryIncidentListShowsTitleStartAndDuration(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	row := regexp.MustCompile(`\d{1,2} [A-Z][a-z]{2}( \d{4})? \d{2}:\d{2} UTC · [^<]+ · (Degraded|Partial outage|Major outage)`)

	for name, body := range map[string]string{
		"/incidents":        do(t, w.incidents, in{}).body,
		"/status/anthropic": do(t, w.status, in{path: map[string]string{"slug": "anthropic"}}).body,
	} {
		text := html.UnescapeString(body)
		if !row.MatchString(text) {
			t.Errorf("%s: no incident row with a start time, a duration and a severity", name)
		}

		if strings.Contains(text, `<span>Degraded · `) || strings.Contains(text, `<span>Partial outage · `) {
			t.Errorf("%s: a row still begins with its severity alone", name)
		}
	}
}

// I26 and I30 in docs/INVARIANTS.md: an incident read from a shared status
// page before the page was split by product says so, and every incident list
// and the incident's own page say the same thing of where it came from.
func TestI26AnIncidentFromTheSharedPageSaysSo(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

	inc := &incident.Incident{ServiceName: "Cursor", Severity: status.Degraded, StartedAt: start, ResolvedAt: start.Add(time.Hour),
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Elevated errors", ByPage: true}}

	if got := LeadNote(inc); got != byPageNote {
		t.Errorf("LeadNote = %q, want the shared-page note", got)
	}

	if got := RowLine(inc, now); strings.Contains(got.Facts, byPageNote) {
		t.Errorf("facts = %q: the note is said once, by LeadNote", got.Facts)
	}

	inc.Detail.ByPage = false
	if got := LeadNote(inc); got != "From the official page" {
		t.Errorf("LeadNote = %q: an incident of the service's own product is from the official page", got)
	}
}

func TestI30AnIncidentListAndItsPageSayWhereItCameFrom(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)
	cursor := w.Config.Get().Catalog.Service("cursor")

	if cursor == nil {
		t.Fatal("the catalog has no Cursor")
	}

	var list []incident.Incident
	for _, inc := range w.Engine.Snapshot().Incidents {
		list = append(list, *inc)
	}

	start := now.Add(-20 * 24 * time.Hour)
	shared := incident.Incident{
		ID: 9101, ServiceID: cursor.ID, Service: cursor.Slug, ServiceName: cursor.Name, Severity: status.Degraded, Current: status.Operational,
		StartedAt: start, ResolvedAt: start.Add(time.Hour), Summary: "Elevated errors.",
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Elevated errors on the shared page", ByPage: true},
	}
	own := shared
	own.ID, own.StartedAt, own.ResolvedAt, own.Detail.ByPage = 9102, start.Add(2*time.Hour), start.Add(3*time.Hour), false
	own.Detail.OfficialTitle = "Elevated errors on Grok Build"

	w.Engine.LoadIncidents(append(list, shared, own))
	rebuild(w, now)

	pages := map[string]string{
		"/incidents":     html.UnescapeString(do(t, w.incidents, in{}).body),
		"/status/cursor": html.UnescapeString(do(t, w.status, in{path: map[string]string{"slug": "cursor"}}).body),
	}

	for _, tc := range []struct {
		inc        incident.Incident
		note, last string
	}{
		{shared, byPageNote, "From the official page"},
		{own, "From the official page", byPageNote},
	} {
		page := html.UnescapeString(do(t, w.incident, in{path: map[string]string{"id": strconv.FormatUint(tc.inc.ID, 10)}}).body)
		if !strings.Contains(page, tc.note) || strings.Contains(page, tc.last) {
			t.Errorf("/incidents/%d does not say %q alone", tc.inc.ID, tc.note)
		}

		for name, body := range pages {
			row := rowOf(body, tc.inc.ID)
			if row == "" {
				t.Errorf("%s: no row for incident %d", name, tc.inc.ID)

				continue
			}

			if !strings.Contains(row, tc.note) || strings.Contains(row, tc.last) || strings.Count(row, tc.note) != 1 {
				t.Errorf("%s: the row of incident %d does not say %q once and alone: %s", name, tc.inc.ID, tc.note, squeeze(row))
			}
		}
	}
}

// rowOf is the link of incident id in a list: its row, up to its </a>.
func rowOf(body string, id uint64) string {
	at := strings.Index(body, `href="/incidents/`+strconv.FormatUint(id, 10)+`"`)
	if at < 0 {
		return ""
	}

	end := strings.Index(body[at:], "</a>")
	if end < 0 {
		return ""
	}

	return body[at : at+end]
}

// A title the provider posted in Chinese is not the row's English: the row
// says in English what we know and shows the provider's words beside it, as
// posted and marked as Chinese.
func TestAChineseTitleIsShownBesideAnEnglishLine(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 12, 7, 7, 30, 0, 0, time.UTC)
	inc := &incident.Incident{ServiceName: "DeepSeek", Severity: status.Partial, StartedAt: start, ResolvedAt: start.Add(time.Hour),
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "网页/API不可用"}}

	got := RowLine(inc, now)
	if got.Posted != "网页/API不可用" || got.Lang != "zh" || got.Title == "" || hasHan(got.Title) {
		t.Errorf("row = %+v; want an English title with the posted one beside it", got)
	}

	if english := RowLine(&incident.Incident{ServiceName: "DeepSeek", Severity: status.Partial, StartedAt: start,
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "API degraded"}}, now); english.Posted != "" || english.Title != "API degraded" {
		t.Errorf("an English title moved: %+v", english)
	}
}
