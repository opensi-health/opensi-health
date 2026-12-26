package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

func note(id, title, state string, started time.Time) Notice {
	return Notice{Notice: probe.Notice{ID: id, Title: title, State: state, Started: started, Impact: probe.ImpactHigher}}
}

// read is one reading of a page that lists its incidents.
func read(s status.Status, notices ...Notice) Observation {
	o := official(s)
	o.Listed, o.Notices = true, notices

	return o
}

// run observes o from minute from to minute to and returns the events.
func run(m *Manager, from, to int, o Observation) []Event {
	var out []Event

	for i := from; i <= to; i++ {
		out = append(out, m.Observe(o, at(i))...)
	}

	return out
}

func only(t *testing.T, evs []Event, kind EventKind) []Incident {
	t.Helper()

	var out []Incident

	for _, e := range evs {
		if e.Kind == kind {
			out = append(out, e.Incident)
		}
	}

	return out
}

func story(inc Incident) string {
	var out []string
	for _, e := range inc.Detail.Timeline {
		out = append(out, e.Text)
	}

	return strings.Join(out, "\n")
}

// Each incident of the page is one of ours: a second one opens beside the
// first, with its own title, severity, start and ID, and closes on its own at
// the provider's end time.
func TestI100TwoNoticesEachOpenAndResolveOnTheirOwn(t *testing.T) {
	m := NewManager()
	a := note("a", "API errors", probe.OfficialDegraded, at(-30))
	b := note("b", "Console down", probe.OfficialMajor, at(2))

	first := only(t, run(m, 0, 1, read(status.Degraded, a)), Opened)
	second := only(t, run(m, 2, 3, read(status.Major, a, b)), Opened)

	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("opened %d then %d, want one each", len(first), len(second))
	}

	one, two := first[0], second[0]
	if one.ID == two.ID || one.Detail.VendorID != "a" || two.Detail.VendorID != "b" {
		t.Fatalf("ids %d/%q and %d/%q", one.ID, one.Detail.VendorID, two.ID, two.Detail.VendorID)
	}

	if one.Severity != status.Degraded || two.Severity != status.Major || two.Detail.OfficialTitle != "Console down" {
		t.Errorf("severities %v and %v, title %q", one.Severity, two.Severity, two.Detail.OfficialTitle)
	}

	// The most severe is the one shown, and the first keeps its own severity.
	if shown, _ := m.Open(7); shown.ID != two.ID {
		t.Errorf("shown %q, want the most severe", shown.Detail.OfficialTitle)
	}

	if live, _ := m.Live(one.ID); live.Severity != status.Degraded || live.Detail.OfficialTitle != "API errors" {
		t.Errorf("the first became %v %q", live.Severity, live.Detail.OfficialTitle)
	}

	// The second is resolved by the page at minute 9; the first stays.
	o := read(status.Degraded, a)
	o.Ended = []EndedNotice{{Ended: probe.Ended{ID: "b", Title: "Console down", Started: at(2), End: at(9)}}}

	done := only(t, m.Observe(o, at(12)), Resolved)
	if len(done) != 1 || done[0].ID != two.ID || !done[0].ResolvedAt.Equal(at(9)) || !done[0].Detail.StillBad {
		t.Fatalf("resolved = %+v", done)
	}

	if done[0].Detail.DurationSource != DurationPosted || done[0].DurationText(at(99)) != "7 min (as posted)" {
		t.Errorf("source %q, %q", done[0].Detail.DurationSource, done[0].DurationText(at(99)))
	}

	// The first leaves the list with no end given: our own reading, after ten
	// minutes, and said to be.
	done = only(t, run(m, 20, 30, read(status.Operational)), Resolved)
	if len(done) != 1 || done[0].ID != one.ID || !done[0].ResolvedAt.Equal(at(20)) {
		t.Fatalf("resolved = %+v", done)
	}

	if done[0].Detail.DurationSource != DurationRead || done[0].AsPosted() || done[0].Detail.StillBad ||
		!strings.Contains(done[0].Summary, "The end is our own reading.") {
		t.Errorf("source %q, summary %q", done[0].Detail.DurationSource, done[0].Summary)
	}

	// From the provider's start, half an hour before we read it.
	if done[0].ShownDuration(at(99)) != 50*time.Minute || done[0].Duration(at(99)) != 50*time.Minute {
		t.Errorf("shown %v, counted %v, want 50m", done[0].ShownDuration(at(99)), done[0].Duration(at(99)))
	}
}

