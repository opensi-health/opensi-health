package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// restart is a new process that took up what the events so far stored.
func restart(t *testing.T, events []Event) *Manager {
	t.Helper()

	stored := map[uint64]Incident{}
	for _, e := range events {
		stored[e.Incident.ID] = e.Incident
	}

	var list []Incident
	for _, inc := range stored {
		list = append(list, inc)
	}

	m := NewManager()
	m.Restore(list)

	return m
}

// follow reads once a minute in [from, to) and returns every event.
func followed(m *Manager, o Observation, from, to int) []Event {
	var out []Event

	for i := from; i < to; i++ {
		out = append(out, m.Observe(o, at(i))...)
	}

	return out
}

func resolvedAt(events []Event) (at time.Time, end Incident) {
	for _, e := range events {
		if e.Kind == Resolved {
			return e.At, e.Incident
		}
	}

	return time.Time{}, Incident{}
}

// The first reading with no problem is the end of an incident. A restart
// while we wait to be sure of it does not move it, nor the alert.
func TestARestartKeepsWhenARecoveryBegan(t *testing.T) {
	bad := official(status.Partial)
	good := official(status.Operational)

	m := NewManager()
	before := followed(m, bad, 0, 5)
	before = append(before, followed(m, good, 5, 8)...)

	for _, e := range before[1:] {
		if !e.Silent() {
			t.Errorf("a %s event while recovering would alert", e.Kind)
		}
	}

	m = restart(t, before)

	// What was stored of the page before the restart is no reading of it.
	stored := bad
	stored.Restored = true
	m.Observe(stored, at(9))

	when, inc := resolvedAt(followed(m, good, 10, 30))
	if !when.Equal(at(15)) || !inc.ResolvedAt.Equal(at(5)) {
		t.Errorf("resolved at %v with end %v, want at %v with end %v", when, inc.ResolvedAt, at(15), at(5))
	}

	if last := inc.Detail.Timeline[len(inc.Detail.Timeline)-1].Text; !strings.Contains(last, at(5).Format("15:04")+" UTC, our first reading") {
		t.Errorf("last line = %q", last)
	}
}

func TestAProblemBackAfterARestartIsTheSameIncident(t *testing.T) {
	bad := official(status.Partial)
	good := official(status.Operational)
	m := NewManager()
	before := followed(m, bad, 0, 5)
	before = append(before, followed(m, good, 5, 8)...)

	m = restart(t, before)
	after := followed(m, good, 9, 10)
	after = append(after, followed(m, bad, 10, 12)...)

	inc, open := m.Open(7)
	if !open || inc.ID != before[0].Incident.ID || inc.Recovering() || len(after) == 0 {
		t.Fatalf("open = %v, incident = %+v", open, inc)
	}

	// That it came back is stored: the next restart does not end it at the
	// recovery that did not last.
	m = restart(t, append(before, after...))
	m.Observe(good, at(20))

	if inc, open = m.Open(7); !open || !inc.Detail.RecoveringSince.Equal(at(20)) {
		t.Errorf("open = %v, recovering since %v, want %v", open, inc.Detail.RecoveringSince, at(20))
	}
}

// Where nothing was read for as long as the wait itself, it is waited again
// with readings; the end stays at the first one with no problem.
func TestAfterALongStopTheWaitIsReadAgain(t *testing.T) {
	good := official(status.Operational)
	m := NewManager()
	before := followed(m, official(status.Partial), 0, 5)
	before = append(before, followed(m, good, 5, 7)...)

	when, inc := resolvedAt(followed(restart(t, before), good, 60, 90))
	if !when.Equal(at(70)) || !inc.ResolvedAt.Equal(at(5)) {
		t.Errorf("resolved at %v with end %v, want at %v with end %v", when, inc.ResolvedAt, at(70), at(5))
	}

	// The incident says that readings are missing between the two.
	said := 0

	for _, e := range inc.Detail.Timeline {
		if e.Text == "We restarted in between, and may have missed some readings." && e.At.Equal(at(60)) {
			said++
		}
	}

	if said != 1 {
		t.Errorf("the timeline says %d times that we restarted: %+v", said, inc.Detail.Timeline)
	}
}

