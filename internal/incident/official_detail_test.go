package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// An incident we learned of from the provider's page says what that page
// called it. "Fireworks AI degraded" with no more is a claim about the whole
// provider; the page said one model. The reader can then find the same entry
// on the provider's own page.
func TestOfficialIncidentNamesWhatThePageCalledIt(t *testing.T) {
	const title = "Service Degradation for Qwen 3.8 Max"

	m := NewManager()

	o := official(status.Degraded)
	o.OfficialTitle = title

	m.Observe(o, at(0))
	m.Observe(o, at(1))

	inc, open := m.Open(7)
	if !open {
		t.Fatal("no incident opened")
	}

	if inc.Detail.OfficialTitle != title {
		t.Errorf("official title = %q, want %q", inc.Detail.OfficialTitle, title)
	}

	if first := inc.Detail.Timeline[0].Text; first != "The official status page lists an incident: “"+title+"”. We show it as degraded." {
		t.Errorf("first timeline line = %q", first)
	}

	if got := Summarise(&inc, at(3)); !strings.HasPrefix(got, "The official Acme status page lists an incident: “"+title+"”. We show it as degraded. Ongoing for ") {
		t.Errorf("summary = %q", got)
	}

	// A title that arrives after the incident opened is kept too, and a
	// later, different one does not replace the first.
	m2 := NewManager()
	m2.Observe(official(status.Degraded), at(0))
	m2.Observe(official(status.Degraded), at(1))
	m2.Observe(o, at(2))

	other := official(status.Degraded)
	other.OfficialTitle = "Something else"
	m2.Observe(other, at(3))

	if inc, _ = m2.Open(7); inc.Detail.OfficialTitle != title {
		t.Errorf("official title after it arrived late = %q, want %q", inc.Detail.OfficialTitle, title)
	}

	// A very long title is cut, so a provider's essay does not fill the page.
	long := official(status.Degraded)
	long.ServiceID, long.OfficialTitle = 8, strings.Repeat("x", 500)
	m.Observe(long, at(0))
	m.Observe(long, at(1))

	if inc, _ = m.Open(8); len([]rune(inc.Detail.OfficialTitle)) > 160 {
		t.Errorf("official title kept %d characters, want at most 160", len([]rune(inc.Detail.OfficialTitle)))
	}
}

// An incident ends at the first reading with no problem. The ten minutes we
// then wait before we close it are our confirmation, not part of the
// provider's outage: they are in neither the end time nor the duration. The
// page stated no window of impact, so the duration says it is as posted (I36).
func TestAnIncidentEndsAtTheFirstGoodReading(t *testing.T) {
	m := NewManager()

	m.Observe(official(status.Degraded), at(0))
	m.Observe(official(status.Degraded), at(1))

	var last []Event

	for i := 30; i <= 40; i++ {
		last = m.Observe(official(status.Operational), at(i))
	}

	if len(last) != 1 || last[0].Kind != Resolved {
		t.Fatalf("events at the close = %s, want one resolved", kinds(last))
	}

	done := last[0].Incident

	if !done.ResolvedAt.Equal(at(30)) {
		t.Errorf("resolved at %v, want the first good reading %v", done.ResolvedAt, at(30))
	}

	if d := done.Duration(at(90)); d != 30*time.Minute {
		t.Errorf("duration = %v, want 30m: the ten minutes of waiting are not outage", d)
	}

	if !strings.Contains(Summarise(&done, at(90)), "The incident lasted 30 min. Start and end are our own readings.") {
		t.Errorf("summary = %q", Summarise(&done, at(90)))
	}

	end := done.Detail.Timeline[len(done.Detail.Timeline)-1]
	if !end.At.Equal(at(40)) || !strings.Contains(end.Text, "Total 30 min.") {
		t.Errorf("closing line = %v %q, want it written at the close with the total of 30 min", end.At, end.Text)
	}
}
