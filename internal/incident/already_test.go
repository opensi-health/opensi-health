package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// vendor is a provider's start long before our first reading.
var vendor = time.Date(2026, 3, 1, 12, 51, 0, 0, time.UTC)

const bahrain = "Amazon EC2 in Bahrain: Increased Error Rates"

// firstSeen is the official reading of a problem on a service first read at
// minute 0.
func firstSeen(started time.Time) Observation {
	o := official(status.Degraded)
	o.OfficialTitle, o.OfficialStarted, o.FirstRead = bahrain, started, at(0)

	return o
}

func openOn(t *testing.T, m *Manager, o Observation, from int) Incident {
	t.Helper()

	m.Observe(o, at(from))

	evs := m.Observe(o, at(from+1))
	if len(evs) != 1 || evs[0].Kind != Opened {
		t.Fatalf("events = %s, want one opened", kinds(evs))
	}

	return evs[0].Incident
}

// noDurationFromOurReading fails when a text of the incident counts time from
// our own first reading.
func noDurationFromOurReading(t *testing.T, inc Incident, now time.Time) {
	t.Helper()

	texts := []string{inc.Summary, Summarise(&inc, now)}
	for _, e := range inc.Detail.Timeline {
		texts = append(texts, e.Text)
	}

	for _, s := range texts {
		for _, bad := range []string{"ongoing for", "lasted", "Total", "Incident opened", "readings in a row"} {
			if strings.Contains(s, bad) {
				t.Errorf("%q in %q", bad, s)
			}
		}
	}
}

func resolve(t *testing.T, m *Manager, from int) Incident {
	t.Helper()

	var last []Event
	for i := from; i <= from+10; i++ {
		last = m.Observe(official(status.Operational), at(i))
	}

	if len(last) != 1 || last[0].Kind != Resolved {
		t.Fatalf("events at the close = %s, want one resolved", kinds(last))
	}

	return last[0].Incident
}

func TestAlreadyOpenAtTheFirstReadingWithAVendorStart(t *testing.T) {
	m := NewManager()
	inc := openOn(t, m, firstSeen(vendor), 0)

	if !inc.Detail.AlreadyOpen || !inc.Detail.VendorStarted.Equal(vendor) || !inc.StartedAt.Equal(at(0)) {
		t.Fatalf("%+v", inc.Detail)
	}

	if got, known := inc.Began(); !known || !got.Equal(vendor) {
		t.Errorf("Began = %v %v", got, known)
	}

	if inc.ShownDuration(at(60)) != at(60).Sub(vendor) || inc.DurationText(at(60)) == "" || inc.Duration(at(60)) != time.Hour {
		t.Errorf("durations: %v %q %v", inc.ShownDuration(at(60)), inc.DurationText(at(60)), inc.Duration(at(60)))
	}

	want := []string{
		"The official status page already listed an incident when we started watching: “" + bahrain + "”. We show it as degraded.",
		"The provider gives 1 Mar 2026, 12:51 UTC as the start.",
	}
	if len(inc.Detail.Timeline) != 2 || inc.Detail.Timeline[0].Text != want[0] || inc.Detail.Timeline[1].Text != want[1] {
		t.Errorf("timeline = %+v", inc.Detail.Timeline)
	}

	if w := "The official Acme status page lists an incident: “" + bahrain + "”. We show it as degraded. " +
		"It was already open when we started watching on 4 Oct 2026. The provider says it started on 1 Mar 2026."; inc.Summary != w {
		t.Errorf("summary = %q", inc.Summary)
	}

	noDurationFromOurReading(t, inc, at(60))

	done := resolve(t, m, 30)

	if !strings.Contains(done.Summary, "It was resolved on 4 Oct 2026.") ||
		strings.Contains(done.Summary, "lasted") || strings.Contains(done.Summary, "ongoing") {
		t.Errorf("resolved summary = %q", done.Summary)
	}

	// The total of a resolved one is counted from the provider's start.
	if last := done.Detail.Timeline[len(done.Detail.Timeline)-1].Text; !strings.Contains(last, "Total "+Human(done.ResolvedAt.Sub(vendor))) {
		t.Errorf("closing line = %q", last)
	}
}

