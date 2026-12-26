package web

import (
	"html"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// asPostedSpan is how a row sets the label of a posted-to-resolved duration
// apart.
const asPostedSpan = `<span class="dur-src">(as posted)</span>`

// asPostedLine is what the incident page says under the Duration tile of
// such an incident.
const asPostedLine = "Duration runs from when the provider posted the incident to when they marked it resolved."

// I36 in docs/INVARIANTS.md: the duration of an incident read from the
// official page is the window of impact the provider stated, with no label,
// or is labelled "(as posted)". One we measured, or one still open, has no
// label.
func TestI36AnIncidentRowSaysWhereItsDurationComesFrom(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	posted := time.Date(2026, 12, 7, 0, 26, 0, 0, time.UTC)

	// Posted 00:26, resolved 00:53; the provider's update says 00:26 to 00:48.
	impact := &incident.Incident{ServiceName: "Anthropic", Severity: status.Degraded, StartedAt: posted, ResolvedAt: posted.Add(27 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Elevated errors on Claude Opus", VendorStarted: posted,
			DurationSource: incident.DurationImpact, ImpactStart: posted, ImpactEnd: posted.Add(22 * time.Minute)}}

	if got := RowLine(impact, now); got.Facts != "7 Dec 00:26 UTC · 22 min · Degraded · Resolved" || got.Label != "" {
		t.Errorf("with a window: row = %+v", got)
	}

	asPosted := *impact
	asPosted.Detail.DurationSource, asPosted.Detail.ImpactStart, asPosted.Detail.ImpactEnd = incident.DurationPosted, time.Time{}, time.Time{}

	got := RowLine(&asPosted, now)
	if got.Facts != "7 Dec 00:26 UTC · 27 min (as posted) · Degraded · Resolved" || got.Label != "(as posted)" ||
		got.When != "7 Dec 00:26 UTC · 27 min" || got.Rest != " · Degraded · Resolved" {
		t.Errorf("as posted: row = %+v", got)
	}

	open := &incident.Incident{ServiceName: "Anthropic", Severity: status.Degraded, Current: status.Degraded, StartedAt: now.Add(-27 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Elevated errors"}}

	if got := RowLine(open, now); got.Label != "" || got.Facts != "First seen 12 Dec 11:33 UTC · 27 min · Degraded" {
		t.Errorf("open: row = %+v", got)
	}

	measured := &incident.Incident{ServiceName: "Anthropic", Severity: status.Partial, StartedAt: posted, ResolvedAt: posted.Add(time.Hour),
		Summary: "About half of requests failed at the worst point; the incident lasted 1 h."}

	if got := RowLine(measured, now); got.Label != "" {
		t.Errorf("measured: row = %+v", got)
	}
}

// Every incident list and the incident's own page render it so: the label
// right after the duration in the row, and on the page a line under the
// Duration tile.
func TestI36EveryIncidentListAndPageSayWhereTheDurationComesFrom(t *testing.T) {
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

	start := now.Add(-2 * time.Hour)
	posted := incident.Incident{
		ID: 9201, ServiceID: cursor.ID, Service: cursor.Slug, ServiceName: cursor.Name, Severity: status.Degraded, Current: status.Operational,
		StartedAt: start, ResolvedAt: start.Add(27 * time.Minute), Summary: "The official status page reported degraded service.",
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Elevated errors as posted", VendorStarted: start, DurationSource: incident.DurationPosted},
	}
	impact := posted
	impact.ID, impact.StartedAt, impact.ResolvedAt = 9202, start.Add(time.Hour), start.Add(time.Hour+27*time.Minute)
	impact.Detail.VendorStarted = impact.StartedAt
	impact.Detail.OfficialTitle, impact.Detail.DurationSource = "Elevated errors with a window", incident.DurationImpact
	impact.Detail.ImpactStart, impact.Detail.ImpactEnd = impact.StartedAt, impact.StartedAt.Add(22*time.Minute)

	w.Engine.LoadIncidents(append(list, posted, impact))
	rebuild(w, now)

	for _, path := range []string{"/incidents", "/status/cursor", "/outages/cursor"} {
		body := fetch(t, w, path).body

		row := incidentRowOf(body, posted.ID)
		if row == "" {
			t.Errorf("%s: no row for the incident as posted", path)
		} else if text := html.UnescapeString(row); !strings.Contains(text, "27 min "+asPostedSpan+" · Degraded") {
			t.Errorf("%s: the row as posted does not say \"27 min (as posted)\": %s", path, squeeze(text))
		}

		row = incidentRowOf(body, impact.ID)
		if row == "" {
			t.Errorf("%s: no row for the incident with a window", path)
		} else if text := html.UnescapeString(row); !strings.Contains(text, "22 min · Degraded") || strings.Contains(text, "dur-src") {
			t.Errorf("%s: the row with a window does not say \"22 min\" alone: %s", path, squeeze(text))
		}
	}

	// The outages page's longest incident is the one as posted, and says so.
	if body := fetch(t, w, "/outages/cursor").body; !strings.Contains(body, `>27 min <small class="dur-src">(as posted)</small>`) {
		t.Error("/outages/cursor: the longest incident is not \"27 min (as posted)\"")
	}

	page := func(id uint64) string {
		return html.UnescapeString(fetch(t, w, "/incidents/"+strconv.FormatUint(id, 10)).body)
	}

	if body := page(posted.ID); !strings.Contains(body, asPostedLine) || !strings.Contains(body, ">27 min<") {
		t.Errorf("/incidents/%d: no %q under a 27 min Duration", posted.ID, asPostedLine)
	}

	if body := page(impact.ID); strings.Contains(body, asPostedLine) || !strings.Contains(body, ">22 min<") {
		t.Errorf("/incidents/%d: want a 22 min Duration and no line on posted times", impact.ID)
	}

	// An incident we measured says nothing of the kind.
	measured := false

	for _, inc := range list {
		if inc.FromOfficial() || inc.Open() {
			continue
		}

		if body := page(inc.ID); strings.Contains(body, asPostedLine) || strings.Contains(body, "(as posted)") {
			t.Errorf("/incidents/%d, measured by us, speaks of posted times", inc.ID)
		}

		measured = true

		break
	}

	if !measured {
		t.Error("the fixture has no resolved incident we measured")
	}
}

// incidentRowOf is the row of incident id in a list drawn by the
// incident-row partial, up to its </a>. A page may link the incident
// elsewhere too, as the home page's latest line does.
func incidentRowOf(body string, id uint64) string {
	at := strings.Index(body, `class="row inc" href="/incidents/`+strconv.FormatUint(id, 10)+`">`)
	if at < 0 {
		return ""
	}

	end := strings.Index(body[at:], "</a>")
	if end < 0 {
		return ""
	}

	return body[at : at+end]
}
