package web

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I165 in docs/INVARIANTS.md: the pages give the level now of an incident that
// goes on, and its worst as that. One loaded with no known level is said to be
// bad at its worst, and home's sample alert, which says "has", is not of it.
func TestI165APageNeverSaysAWorstLevelIsNow(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	c := w.Config.Get().Catalog

	load := func(id uint64, slug string, set func(*incident.Incident)) incident.Incident {
		def := c.Service(slug)
		inc := incident.Incident{ID: id, ServiceID: def.ID, Service: def.Slug, ServiceName: def.Name, Severity: status.Major, StartedAt: now.Add(-3 * time.Hour),
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Failing requests", VendorStarted: now.Add(-3 * time.Hour), MinSuccess: 1}}
		set(&inc)
		inc.ReadLevel()

		return inc
	}

	w.Engine.LoadIncidents([]incident.Incident{
		load(921, "notion", func(i *incident.Incident) { i.Detail.LevelNow = "partial-outage" }),
		load(922, "cursor", func(i *incident.Incident) { i.Detail.ReopenedAt = now.Add(-time.Hour) }),
	})
	w.Engine.Build(now)

	text := func(name string, o out) string {
		t.Helper()

		if o.code != 200 {
			t.Fatalf("%s: %d", name, o.code)
		}

		return html.UnescapeString(o.body)
	}

	home := text("home", do(t, w.home, in{}))
	mustHave(t, "home", home, "Notion has a partial outage")
	mustLack(t, "home", home, "has a major outage")

	list := text("incidents", do(t, w.incidents, in{}))
	mustHave(t, "incidents", list, " · Partial outage", " · Major outage at its worst")

	if n := strings.Count(list, " · Major outage"); n != strings.Count(list, " · Major outage at its worst") {
		t.Errorf("the list calls %d a major outage", n)
	}

	for slug, want := range map[string]string{"notion": " · Partial outage", "cursor": " · Major outage at its worst"} {
		mustHave(t, slug, text(slug, do(t, w.outages, in{path: map[string]string{"slug": slug}})), want)
	}

	mustHave(t, "eased", incidentBody(t, w, 921), "Major outage at its worst", "a partial outage now, a major outage at its worst")

	unknown := incidentBody(t, w, 922)
	mustHave(t, "not known", unknown, "Major outage at its worst")
	mustLack(t, "not known", unknown, "outage now", "show it as a major outage.")

	// The filter by severity goes by the word on the row.
	for sev, want := range map[string]bool{"partial": true, "major": false} {
		body := text(sev, do(t, w.incidents, in{query: map[string]string{"severity": sev}}))
		if strings.Contains(body, "/incidents/921") != want {
			t.Errorf("severity=%s: the eased one is listed: %v, want %v", sev, !want, want)
		}
	}
}
