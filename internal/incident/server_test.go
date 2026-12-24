package incident

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
)

func server(s status.Status) Observation {
	o := obs(s, true)
	o.Affected, o.Healthy, o.Reach = nil, nil, true

	return o
}

// Checks of an API server run no model: the texts speak of the checks.
func TestChecksOfTheServerAreNotCalledRequests(t *testing.T) {
	m := NewManager()
	m.Observe(server(status.Major), at(0))

	inc := m.Observe(server(status.Major), at(1))[0].Incident
	if inc.Summary != "About 9 in 10 of our checks failed at the worst point; ongoing for 1 min." ||
		inc.Detail.Timeline[0].Text != "Our checks from Mumbai get no good answer from its API server." {
		t.Errorf("%q, %q", inc.Summary, inc.Detail.Timeline[0].Text)
	}

	// The model calls beside them were answered: there is no share to give.
	inc.Detail.MinSuccess = 1
	if got := Summarise(&inc, at(1)); got != "The Acme API server did not answer our checks; ongoing for 1 min." {
		t.Errorf("no share: %q", got)
	}

	// Once a model fails too it is more than the server.
	if inc.Detail.Models = []string{"big"}; inc.ServerCheck() {
		t.Error("an incident with a failing model is told as a server check")
	}
}

// A stored incident is told in today's words, once.
func TestStoredServerChecksArePutRight(t *testing.T) {
	stored := func(first string, models ...string) *Incident {
		return &Incident{ServiceName: "Acme", Severity: status.Major, StartedAt: at(0), ResolvedAt: at(4),
			Summary: "About half of requests failed at the worst point; the incident lasted 4 min.",
			Detail: Detail{Models: models, Regions: []string{"bom"}, MinSuccess: 0.5, Series: []Point{{}}, Timeline: []Entry{
				{Text: first}, {Text: "Incident opened after 2 bad windows in a row."}, {Text: "Success rate recovering."},
				{Text: "Resolved: our checks have found no problem for 10 min. Total 4 min."}}}}
	}

	lines := func(inc *Incident) string {
		var out []string
		for _, e := range inc.Detail.Timeline {
			out = append(out, e.Text)
		}

		return strings.Join(out, "|")
	}

	inc := stored("Our probes see most requests failing from Mumbai.")
	if !Relabel(inc) || Relabel(inc) {
		t.Error("not put right once")
	}

	if got, want := lines(inc), "Our checks from Mumbai get no good answer from its API server.|Incident opened: our checks showed a problem on 2 readings in a row.|"+
		"Its API server answers our checks again.|Closed: our checks have found no problem for 10 min. Total 4 min."; got != want {
		t.Errorf("timeline = %q", got)
	}

	if want := "About half of our checks failed at the worst point; the incident lasted 4 min."; inc.Summary != want || Summarise(inc, at(20)) != want {
		t.Errorf("summary = %q, written now %q", inc.Summary, Summarise(inc, at(20)))
	}

	// One of model calls keeps its words.
	calls := stored("Our probes see most requests failing on big from Mumbai.", "big")
	Relabel(calls)

	if calls.ServerCheck() || !strings.HasPrefix(calls.Summary, "About half of requests") || !strings.Contains(lines(calls), "on big from Mumbai.|") || !strings.Contains(lines(calls), "|Success rate recovering.|") {
		t.Errorf("calls: %q, %q", calls.Summary, lines(calls))
	}
}
