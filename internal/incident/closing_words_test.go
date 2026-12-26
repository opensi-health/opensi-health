package incident

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
)

// Nothing of an incident with no problem at its last reading shows now: its
// summary quotes the page in the past tense. When the problem comes back, so
// does the present.
func TestARecoveringIncidentIsSaidInThePast(t *testing.T) {
	m := NewManager()

	bad := official(status.Degraded)
	bad.Headline, bad.OfficialTitle = "Minor Service Outage", "API errors"

	m.Observe(bad, at(0))
	m.Observe(bad, at(1))
	m.Observe(official(status.Operational), at(5))

	inc, _ := m.Open(7)
	want := "The official Acme status page said: “Minor Service Outage”. Its incident was: “API errors”. We showed it as degraded. Our first reading with no problem was at " + at(5).Format("15:04") + " UTC."

	if got := Summarise(&inc, at(7)); !strings.HasPrefix(got, want) {
		t.Errorf("recovering: %q, want %q", got, want)
	}

	m.Observe(bad, at(7))

	inc, _ = m.Open(7)
	if got := Summarise(&inc, at(8)); !strings.Contains(got, " says: “") || !strings.Contains(got, "We show it as degraded.") {
		t.Errorf("back again: %q", got)
	}
}

// A page whose headline is all it gives is quoted once.
func TestAHeadlineIsNotQuotedTwice(t *testing.T) {
	inc := &Incident{ServiceName: "Acme", Severity: status.Partial, Current: status.Partial, StartedAt: at(0),
		Detail: Detail{Source: SourceOfficial, Headline: "Partial System Outage", OfficialTitle: "Partial System Outage"}}

	want := "The official Acme status page says: “Partial System Outage”. We show it as a partial outage. Ongoing for 5 min."
	if got := Summarise(inc, at(5)); got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}

// The closing lines stored in older words are put right once, with the time
// that is the end and the total they had.
func TestStoredClosingLinesArePutRight(t *testing.T) {
	line := func(d Detail, text string) string {
		d.Source, d.Timeline = SourceOfficial, []Entry{{At: at(30), Text: text}}
		inc := &Incident{ServiceName: "Acme", Severity: status.Degraded, StartedAt: at(0), ResolvedAt: at(20), Detail: d}

		if !Relabel(inc) || Relabel(inc) {
			t.Errorf("%q: not put right once: %q", text, inc.Detail.Timeline[0].Text)
		}

		return inc.Detail.Timeline[0].Text
	}

	end := at(20).Format("15:04 UTC")

	for _, c := range []struct {
		d         Detail
		old, want string
	}{
		{Detail{DurationSource: DurationRead}, "Resolved after 10 calm minutes. Total 20 min.",
			"Resolved: the official status page has shown no problem for 10 min. We take " + end + ", our first reading with no problem, as the end. Total 20 min."},
		{Detail{DurationSource: DurationPosted, VendorStarted: at(0)}, "Resolved after 10 calm minutes. Total 20 min (as posted).",
			"Resolved: the official status page has shown no problem for 10 min. Total 20 min (as posted)."},
		{Detail{DurationSource: DurationRead, VendorID: "x1"}, "Resolved: the official status page has not listed it as open for 10 min. The end is our own reading. Total 20 min.",
			"Resolved: the official status page has not listed it as open for 10 min. We take " + end + ", when it was first gone, as the end. Total 20 min."},
	} {
		if got := line(c.d, c.old); got != c.want {
			t.Errorf("%q became %q, want %q", c.old, got, c.want)
		}
	}

	measured := &Incident{ServiceName: "Acme", Severity: status.Major, StartedAt: at(0), ResolvedAt: at(20),
		Detail: Detail{Timeline: []Entry{{At: at(30), Text: "Resolved after 10 calm minutes. Total 20 min."}}}}
	Relabel(measured)

	if got := measured.Detail.Timeline[0].Text; got != "Closed: our checks have found no problem for 10 min. Total 20 min." {
		t.Errorf("measured: %q", got)
	}
}

// An incident opened again has a closing line for each stretch. The end that
// is stored is the last one's, so an earlier line is not given it.
func TestAnEarlierClosingLineKeepsItsOwnEnd(t *testing.T) {
	const old = "Resolved: the official status page has not listed it as open for 10 min. The end is our own reading. Total 20 min."

	inc := &Incident{ServiceName: "Acme", Severity: status.Degraded, StartedAt: at(0), ResolvedAt: at(320),
		Detail: Detail{Source: SourceOfficial, VendorID: "x1", DurationSource: DurationRead, ReopenedAt: at(300),
			Periods: []Period{{From: at(0), To: at(20)}}, Timeline: []Entry{{At: at(30), Text: old}, {At: at(330), Text: old}}}}
	Relabel(inc)

	if got := inc.Detail.Timeline[0].Text; got != old {
		t.Errorf("the first stretch: %q", got)
	}

	if got := inc.Detail.Timeline[1].Text; !strings.Contains(got, "We take "+at(320).Format("15:04 UTC")) {
		t.Errorf("the last stretch: %q", got)
	}
}
