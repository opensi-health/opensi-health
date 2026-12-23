package web

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// The time with an incident open counts overlapping incidents once, only
// inside the window, and counts no incident the official page did not report.
func TestOfficialSideCountsOnlyWhatThePageReported(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	from := now.Add(-10 * 24 * time.Hour)
	w, _ := site(t)
	s := w.Engine.Snapshot()
	v := s.Service("openai")

	official := func(id uint64, start, end time.Time) *incident.Incident {
		return &incident.Incident{ID: id, ServiceID: v.Def.ID, StartedAt: start, ResolvedAt: end,
			OfficialStartedAt: start, Detail: incident.Detail{Source: incident.SourceOfficial}}
	}

	day := now.Add(-48 * time.Hour)
	ours := &incident.Incident{ID: 4, ServiceID: v.Def.ID, StartedAt: now.Add(-24 * time.Hour), ResolvedAt: now.Add(-23 * time.Hour)}

	shot := &engine.Snapshot{Incidents: []*incident.Incident{
		// Ours alone: the page never reported it.
		ours,
		// Two that overlap: 10:00 to 13:00 of one day is three hours.
		official(1, day.Add(time.Hour), day.Add(3*time.Hour)),
		official(2, day, day.Add(2*time.Hour)),
		// Started before the window: only its part inside counts.
		official(3, from.Add(-time.Hour), from.Add(time.Hour)),
		// Ended before it.
		official(5, from.Add(-3*time.Hour), from.Add(-2*time.Hour)),
	}}

	got := officialSide(shot, v, from, now)
	if got.Count != 3 || got.Ours != 0 || got.Open {
		t.Errorf("count %d, ours %d, open %v; want 3, 0, false", got.Count, got.Ours, got.Open)
	}

	if want := incident.Human(4 * time.Hour); got.Time != want {
		t.Errorf("time %q, want %q", got.Time, want)
	}
}

func TestAProviderThatForbidsComparisonsIsNotComparedByItsIncidents(t *testing.T) {
	w, _ := site(t)
	s := w.Engine.Snapshot()

	a := *s.Service("openai")
	def := *a.Def
	def.HideComparisons = true
	a.Def = &def

	if officialRead(&a) {
		t.Error("a provider whose terms forbid comparisons is compared")
	}

}
