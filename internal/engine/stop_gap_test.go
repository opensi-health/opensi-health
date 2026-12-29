package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// After a stop, an incident that was open through it is not said to have been
// at its level all that time; a quick restart changes nothing.
func TestL1AStopLeavesTheLevelOfAnOpenIncidentUnknown(t *testing.T) {
	for _, c := range []struct {
		stop time.Duration
		gap  bool
	}{{3 * time.Hour, true}, {15 * time.Minute, true}, {2 * time.Minute, false}, {5 * time.Minute, false}} {
		f := newSince(t)
		svc, _ := cloudID(f)
		down := sinceStart.Add(48 * time.Hour)
		up := down.Add(c.stop)
		began := down.Add(-10 * time.Minute)

		f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})
		readEvery(f, down.Add(-20*time.Hour), down)
		f.eng.LoadUnread(Unread{Since: down.Add(-20 * time.Hour)}, nil, time.Time{}, down)
		f.eng.Build(down)

		// The next run: the history, the stored incidents, the record.
		f.eng.LoadIncidents([]incident.Incident{
			{ID: 1, ServiceID: svc, Severity: status.Major, StartedAt: began, Detail: incident.Detail{Source: incident.SourceOfficial, VendorStarted: began}},
			{ID: 2, ServiceID: svc, Severity: status.Major, StartedAt: began.Add(-time.Hour), ResolvedAt: began, Detail: incident.Detail{Source: incident.SourceOfficial}},
		})

		changed := f.eng.MarkStop(up)
		if (len(changed) == 1) != c.gap || len(changed) > 1 || c.gap && (changed[0].ID != 1 || !changed[0].Detail.LevelGap) {
			t.Errorf("a stop of %s: changed %+v", c.stop, changed)
		}

		for _, inc := range f.eng.Build(up).Incidents {
			if inc.ID == 1 && (inc.Detail.LevelGap != c.gap || c.gap && inc.OneLevel()) {
				t.Errorf("a stop of %s: gap %v, one level %v", c.stop, inc.Detail.LevelGap, inc.OneLevel())
			}

			if inc.ID == 2 && inc.Detail.LevelGap {
				t.Errorf("a stop of %s: one already over is marked", c.stop)
			}
		}

		if kept, ok := f.eng.o.Incidents.Open(svc); !ok || kept.Detail.LevelGap != c.gap {
			t.Errorf("a stop of %s: the one followed has gap %v (%v)", c.stop, kept.Detail.LevelGap, ok)
		}

		if again := f.eng.MarkStop(up); len(again) != 0 {
			t.Errorf("a stop of %s: marked again %+v", c.stop, again)
		}
	}
}
