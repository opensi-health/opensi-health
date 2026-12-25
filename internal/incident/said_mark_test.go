package incident

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Where the page lists several incidents, one keeps its own level while the
// service's differs: the end of the provider's minor mark is still said.
func TestI80TheEndOfTheMinorMarkIsSaidBesideOtherIncidents(t *testing.T) {
	m := NewManager()
	a := note("a", "Slow exports", probe.OfficialDegraded, at(0))
	b := note("b", "Console down", probe.OfficialPartial, at(0))
	a.Impact = probe.ImpactMinor

	opened := byID(only(t, run(m, 0, 1, read(status.Partial, a, b)), Opened))
	if first := opened["a"]; !first.Minor() {
		t.Fatalf("not minor: %+v", first.Detail)
	}

	a.Impact = probe.ImpactHigher
	m.Observe(read(status.Partial, a, b), at(2))

	got, ok := m.Live(opened["a"].ID)
	if !ok || !strings.Contains(story(got), "It is no longer counted as minor.") {
		t.Errorf("story = %q", story(got))
	}
}

// A change of level is written as ShownLine writes a level.
func TestAChangedLevelIsWrittenInLowerCase(t *testing.T) {
	m := NewManager()
	a := note("a", "Errors", probe.OfficialDegraded, at(0))
	inc := only(t, run(m, 0, 1, read(status.Degraded, a)), Opened)[0]

	a.State = probe.OfficialMajor
	run(m, 2, 3, read(status.Major, a))

	if got, _ := m.Live(inc.ID); !strings.Contains(story(got), "We now show it as a major outage.") {
		t.Errorf("story = %q", story(got))
	}
}
