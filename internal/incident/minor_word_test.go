package incident

import (
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// "Minor" is the provider's mark, said as theirs beside our level: in the
// badge, the summary and the timeline.
func TestI80AMinorIncidentHasOneWord(t *testing.T) {
	m := NewManager()
	n := note("a", "Slow exports", probe.OfficialDegraded, at(0))
	n.Impact = probe.ImpactMinor
	o := read(status.Degraded, n)

	inc := only(t, run(m, 0, 1, o), Opened)[0]
	if !inc.Minor() {
		t.Fatalf("not minor: %+v", inc.Detail)
	}

	text := inc.Summary + " " + story(inc)
	const marked = "The provider marks it minor; we show it as degraded."
	if strings.Count(text, marked) != 2 || strings.Contains(text, "We show it as") || inc.SeverityWord() != "Minor (provider’s mark)" {
		t.Errorf("%q, texts = %q", inc.SeverityWord(), text)
	}

	if got := Title(&inc); got != "Acme degraded" {
		t.Errorf("title = %q", got)
	}

	// Marked higher later: the word changes, and the story says so.
	o.Notices[0].Impact = probe.ImpactHigher
	up := only(t, m.Observe(o, at(2)), Updated)[0]

	if up.SeverityWord() != "Degraded" || !strings.Contains(story(up), "It is no longer counted as minor.") ||
		!strings.Contains(up.Summary, "We show it as degraded.") {
		t.Errorf("after the higher mark: %s, %q, %q", up.SeverityWord(), up.Summary, story(up))
	}
}

// Texts stored for a minor incident without the provider's mark get it, and
// those of any other incident are left alone.
func TestRelabelGivesAStoredMinorIncidentItsWord(t *testing.T) {
	stored := Incident{
		ServiceName: "Acme", Severity: status.Degraded,
		Summary: "The official Acme status page reported a problem. We show it as Degraded. The incident lasted 5 min.",
		Detail: Detail{
			Source: SourceOfficial, Impact: probe.ImpactMinor,
			Timeline: []Entry{
				{Text: "The official status page lists an incident: “Slow exports”. We show it as Degraded."},
				{Text: "We now show it as Partial outage."},
				{Text: "Status changed to degraded."},
			},
		},
	}

	plain := stored
	plain.Detail.Impact = probe.ImpactHigher
	plain.Detail.Timeline = slices.Clone(stored.Detail.Timeline)

	if !Relabel(&stored) {
		t.Fatal("nothing changed")
	}

	got := stored.Summary + " " + story(stored)
	if strings.Contains(got, "We show it as") || strings.Count(got, "The provider marks it minor; we show it as degraded.") != 2 ||
		!strings.Contains(got, "We now show it as a partial outage.") {
		t.Errorf("texts = %q", got)
	}

	if Relabel(&stored) {
		t.Error("a second time changes again")
	}

	// Any other gets the spelling and no mark.
	if !Relabel(&plain) || Relabel(&plain) {
		t.Error("one that is not minor is not put right once")
	}

	if got := plain.Summary + " " + story(plain); strings.Contains(got, "marks it minor") || strings.Contains(got, "Degraded") ||
		!strings.Contains(got, "We now show it as a partial outage.") {
		t.Errorf("one that is not minor says %q", got)
	}
}

// An incident says its level one way, whenever its text was written.
func TestRelabelSpellsALevelAsWeDoNow(t *testing.T) {
	for old, want := range map[string]string{
		"We show it as Degraded.":                                  "We show it as degraded.",
		"We showed it as major outage.":                            "We showed it as a major outage.",
		"We show it as degraded now, major outage at its worst.":   "We show it as degraded now, a major outage at its worst.",
		"The provider marks it minor; we show it as Major outage.": "The provider marks it minor; we show it as a major outage.",
		"It does not count against AWS's status.":                  "It does not count against AWS’s status.",
		"The provider's update puts the impact from 1:00 to 2:00.": "The provider’s update puts the impact from 1:00 to 2:00.",
		"“AWS's status.” is theirs.":                               "“AWS's status.” is theirs.",
		"We show it as a partial outage.":                          "We show it as a partial outage.",
	} {
		inc := Incident{Summary: old}
		if got := Relabel(&inc); got != (old != want) || inc.Summary != want {
			t.Errorf("%q becomes %q, want %q", old, inc.Summary, want)
		}
	}
}

// The summary of an open incident that has eased says which level is now and
// which was the worst, the one its record is kept by.
func TestI104AnEasedIncidentSaysWhatItIsNowAndAtItsWorst(t *testing.T) {
	m := NewManager()
	o := read(status.Partial, note("a", "Errors", probe.OfficialPartial, at(0)))
	run(m, 0, 1, o)

	o = read(status.Degraded, note("a", "Errors", probe.OfficialDegraded, at(0)))
	inc := only(t, m.Observe(o, at(2)), Updated)[0]

	if inc.SeverityWord() != "Partial outage" || inc.LevelWord() != "Degraded now" ||
		!strings.Contains(inc.Summary, "We show it as degraded now, a partial outage at its worst.") {
		t.Errorf("listed as %q, summary %q", inc.SeverityWord(), inc.Summary)
	}
}
