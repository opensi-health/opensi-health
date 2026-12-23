package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A page that monitors none of its parts gives no status once its report is
// over. The incident ends all the same, and the service is not called fine.
func TestAnIncidentEndsOnAPageThatMonitorsNothing(t *testing.T) {
	quiet := probe.OfficialState{State: probe.OfficialUnknown, Listed: true, Unmonitored: true}
	open := func(at time.Time) probe.OfficialState {
		return probe.OfficialState{
			State: probe.OfficialDegraded, IncidentTitle: "API errors", IncidentStarted: at, Listed: true,
			Notices: probe.PackNotices([]probe.Notice{{ID: "9", Title: "API errors", State: probe.OfficialDegraded, Started: at}}),
		}
	}

	run := func(f *sinceFixture, id uint32, st probe.OfficialState, minutes int) *Snapshot {
		var s *Snapshot

		for range minutes {
			f.eng.Ingest(probe.Result{MonitorID: id, At: f.now, Class: probe.OK, Official: &st})
			f.eng.Step(f.now)
			s = f.eng.Build(f.now)
			f.now = f.now.Add(time.Minute)
		}

		return s
	}

	for _, stored := range []bool{false, true} {
		f := newSince(t)
		m := f.monitor("cloud", catalog.ModeOfficial)
		at := f.now.Add(-time.Hour)

		if stored {
			// Open in an older version, which kept no provider's id.
			f.eng.LoadIncidents([]incident.Incident{{
				ID: 1, ServiceID: m.ServiceID, Service: "cloud", StartedAt: at,
				Severity: status.Degraded, Current: status.Degraded,
				Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "API errors", VendorStarted: at},
			}})
		} else if s := run(f, m.ID, open(at), 6); s.Service("cloud").Open == nil {
			t.Fatal("the report opened no incident")
		}

		s := run(f, m.ID, quiet, 1)
		if s.Service("cloud").Open == nil {
			t.Fatalf("stored %v: closed at the first reading without it", stored)
		}

		s = run(f, m.ID, quiet, 15)

		v := s.Service("cloud")
		if v.Open != nil || len(s.Incidents) != 1 || s.Incidents[0].Open() {
			t.Errorf("stored %v: still open: %+v", stored, v.Open)
		} else if s.Incidents[0].Detail.StillBad {
			t.Errorf("stored %v: said to leave a problem", stored)
		}

		if v.Status == status.Operational {
			t.Errorf("stored %v: a page that monitors nothing reads as operational", stored)
		}
	}

	// A page that could not be read ends nothing.
	f := newSince(t)
	m := f.monitor("cloud", catalog.ModeOfficial)
	run(f, m.ID, open(f.now.Add(-time.Hour)), 6)

	if s := run(f, m.ID, probe.OfficialState{State: probe.OfficialUnknown}, 15); s.Service("cloud").Open == nil {
		t.Error("an unread page closed the incident")
	}
}
