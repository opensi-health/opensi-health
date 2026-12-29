package web

import (
	"html"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// For the minutes between the last bad reading and the close, no page of the
// service says that the incident goes on: its status is operational.
func TestARecoveringIncidentIsNowhereOngoing(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	def := w.Config.Get().Catalog.Service("notion")
	from, quiet := now.Add(-3*time.Hour), now.Add(-4*time.Minute)
	w.Engine.LoadIncidents([]incident.Incident{{
		ID: 911, ServiceID: def.ID, Service: def.Slug, ServiceName: def.Name, Severity: status.Partial, Current: status.Partial,
		StartedAt: from, Detail: incident.Detail{Source: incident.SourceOfficial, VendorStarted: from, RecoveringSince: quiet, RecoverySaved: true, MinSuccess: 1},
	}})
	reads(t, w, now, "notion", probe.OfficialState{State: probe.OfficialOperational, Description: "All good"})

	slug := in{path: map[string]string{"slug": "notion"}}
	since := "our first reading with no problem was at " + quiet.UTC().Format("15:04 UTC")

	for name, c := range map[string]struct{ body, want string }{
		"status":    {do(t, w.status, slug).body, ">Incident just ending: "},
		"is-down":   {do(t, w.isDown, slug).body, "<strong>Incident just ending</strong> that began " + from.UTC().Format("2 Jan, 15:04 UTC") + ": " + since + "."},
		"outages":   {do(t, w.outages, slug).body, "It began on " + from.UTC().Format("2 Jan 2006") + " and seems to be over: " + since + "."},
		"last tile": {do(t, w.outages, slug).body, "<dt>Last one</dt><dd>Ending now</dd>"},
	} {
		body := html.UnescapeString(c.body)
		mustHave(t, name, body, c.want)
		mustLack(t, name, body, "Ongoing", "happening now", "so far")
	}
}

// The last incident is the one that goes on, wherever the list has it. The
// starts are the ones the rows show.
func TestTheLastOutageIsTheOneThatGoesOn(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 12, 35, 0, 0, time.UTC)
	watched := now.Add(-time.Hour)

	open := &incident.Incident{ID: 1, StartedAt: watched, Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: now.AddDate(0, 0, -13)}}
	closed := &incident.Incident{ID: 2, StartedAt: now.Add(-20 * time.Minute), ResolvedAt: now.Add(-5 * time.Minute)}
	list := []*incident.Incident{closed, open}

	if got := lastOf(list); got != open {
		t.Errorf("last = %d, want the open one", got.ID)
	}

	open.Detail.RecoveringSince = now
	if got := lastOf(list); got != open {
		t.Errorf("last = %d, want the recovering one", got.ID)
	}

	open.ResolvedAt = now
	if got := lastOf(list); got != closed {
		t.Errorf("last = %d, want the one that began last", got.ID)
	}

	rows := byShownStart([]incidentRow{{I: open}, {I: closed}})
	if rows[0].I != closed {
		t.Error("the rows are not newest first by the start they show")
	}
}

// Minutes of an hour the graph shows no data for are in no total.
func TestTheHourTotalLeavesOutHoursWithNoData(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	c := hourChart([]problemHour{
		{At: at, Minutes: 60, Worst: status.Degraded, NoData: true},
		{At: at.Add(time.Hour), Minutes: 27, Worst: status.Degraded},
	}, time.Time{})

	if c.Total != "27 min" {
		t.Errorf("total = %q, want 27 min", c.Total)
	}
}

// On the day itself a list says the hour an open incident began.
func TestAnOpenRowSaysTheHourOnTheDayItself(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 12, 35, 0, 0, time.UTC)
	inc := &incident.Incident{StartedAt: now.Add(-20 * time.Minute), Detail: incident.Detail{AlreadyOpen: true, VendorStarted: now.Add(-21 * time.Minute)}}

	if got, want := openSince(inc, now), "Open since 24 Dec, 12:14 UTC, already open when we started watching"; got != want {
		t.Errorf("today: %q, want %q", got, want)
	}

	if got, want := openSince(inc, now.AddDate(0, 0, 1)), "Open since 24 Dec, already open when we started watching"; got != want {
		t.Errorf("the next day: %q, want %q", got, want)
	}
}

// A service whose API server we check: its status comes from its own page
// first. While there are too few checks for a figure, the page's word is not
// said a second time under the answer.
func TestACheckedServiceNamesItsPageFirst(t *testing.T) {
	t.Parallel()

	w, now := keyedSite(t, 0, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test"}, 0)
	v := *w.Engine.Snapshot().Public().Service("anthropic")

	if got, want := sourceLine(&v), "from its official status page and our checks that its API server answers"; got != want {
		t.Errorf("source = %q, want %q", got, want)
	}

	v.HasUptime = false
	if got, want := verdictAfter(&v, answerDetail(&v, now, false)).Text, "Its API server answers our checks. "+reachNote; got != want {
		t.Errorf("verdict = %q, want %q", got, want)
	}

	v.HasO, v.Official = false, status.NoData
	if got, want := sourceLine(&v), "from our checks that its API server answers"; got != want {
		t.Errorf("with no page: %q, want %q", got, want)
	}
}

// Of two incidents over the same time the worse one is named as the last,
// though the other began later.
func TestTheLastOutageOfTwoAtOnceIsTheWorseOne(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	mk := func(id uint64, sev status.Status, from, to int) *incident.Incident {
		inc := &incident.Incident{ID: id, Severity: sev, StartedAt: at.Add(time.Duration(from) * time.Minute)}
		if to > 0 {
			inc.ResolvedAt = at.Add(time.Duration(to) * time.Minute)
		}

		return inc
	}

	for name, c := range map[string]struct {
		list []*incident.Incident
		want uint64
	}{
		"over, at once":   {[]*incident.Incident{mk(1, status.Major, 0, 60), mk(2, status.Degraded, 10, 50)}, 1},
		"going on":        {[]*incident.Incident{mk(1, status.Major, 0, 0), mk(2, status.Degraded, 10, 0)}, 1},
		"one after other": {[]*incident.Incident{mk(1, status.Major, 0, 20), mk(2, status.Degraded, 30, 50)}, 2},
		"one goes on":     {[]*incident.Incident{mk(1, status.Major, 0, 60), mk(2, status.Degraded, 10, 0)}, 2},
	} {
		if got := lastOf(c.list); got.ID != c.want {
			t.Errorf("%s: %d is named, want %d", name, got.ID, c.want)
		}
	}
}
