package incident

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Detail.PageMark is what the page itself said: our own checks raise Impact,
// which decides what is counted as minor, and not the page's mark.
func TestI108OurChecksDoNotRaiseThePagesMark(t *testing.T) {
	m := NewManager()
	n := note("a", "Errors", probe.OfficialDegraded, at(0))
	n.Impact = probe.ImpactMinor

	inc := only(t, run(m, 0, 3, read(status.Degraded, n)), Opened)[0]
	if inc.Detail.Impact != probe.ImpactMinor || inc.Detail.PageMark != probe.ImpactMinor {
		t.Fatalf("opened with %q, the page's %q", inc.Detail.Impact, inc.Detail.PageMark)
	}

	o := obs(status.Major, true)
	o.OfficialBad, o.OfficialImpact, o.Listed, o.Notices = true, probe.ImpactMinor, true, []Notice{n}
	run(m, 4, 8, o)

	inc, _ = m.Open(o.ServiceID)
	if inc.Detail.Impact != probe.ImpactHigher || inc.Detail.PageMark != probe.ImpactMinor {
		t.Fatalf("our checks: %q, the page's %q", inc.Detail.Impact, inc.Detail.PageMark)
	}

	// The page's own higher mark is kept, though Impact cannot go higher.
	o.Notices[0].Impact = probe.ImpactHigher
	evs := run(m, 9, 9, o)

	inc, _ = m.Open(o.ServiceID)
	if inc.Detail.PageMark != probe.ImpactHigher || len(evs) != 1 || evs[0].Kind != Noted && evs[0].Kind != Updated {
		t.Errorf("the page's mark is %q, events %v", inc.Detail.PageMark, kinds(evs))
	}

	// And it stays: it is the highest.
	o.Notices[0].Impact = probe.ImpactMinor
	run(m, 10, 11, o)

	if inc, _ = m.Open(o.ServiceID); inc.Detail.PageMark != probe.ImpactHigher {
		t.Errorf("the page's mark is %q", inc.Detail.PageMark)
	}
}

// Of an incident read from a page that names none, the page's mark is kept too,
// and what was stored before a restart is no reading of it.
func TestI108ThePagesMarkOfAnUnnamedIncident(t *testing.T) {
	inc := &Incident{Detail: Detail{PageMark: ImpactUnmarked}}
	o := Observation{Source: SourceOfficial, OfficialBad: true, OfficialImpact: probe.ImpactHigher, Restored: true}

	if pageMarked(inc, o) || inc.Detail.PageMark != ImpactUnmarked {
		t.Errorf("from what was stored: %q", inc.Detail.PageMark)
	}

	o.Restored = false
	if !pageMarked(inc, o) || inc.Detail.PageMark != probe.ImpactHigher {
		t.Errorf("read: %q", inc.Detail.PageMark)
	}
}

// One that was open before the mark was kept takes none: the page may have
// marked it higher than it does now.
func TestI108AnIncidentOpenBeforeTakesNoMark(t *testing.T) {
	m := NewManager()
	n := note("a", "Errors", probe.OfficialDegraded, at(0))
	n.Impact = probe.ImpactMinor

	stored := only(t, run(m, 0, 3, read(status.Degraded, n)), Opened)[0]
	stored.Detail.PageMark = ""

	next := NewManager()
	next.Restore([]Incident{stored})
	run(next, 4, 6, read(status.Degraded, n))

	if inc, ok := next.Open(stored.ServiceID); !ok || inc.Detail.PageMark != "" {
		t.Errorf("open %v, the page's mark %q", ok, inc.Detail.PageMark)
	}
}