// The same for an incident followed by the page's own id.
func TestARestartKeepsWhenANamedIncidentWasGone(t *testing.T) {
	m := NewManager()
	listed := read(status.Partial, note("a", "Errors", probe.OfficialPartial, at(0)))
	gone := read(status.Operational)

	before := followed(m, listed, 0, 5)
	before = append(before, followed(m, gone, 5, 8)...)

	when, inc := resolvedAt(followed(restart(t, before), gone, 10, 30))
	if !when.Equal(at(15)) || !inc.ResolvedAt.Equal(at(5)) {
		t.Errorf("resolved at %v with end %v, want at %v with end %v", when, inc.ResolvedAt, at(15), at(5))
	}

	// Listed again, and that is stored.
	m = restart(t, before)
	after := followed(m, listed, 10, 11)

	if len(after) != 1 || after[0].Incident.Recovering() || !after[0].Silent() {
		t.Errorf("events when listed again = %+v", after)
	}
}

// A row written before every change was stored may still say that a problem
// was gone that had come back since: nothing ends at that time.
func TestAnOlderRowsRecoveryIsNotTakenUp(t *testing.T) {
	good := official(status.Operational)

	for name, first := range map[string]Observation{
		"one":   official(status.Partial),
		"named": read(status.Partial, note("a", "Errors", probe.OfficialPartial, at(0))),
	} {
		m := NewManager()
		before := followed(m, first, 0, 5)

		if name == "named" {
			good = read(status.Operational)
		}

		before = append(before, followed(m, good, 5, 7)...)

		row := before[len(before)-1].Incident
		if !row.Detail.RecoverySaved {
			t.Errorf("%s: the row does not say that its recovery is kept", name)
		}

		row.Detail.RecoverySaved = false

		// What the pages show at once after a start.
		if shown := row; !Relabel(&shown) || shown.Recovering() || Relabel(&shown) {
			t.Errorf("%s: shown as recovering since %v", name, shown.Detail.RecoveringSince)
		}

		m = NewManager()
		m.Restore([]Incident{row})

		if inc, open := m.Open(7); !open || inc.Recovering() {
			t.Errorf("%s: open = %v, recovering since %v", name, open, inc.Detail.RecoveringSince)
		}

		when, inc := resolvedAt(followed(m, good, 100, 120))
		if !when.Equal(at(110)) || !inc.ResolvedAt.Equal(at(100)) {
			t.Errorf("%s: resolved at %v with end %v, want at %v with end %v", name, when, inc.ResolvedAt, at(110), at(100))
		}
	}
}

// What a page still lists beside it is no part of what is said of the
// incident that is gone.
func TestTheLineAboutARestartHoldsBesideAnotherIncident(t *testing.T) {
	m := NewManager()
	both := read(status.Partial, note("a", "Errors", probe.OfficialPartial, at(0)), note("b", "Slow", probe.OfficialPartial, at(0)))
	other := read(status.Partial, note("b", "Slow", probe.OfficialPartial, at(0)))

	before := followed(m, both, 0, 5)
	before = append(before, followed(m, other, 5, 7)...)

	_, inc := resolvedAt(followed(restart(t, before), other, 60, 90))
	if inc.Detail.OfficialTitle != "Errors" || !inc.ResolvedAt.Equal(at(5)) {
		t.Fatalf("resolved %q with end %v", inc.Detail.OfficialTitle, inc.ResolvedAt)
	}

	for _, e := range inc.Detail.Timeline {
		if e.At.After(at(5)) && strings.Contains(e.Text, "no problem") {
			t.Errorf("while another is listed: %q", e.Text)
		}
	}
}