func TestI101ARenameAndABackdatedStartAreFollowed(t *testing.T) {
	m := NewManager()
	m.Observe(read(status.Degraded, note("a", "Errors", probe.OfficialDegraded, at(0))), at(0))
	opened := only(t, m.Observe(read(status.Degraded, note("a", "Errors", probe.OfficialDegraded, at(0))), at(1)), Opened)

	evs := m.Observe(read(status.Degraded, note("a", "Login errors in Europe", probe.OfficialDegraded, at(-45))), at(2))
	if kinds(evs) != "noted" {
		t.Fatalf("events = %q", kinds(evs))
	}

	inc := evs[0].Incident
	if inc.ID != opened[0].ID || inc.Detail.OfficialTitle != "Login errors in Europe" || !strings.Contains(inc.Summary, "“Login errors in Europe”") {
		t.Errorf("title %q, summary %q", inc.Detail.OfficialTitle, inc.Summary)
	}

	if !strings.Contains(story(inc), "The provider renamed it: “Login errors in Europe”.") ||
		!strings.Contains(story(inc), "The provider now gives 4 Oct 2026, 13:36 UTC as the start.") {
		t.Errorf("timeline:\n%s", story(inc))
	}

	if began, _ := inc.Began(); !began.Equal(at(-45)) || !inc.StartedAt.Equal(at(0)) {
		t.Errorf("began %v, read %v", began, inc.StartedAt)
	}

	if !strings.Contains(inc.Summary, "The provider gives 13:36 UTC as the start; we first read it at 14:21 UTC.") {
		t.Errorf("summary = %q", inc.Summary)
	}

	// A start after our own reading is not taken.
	evs = m.Observe(read(status.Degraded, note("a", "Login errors in Europe", probe.OfficialDegraded, at(600))), at(3))
	if began, _ := evs[0].Incident.Began(); !began.Equal(at(0)) {
		t.Errorf("began %v, want our reading", began)
	}
}

// A component shown as working does not end an incident whose notice is open.
func TestI102AGreenComponentDoesNotEndAnOpenNotice(t *testing.T) {
	m := NewManager()
	a := note("a", "Errors", probe.OfficialDegraded, at(0))
	run(m, 0, 1, read(status.Degraded, a))

	if evs := run(m, 2, 60, read(status.Operational, a)); kinds(evs) != "noted" {
		t.Fatalf("events = %q, want the one line that says so", kinds(evs))
	}

	inc, open := m.Open(7)
	if !open || inc.Recovering() || !strings.Contains(story(inc), "still lists this incident as open") {
		t.Errorf("open %v, recovering %v:\n%s", open, inc.Recovering(), story(inc))
	}
}

// A notice that opens again under the same id reopens our incident, and the
// time between is not counted, also after a restart.
func TestI103AReopenedNoticeReopensTheIncident(t *testing.T) {
	a := note("a", "Errors", probe.OfficialDegraded, at(0))

	for _, restart := range []bool{false, true} {
		m := NewManager()
		run(m, 0, 1, read(status.Degraded, a))

		o := read(status.Operational)
		o.Ended = []EndedNotice{{Ended: probe.Ended{ID: "a", Title: "Errors", Started: at(0), End: at(30)}}}

		closed := only(t, m.Observe(o, at(31)), Resolved)
		if len(closed) != 1 {
			t.Fatalf("closed = %+v", closed)
		}

		if restart {
			m = NewManager()
			m.Restore(closed)
		}

		// Open again 110 minutes after it closed.
		if evs := run(m, 140, 140, read(status.Degraded, a)); len(evs) != 0 {
			t.Fatalf("one reading gave %q", kinds(evs))
		}

		evs := m.Observe(read(status.Degraded, a), at(141))
		if kinds(evs) != "updated" || !evs[0].Reopened {
			t.Fatalf("restart %v: events = %q, want the incident taken up and said to be open again", restart, kinds(evs))
		}

		inc := evs[0].Incident
		if inc.ID != closed[0].ID || !inc.Open() || !strings.Contains(story(inc), "open again") {
			t.Fatalf("restart %v: %+v", restart, inc)
		}

		if got := inc.DurationText(at(255)); got != "2 periods, 2 h 25 min in all" {
			t.Errorf("restart %v: duration %q", restart, got)
		}

		if inc.Duration(at(255)) != 145*time.Minute {
			t.Errorf("restart %v: counted %v", restart, inc.Duration(at(255)))
		}
	}
}

