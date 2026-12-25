package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// I36 in docs/INVARIANTS.md: the window of impact the official page states
// for the incident it closed reaches the incident, whose duration is then
// that window's.
func TestI36TheProvidersImpactWindowReachesTheIncident(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("app", catalog.ModeOfficial, "")
	// A reading with no problem first: a window is not an incident's own when
	// it was already open as we started watching.
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &probe.OfficialState{State: probe.OfficialOperational}})
	f.minute()

	posted := f.now

	for range 3 {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &probe.OfficialState{
			State: probe.OfficialDegraded, IncidentTitle: "Elevated errors", IncidentStarted: posted,
		}})
		f.minute()
	}

	var s *Snapshot

	for range 12 {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &probe.OfficialState{
			State: probe.OfficialOperational, ResolvedTitle: "Elevated errors", ResolvedStarted: posted, ResolvedAt: posted.Add(3 * time.Minute),
			ResolvedImpactStart: posted.Add(-time.Minute), ResolvedImpactEnd: posted.Add(2 * time.Minute),
		}})
		s = f.minute()
	}

	var got *incident.Incident

	for _, inc := range s.Incidents {
		if inc.Service == "app" && !inc.Open() {
			got = inc
		}
	}

	if got == nil {
		t.Fatal("no resolved incident of app")
	}

	if got.Detail.DurationSource != incident.DurationImpact || got.ShownDuration(f.now) != 3*time.Minute || got.AsPosted() {
		t.Errorf("source %q, shown %v, as posted %v; want the provider's 3-minute window", got.Detail.DurationSource, got.ShownDuration(f.now), got.AsPosted())
	}
}