func TestAlreadyOpenWithNoVendorStartHasNoDuration(t *testing.T) {
	m := NewManager()
	inc := openOn(t, m, firstSeen(time.Time{}), 0)

	if !inc.Detail.AlreadyOpen || inc.HasDuration() || inc.ShownDuration(at(60)) != 0 || inc.DurationText(at(60)) != "" {
		t.Fatalf("%+v has %v", inc.Detail, inc.ShownDuration(at(60)))
	}

	if len(inc.Detail.Timeline) != 1 || strings.Contains(inc.Summary, "The provider says") {
		t.Errorf("timeline %+v summary %q", inc.Detail.Timeline, inc.Summary)
	}

	noDurationFromOurReading(t, inc, at(60))

	done := resolve(t, m, 30)
	noDurationFromOurReading(t, done, at(60))

	if done.DurationText(at(60)) != "" || done.AsPosted() || done.ShownDuration(at(60)) != 0 {
		t.Errorf("resolved: %q %v", done.DurationText(at(60)), done.ShownDuration(at(60)))
	}

	if last := done.Detail.Timeline[len(done.Detail.Timeline)-1].Text; last != "Resolved: the official status page has shown no problem for 10 min. We take 14:51 UTC, our first reading with no problem, as the end." {
		t.Errorf("closing line = %q", last)
	}
}

func TestNotAlreadyOpen(t *testing.T) {
	good := official(status.Operational)
	good.FirstRead = at(0)

	m := NewManager()
	m.Observe(good, at(0))

	if inc := openOn(t, m, firstSeen(vendor), 1); inc.Detail.AlreadyOpen || !inc.Detail.VendorStarted.Equal(vendor) {
		t.Errorf("a good reading came first: %+v", inc.Detail)
	}

	// A restart of a long-watched service: the manager has seen nothing, and
	// the first reading is long ago.
	o := firstSeen(vendor)
	o.FirstRead = at(-3 * 24 * 60)

	if inc := openOn(t, NewManager(), o, 0); inc.Detail.AlreadyOpen {
		t.Error("marked already open after a restart")
	}

	// The provider says it began after we first read the page.
	if inc := openOn(t, NewManager(), firstSeen(at(1)), 2); inc.Detail.AlreadyOpen {
		t.Error("marked already open though it began after our first reading")
	}

	// Never read before, or measured by us.
	o = firstSeen(vendor)
	o.FirstRead = time.Time{}

	if inc := openOn(t, NewManager(), o, 0); inc.Detail.AlreadyOpen {
		t.Error("marked already open with no first reading")
	}

	measured := obs(status.Major, true)
	measured.FirstRead = at(0)

	if inc := openOn(t, NewManager(), measured, 0); inc.Detail.AlreadyOpen {
		t.Error("a measured incident marked already open")
	}
}

func longObs(s status.Status) Observation {
	o := official(s)
	o.LongRunning, o.FirstRead = true, at(-9999)

	if s.Bad() {
		o.OfficialTitle, o.OfficialStarted, o.LongRegions = bahrain, vendor, "Bahrain"
	}

	return o
}

func TestAnOpenIncidentMovesToTheLongLane(t *testing.T) {
	m := NewManager()
	old := openOn(t, m, firstSeen(vendor), 0)

	// Stored with a start a fraction of a millisecond off the page's.
	lo := longObs(status.Degraded)
	lo.OfficialStarted = vendor.Add(400 * time.Microsecond)

	evs := m.Observe(lo, at(2))
	if len(evs) != 1 || evs[0].Kind != Updated {
		t.Fatalf("events = %s, want one updated", kinds(evs))
	}

	moved := evs[0].Incident
	if moved.ID != old.ID || !moved.Open() || !moved.Detail.LongRunning || moved.Detail.LongRegions != "Bahrain" {
		t.Fatalf("%+v", moved)
	}

	want := "Open for more than 14 days in Bahrain: now followed as a long-running regional event."
	if last := moved.Detail.Timeline[len(moved.Detail.Timeline)-1].Text; last != want {
		t.Errorf("last line = %q", last)
	}

	if Title(&moved) != "Acme long-running regional event" || !strings.Contains(moved.Summary, "does not count against Acme's status") {
		t.Errorf("title %q summary %q", Title(&moved), moved.Summary)
	}

	if _, ok := m.Open(7); ok {
		t.Error("the service's own lane still holds it")
	}

	if live, ok := m.OpenLong(7); !ok || live.ID != old.ID {
		t.Error("the long lane does not hold it")
	}

	// The main lane, reading no problem, says nothing of it.
	for i := 3; i < 30; i++ {
		if evs := m.Observe(official(status.Operational), at(i)); len(evs) != 0 {
			t.Fatalf("main lane events = %s", kinds(evs))
		}
	}

	// A new event elsewhere opens an incident of its own.
	other := openOn(t, m, firstSeen(at(30)), 31)
	if other.ID == old.ID || other.Detail.LongRunning || other.Detail.AlreadyOpen {
		t.Errorf("the new incident: %+v", other.Detail)
	}
}

