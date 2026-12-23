package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A part turned red fifteen minutes before the notice was posted. The start
// that is shown is our own reading, so the duration is not "as posted".
func TestADurationFromOurOwnStartIsNotAsPosted(t *testing.T) {
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	m := NewManager()

	var last Incident

	for i := range 45 {
		o := Observation{ServiceID: 1, Name: "X", Status: status.Operational, Source: SourceOfficial, Listed: true, Fresh: true}
		if i >= 5 && i < 40 {
			o.Status, o.OfficialBad = status.Partial, true
		}

		if i >= 20 && i < 40 {
			o.Notices = []Notice{{Notice: probe.Notice{ID: "a", Title: "API errors", State: probe.OfficialPartial, Started: at.Add(20 * time.Minute)}}}
		}

		if i >= 40 {
			o.Ended = []EndedNotice{{Ended: probe.Ended{ID: "a", Title: "API errors", Started: at.Add(20 * time.Minute), End: at.Add(39 * time.Minute)}}}
		}

		for _, e := range m.Observe(o, at.Add(time.Duration(i)*time.Minute)) {
			last = e.Incident
		}
	}

	if last.Open() || !last.CountStart().Equal(at.Add(5*time.Minute)) {
		t.Fatalf("open %v, start %v", last.Open(), last.CountStart())
	}

	if last.AsPosted() || strings.Contains(last.Summary, "as posted") {
		t.Errorf("34 minutes from our own reading are said to be as posted: %s", last.Summary)
	}
}
