package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// I36 in docs/INVARIANTS.md: an incident we learned of from the provider's
// page records where its duration comes from. With a window of impact the
// provider stated, the duration is that window's; without one it is the
// time from posted to resolved and says so: "(as posted)".
func TestI36AnOfficialIncidentSaysWhereItsDurationComesFrom(t *testing.T) {
	const title = "Elevated errors on Claude Opus"

	run := func(first Observation, good func() Observation) Incident {
		t.Helper()

		m := NewManager()
		m.Observe(first, at(0))
		m.Observe(first, at(1))

		var last []Event

		for i := 30; i <= 40; i++ {
			last = m.Observe(good(), at(i))
		}

		if len(last) != 1 || last[0].Kind != Resolved {
			t.Fatalf("events at the close = %s, want one resolved", kinds(last))
		}

		return last[0].Incident
	}

	bad := official(status.Degraded)
	bad.OfficialTitle, bad.OfficialStarted = title, at(0)

	closed := func(window bool) func() Observation {
		return func() Observation {
			o := official(status.Operational)
			o.OfficialResolvedTitle, o.OfficialResolved = title, at(11)

			if window {
				o.OfficialImpactStart, o.OfficialImpactEnd = at(0), at(7)
			}

			return o
		}
	}

	// The provider stated the window: its 7 minutes are the duration shown,
	// with no label, while the incident's own times stay as they were. Reports
	// add up the same window.
	impact := run(bad, closed(true))

	if impact.Detail.DurationSource != DurationImpact || !impact.Detail.ImpactStart.Equal(at(0)) || !impact.Detail.ImpactEnd.Equal(at(7)) {
		t.Errorf("detail = source %q, window %v to %v; want impact from %v to %v",
			impact.Detail.DurationSource, impact.Detail.ImpactStart, impact.Detail.ImpactEnd, at(0), at(7))
	}

	if impact.ShownDuration(at(99)) != 7*time.Minute || impact.AsPosted() || impact.DurationText(at(99)) != "7 min" {
		t.Errorf("shown %v, as posted %v, text %q; want 7 min with no label", impact.ShownDuration(at(99)), impact.AsPosted(), impact.DurationText(at(99)))
	}

	if impact.Duration(at(99)) != 7*time.Minute || !impact.ResolvedAt.Equal(at(11)) {
		t.Errorf("Duration = %v, resolved %v: reports add up the span the page shows", impact.Duration(at(99)), impact.ResolvedAt)
	}

	if !strings.Contains(impact.Summary, "lasted 7 min.") {
		t.Errorf("summary = %q, want the window's duration", impact.Summary)
	}

	// No window: the duration runs from posted to resolved, and says so.
	posted := run(bad, closed(false))

	if posted.Detail.DurationSource != DurationPosted || !posted.AsPosted() || posted.DurationText(at(99)) != "11 min (as posted)" {
		t.Errorf("source %q, as posted %v, text %q; want posted", posted.Detail.DurationSource, posted.AsPosted(), posted.DurationText(at(99)))
	}

	if !strings.Contains(posted.Summary, "lasted 11 min (as posted).") {
		t.Errorf("summary = %q, want the duration labelled as posted", posted.Summary)
	}

	// An incident we measured has a duration of our own: no source, no
	// label, and no window, whatever the provider's page says.
	measured := run(obs(status.Major, true), func() Observation {
		o := obs(status.Operational, true)
		o.OfficialResolvedTitle, o.OfficialResolved = title, at(11)
		o.OfficialImpactStart, o.OfficialImpactEnd = at(2), at(9)

		return o
	})

	if measured.Detail.DurationSource != "" || measured.AsPosted() || !measured.Detail.ImpactStart.IsZero() || strings.Contains(measured.DurationText(at(99)), "as posted") {
		t.Errorf("measured: source %q, as posted %v, window %v; want none", measured.Detail.DurationSource, measured.AsPosted(), measured.Detail.ImpactStart)
	}

	// One stored before the source was recorded is as posted too, with the
	// provider's start; without it, its start is our own reading, and stored
	// texts that say otherwise are put right. An open one is not labelled:
	// its duration is "so far".
	ours := Incident{StartedAt: at(0), ResolvedAt: at(4), Summary: "It lasted 4 min (as posted).",
		Detail: Detail{Source: SourceOfficial, DurationSource: DurationPosted, Timeline: []Entry{{Text: "Resolved. Total 4 min (as posted)."}}}}
	if ours.AsPosted() || ours.DurationText(at(99)) != "4 min (from our first reading)" {
		t.Errorf("with no start of the provider's: as posted %v, text %q", ours.AsPosted(), ours.DurationText(at(99)))
	}

	if !Relabel(&ours) || ours.Summary != "It lasted 4 min (from our first reading)." || strings.Contains(ours.Detail.Timeline[0].Text, "as posted") || Relabel(&ours) {
		t.Errorf("relabelled: %q, %q", ours.Summary, ours.Detail.Timeline[0].Text)
	}

	// The label had other words once.
	ours.Summary = "It lasted 4 min (by our own readings)."
	if !Relabel(&ours) || ours.Summary != "It lasted 4 min (from our first reading)." {
		t.Errorf("relabelled from the old words: %q", ours.Summary)
	}

	old := Incident{StartedAt: at(0), ResolvedAt: at(20), Detail: Detail{Source: SourceOfficial, VendorStarted: at(0)}}
	if Relabel(&old) || !old.AsPosted() || old.DurationText(at(99)) != "20 min (as posted)" {
		t.Errorf("an official incident stored before: as posted %v, text %q", old.AsPosted(), old.DurationText(at(99)))
	}

	open := Incident{StartedAt: at(0), Detail: Detail{Source: SourceOfficial}}
	if open.AsPosted() || open.DurationText(at(25)) != "25 min" {
		t.Errorf("an open official incident: as posted %v, text %q", open.AsPosted(), open.DurationText(at(25)))
	}
}

// I122 in docs/INVARIANTS.md: the line of the timeline that gives the window
// is there only where the incident's start and end are that window.
func TestI122TheTimelineGivesNoWindowTheIncidentDoesNot(t *testing.T) {
	const line = "The provider’s update puts the impact from "

	at := func(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }
	inc := Incident{StartedAt: at(0), ResolvedAt: at(11), Detail: Detail{Source: SourceOfficial, DurationSource: DurationImpact,
		ImpactStart: at(0), ImpactEnd: at(7), Timeline: []Entry{{Text: windowLine(at(0), at(7))}, {Text: "Resolved."}}}}

	if got := inc.ShownTimeline(); len(got) != 2 || !strings.HasPrefix(got[0].Text, line) {
		t.Errorf("the window's line is not shown: %+v", got)
	}

	// Another window than the line's, and a window that is refused because it
	// begins after we first read the incident.
	for _, from := range []int{1, 2} {
		inc.Detail.ImpactStart = at(from)

		if got := inc.ShownTimeline(); len(got) != 1 || got[0].Text != "Resolved." {
			t.Errorf("window from minute %d: %+v", from, got)
		}

		written := inc
		written.Detail.Timeline = nil
		written.sayWindow(at(12))

		if _, _, ok := written.Window(); ok != (len(written.Detail.Timeline) == 1) {
			t.Errorf("window from minute %d: has one %v, lines %+v", from, ok, written.Detail.Timeline)
		}
	}
}