// A restart does not open, or alert, the same incident again. One stored
// before the provider's id was kept takes it from the same notice.
func TestI100RestoredIncidentsAreMatchedNotOpenedAgain(t *testing.T) {
	a := note("a", "Errors", probe.OfficialDegraded, at(0))

	for _, keepID := range []bool{true, false} {
		m := NewManager()
		stored := only(t, run(m, 0, 1, read(status.Degraded, a)), Opened)[0]

		if !keepID {
			stored.Detail.VendorID, stored.Detail.VendorStarted = "", time.Time{}
		}

		m = NewManager()
		m.Restore([]Incident{stored})

		evs := run(m, 10, 14, read(status.Degraded, a))
		for _, e := range evs {
			if e.Kind != Noted {
				t.Fatalf("id kept %v: events = %q", keepID, kinds(evs))
			}
		}

		inc, _ := m.Open(7)
		if inc.ID != stored.ID || inc.Detail.VendorID != "a" {
			t.Errorf("id kept %v: open = %d %q", keepID, inc.ID, inc.Detail.VendorID)
		}
	}
}

// A problem a page reports with no incident listed opens one, which takes up
// the notice when the page lists it.
func TestAComponentProblemTakesUpTheNoticeThatFollows(t *testing.T) {
	m := NewManager()
	bare := read(status.Partial)

	first := only(t, run(m, 0, 1, bare), Opened)[0]
	if first.Detail.VendorID != "" {
		t.Fatalf("vendor id %q", first.Detail.VendorID)
	}

	if evs := run(m, 2, 3, read(status.Partial, note("a", "Errors", probe.OfficialDegraded, at(0)))); len(only(t, evs, Opened)) != 0 {
		t.Fatalf("a twin opened: %q", kinds(evs))
	}

	if inc, _ := m.Open(7); inc.ID != first.ID || inc.Detail.VendorID != "a" || inc.Detail.OfficialTitle != "Errors" {
		t.Errorf("open = %+v", inc.Detail)
	}
}

// Another product's incident and the service's own, on one page, are followed
// apart, each by its id.
func TestNoticesOfTwoProductsOnOnePage(t *testing.T) {
	m := NewManager()
	own := read(status.Degraded, note("a", "API errors", probe.OfficialDegraded, at(0)))
	other := read(status.Partial, note("x", "Console errors", probe.OfficialPartial, at(0)), note("y", "Add-in down", probe.OfficialMajor, at(0)))
	other.Other = "Acme"

	var opened []Incident

	for i := range 2 {
		opened = append(opened, only(t, m.Observe(own, at(i)), Opened)...)
		opened = append(opened, only(t, m.Observe(other, at(i)), Opened)...)
	}

	ids := map[uint64]bool{}
	for _, inc := range opened {
		ids[inc.ID] = true
	}

	if len(opened) != 3 || len(ids) != 3 {
		t.Fatalf("opened %d with %d ids", len(opened), len(ids))
	}

	other.Notices = other.Notices[:1]

	done := only(t, run(m, 5, 20, other), Resolved)
	if len(done) != 1 || done[0].Detail.VendorID != "y" || done[0].Detail.Other != "Acme" {
		t.Fatalf("resolved = %+v", done)
	}

	if inc, _ := m.Open(7); inc.Detail.VendorID != "a" {
		t.Errorf("the service's own = %+v", inc.Detail)
	}
}

