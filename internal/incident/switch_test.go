package incident

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// stored is an open incident kept before the provider's id was.
func stored() Incident {
	return Incident{
		ID: 7, ServiceID: 7, Service: "acme", ServiceName: "Acme", Severity: status.Partial, Current: status.Partial, StartedAt: at(-60),
		Detail: Detail{Source: SourceOfficial, OfficialTitle: "API errors", VendorStarted: at(-61), MinSuccess: 1},
	}
}

func loud(evs []Event) (n int) {
	for _, e := range evs {
		if !e.Silent() {
			n++
		}
	}

	return n
}

// The version before this one kept one incident for a page. What else the
// page already listed opens at the switch with no alert, and no alert says
// that it ended. One that is posted later alerts, and so does one that gets
// worse.
func TestI111WhatAPageAlreadyListedAtTheSwitchAlertsNobody(t *testing.T) {
	m := NewManager()
	m.Restore([]Incident{stored()})

	o := official(status.Partial)
	a := note("a", "API errors", probe.OfficialPartial, at(-61))
	b := note("b", "Console slow", probe.OfficialDegraded, at(-30))
	c := note("c", "Batch slow", probe.OfficialDegraded, at(-20))

	first := run(m, 0, 3, read(status.Partial, a, b, c))
	if got := only(t, first, Opened); len(got) != 2 || loud(first) != 0 {
		t.Fatalf("at the switch: %d opened, %d alerts; want 2 and none", len(got), loud(first))
	}

	later := run(m, 4, 5, read(status.Partial, a, b, c, note("d", "Search down", probe.OfficialPartial, at(4))))
	if len(only(t, later, Opened)) != 1 || loud(later) != 1 {
		t.Errorf("one posted later: %d alerts, want 1", loud(later))
	}

	b.State = probe.OfficialMajor
	if worse := run(m, 6, 6, read(status.Major, a, b, c, note("d", "Search down", probe.OfficialPartial, at(4)))); loud(worse) != 1 {
		t.Errorf("one that got worse: %d alerts, want 1", loud(worse))
	}

	// b was told of when it got worse, so its end is too; c never was.
	o.Status, o.Listed = status.Partial, true
	o.Notices = []Notice{a, note("d", "Search down", probe.OfficialPartial, at(4))}

	over := run(m, 7, 20, o)
	if len(only(t, over, Resolved)) != 2 || loud(over) != 1 {
		t.Errorf("at the end: %d resolved, %d alerts; want 2 and 1", len(only(t, over, Resolved)), loud(over))
	}
}

// A stored incident with no id was matched to one of the page's: that its
// title or start differs does not mean that the provider changed it.
func TestAStoredIncidentIsNotSaidToBeRenamedAtTheSwitch(t *testing.T) {
	for name, n := range map[string]Notice{
		"another title": note("a", "API errors in one region", probe.OfficialPartial, at(-61)),
		"another start": note("a", "API errors", probe.OfficialPartial, at(-90)),
	} {
		m := NewManager()
		m.Restore([]Incident{stored()})

		evs := run(m, 0, 1, read(status.Partial, n))
		if len(evs) == 0 || loud(evs) != 0 {
			t.Fatalf("%s: %d events, %d alerts", name, len(evs), loud(evs))
		}

		if got := story(evs[len(evs)-1].Incident); strings.Contains(got, "renamed") || strings.Contains(got, "now gives") {
			t.Errorf("%s: %s", name, got)
		}

		// From then on it is the provider's own change.
		n.Title = "Renamed by the page"
		if got := story(run(m, 2, 2, read(status.Partial, n))[0].Incident); !strings.Contains(got, "The provider renamed it") {
			t.Errorf("%s, renamed later: %s", name, got)
		}
	}
}

// A broken page cannot open incidents without end. The most severe go first.
func TestI112APageOpensOnlySoManyIncidents(t *testing.T) {
	m := NewManager()
	total := 0

	for i := range 120 {
		// A new id for each of 200 entries every other minute.
		var list []Notice
		for j := range 200 {
			state := probe.OfficialDegraded
			if j == 199 {
				state = probe.OfficialMajor
			}

			list = append(list, note(fmt.Sprintf("%d-%d", i/2, j), "Broken", state, at(0)))
		}

		opened := only(t, m.Observe(read(status.Major, list...), at(i)), Opened)
		if total == 0 && len(opened) > 0 && opened[0].Severity != status.Major {
			t.Error("the most severe did not open first")
		}

		if len(opened) > openPerReading {
			t.Fatalf("%d opened in one reading", len(opened))
		}

		if total += len(opened); i < 60 && total > openPerHour {
			t.Fatalf("%d opened within the hour", total)
		}
	}

	if total == 0 || total > 2*openPerHour {
		t.Errorf("%d opened in two hours", total)
	}
}

