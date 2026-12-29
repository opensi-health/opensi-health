package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Names past the limit are counted, not dropped in silence.
func TestThePartsNotNamedAreCounted(t *testing.T) {
	inc := &incident.Incident{Detail: incident.Detail{Parts: []string{"API", "Web"}, MoreParts: 3}}

	if got := affectedParts(inc); got != "API, Web and at least 3 more" {
		t.Errorf("affected = %q", got)
	}
}

// A month's file keeps the names it has and says that there were more.
func TestAReportFileCountsThePartsNotNamed(t *testing.T) {
	rep := &Report{Month: "2026-12", List: []ReportIncident{{Service: "Acme", Parts: []string{"API"}, MoreParts: 3, Source: "https://status.acme.example"}}}

	body, err := rep.CSV("")
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.TrimSpace(string(body)); !strings.Contains(got, ",parts_not_listed_at_least,our_level_all_along\n") || !strings.HasSuffix(got, ",https://status.acme.example,3,") {
		t.Errorf("the file is\n%s", got)
	}

	inc := &incident.Incident{Detail: incident.Detail{Parts: []string{"API"}, MoreParts: 3}}
	got := reportIncident(&engine.Service{Def: &catalog.Service{Name: "Acme"}}, inc, time.Now())

	if raw, err := json.Marshal(got); err != nil || !strings.Contains(string(raw), `"more_parts":3`) {
		t.Errorf("the report holds %s, %v", raw, err)
	}
}

// The page's tile shows a few names and folds the rest, which stay on it.
func TestALongListOfPartsIsFolded(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}

	shown, fold, rest := foldAffected(&incident.Incident{Detail: incident.Detail{Parts: names[:8]}})
	if shown != "a, b, c, d, e, f, g, h" || fold != "" || rest != "" {
		t.Errorf("eight = %q, %q, %q", shown, fold, rest)
	}

	shown, fold, rest = foldAffected(&incident.Incident{Detail: incident.Detail{Parts: names}})
	if shown != "a, b, c, d, e, f, g, h" || fold != "and 2 more" || rest != "i, j" {
		t.Errorf("ten = %q, %q, %q", shown, fold, rest)
	}

	_, fold, rest = foldAffected(&incident.Incident{Detail: incident.Detail{Parts: names, MoreParts: 3}})
	if fold != "and at least 5 more" || rest != "i, j and at least 3 more" {
		t.Errorf("past the limit = %q, %q", fold, rest)
	}
}

func TestTheIncidentPageHoldsEveryNameOfAFoldedList(t *testing.T) {
	w, now := site(t)
	v := w.Engine.Snapshot().Public().Service("notion")
	body := incidentPage(t, w, now, &incident.Incident{ID: 905, ServiceID: v.Def.ID, Service: v.Def.Slug, ServiceName: v.Def.Name,
		Severity: status.Degraded, Current: status.Degraded, StartedAt: now.Add(-time.Hour), Detail: incident.Detail{
			Source: incident.SourceOfficial, Parts: []string{"a", "b", "c", "d", "e", "f", "g", "h", "Ninth", "Tenth"},
		}})

	mustHave(t, "folded", body, "a, b, c, d, e, f, g, h<details", "and 2 more", "<p>Ninth, Tenth</p>")
}
