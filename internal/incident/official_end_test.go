package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// An incident nobody measured ends when the provider's page says it ended.
// One we measured keeps our own end time, whatever the page says.
func TestAnOfficialIncidentEndsWhenTheProviderSaysUnlessWeMeasuredIt(t *testing.T) {
	const title = "Service Degradation for Qwen 3.8 Max"

	run := func(first Observation, good func(min int) Observation) Incident {
		t.Helper()

		m := NewManager()
		m.Observe(first, at(0))
		m.Observe(first, at(1))

		var last []Event

		for i := 30; i <= 40; i++ {
			last = m.Observe(good(i), at(i))
		}

		if len(last) != 1 || last[0].Kind != Resolved {
			t.Fatalf("events at the close = %s, want one resolved", kinds(last))
		}

		return last[0].Incident
	}

	bad := official(status.Degraded)
	bad.OfficialTitle = title

	// The page's list says it ended at minute 11. We read "no problem" at 30.
	said := func(int) Observation {
		o := official(status.Operational)
		o.OfficialResolvedTitle, o.OfficialResolved = title, at(11)

		return o
	}

	done := run(bad, said)

	if !done.ResolvedAt.Equal(at(11)) || done.Duration(at(99)) != 11*time.Minute {
		t.Errorf("official incident: resolved %v, lasted %v; want the provider's %v and 11m", done.ResolvedAt, done.Duration(at(99)), at(11))
	}

	said1 := 0

	for _, e := range done.Detail.Timeline {
		if strings.Contains(e.Text, "The official status page gives") && strings.Contains(e.Text, "as the end") {
			said1++
		}
	}

	if said1 != 1 {
		t.Errorf("the timeline names the provider's end time %d times, want once: %+v", said1, done.Detail.Timeline)
	}

	// A measured incident: the page's time is not used.
	measured := obs(status.Major, true)

	goodMeasured := func(int) Observation {
		o := obs(status.Operational, true)
		o.OfficialResolvedTitle, o.OfficialResolved = title, at(11)

		return o
	}

	if done = run(measured, goodMeasured); !done.ResolvedAt.Equal(at(30)) {
		t.Errorf("measured incident: resolved %v, want our first good reading %v", done.ResolvedAt, at(30))
	}

	// Times that cannot be true are not used: an end before the incident
	// began, an end after our own first good reading, another incident's.
	for name, o := range map[string]Observation{
		"before it began":        {OfficialResolvedTitle: title, OfficialResolved: at(-5)},
		"after our good reading": {OfficialResolvedTitle: title, OfficialResolved: at(35)},
		"another incident":       {OfficialResolvedTitle: "Something else", OfficialResolved: at(11)},
	} {
		wrong := func(int) Observation {
			g := official(status.Operational)
			g.OfficialResolvedTitle, g.OfficialResolved = o.OfficialResolvedTitle, o.OfficialResolved

			return g
		}

		if done = run(bad, wrong); !done.ResolvedAt.Equal(at(30)) {
			t.Errorf("%s: resolved %v, want our first good reading %v", name, done.ResolvedAt, at(30))
		}
	}
}
