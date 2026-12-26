package incident

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
)

// An incident stays open for ResolveAfter after the first reading with no
// problem, so that a provider that flaps does not open and close an incident
// each minute. In that time the service's status is already operational. The
// incident says so: it is recovering, not ongoing.
func TestAnOpenIncidentSaysWhenItIsRecovering(t *testing.T) {
	m := NewManager()

	m.Observe(official(status.Degraded), at(0))
	m.Observe(official(status.Degraded), at(1))

	inc, open := m.Open(7)
	if !open {
		t.Fatal("no incident opened")
	}

	if inc.Recovering() {
		t.Error("an incident with a problem at its last reading says it is recovering")
	}

	if got := Summarise(&inc, at(3)); !strings.Contains(got, " Ongoing for ") {
		t.Errorf("summary of an ongoing incident = %q", got)
	}

	// The first reading with no problem.
	m.Observe(official(status.Operational), at(5))

	inc, open = m.Open(7)
	if !open {
		t.Fatal("the incident closed at the first good reading")
	}

	if !inc.Recovering() || !inc.Detail.RecoveringSince.Equal(at(5)) {
		t.Errorf("recovering = %v since %v, want true since %v", inc.Recovering(), inc.Detail.RecoveringSince, at(5))
	}

	got := Summarise(&inc, at(7))
	if strings.Contains(got, "ongoing") {
		t.Errorf("summary of a recovering incident still says ongoing: %q", got)
	}

	if !strings.Contains(got, " Our first reading with no problem was at "+at(5).Format("15:04")+" UTC.") || !strings.Contains(got, "The incident closes after 10 min with no problem.") {
		t.Errorf("summary of a recovering incident = %q", got)
	}

	// The problem comes back: it is ongoing again.
	m.Observe(official(status.Degraded), at(7))

	if inc, _ = m.Open(7); inc.Recovering() || !inc.Detail.RecoveringSince.IsZero() {
		t.Errorf("recovering = %v since %v after the problem came back", inc.Recovering(), inc.Detail.RecoveringSince)
	}

	// Ten minutes with no problem close it.
	var last []Event

	for i := 8; i <= 18; i++ {
		last = m.Observe(official(status.Operational), at(i))
	}

	if _, open = m.Open(7); open {
		t.Fatal("the incident is still open after ten minutes with no problem")
	}

	if len(last) != 1 || last[0].Kind != Resolved {
		t.Fatalf("last events = %s, want one resolved", kinds(last))
	}

	if done := last[0].Incident; done.Recovering() || !strings.Contains(Summarise(&done, at(30)), "The incident lasted") {
		t.Errorf("a resolved incident: recovering = %v, summary = %q", done.Recovering(), Summarise(&done, at(30)))
	}
}

// How long there was no problem is not said of time in which nothing was read:
// the reading has a time, and a day where it is not today's.
func TestARecoveryIsSaidByTheTimeOfItsReading(t *testing.T) {
	inc := Incident{StartedAt: at(0), Detail: Detail{RecoveringSince: at(5)}}

	if got, want := inc.FirstWithout(at(9)), "our first reading with no problem was at "+at(5).Format("15:04")+" UTC"; got != want {
		t.Errorf("%q, want %q", got, want)
	}

	inc.Detail.VendorID = "a"

	if got, want := inc.FirstWithout(at(5).AddDate(0, 0, 2)), "our first reading that no longer listed it as open was on "+at(5).Format("2 Jan 2006, 15:04 UTC"); got != strings.Replace(want, ", ", " at ", 1) {
		t.Errorf("%q, want %q", got, want)
	}
}
