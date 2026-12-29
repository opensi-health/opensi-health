package incident

import (
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// What our checks find worse than every listed incident is told as soon with
// several listed as with one, once, by one of them, and only that one is given
// the time at that level. No line puts it in the provider's mouth.
func TestI165AWorseLevelIsToldWithSeveralIncidentsListed(t *testing.T) {
	bad := world{page: status.Degraded, calls: status.Degraded}
	worse := world{page: status.Degraded, calls: status.Major}

	told := func(ids uint8) (when []int, k *kept) {
		k = newKept()
		min := 0

		for _, w := range slices.Concat(times(5, bad), times(20, worse), times(20, bad)) {
			w.ids = ids

			for _, e := range k.step(w, true, min) {
				if e.Kind == Updated {
					when = append(when, min)
				}
			}

			min++
		}

		return when, k
	}

	one, _ := told(1)
	if !slices.Equal(one, []int{5, 25}) {
		t.Fatalf("one listed: updates at %v", one)
	}

	for _, ids := range []uint8{3, 7} {
		when, k := told(ids)
		if !slices.Equal(when, one) {
			t.Errorf("ids %d: updates at %v, with one listed at %v", ids, when, one)
		}

		raised := 0

		for _, inc := range k.stored {
			got := LevelsIn([]*Incident{&inc}, at(0), at(60), at(45), nil)

			if inc.Severity != status.Major {
				if !inc.OneLevel() || got.Words() != "degraded for 45 min" {
					t.Errorf("ids %d: another one says %q", ids, got.Words())
				}

				continue
			}

			raised++

			if want := "major outage for 20 min and degraded for 25 min"; got.Words() != want {
				t.Errorf("ids %d: %q, want %q\n%s", ids, got.Words(), want, timeline(inc))
			}

			for _, e := range inc.Detail.Timeline {
				if strings.Contains(e.Text, "major") && !strings.HasPrefix(e.Text, "We now show it as") {
					t.Errorf("ids %d: %q", ids, e.Text)
				}
			}
		}

		if raised != 1 {
			t.Errorf("ids %d: %d raised", ids, raised)
		}
	}
}

// Which one is raised does not go by the order the page lists them in.
func TestI165TheRaisedOneStaysAsTheListIsReordered(t *testing.T) {
	m := NewManager()
	a, b := note("a", "API errors", probe.OfficialDegraded, at(0)), note("b", "Slow responses", probe.OfficialDegraded, at(1))
	run(m, 0, 3, read(status.Degraded, a, b))

	o := obs(status.Major, true)
	o.OfficialBad, o.Listed, o.Notices = true, true, []Notice{b, a}
	evs := run(m, 4, 6, o)

	o.Notices = []Notice{a, b}
	evs = append(evs, run(m, 7, 9, o)...)

	got := only(t, evs, Updated)
	if len(got) != 1 || got[0].Detail.VendorID != "a" || got[0].Current != status.Major {
		t.Errorf("%s: %+v", kinds(evs), got)
	}
}

// One that the page rates as no problem while it still lists it is shown at
// what we see: what our checks find is told by it alone, and no other listed
// one is raised as well.
func TestI165NoSecondIsRaisedBesideOneThePageRatesAsFine(t *testing.T) {
	m := NewManager()
	a, b := note("a", "API errors", probe.OfficialDegraded, at(0)), note("b", "Slow responses", probe.OfficialDegraded, at(1))
	run(m, 0, 3, read(status.Degraded, a, b))

	a.State = probe.OfficialOperational
	o := obs(status.Major, true)
	o.OfficialBad, o.Listed, o.Notices = true, true, []Notice{a, b}

	var raised []string

	for _, e := range run(m, 4, 8, o) {
		if e.Kind == Updated && e.Incident.Current == status.Major {
			raised = append(raised, e.Incident.Detail.VendorID)
		}
	}

	if !slices.Equal(raised, []string{"a"}) {
		t.Errorf("raised: %v, want only the one the page rates as fine", raised)
	}
}
