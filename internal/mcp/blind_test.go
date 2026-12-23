package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// "No incidents of pages" over a page that monitors nothing says why the list
// is empty.
func TestGetIncidentsSaysWhenNothingCouldHaveShownOne(t *testing.T) {
	f := newFixture(t)

	for _, m := range f.cat.Service("pages").Monitors {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now, Class: probe.OK, Total: time.Second, Official: &probe.OfficialState{
			State: probe.OfficialUnknown, Unmonitored: true, Listed: true,
		}})

		if m.Mode != catalog.ModeOfficial {
			t.Fatalf("pages has a %s monitor", m.Mode)
		}
	}

	f.eng.LoadIncidents(nil) // nothing is listed
	f.eng.Build(now)

	got := f.call(t, "get_incidents", map[string]any{"service": "pages", "since": now.Format(time.RFC3339)}).text()
	if !strings.Contains(got, "doesn’t monitor the parts it lists, so an empty list here does not mean there was no incident") {
		t.Errorf("get_incidents:\n%s", got)
	}
}
