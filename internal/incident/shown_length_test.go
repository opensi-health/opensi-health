package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// The ten minutes we wait to be sure are no part of an incident: its length
// stands still from the first reading with no problem, and closing changes
// nothing of it.
func TestTheLengthStandsStillWhileAnIncidentRecovers(t *testing.T) {
	m := NewManager()
	m.Observe(official(status.Partial), at(0))
	m.Observe(official(status.Partial), at(1))
	m.Observe(official(status.Operational), at(19))

	for i := 20; i < 29; i++ {
		m.Observe(official(status.Operational), at(i))

		inc, open := m.Open(7)
		if !open || inc.ShownDuration(at(i)) != 19*time.Minute || inc.Duration(at(i)) != 19*time.Minute {
			t.Fatalf("minute %d: open %v, shown %v, counted %v; want 19 min", i, open, inc.ShownDuration(at(i)), inc.Duration(at(i)))
		}
	}

	evs := m.Observe(official(status.Operational), at(29))
	if kinds(evs) != "resolved" {
		t.Fatalf("events = %s", kinds(evs))
	}

	if inc := evs[0].Incident; inc.ShownDuration(at(29)) != 19*time.Minute || !inc.ResolvedAt.Equal(at(19)) {
		t.Errorf("closed: %v, ended %v", inc.ShownDuration(at(29)), inc.ResolvedAt)
	}
}

// 13:02 to 13:22 is 20 min, whatever the seconds that no page shows.
func TestTheLengthIsTheDifferenceOfTheTwoMinutesShown(t *testing.T) {
	day := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)
	inc := &Incident{ServiceName: "Acme", Severity: status.Partial, StartedAt: day.Add(2*time.Minute + 50*time.Second), ResolvedAt: day.Add(22*time.Minute + 5*time.Second),
		Summary: "Acme had a partial outage; the incident lasted 19 min. We detected it 3 min before the official status page.",
		Detail:  Detail{Timeline: []Entry{{Text: "Resolved: our checks have found no problem for 10 min. Total 19 min."}}}}

	if got := inc.DurationText(day); got != "20 min" || inc.Duration(day) != 20*time.Minute {
		t.Errorf("length = %q, counted %v, want 20 min", got, inc.Duration(day))
	}

	// What was stored with the seconds counted is put right once.
	if !Relabel(inc) || Relabel(inc) || !strings.HasSuffix(inc.Detail.Timeline[0].Text, " Total 20 min.") ||
		inc.Summary != "Acme had a partial outage; the incident lasted 20 min. We detected it 3 min before the official status page." {
		t.Errorf("stored: %q, %q", inc.Summary, inc.Detail.Timeline[0].Text)
	}

	inc.ResolvedAt = inc.StartedAt.Add(5 * time.Second)
	if got := inc.DurationText(day); got != "under a minute" || len(inc.CountedSpans(day)) != 1 || inc.Duration(day) <= 0 {
		t.Errorf("inside one minute: %q, %v", got, inc.CountedSpans(day))
	}
}

// A page with only a headline lists no incident, and no line says it did.
func TestAHeadlineIsNoListedIncident(t *testing.T) {
	m := NewManager()

	bad := firstSeen(time.Time{})
	bad.Headline, bad.OfficialTitle = "Partial System Outage", "Partial System Outage"

	inc := openOn(t, m, bad, 0)
	if inc.Listed() || !strings.HasPrefix(inc.Detail.Timeline[0].Text, "The official status page already reported a problem when we started watching") {
		t.Errorf("listed %v: %q", inc.Listed(), inc.Detail.Timeline[0].Text)
	}

	// One stored in the older words is put right once.
	inc.Detail.Timeline = append(inc.Detail.Timeline[:0:0], Entry{Text: alreadyListed + ". We show it as degraded."}, Entry{Text: noLongerListed}, Entry{At: at(30), Text: goneLine + " We take 14:41 UTC, when it was first gone, as the end."})
	inc.Detail.DurationSource, inc.ResolvedAt = DurationRead, at(20)

	if !Relabel(&inc) || Relabel(&inc) {
		t.Error("not put right once")
	}

	for i, want := range []string{alreadyReported + ". We show it as degraded.", noLongerBad, quietLine + " We take " + at(20).Format("15:04 UTC") + ", our first reading with no problem, as the end."} {
		if got := inc.Detail.Timeline[i].Text; got != want {
			t.Errorf("line %d = %q, want %q", i, got, want)
		}
	}

	inc.Detail.VendorID = "x1"
	if !inc.Listed() {
		t.Error("one with an id of the provider's is listed")
	}
}
