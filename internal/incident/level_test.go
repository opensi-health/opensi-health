package incident

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// reload is inc as it comes back from the database: its columns, its detail,
// and no level but what the detail holds.
func reload(t *testing.T, inc Incident) Incident {
	t.Helper()

	b, err := json.Marshal(inc.KeepLevel())
	if err != nil {
		t.Fatal(err)
	}

	out := inc
	out.Current, out.Detail = 0, Detail{}

	if err := json.Unmarshal(b, &out.Detail); err != nil {
		t.Fatal(err)
	}

	out.ReadLevel()

	return out
}

// I165 in docs/INVARIANTS.md: an incident stored before its level was kept
// says it in its timeline; one whose level can't be told says so, and none is
// called worse now than what is known.
func TestI165TheLevelNowOfAStoredIncident(t *testing.T) {
	t.Parallel()

	line := func(min int, text string) Entry { return Entry{At: at(min), Text: text, Tone: ToneBad} }

	for name, c := range map[string]struct {
		inc  Incident
		want status.Status
		word string
	}{
		"kept": {Incident{Severity: status.Major, Detail: Detail{LevelNow: "partial-outage"}}, status.Partial, "Partial outage now"},
		"kept wins over the timeline": {Incident{Severity: status.Major, Detail: Detail{LevelNow: "degraded",
			Timeline: []Entry{line(5, "Status changed to partial outage.")}}}, status.Degraded, "Degraded now"},
		"kept, and worse than its worst": {Incident{Severity: status.Degraded, Detail: Detail{LevelNow: "major-outage"}}, status.Degraded, "Degraded"},
		"kept, and no level":             {Incident{Severity: status.Partial, Detail: Detail{LevelNow: "operational"}}, status.Partial, "Partial outage"},
		"told by its last line": {Incident{Severity: status.Major, Detail: Detail{Timeline: []Entry{line(1, "Status changed to major outage."),
			line(5, "We now show it as a partial outage."), line(6, "Mistral posted an update.")}}}, status.Partial, "Partial outage now"},
		"told in the old words": {Incident{Severity: status.Major, Detail: Detail{Timeline: []Entry{line(5, "We now show it as Degraded.")}}}, status.Degraded, "Degraded now"},
		"a line of someone else": {Incident{Severity: status.Major, Detail: Detail{Timeline: []Entry{
			line(5, "Acme: “Status changed to degraded.”")}}}, status.Major, "Major outage"},
		"never changed": {Incident{Severity: status.Major}, status.Major, "Major outage"},
		"opened again since": {Incident{Severity: status.Major, Detail: Detail{ReopenedAt: at(9),
			Timeline: []Entry{line(5, "Status changed to partial outage.")}}}, status.NoData, "Major outage at its worst"},
		"opened again, and told since": {Incident{Severity: status.Major, Detail: Detail{ReopenedAt: at(9),
			Timeline: []Entry{line(12, "Status changed to partial outage.")}}}, status.Partial, "Partial outage now"},
		"opened again at the lowest there is": {Incident{Severity: status.Degraded, Detail: Detail{ReopenedAt: at(9)}}, status.Degraded, "Degraded"},
		"over":                                {Incident{Severity: status.Major, ResolvedAt: at(60), Detail: Detail{LevelNow: "degraded"}}, status.Operational, "Major outage"},
	} {
		c.inc.StartedAt = at(0)
		c.inc.ReadLevel()

		if c.inc.Current != c.want || c.inc.LevelWord() != c.word || c.inc.LevelUnknown() != (c.want == status.NoData) {
			t.Errorf("%s: %s, said as %q (unknown %v), want %s and %q", name, c.inc.Current, c.inc.LevelWord(), c.inc.LevelUnknown(), c.want, c.word)
		}

		// What is known is kept the next time, and nothing is made up.
		if again := reload(t, c.inc); again.Current != c.want {
			t.Errorf("%s: stored again it is %s, want %s", name, again.Current, c.want)
		}
	}

	unknown := Incident{Severity: status.Major, StartedAt: at(0)}
	if got := unknown.ShownLine(); got != "We showed it as a major outage at its worst." {
		t.Errorf("one whose level is not known: %q", got)
	}
}

