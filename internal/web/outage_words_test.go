package web

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The sentence that begins "It is happening now" does not say "now" again after
// the level.
func TestOutagesPageSaysNowOnce(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	svc := w.Config.Get().Catalog.Services[0]
	from := now.Add(-3 * time.Hour)

	w.Engine.LoadIncidents([]incident.Incident{{
		ID: 9001, ServiceID: svc.ID, Service: svc.Slug, ServiceName: svc.Name, Severity: status.Major, StartedAt: from,
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors", VendorStarted: from.Add(-time.Hour),
			AlreadyOpen: true, MinSuccess: 1},
	}})
	w.Engine.Build(now)

	for _, inc := range w.Engine.Snapshot().Incidents {
		if inc.ID == 9001 {
			inc.Current = status.Partial // as the next reading of the page sets it
		}
	}

	out := do(t, w.outages, in{path: map[string]string{"slug": svc.Slug}})
	text := strings.Join(strings.Fields(visible(out.body)), " ")

	if !strings.Contains(text, "It is happening now: partial outage.") {
		i := strings.Index(text, "It is happening now")
		t.Errorf("the page says %.200q", text[max(i, 0):])
	}
}

// Every icon of a list of days has a size, and a tab with a long name stays
// inside a narrow page: without either the page is drawn wider than a phone.
func TestDayListIconsAndLongTabsHaveASize(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("../../web/static/look.css")
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{".days-list li svg { flex: none; width: 15px; height: 15px;", ".line > .tab { max-width: 100%; }"} {
		if !strings.Contains(string(css), want) {
			t.Errorf("look.css lacks %q", want)
		}
	}
}

// An incident never worse than degraded is not said to have been that "at its
// worst" at the head of its page; a worse one that changed still is.
func TestIncidentPageSaysDegradedAlone(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	svc := w.Config.Get().Catalog.Services[0]
	from := now.Add(-5 * time.Hour)
	mk := func(id uint64, sev status.Status) incident.Incident {
		// The page showed no problem for a while and the incident went on.
		calm := []incident.Entry{{At: from.Add(10 * time.Minute), Text: "The official status page shows no problem now, and still lists this incident as open."}}

		return incident.Incident{
			ID: id, ServiceID: svc.ID, Service: svc.Slug, ServiceName: svc.Name, Severity: sev, StartedAt: from, ResolvedAt: from.Add(time.Hour),
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors", VendorStarted: from, Timeline: calm, MinSuccess: 1},
		}
	}

	w.Engine.LoadIncidents([]incident.Incident{mk(9002, status.Degraded), mk(9003, status.Major)})
	w.Engine.Build(now)

	for id, want := range map[string]bool{"9002": false, "9003": true} {
		out := do(t, w.incident, in{path: map[string]string{"id": id}})
		text := strings.Join(strings.Fields(visible(out.body)), " ")

		if out.body == "" || strings.Contains(text, "outage at its worst") != want || strings.Contains(text, "Degraded at its worst") {
			t.Errorf("incident %s: %.300s", id, text)
		}
	}
}
