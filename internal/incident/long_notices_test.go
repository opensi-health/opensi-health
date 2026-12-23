package incident

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

var (
	uaeBegan     = time.Date(2026, 3, 1, 12, 51, 0, 0, time.UTC)
	bahrainBegan = time.Date(2026, 3, 2, 14, 30, 0, 0, time.UTC)
)

const (
	uaeTitle     = "Amazon EC2 in UAE: Region Availability"
	bahrainTitle = "Amazon EC2 in Bahrain: Increased Error Rates"
)

func regional(id, title, region string, started time.Time) Notice {
	n := note(id, title, probe.OfficialDegraded, started)
	n.Region = region

	return n
}

// longRead is a reading of the page's long-running events.
func longRead(notices ...Notice) Observation {
	o := read(status.Operational, notices...)
	o.LongRunning, o.FirstRead = true, at(-9999)

	if len(notices) > 0 {
		o.Status, o.OfficialBad = status.Degraded, true
		o.OfficialTitle, o.OfficialStarted, o.LongRegions = notices[0].Title, notices[0].Started, notices[0].Region
	}

	return o
}

func byID(list []Incident) map[string]Incident {
	out := map[string]Incident{}
	for _, inc := range list {
		out[inc.Detail.VendorID] = inc
	}

	return out
}

func sameAsGiven(t *testing.T, inc Incident, title, region string, started time.Time) {
	t.Helper()

	if !inc.Detail.LongRunning || inc.Detail.OfficialTitle != title || inc.Detail.LongRegions != region ||
		!inc.Detail.VendorStarted.Equal(started) {
		t.Errorf("%q in %q from %s (long %v)", inc.Detail.OfficialTitle, inc.Detail.LongRegions, inc.Detail.VendorStarted, inc.Detail.LongRunning)
	}
}

// Each long-running event is an incident of its own, with its own title,
// start and region, and ends on its own.
func TestI47EachLongRunningEventIsItsOwnIncident(t *testing.T) {
	m := NewManager()
	uae, bahrain := regional("u", uaeTitle, "UAE", uaeBegan), regional("b", bahrainTitle, "Bahrain", bahrainBegan)

	opened := byID(only(t, run(m, 0, 1, longRead(uae, bahrain)), Opened))
	if len(opened) != 2 || opened["u"].ID == opened["b"].ID {
		t.Fatalf("opened %+v", opened)
	}

	sameAsGiven(t, opened["u"], uaeTitle, "UAE", uaeBegan)
	sameAsGiven(t, opened["b"], bahrainTitle, "Bahrain", bahrainBegan)

	if first, ok := m.OpenLong(7); !ok || first.ID != opened["u"].ID {
		t.Errorf("the one that began first = %+v", first.Detail)
	}

	done := only(t, run(m, 2, 20, longRead(bahrain)), Resolved)
	if len(done) != 1 || done[0].Detail.VendorID != "u" {
		t.Fatalf("resolved %+v", done)
	}

	if live, ok := m.Live(opened["b"].ID); !ok || !live.Open() {
		t.Error("the other one is gone")
	}
}

// The one incident stored for two events, under a title that counted them,
// is taken up by the event whose start it has; the other gets its own.
func TestI47AStoredPairOfLongEventsIsToldApart(t *testing.T) {
	stored := Incident{
		ID: ID(7, at(-100)), ServiceID: 7, Service: "acme", ServiceName: "Acme", Severity: status.Degraded,
		Current: status.Degraded, StartedAt: at(-100),
		Detail: Detail{Source: SourceOfficial, LongRunning: true, LongRegions: "Bahrain and UAE",
			VendorStarted: bahrainBegan, OfficialTitle: bahrainTitle + " (and 1 more event)"},
	}

	m := NewManager()
	m.Restore([]Incident{stored})

	evs := run(m, 0, 2, longRead(regional("u", uaeTitle, "UAE", uaeBegan), regional("b", bahrainTitle, "Bahrain", bahrainBegan)))

	opened := only(t, evs, Opened)
	if len(opened) != 1 || len(only(t, evs, Resolved)) != 0 {
		t.Fatalf("events %+v", evs)
	}

	sameAsGiven(t, opened[0], uaeTitle, "UAE", uaeBegan)

	old, ok := m.Live(stored.ID)
	if !ok {
		t.Fatal("the stored incident is gone")
	}

	sameAsGiven(t, old, bahrainTitle, "Bahrain", bahrainBegan)
}

// An event that becomes long-running while we follow it keeps its incident.
func TestI47AnEventThatGrowsOldKeepsItsIncident(t *testing.T) {
	m := NewManager()
	uae := regional("u", uaeTitle, "UAE", uaeBegan)

	own := only(t, run(m, 0, 1, read(status.Degraded, uae)), Opened)[0]
	evs := run(m, 2, 3, longRead(uae))

	live, ok := m.Live(own.ID)
	if !ok || len(only(t, evs, Opened)) != 0 {
		t.Fatalf("events %+v", evs)
	}

	sameAsGiven(t, live, uaeTitle, "UAE", uaeBegan)

	if _, open := m.Open(7); open {
		t.Error("it still counts against the service")
	}
}
