package incident

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// closedAs is an incident read from a provider's page as the database holds it.
func closedAs(sev, now status.Status, from, to time.Time, lines ...Entry) *Incident {
	inc := &Incident{ID: 1, ServiceID: 7, Service: "acme", ServiceName: "Acme", Severity: sev, Current: now, StartedAt: from, ResolvedAt: to,
		Detail: Detail{Source: SourceOfficial, OfficialTitle: "API errors", VendorStarted: from, DurationSource: DurationPosted}}
	inc.Detail.Timeline = append([]Entry{{At: from, Text: "The official status page lists an incident: “API errors”."}}, lines...)

	return inc
}

func turned(at time.Time, to string) Entry {
	return Entry{At: at, Text: "We now show it as " + to + "."}
}

// L1: a stretch of time gives each level its own time where the record holds
// it, and where it doesn't, the whole time and the worst level apart.
func TestL1EachLevelHasItsOwnTime(t *testing.T) {
	day := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h := func(hours float64) time.Time { return day.Add(time.Duration(hours * float64(time.Hour))) }
	opened := func(inc *Incident, as string) *Incident {
		inc.Detail.OpenedLevel = as

		return inc
	}
	with := func(inc *Incident, change func(*Incident)) *Incident {
		change(inc)

		return inc
	}

	for name, c := range map[string]struct {
		incs  []*Incident
		words string
		worst status.Status
		gaps  []Period
	}{
		"one level all along": {
			[]*Incident{closedAs(status.Partial, status.Operational, h(1), h(3))},
			"partial outage for 2 h", status.Partial, nil,
		},
		// Mistral, 26 Dec 2026: major when it opened, partial since, still open.
		"opened at its worst and eased": {
			[]*Incident{closedAs(status.Major, status.Partial, h(1), time.Time{}, turned(h(4.5), "a partial outage"))},
			"major outage for 3 h 30 min and partial outage for 10 h 30 min", status.Major, nil,
		},
		"got worse, from the level it opened at": {
			[]*Incident{opened(closedAs(status.Major, status.Operational, h(1), h(5), turned(h(2), "a major outage")), "degraded")},
			"major outage for 3 h and degraded for 1 h", status.Major, nil,
		},
		"got worse, and the first line says from what": {
			[]*Incident{with(closedAs(status.Major, status.Operational, h(1), h(5), turned(h(2), "a major outage")), func(i *Incident) {
				i.Detail.Timeline[0].Text += " We show it as a partial outage."
			})},
			"major outage for 3 h and partial outage for 1 h", status.Major, nil,
		},
		"got worse, from a level that is not recorded": {
			[]*Incident{closedAs(status.Major, status.Operational, h(1), h(5), turned(h(2), "a major outage"))},
			"an incident open for 4 h, a major outage at its worst", status.Major, nil,
		},
		"opened again by the provider": {
			[]*Incident{with(closedAs(status.Major, status.Operational, h(1), h(5)), func(i *Incident) {
				i.Detail.Periods, i.Detail.ReopenedAt = []Period{{h(1), h(2)}}, h(4)
			})},
			"an incident open for 2 h, a major outage at its worst", status.Major, nil,
		},
		"no problem showed for a part of it": {
			[]*Incident{closedAs(status.Major, status.Operational, h(1), h(5), Entry{At: h(2), Text: "The official status page shows no problem now, and still lists this incident as open."})},
			"an incident open for 4 h, a major outage at its worst", status.Major, nil,
		},
		"the start is long before our first reading": {
			[]*Incident{with(closedAs(status.Major, status.Operational, h(3), h(5), turned(h(4), "degraded")), func(i *Incident) { i.Detail.VendorStarted = h(1) })},
			"an incident open for 4 h, a major outage at its worst", status.Major, nil,
		},
		"it is at a level that no line leads to": {
			[]*Incident{closedAs(status.Major, status.Partial, h(1), time.Time{})},
			"an incident open for 14 h, a major outage at its worst", status.Major, nil,
		},
		"the start is long before our first reading, at one level": {
			[]*Incident{with(closedAs(status.Major, status.Operational, h(3), h(5)), func(i *Incident) { i.Detail.VendorStarted = h(1) })},
			"an incident open for 4 h, a major outage at its worst", status.Major, nil,
		},
		"it changed while we had no readings": {
			[]*Incident{closedAs(status.Major, status.Operational, h(1), h(8), turned(h(7), "degraded"))},
			"an incident open for 7 h, a major outage at its worst", status.Major, []Period{{h(1.5), h(6.95)}},
		},
		"it changed long after we had no readings": {
			[]*Incident{closedAs(status.Major, status.Operational, h(1), h(8), turned(h(7), "degraded"))},
			"major outage for 6 h and degraded for 1 h", status.Major, []Period{{h(1.5), h(3)}},
		},
		"the level it opened at contradicts its worst": {
			[]*Incident{opened(closedAs(status.Major, status.Operational, h(1), h(3)), "partial-outage")},
			"an incident open for 2 h, a major outage at its worst", status.Major, nil,
		},
		"the level now is not known": {
			[]*Incident{closedAs(status.Major, status.NoData, h(1), time.Time{})},
			"an incident open for 14 h, a major outage at its worst", status.Major, nil,
		},
		"two at once: the worse one counts": {
			[]*Incident{closedAs(status.Degraded, status.Operational, h(1), h(5)), closedAs(status.Major, status.Operational, h(2), h(3))},
			"major outage for 1 h and degraded for 3 h", status.Major, nil,
		},
		"worst for less than a minute": {
			[]*Incident{closedAs(status.Major, status.Operational, h(1), h(2), turned(h(1).Add(20*time.Second), "degraded"))},
			"major outage for under a minute and degraded for 1 h", status.Major, nil,
		},
		// The bad hour was yesterday's.
		"eased before the day began": {
			[]*Incident{closedAs(status.Major, status.Operational, h(-5), h(2), turned(h(-4), "degraded"))},
			"degraded for 2 h", status.Degraded, nil,
		},
	} {
		got := LevelsIn(c.incs, day, day.Add(24*time.Hour), h(15), c.gaps)
		if got.Words() != c.words || got.Worst != c.worst {
			t.Errorf("%s: %q, worst %s; want %q, %s", name, got.Words(), got.Worst, c.words, c.worst)
		}

		var sum time.Duration
		for _, s := range got.Shares {
			sum += s.Time
		}

		if got.Known && sum != got.Total {
			t.Errorf("%s: the levels add up to %s, the whole is %s", name, sum, got.Total)
		}
	}

	if got := LevelsIn(nil, day, day.Add(24*time.Hour), h(15), nil); got.Worst.Bad() || got.Total != 0 {
		t.Errorf("with no incident: %+v", got)
	}
}

