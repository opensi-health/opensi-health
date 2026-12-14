package official

import (
	"context"
	"net/http"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

// Anthropic's page as it read with an incident on the Microsoft 365 add-in:
// the page's headline is "minor" for that alone.
const claudePageOtherProduct = `{"page":{"id":"p","name":"Anthropic"},
"components":[
 {"name":"claude.ai","status":"operational"},
 {"name":"Claude API (api.anthropic.com)","status":"operational"},
 {"name":"Claude Code","status":"operational"},
 {"name":"Claude for Microsoft 365","status":"degraded_performance"}
],
"incidents":[
 {"name":"Claude for Microsoft 365 add-in missing for some users","status":"identified","impact":"minor",
  "started_at":"2026-10-04T10:00:00Z","components":[{"name":"Claude for Microsoft 365"}]}
],
"scheduled_maintenances":[],"status":{"indicator":"minor","description":"Minor Service Outage"}}`

var claudeScope = scope{components: []string{"Claude API (api.anthropic.com)", "claude.ai"}}

// I20 in docs/INVARIANTS.md: an incident the provider's page files under
// components that are none of the service's is another product's. It sets
// nothing about the service; it is reported apart, to be listed.
func TestI20AnIncidentOnAnotherProductDoesNotSetTheStatus(t *testing.T) {
	st, err := parseSummaryIn([]byte(claudePageOtherProduct), "", claudeScope)
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialOperational || st.IncidentTitle != "" {
		t.Errorf("state = %s, incident %q; another product's incident must not set them", st.State, st.IncidentTitle)
	}

	if st.OtherTitle != "Claude for Microsoft 365 add-in missing for some users" || st.OtherState != probe.OfficialDegraded || st.OtherStarted.IsZero() {
		t.Errorf("other = %q (%s, %v), want the add-in incident reported apart", st.OtherTitle, st.OtherState, st.OtherStarted)
	}

	// Without the list, the page reads as before: every incident counts.
	whole, err := parseSummary([]byte(claudePageOtherProduct), "")
	if err != nil || whole.State != probe.OfficialDegraded || whole.OtherTitle != "" {
		t.Errorf("without an allow-list: %+v, %v", whole, err)
	}
}

func TestI20AnIncidentOnAListedComponentOrOnNoneCounts(t *testing.T) {
	tests := []struct {
		name, incidents, want, title string
	}{
		{"on a listed component, spelt in another case",
			`[{"name":"Elevated errors on claude.ai","status":"investigating","impact":"major","started_at":"2026-10-04T11:00:00Z","components":[{"name":"CLAUDE.AI"}]}]`,
			probe.OfficialPartial, "Elevated errors on claude.ai"},
		{"on a listed component among others",
			`[{"name":"Errors everywhere","status":"investigating","impact":"critical","started_at":"2026-10-04T11:00:00Z","components":[{"name":"Claude Code"},{"name":"Claude API (api.anthropic.com)"}]}]`,
			probe.OfficialMajor, "Errors everywhere"},
		{"in affected_components",
			`[{"name":"Slow API","status":"investigating","impact":"minor","started_at":"2026-10-04T11:00:00Z","affected_components":[{"name":"Claude API (api.anthropic.com)"}]}]`,
			probe.OfficialDegraded, "Slow API"},
		{"naming no component",
			`[{"name":"Something is wrong","status":"investigating","impact":"major","started_at":"2026-10-04T11:00:00Z"}]`,
			probe.OfficialPartial, "Something is wrong"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			page := `{"components":[{"name":"claude.ai","status":"operational"},{"name":"Claude API (api.anthropic.com)","status":"operational"},{"name":"Claude Code","status":"operational"}],
"incidents":` + tc.incidents + `,"status":{"indicator":"major","description":"Partial System Outage"}}`

			st, err := parseSummaryIn([]byte(page), "", claudeScope)
			if err != nil {
				t.Fatal(err)
			}

			if st.State != tc.want || st.IncidentTitle != tc.title || st.OtherTitle != "" {
				t.Errorf("state = %s, incident %q, other %q; want %s and %q", st.State, st.IncidentTitle, st.OtherTitle, tc.want, tc.title)
			}
		})
	}
}

func TestI20AListedComponentsOwnStateCounts(t *testing.T) {
	page := `{"components":[{"name":"claude.ai","status":"partial_outage"},{"name":"Claude Code","status":"major_outage"}],
"incidents":[],"status":{"indicator":"critical","description":"Major System Outage"}}`

	st, err := parseSummaryIn([]byte(page), "", claudeScope)
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialPartial {
		t.Errorf("state = %s, want the listed component's partial outage, not another's major one", st.State)
	}
}

// A page that renamed its components lists none of the allow-list. Reading
// every incident as another product's would hide them all; the list is not
// used and the page reads as a whole.
func TestI20AnAllowListThePageNoLongerHasIsNotUsed(t *testing.T) {
	st, err := parseSummaryIn([]byte(claudePageOtherProduct), "", scope{components: []string{"Renamed API"}})
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialDegraded || st.IncidentTitle == "" || st.OtherTitle != "" {
		t.Errorf("state = %s, incident %q, other %q; want the page read as a whole", st.State, st.IncidentTitle, st.OtherTitle)
	}
}

// Claude Code keeps reading its one component through "#component=".
func TestI20AComponentInTheURLStillNarrowsThePage(t *testing.T) {
	st, err := parseSummary([]byte(claudePageOtherProduct), "Claude Code")
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialOperational || st.IncidentTitle != "" || st.OtherTitle != "" {
		t.Errorf("Claude Code = %+v, want operational with no incident", st)
	}
}

// The catalog's list reaches the reading through the monitor.
func TestI20TheProbeReadsThePageWithTheCatalogsList(t *testing.T) {
	srv, _ := kittest.Server(t, func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
		_, _ = w.Write([]byte(claudePageOtherProduct))
	})

	m := &catalog.Monitor{ID: 9, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL + "/summary.json",
		Format: "statuspage", Components: claudeScope.components}

	got := New(kittest.Deps(nil)).Probe(context.Background(), m)
	if got.Official == nil || got.Official.State != probe.OfficialOperational || got.Official.OtherTitle == "" {
		t.Fatalf("official = %+v", got.Official)
	}
}
