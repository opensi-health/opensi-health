package incident

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I166 in docs/INVARIANTS.md: an incident opened again starts anew from the
// level it was opened again at, and one whose level then was not kept takes a
// level worse than the first change for news.
func TestI166AReopenedIncident(t *testing.T) {
	t.Parallel()

	line := func(min int, s status.Status) Entry {
		return Entry{At: at(min), Text: "Status changed to " + map[status.Status]string{status.Degraded: "degraded", status.Partial: "partial outage"}[s] + "."}
	}

	inc := Incident{Severity: status.Partial, StartedAt: at(0), ResolvedAt: at(20), Detail: Detail{
		OpenedLevel: "partial-outage", Timeline: []Entry{line(3, status.Degraded), line(6, status.Partial)},
	}}
	reopen(&inc, status.Partial, at(100), at(101))

	for i, c := range []struct {
		min   int
		level status.Status
		n     int
		news  bool
	}{{104, status.Degraded, 1, true}, {107, status.Partial, 2, true}, {110, status.Degraded, 1, false}, {140, status.Partial, 2, true}, {141, status.Degraded, 2, true}} {
		inc.Current = c.level
		inc.Detail.Timeline = append(inc.Detail.Timeline, line(c.min, c.level))

		stored := reload(t, inc)
		if n, news := stored.LevelNews(); n != c.n || news != c.news {
			t.Errorf("step %d: %d %v, want %d %v", i, n, news, c.n, c.news)
		}
	}

	// Stored before: the alert about the opening again has a key with no
	// number, which the return to its level must not take.
	inc.Detail.ReopenedLevel = ""
	inc.Detail.Timeline = []Entry{{At: at(101), Text: reopenedLine}, line(104, status.Degraded), line(107, status.Partial)}
	inc.Current = status.Partial

	if n, news := inc.LevelNews(); n != 2 || !news {
		t.Errorf("stored before: %d %v, want 2 true", n, news)
	}
}

// I166: a change nobody was alerted to, here a milder level read first after a
// restart that did not keep the level, is not one that was told.
func TestI166AChangeNobodyHeardOf(t *testing.T) {
	t.Parallel()

	note := func(s status.Status, state string) Observation {
		return read(s, note("a", "API errors", state, at(0)))
	}

	for name, c := range map[string]struct{ major, partial Observation }{
		"listed":       {note(status.Major, probe.OfficialMajor), note(status.Partial, probe.OfficialPartial)},
		"with no list": {official(status.Major), official(status.Partial)},
	} {
		m := NewManager()
		open := only(t, run(m, 0, 2, c.major), Opened)[0]
		// Stored before the level was kept, opened again, and never changed
		// since: what it is at is not known.
		open.Detail.LevelNow, open.Detail.ReopenedAt, open.Current = "", at(2), status.NoData

		m = NewManager()
		m.Restore([]Incident{open})

		evs := run(m, 10, 10, c.partial)
		if len(only(t, evs, Updated)) != 0 {
			t.Fatalf("%s: events %q", name, kinds(evs))
		}

		now, _ := m.Open(7)
		if len(now.Detail.Unsent) != 1 || !now.Detail.Unsent[0].Equal(at(10)) {
			t.Errorf("%s: unsent %v", name, now.Detail.Unsent)
		}

		if _, news := now.LevelNews(); news {
			t.Errorf("%s: a milder level nobody heard of is taken for told", name)
		}
	}
}