// Everything of the page's that goes into a text is on one line.
func TestAProvidersTitleIsOneLine(t *testing.T) {
	m := NewManager()
	n := note("a", "API errors\r\nBcc: x@example.com\u2028\tnow\x00.", probe.OfficialPartial, at(0))

	inc := only(t, run(m, 0, 1, read(status.Partial, n)), Opened)[0]
	if inc.Detail.OfficialTitle != "API errors Bcc: x@example.com now" || strings.ContainsAny(inc.Summary, "\r\n\u2028\x00") {
		t.Errorf("title %q, summary %q", inc.Detail.OfficialTitle, inc.Summary)
	}
}

// The summary gives the page's headline of now, our status of now, whose
// page it is, and says "said" once it is over.
func TestASummaryFollowsThePage(t *testing.T) {
	m := NewManager()
	a := note("a", "API errors", probe.OfficialMajor, at(0))
	o := read(status.Major, a)
	o.Headline, o.Owner = "Major Outage", "Acme Corp"

	run(m, 0, 1, o)

	o.Status, o.Headline = status.Degraded, "Minor\nissues"
	evs := run(m, 2, 2, o)

	if got := evs[0].Incident.Summary; !strings.HasPrefix(got, "The official Acme Corp status page says: “Minor issues”. Its incident: “API errors”. We show it as Degraded.") {
		t.Errorf("milder: %q", got)
	}

	done := read(status.Operational)
	done.Owner, done.Ended = "Acme Corp", []EndedNotice{{Ended: probe.Ended{ID: "a", Started: at(0), End: at(3)}}}

	if got := only(t, run(m, 4, 4, done), Resolved)[0].Summary; !strings.HasPrefix(got, "The official Acme Corp status page said: “Minor issues”.") || !strings.Contains(got, "We show it as Major outage.") {
		t.Errorf("over: %q", got)
	}
}

// Who still shows a problem when an incident closes: the page or our calls.
func TestAClosedIncidentSaysWhoStillShowsAProblem(t *testing.T) {
	a, b := note("a", "API errors", probe.OfficialPartial, at(0)), note("b", "Console slow", probe.OfficialDegraded, at(0))
	ended := []EndedNotice{{Ended: probe.Ended{ID: "a", Started: at(0), End: at(3)}}}

	for want, after := range map[string]func(*Observation){
		"":          func(o *Observation) { o.Status, o.OfficialBad = status.Operational, false },
		StillListed: func(o *Observation) { o.Notices = []Notice{b} },
		StillPage:   func(o *Observation) { o.OfficialBad = true },
		StillCalls:  func(o *Observation) { o.Source, o.OfficialBad = "measured", false },
	} {
		m := NewManager()
		run(m, 0, 1, read(status.Partial, a, b))

		if want != StillListed {
			m = NewManager()
			run(m, 0, 1, read(status.Partial, a))
		}

		o := read(status.Partial)
		o.Ended = ended
		after(&o)

		got := only(t, run(m, 4, 4, o), Resolved)
		if len(got) != 1 || got[0].Detail.StillBy != want || got[0].Detail.StillBad != (want != "") {
			t.Errorf("want %q: %+v", want, got)
		}
	}
}

// A page that keeps one entry for an incident dates it anew at each update.
func TestARedatedEntryDoesNotMoveTheStart(t *testing.T) {
	m := NewManager()
	n := note("a", "API errors", probe.OfficialPartial, at(0))
	n.Redated = true
	run(m, 0, 1, read(status.Partial, n))

	n.Started = at(9)
	run(m, 2, 9, read(status.Partial, n))

	o := read(status.Operational)
	o.Ended = []EndedNotice{{Ended: probe.Ended{ID: "a", End: at(12)}}}
	inc := only(t, run(m, 13, 13, o), Resolved)[0]

	if strings.Contains(story(inc), "now gives") || inc.ShownDuration(at(13)) != 12*time.Minute || !inc.AsPosted() {
		t.Errorf("lasted %v, as posted %v: %s", inc.ShownDuration(at(13)), inc.AsPosted(), story(inc))
	}
}
