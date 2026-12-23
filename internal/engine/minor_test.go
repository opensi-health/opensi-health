package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An incident the vendor itself marks minor opens and reads as degraded now,
// and colours no day. Once the vendor marks it higher, it colours the day.
func TestI80AVendorsMinorIncidentColoursNoDay(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("acme", catalog.ModeOfficial, "")

	read := func(state, impact string) *Snapshot {
		f.probe("acme", "small", probe.OK, 300*time.Millisecond)
		f.probe("acme", "big", probe.OK, 300*time.Millisecond)
		// A day with a figure of ours, as a day of a measured service has.
		f.eng.History().AddMinute(f.monitor("acme", catalog.ModeInference, "small").ID, Bucket{At: f.now, N: 1, OK: 1})
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &probe.OfficialState{
			State: state, IncidentTitle: "Elevated errors", IncidentStarted: f.now.Add(-time.Minute), IncidentImpact: impact}})

		return f.minute()
	}

	read(probe.OfficialOperational, "")

	var s *Snapshot
	for range 3 {
		s = read(probe.OfficialDegraded, probe.ImpactMinor)
	}

	v := s.Service("acme")
	if v.Status != status.Degraded || v.Open == nil || !v.Open.Minor() || v.Open.SeverityWord() != "Minor (provider’s mark)" {
		t.Fatalf("status %v, open %+v", v.Status, v.Open)
	}

	// The strip is rebuilt once a minute.
	f.now = f.now.Add(2 * time.Minute)
	s = read(probe.OfficialDegraded, probe.ImpactMinor)

	today := s.Service("acme").Days[len(s.Service("acme").Days)-1]
	if today.Status.Bad() || !strings.Contains(today.Tip, "minor") {
		t.Errorf("today is %v %q", today.Status, today.Tip)
	}

	f.now = f.now.Add(2 * time.Minute)
	read(probe.OfficialPartial, probe.ImpactHigher)
	s = read(probe.OfficialDegraded, probe.ImpactMinor)

	if open := s.Service("acme").Open; open == nil || open.Minor() {
		t.Fatalf("an incident the vendor marked higher is still minor: %+v", open)
	}

	f.now = f.now.Add(2 * time.Minute)
	s = read(probe.OfficialDegraded, probe.ImpactMinor)

	if today := s.Service("acme").Days[len(s.Service("acme").Days)-1]; !today.Status.Bad() {
		t.Errorf("today is %v %q after a higher mark", today.Status, today.Tip)
	}
}

// An incident stored before the mark was kept has none, and is read as before,
// whatever the page says of it now.
func TestI80AStoredIncidentWithoutAMarkStaysAsItWas(t *testing.T) {
	f := newFixture(t)
	svc := f.b.Catalog.Service("app")
	start := f.now.Add(-time.Hour)
	f.eng.o.Incidents.Restore([]incident.Incident{{ID: 1, ServiceID: svc.ID, Service: "app", Severity: status.Degraded,
		Current: status.Degraded, StartedAt: start, Detail: incident.Detail{Source: incident.SourceOfficial}}})

	m := f.monitor("app", catalog.ModeOfficial, "")
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &probe.OfficialState{
		State: probe.OfficialDegraded, IncidentTitle: "Elevated errors", IncidentStarted: start, IncidentImpact: probe.ImpactMinor}})
	f.minute()

	if open, ok := f.eng.o.Incidents.Open(svc.ID); !ok || open.Minor() {
		t.Errorf("a stored incident became minor: %+v", open)
	}
}
