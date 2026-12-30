package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

func weekRow(name string, at time.Time, level status.Status) listRow {
	r := listRow{}
	r.Name = name
	r.I = &incident.Incident{Service: name, ServiceName: name, Severity: level, Current: level, StartedAt: at}

	return r
}

// eachOf is the incidents of rows that merge none.
func eachOf(rows []listRow) []incidentRow {
	out := make([]incidentRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.incidentRow)
	}

	return out
}

// An incident of a provider over two services is one incident of the week and
// one of each service. Kept twice for a service it is one of it, and one of
// another product of the provider is no service's.
func TestAnIncidentOfTwoServicesCountsForBoth(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(name, key string) listRow {
		r := weekRow(name, now.Add(-time.Hour), status.Major)
		r.I.Detail.Source = incident.SourceOfficial
		r.I.Detail.Vendor = &incident.Vendor{Key: key}

		return r
	}

	other := at("Claude", "3")
	other.Name, other.I.Detail.Other = "Other Anthropic product", "Console"

	each := eachOf([]listRow{at("Claude", "1"), at("Claude Code", "1"), at("Claude", "1"), at("Claude Code", "2"), other})
	w := weekOf([]listRow{at("Claude", "1"), at("Claude Code", "2"), other}, each, now.Add(-9*24*time.Hour), now)

	if w.Incidents != 3 || w.Hit != 2 {
		t.Errorf("the week is %d incidents, %d services", w.Incidents, w.Hit)
	}
}

// The home page has the week's figures and its seven bars, and none of them
// while we have read for less than a week.
func TestTheHomePageHasTheWeek(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	p := w.homeOf(w.page("", "", "/"))

	for _, week := range []*homeWeek{nil, weekOf(nil, nil, w.Now().Add(-8*24*time.Hour), w.Now())} {
		p.D.(map[string]any)["Week"] = week

		body, err := w.html("home", p)
		if err != nil {
			t.Fatal(err)
		}

		if got := strings.Contains(string(body), `id="week"`); got != (week != nil) {
			t.Errorf("the week is shown: %v, with %v", got, week)
		}
	}
}

// "This week" counts the incidents of the last seven days, each from its
// counted start: all of them, the major outages and the services they hit.
// Exactly now and exactly 7 days back are this week. One not begun, one of
// before, one the provider opened before we saw it and a long-running regional
// event are in nothing. One that eased was still a major outage.
func TestThisWeekCounts(t *testing.T) {
	t.Parallel()

	const day = 24 * time.Hour

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	week := now.Add(-7 * day)

	long, already, eased := weekRow("Long", now.Add(-day), status.Major), weekRow("Already", now.Add(-day), status.Major), weekRow("B", now.Add(-4*day), status.Major)
	long.I.Detail.LongRunning, already.I.Detail.AlreadyOpen, eased.I.Current = true, true, status.Degraded

	rows := []listRow{
		weekRow("A", now, status.Major), weekRow("A", now.Add(-2*day), status.Degraded), weekRow("A", now.Add(-3*day), status.Partial),
		eased, weekRow("B", now.Add(-2*day), status.Degraded), weekRow("C", week, status.Degraded),
		weekRow("Before", week.Add(-time.Nanosecond), status.Major), weekRow("Later", now.Add(time.Hour), status.Major), long, already,
	}
	w := weekOf(rows, eachOf(rows), week, now)

	if w.Incidents != 6 || w.Major != 2 || w.Hit != 3 {
		t.Errorf("the week is %+v", w)
	}

	if len(w.Days) != 7 || !w.Days[6].End.Equal(now) {
		t.Fatalf("the days are %+v", w.Days)
	}

	for i, n := range []int{1, 0, 0, 1, 1, 2, 1} {
		if d := w.Days[i]; d.N != n || d.Share != n*50 || d.Y() != 100-n*50 {
			t.Errorf("day %d is %+v, want %d", i, d, n)
		}
	}
}

// Before we have read for a whole week nothing is said of one: fewer days
// would pass for a quiet week. A week without an incident has its seven days.
func TestTheWeekNeedsAWeekOfReadings(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if w := weekOf(nil, nil, now.Add(-7*24*time.Hour+time.Second), now); w != nil {
		t.Errorf("six days and some make %+v", w)
	}

	if w := weekOf(nil, nil, time.Time{}, now); w != nil {
		t.Errorf("no reading makes %+v", w)
	}

	if w := weekOf(nil, nil, now.Add(-8*24*time.Hour), now); w == nil || len(w.Days) != 7 || w.Incidents != 0 {
		t.Errorf("a quiet week is %+v", w)
	}
}

// A day of the bars says its date and its count with the noun in the right
// number. It is named by the date it starts on.
func TestADayOfTheWeekSaysItself(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC)
	for n, want := range map[int]string{0: "22 Dec: 0 incidents", 1: "22 Dec: 1 incident", 4: "22 Dec: 4 incidents"} {
		if got := (weekDay{End: end, N: n}).Says(); got != want {
			t.Errorf("%d says %q, want %q", n, got, want)
		}
	}
}
