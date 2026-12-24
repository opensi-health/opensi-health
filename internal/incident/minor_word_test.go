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
		!strings.Contains(got, "We now show it as Partial outage.") {
		t.Errorf("texts = %q", got)
	}

	if Relabel(&stored) {
		t.Error("a second time changes again")
	}

	if Relabel(&plain) {
		t.Errorf("an incident that is not minor was rewritten: %q", story(plain))
	}
}

// An open incident that has eased is listed by how bad it was at its worst.
// Its summary says which word is which, so the two do not contradict.
func TestI104AnEasedIncidentSaysWhatItIsNowAndAtItsWorst(t *testing.T) {
	m := NewManager()
	o := read(status.Partial, note("a", "Errors", probe.OfficialPartial, at(0)))
	run(m, 0, 1, o)

	o = read(status.Degraded, note("a", "Errors", probe.OfficialDegraded, at(0)))
	inc := only(t, m.Observe(o, at(2)), Updated)[0]

	if inc.SeverityWord() != "Partial outage" ||
		!strings.Contains(inc.Summary, "We show it as degraded now, partial outage at its worst.") {
		t.Errorf("listed as %q, summary %q", inc.SeverityWord(), inc.Summary)
	}
}