func TestLevelsInAFewWords(t *testing.T) {
	for want, l := range map[string]Levels{
		"Partial outage, 2 h": {Worst: status.Partial, Known: true, Total: 2 * time.Hour, Shares: []Share{{status.Partial, 2 * time.Hour}}},
		"Major outage 3 h 25 min, partial outage 11 h 10 min": {Worst: status.Major, Known: true, Total: 875 * time.Minute,
			Shares: []Share{{status.Major, 205 * time.Minute}, {status.Partial, 670 * time.Minute}}},
		"Incident open 2 h, a major outage at its worst": {Worst: status.Major, Total: 2 * time.Hour},
	} {
		if got := l.Short(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// L1: beside how long it lasted, an incident that was not at its worst all
// along says "at its worst": in a list, in its sentence and in its summary.
func TestL1AWorstLevelIsNotSaidOfTheWholeTime(t *testing.T) {
	from := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	flat := closedAs(status.Major, status.Operational, from, from.Add(4*time.Hour))
	eased := closedAs(status.Major, status.Operational, from, from.Add(4*time.Hour), turned(from.Add(time.Hour), "a partial outage"))

	if flat.LevelWord() != "Major outage" || flat.ShownLine() != "We showed it as a major outage." {
		t.Errorf("one level: %q, %q", flat.LevelWord(), flat.ShownLine())
	}

	if eased.LevelWord() != "Major outage at its worst" || eased.ShownLine() != "We showed it as a major outage at its worst." {
		t.Errorf("eased: %q, %q", eased.LevelWord(), eased.ShownLine())
	}

	// One that got worse and goes on is a major outage now, not since it began.
	open := closedAs(status.Major, status.Major, from, time.Time{}, turned(from.Add(9*time.Hour), "a major outage"))
	if open.LevelWord() != "Major outage now" {
		t.Errorf("got worse: %q", open.LevelWord())
	}

	open.Detail.Source, open.Detail.Timeline[0].Text = "", "Our probes see slow or failing responses."
	if got := Summarise(open, from.Add(10*time.Hour)); !strings.HasPrefix(got, "Acme had a problem, a major outage at its worst; ongoing for 10 h") {
		t.Errorf("measured, going on: %q", got)
	}

	// We read an hour of it, and its length is given from the provider's start.
	long := closedAs(status.Major, status.Operational, from, from.Add(time.Hour))
	long.Detail.AlreadyOpen, long.Detail.VendorStarted = true, from.Add(-100*time.Hour)

	if got := long.ShownLine(); got != "We showed it as a major outage at its worst." {
		t.Errorf("already open: %q", got)
	}

	eased.Detail.Source, eased.Detail.Timeline[0].Text = "", "Our probes see most requests failing."
	if got := Summarise(eased, from.Add(5*time.Hour)); !strings.HasPrefix(got, "Acme had a problem, a major outage at its worst; the incident lasted 4 h") {
		t.Errorf("measured: %q", got)
	}
}

// The level an incident opens at is stored, and the lines the manager writes
// are the ones read here.
func TestTheManagerKeepsWhatTheLevelsAreReadFrom(t *testing.T) {
	m := NewManager()
	n := note("a", "API errors", probe.OfficialDegraded, at(0))

	evs := run(m, 0, 4, read(status.Degraded, n))
	n.State = probe.OfficialMajor
	evs = append(evs, run(m, 5, 9, read(status.Major, n))...)

	inc := evs[len(evs)-1].Incident
	if inc.Detail.OpenedLevel != "degraded" || inc.Severity != status.Major {
		t.Fatalf("opened at %q, worst %s", inc.Detail.OpenedLevel, inc.Severity)
	}

	got := LevelsIn([]*Incident{&inc}, at(0), at(60), at(9), nil)
	if !got.Known || !slices.Equal(got.Shares, []Share{{status.Major, 4 * time.Minute}, {status.Degraded, 5 * time.Minute}}) {
		t.Errorf("%+v", got)
	}
}
