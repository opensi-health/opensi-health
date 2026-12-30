package web

import (
	"fmt"
	"strconv"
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

	var got []string
	for _, r := range w.Rank {
		got = append(got, fmt.Sprint(r.Name, " ", r.N))
	}

	if w.Incidents != 3 || w.Hit != 2 || w.More != 0 || strings.Join(got, ", ") != "Claude Code 2, Claude 1" {
		t.Errorf("the week is %d incidents, %d services, %v and %d more", w.Incidents, w.Hit, got, w.More)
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

// The home page shows the newest incidents, each as the incidents page shows
// it, and links to the whole list. With none it has no such list.
func TestTheHomePageShowsTheNewestIncidents(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	p := w.homeOf(w.page("", "", "/"))
	d := p.D.(map[string]any)
	d["Week"] = weekOf(nil, nil, w.Now().Add(-8*24*time.Hour), w.Now())

	latest := latestOf(w.listRows(w.Engine.Snapshot().Public(), listFilter{}, w.Now()))
	if len(latest.Rows) == 0 {
		t.Fatal("the fixture has no incident: the test needs one")
	}

	for _, l := range []homeLatest{latest, {}, {Rows: latest.Rows, More: 7}} {
		d["Latest"] = l

		body, err := w.html("home", p)
		if err != nil {
			t.Fatal(err)
		}

		part := section(string(body), `id="week"`)
		if got := strings.Contains(part, `id="latest"`); got != (len(l.Rows) > 0) {
			t.Errorf("the latest are shown: %v, with %d", got, len(l.Rows))
		}

		if len(l.Rows) > 0 {
			mustHave(t, "latest", part, `href="/incidents/`+strconv.FormatUint(l.Rows[0].I.ID, 10)+`"`)
		}

		if got := strings.Contains(part, "7 more incidents"); got != (l.More == 7) {
			t.Errorf("the rest is told of: %v, with %d", got, l.More)
		}
	}
}

// The list is cut at homeRecentMax and keeps the order of the incidents page.
// One whose start we didn't see is only one of the more: the page would say
// "3 h ago" of what has been open for longer.
func TestTheLatestIncidentsAreCut(t *testing.T) {
	t.Parallel()

	rows := make([]listRow, homeRecentMax+3)
	for i := range rows {
		rows[i].I = &incident.Incident{ID: uint64(i + 1)}
	}

	long, already := listRow{}, listRow{}
	long.I, already.I = &incident.Incident{ID: 98}, &incident.Incident{ID: 99}
	long.I.Detail.LongRunning, already.I.Detail.AlreadyOpen = true, true
	rows = append([]listRow{long, already}, rows...)

	got := latestOf(rows)
	if len(got.Rows) != homeRecentMax || got.Rows[0].I.ID != 1 || got.Rows[homeRecentMax-1].I.ID != uint64(homeRecentMax) || got.More != 5 {
		t.Errorf("the latest are %d rows from %d and %d more", len(got.Rows), got.Rows[0].I.ID, got.More)
	}

	if got := latestOf(rows[:4]); len(got.Rows) != 2 || got.More != 2 {
		t.Errorf("two incidents make %d rows and %d more", len(got.Rows), got.More)
	}
}

// The ranking is of the services with the most incidents of the week, most
// first and among equals the one hit most lately, each with its share of the
// largest; at most homeRankMax, and how many more were hit.
func TestTheWeekRanksItsServices(t *testing.T) {
	t.Parallel()

	const day = 24 * time.Hour

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	rows := []listRow{weekRow("Late", now, status.Degraded)}

	for name, n := range map[string]int{"Three": 3, "Two": 2} {
		for i := range n {
			rows = append(rows, weekRow(name, now.Add(-day-time.Duration(i)*time.Hour), status.Degraded))
		}
	}

	for _, name := range []string{"D", "E", "F"} {
		rows = append(rows, weekRow(name, now.Add(-2*day), status.Degraded))
	}

	rows = append(rows, weekRow("Before", now.Add(-8*day), status.Major))
	w := weekOf(rows, eachOf(rows), now.Add(-9*day), now)

	var got []string
	for _, r := range w.Rank {
		got = append(got, fmt.Sprint(r.Name, " ", r.N, " ", r.Share))
	}

	if want := "Three 3 100, Two 2 67, Late 1 33, D 1 33, E 1 33"; strings.Join(got, ", ") != want || w.More != 1 {
		t.Errorf("the ranking is %v and %d more, want %s and 1", got, w.More, want)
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