// I165: a restart changes nothing about an incident, and the first reading
// after it sends an alert for a real change alone: once, and never for a level
// that may be the one it had.
func TestI165ARestartSendsNoWrongAlert(t *testing.T) {
	t.Parallel()

	major := read(status.Major, note("a", "API errors", probe.OfficialMajor, at(0)))
	partial := read(status.Partial, note("a", "API errors", probe.OfficialPartial, at(0)))
	degraded := read(status.Degraded, note("a", "API errors", probe.OfficialDegraded, at(0)))

	for name, named := range map[string]bool{"listed": true, "with no list": false} {
		if !named {
			major, partial, degraded = official(status.Major), official(status.Partial), official(status.Degraded)
		}

		// open is the incident as it was when the process stopped: major,
		// then partial.
		open := func(eased bool) Incident {
			m := NewManager()
			inc := only(t, run(m, 0, 2, major), Opened)[0]

			if eased {
				inc = only(t, run(m, 3, 4, partial), Updated)[0]
			}

			return inc
		}

		for what, c := range map[string]struct {
			before  Incident
			forget  func(*Incident)
			first   Observation
			updates int
			level   status.Status
		}{
			"eased, and the same":           {open(true), nil, partial, 0, status.Partial},
			"eased, and eased further":      {open(true), nil, degraded, 1, status.Degraded},
			"eased, and worse again":        {open(true), nil, major, 1, status.Major},
			"at its worst, and eased":       {open(false), nil, partial, 1, status.Partial},
			"stored before, eased, same":    {open(true), func(i *Incident) { i.Detail.LevelNow = "" }, partial, 0, status.Partial},
			"stored before, never changed":  {open(false), func(i *Incident) { i.Detail.LevelNow = "" }, partial, 0, status.Partial},
			"not known, and an easier one":  {open(false), func(i *Incident) { i.Detail.LevelNow, i.Detail.ReopenedAt = "", at(2) }, partial, 0, status.Partial},
			"not known, and at its worst":   {open(false), func(i *Incident) { i.Detail.LevelNow, i.Detail.ReopenedAt = "", at(2) }, major, 0, status.Major},
			"not known, and nothing to see": {open(false), func(i *Incident) { i.Detail.LevelNow, i.Detail.ReopenedAt = "", at(2) }, official(status.NoData), 0, status.NoData},
		} {
			inc := c.before
			inc.Detail = inc.KeepLevel()

			if c.forget != nil {
				c.forget(&inc)
			}

			inc.Current = 0
			inc.ReadLevel()

			if c.forget == nil && inc.Current != c.before.Current {
				t.Errorf("%s, %s: %s before the first reading, want %s", name, what, inc.Current, c.before.Current)
			}

			m := NewManager()
			m.Restore([]Incident{inc})

			evs := run(m, 10, 14, c.first)
			if got := only(t, evs, Updated); len(got) != c.updates || len(only(t, evs, Opened)) != 0 || len(only(t, evs, Resolved)) != 0 {
				t.Errorf("%s, %s: events %q, want %d updates and nothing else", name, what, kinds(evs), c.updates)
			}

			if now, ok := m.Open(7); !ok || now.Current != c.level {
				t.Errorf("%s, %s: open %v at %s, want %s", name, what, ok, now.Current, c.level)
			} else if now.Detail.LevelNow != "" {
				t.Errorf("%s, %s: the stored level is still on it", name, what)
			}
		}
	}
}

// The words of a list: the level now while it is open, the worst once over.
func TestI165AListSaysTheLevelNow(t *testing.T) {
	t.Parallel()

	inc := Incident{Severity: status.Major, Current: status.Partial, StartedAt: at(0)}
	if inc.LevelWord() != "Partial outage now" || inc.SeverityWord() != "Major outage" || inc.Level() != status.Partial {
		t.Errorf("open: %q, record %q", inc.LevelWord(), inc.SeverityWord())
	}

	// No problem at its last reading: how bad it was, as nothing is wrong now.
	inc.Current = status.Operational
	if inc.LevelWord() != "Major outage" || inc.LevelUnknown() {
		t.Errorf("just ending: %q", inc.LevelWord())
	}

	// So too where the page has other trouble but no longer lists this one.
	inc.Current, inc.Detail.RecoveringSince = status.Partial, at(5)
	if level, ok := inc.LevelNow(); inc.LevelWord() != "Major outage at its worst" || ok {
		t.Errorf("no longer listed: %q, level now %v %v", inc.LevelWord(), level, ok)
	}

	inc.Detail.RecoveringSince = time.Time{}
	if level, ok := inc.LevelNow(); level != status.Partial || !ok {
		t.Errorf("open: level now %v %v", level, ok)
	}

	inc.ResolvedAt = at(0).Add(time.Hour)
	if inc.LevelWord() != "Major outage" || inc.LevelUnknown() {
		t.Errorf("over: %q", inc.LevelWord())
	}

	minor := Incident{Severity: status.Degraded, Current: status.Degraded, StartedAt: at(0), Detail: Detail{Source: SourceOfficial, Impact: probe.ImpactMinor}}
	if !strings.HasPrefix(minor.LevelWord(), "Minor") {
		t.Errorf("minor: %q", minor.LevelWord())
	}
}

// Degraded is the lowest level there is: one never worse is not said to be so
// "now" or "at its worst".
func TestL1DegradedAloneIsSaidPlainly(t *testing.T) {
	for name, inc := range map[string]Incident{
		"level not known": {Severity: status.Degraded, Current: status.NoData, StartedAt: at(0)},
		"over, with a gap": {Severity: status.Degraded, Current: status.Operational, StartedAt: at(0), ResolvedAt: at(60),
			Detail: Detail{LevelGap: true}},
		"going on, with a time no problem showed": {Severity: status.Degraded, Current: status.Degraded, StartedAt: at(30),
			Detail: Detail{Source: SourceOfficial, VendorStarted: at(0)}},
	} {
		word, line := inc.LevelWord(), inc.ShownLine()
		if word != "Degraded" || strings.Contains(line, "at its worst") || strings.Contains(line, "degraded now") {
			t.Errorf("%s: %q, %q", name, word, line)
		}
	}
}
