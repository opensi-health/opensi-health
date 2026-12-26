package web

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// A status page that monitors none of its parts, and no check of ours, could
// not have shown an incident: an empty list is not said to mean that there was
// none, and no page offers a history it cannot hold.
func TestAServiceWithNoSignalIsNotSaidToHaveHadNoIncident(t *testing.T) {
	t.Parallel()

	w, now := site(t)

	var m *catalog.Monitor
	for _, x := range w.Config.Get().Catalog.Service("smithery").Monitors {
		if x.Mode == catalog.ModeOfficial {
			m = x
		}
	}

	w.Engine.Ingest(probe.Result{MonitorID: m.ID, At: now, Class: probe.OK, Total: time.Second, Official: &probe.OfficialState{
		State: probe.OfficialUnknown, Unmonitored: true, Description: "This status page doesn’t monitor the parts it lists", Listed: true,
	}})
	w.Engine.Build(now)

	slug := map[string]string{"slug": "smithery"}

	for name, body := range map[string]string{
		"status page": do(t, w.status, in{path: slug}).body,
		"is it down":  do(t, w.isDown, in{path: slug}).body,
	} {
		text := html.UnescapeString(body)

		for _, never := range []string{"No incidents since", "No incidents in the last", "with its incidents and history", "A live Super Intelligence (AI) answer"} {
			if strings.Contains(text, never) {
				t.Errorf("the %s says %q", name, never)
			}
		}

		if !strings.Contains(text, "doesn’t monitor the parts it lists") {
			t.Errorf("the %s does not say why", name)
		}
	}

	status := html.UnescapeString(do(t, w.status, in{path: slug}).body)
	if !strings.Contains(status, "an empty list here does not mean there was no incident") {
		t.Error("the incident list says nothing of why it is empty")
	}

	for _, path := range []map[string]string{slug} {
		if got := do(t, w.outages, in{path: path}); strings.Contains(got.body, "none in the") {
			t.Error("the outage page says there was none")
		}
	}
}