func TestASecondEventMovingKeepsTheOlderAndResolvesNothing(t *testing.T) {
	m := NewManager()
	first := openOn(t, m, firstSeen(vendor), 0)
	m.Observe(longObs(status.Degraded), at(2))

	second := openOn(t, m, firstSeen(at(3)), 4)

	lo := longObs(status.Degraded)
	lo.OfficialStarted = at(3)

	evs := m.Observe(lo, at(100))
	if len(evs) != 1 || evs[0].Kind != Updated || evs[0].Incident.ID != second.ID || !evs[0].Incident.Open() {
		t.Fatalf("events = %s", kinds(evs))
	}

	if live, _ := m.OpenLong(7); live.ID != first.ID {
		t.Error("the older one is not the one followed")
	}

	if _, ok := m.Open(7); ok {
		t.Error("the main lane still holds it")
	}

	// Both close when the long-running events are over.
	var last []Event
	for i := 101; i <= 111; i++ {
		last = m.Observe(longObs(status.Operational), at(i))
	}

	if kinds(last) != "resolved,resolved" {
		t.Errorf("events = %s", kinds(last))
	}
}

func TestRestorePutsEachIncidentInItsLane(t *testing.T) {
	m := NewManager()
	m.Restore([]Incident{
		{ID: 3, ServiceID: 7, StartedAt: at(5), Detail: Detail{LongRunning: true}},
		{ID: 1, ServiceID: 7, StartedAt: at(0), Detail: Detail{LongRunning: true}},
		{ID: 2, ServiceID: 7, StartedAt: at(9)},
		{ID: 4, ServiceID: 7, StartedAt: at(9), Detail: Detail{Other: "Acme"}},
	})

	main, _ := m.Open(7)
	long, _ := m.OpenLong(7)
	other, _ := m.OpenOther(7)

	if main.ID != 2 || long.ID != 1 || other.ID != 4 {
		t.Errorf("main %d long %d other %d", main.ID, long.ID, other.ID)
	}
}

func TestALongLaneOpensUnderItsOwnID(t *testing.T) {
	m := NewManager()
	own := openOn(t, m, firstSeen(vendor), 0)

	lo := longObs(status.Degraded)
	lo.OfficialStarted = vendor.Add(-24 * time.Hour)
	long := openOn(t, m, lo, 0)

	if long.ID == own.ID || long.ID != ID(7, at(0).Add(2*time.Second)) || !long.Detail.LongRunning {
		t.Errorf("ids %d %d", own.ID, long.ID)
	}
}

func TestMarkAlreadyOpenRewritesAStoredIncident(t *testing.T) {
	m := NewManager()
	o := firstSeen(vendor)
	o.FirstRead = time.Time{}
	openOn(t, m, o, 0)
	done := resolve(t, m, 30)

	done.Detail.VendorStarted = time.Time{}
	MarkAlreadyOpen(&done, vendor, at(99))

	if !done.Detail.AlreadyOpen || !done.Detail.VendorStarted.Equal(vendor) || done.Detail.Timeline[1].Text != "The provider gives 1 Mar 2026, 12:51 UTC as the start." {
		t.Fatalf("%+v", done.Detail)
	}

	var all []string
	for _, e := range done.Detail.Timeline {
		all = append(all, e.Text)
	}

	joined := strings.Join(all, "\n")
	if strings.Contains(joined, "Incident opened") || strings.Contains(joined, "page reports degraded") ||
		!strings.Contains(joined, "Total "+Human(done.ResolvedAt.Sub(vendor))) {
		t.Errorf("timeline:\n%s", joined)
	}
}
