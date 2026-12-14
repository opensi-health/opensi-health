package engine

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I21 in docs/INVARIANTS.md: the incident of one model, read from a page
// that files incidents per model, is the service degraded and names the
// model.
func TestI21AnIncidentOfOneModelNamesTheModel(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("app", catalog.ModeOfficial, "")

	var s *Snapshot

	for range 3 {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &probe.OfficialState{
			State: probe.OfficialDegraded, IncidentTitle: "Service Degradation for DeepSeek V4.1 Flash 1017 Flex",
			IncidentModel: "DeepSeek V4.1 Flash 1017 Flex", IncidentStarted: f.now,
		}})
		s = f.minute()
	}

	v := s.Service("app")
	if v.Status != status.Degraded || v.Open == nil {
		t.Fatalf("app = %s, open %v", v.Status.Label(), v.Open)
	}

	if v.Open.Detail.Model != "DeepSeek V4.1 Flash 1017 Flex" || incident.Title(v.Open) != "App degraded on DeepSeek V4.1 Flash 1017 Flex" {
		t.Errorf("model = %q, title %q", v.Open.Detail.Model, incident.Title(v.Open))
	}
}