// The page's own words are quoted as its own, and our label is named as ours.
func TestI104TheSummaryQuotesThePageAndNamesOurLabel(t *testing.T) {
	m := NewManager()
	o := read(status.Partial, note("a", "Errors", probe.OfficialPartial, at(0)))
	o.Headline = "Major service outage"

	inc := only(t, run(m, 0, 1, o), Opened)[0]

	want := "The official Acme status page says: “Major service outage”. Its incident: “Errors”. We show it as a partial outage. Ongoing for 1 min."
	if inc.Summary != want {
		t.Errorf("summary = %q", inc.Summary)
	}
}

// A title we build from the provider's name and the parts it names changes
// without a rename.
func TestI101APartAddedToATitleIsNotARename(t *testing.T) {
	m := NewManager()
	a := note("a", "Workers: Delays", probe.OfficialDegraded, at(0))
	a.Name = "Delays"
	run(m, 0, 1, read(status.Degraded, a))

	a.Title = "Workers, Queues: Delays"

	evs := m.Observe(read(status.Degraded, a), at(2))
	if inc := evs[0].Incident; inc.Detail.OfficialTitle != a.Title || strings.Contains(story(inc), "renamed") {
		t.Errorf("title %q:\n%s", inc.Detail.OfficialTitle, story(inc))
	}
}

// A close and a reopening that fell between two of our readings, or before
// the first, are taken from the page's own updates, and not counted.
func TestI106ThePagesOwnStretchesAreCounted(t *testing.T) {
	earlier, since := []probe.Span{{From: at(-300), To: at(-240)}}, at(-5)

	for _, open := range []bool{true, false} {
		m := NewManager()
		m.Observe(read(status.Operational), at(-2))

		a := note("a", "Errors", probe.OfficialDegraded, at(-300))
		if open {
			a.Earlier, a.Since = earlier, since
		}

		run(m, 0, 1, read(status.Degraded, a))

		o := read(status.Operational)
		o.Ended = []EndedNotice{{Ended: probe.Ended{ID: "a", Title: "Errors", Started: at(-300), End: at(30), Earlier: earlier, Since: since}}}

		done := only(t, m.Observe(o, at(31)), Resolved)
		if len(done) != 1 || done[0].Duration(at(40)) != 95*time.Minute || done[0].DurationText(at(40)) != "2 periods, 1 h 35 min in all" {
			t.Errorf("open %v: %+v", open, done)
		}
	}
}

// A restart keeps the worst level of an open incident and not its last one:
// an easier first reading is noted and alerts nobody. What comes after it is
// news again, and so is a worse level at once.
func TestTheFirstReadingAfterARestartIsNoNewsWhenItIsEasier(t *testing.T) {
	const degraded, partial, major = status.Degraded, status.Partial, status.Major

	listed := func(s status.Status) Observation {
		return read(s, note("a", "Errors", map[status.Status]string{
			degraded: probe.OfficialDegraded, partial: probe.OfficialPartial, major: probe.OfficialMajor}[s], at(0)))
	}
	measured := func(s status.Status) Observation {
		return Observation{ServiceID: 7, Service: "acme", Name: "Acme", Status: s, HasSuccess: true, Success: 0.5, Fresh: true}
	}
	named := Incident{ID: 1, ServiceID: 7, Service: "acme", ServiceName: "Acme", StartedAt: at(0), Severity: partial, Current: partial,
		Detail: Detail{Source: SourceOfficial, VendorID: "a", OfficialTitle: "Errors", VendorStarted: at(0), Impact: probe.ImpactHigher}}
	ours := Incident{ID: 1, ServiceID: 7, Service: "acme", ServiceName: "Acme", StartedAt: at(0), Severity: partial, Current: partial}

	for name, c := range map[string]struct {
		stored Incident
		read   func(status.Status) Observation
	}{"on the page": {named, listed}, "measured": {ours, measured}} {
		m := NewManager()
		m.Restore([]Incident{c.stored})

		for i, s := range []struct {
			level status.Status
			want  string
		}{{degraded, "noted"}, {degraded, ""}, {partial, "updated"}, {degraded, "updated"}, {major, "updated"}} {
			evs := m.Observe(c.read(s.level), at(10+i))
			if s.want == "" && loud(evs) == 0 {
				continue
			}

			if kinds(evs) != s.want {
				t.Errorf("%s, reading %d (%v): events = %q, want %q", name, i, s.level, kinds(evs), s.want)
			}
		}

		if inc, _ := m.Open(7); inc.Current != major {
			t.Errorf("%s: shown as %v", name, inc.Current)
		}

		m = NewManager()
		m.Restore([]Incident{c.stored})

		if evs := m.Observe(c.read(major), at(10)); kinds(evs) != "updated" {
			t.Errorf("%s: a worse first reading gave %q", name, kinds(evs))
		}
	}
}

// I164: an incident kept by its link before the page's own id was read is the
// same incident, open or closed a moment ago, and is not opened again.
func TestI164AnIncidentKeptByItsLinkIsTheOneOfThePagesID(t *testing.T) {
	const link = "https://status.x.ai/cloud-agents/ps_1"

	m := NewManager()
	stored := only(t, run(m, 0, 1, read(status.Degraded, note(link, "Errors", probe.OfficialDegraded, at(0)))), Opened)[0]

	m = NewManager()
	m.Restore([]Incident{stored})

	by := note("ps_1", "Errors", probe.OfficialDegraded, at(0))
	if evs := run(m, 10, 14, read(status.Degraded, by)); len(only(t, evs, Opened)) != 0 || len(only(t, evs, Resolved)) != 0 {
		t.Fatalf("events = %q", kinds(evs))
	}

	if inc, _ := m.Open(7); inc.ID != stored.ID || inc.Detail.VendorID != "ps_1" {
		t.Errorf("open = %d %q, want %d by the page's id", inc.ID, inc.Detail.VendorID, stored.ID)
	}

	// Another incident of the page is another one.
	if evs := run(m, 15, 18, read(status.Degraded, by, note("ps_11", "More errors", probe.OfficialDegraded, at(15)))); len(only(t, evs, Opened)) != 1 {
		t.Errorf("events = %q, want one opened", kinds(evs))
	}
}

// I164: one that was kept once for each part before the page's own id was read
// is over for each when the page says so, and not while the page still lists it.
func TestI164IncidentsKeptForEachPartLastAsLongAsThePagesOne(t *testing.T) {
	const page = "https://status.x.ai/"

	m := NewManager()
	stored := only(t, run(m, 0, 1, read(status.Degraded,
		note(page+"desktop/ps_1", "Errors", probe.OfficialDegraded, at(0)),
		note(page+"cloud-agents/ps_1", "Errors", probe.OfficialDegraded, at(0)),
		note(page+"cli/ps_1", "Errors", probe.OfficialDegraded, at(0)))), Opened)

	if len(stored) != 3 {
		t.Fatalf("%d stored, want 3", len(stored))
	}

	m = NewManager()
	m.Restore(stored)

	if evs := run(m, 10, 40, read(status.Degraded, note("ps_1", "Errors", probe.OfficialDegraded, at(0)))); loud(evs) != 0 {
		t.Fatalf("while the page lists it: events = %q", kinds(evs))
	}

	// Another restart: each is kept by the page's id now.
	var kept []Incident
	for _, i := range stored {
		inc, ok := m.Live(i.ID)
		if !ok || inc.Detail.VendorID != "ps_1" || inc.Recovering() {
			t.Fatalf("%d = %v %+v", i.ID, ok, inc.Detail)
		}

		kept = append(kept, inc)
	}

	m = NewManager()
	m.Restore(kept)

	if evs := run(m, 41, 60, read(status.Degraded, note("ps_1", "Errors", probe.OfficialDegraded, at(0)))); loud(evs) != 0 {
		t.Fatalf("after a restart: events = %q", kinds(evs))
	}

	if evs := only(t, run(m, 61, 80, read(status.Operational)), Resolved); len(evs) != 3 {
		t.Errorf("%d resolved, want each once", len(evs))
	}
}
