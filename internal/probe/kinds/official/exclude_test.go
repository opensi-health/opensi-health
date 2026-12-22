package official

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Vercel's page in the shape Statuspage serves it, with a group component.
// The component names are from the catalog, not read from the live page.
func vercelPage(gateway, v0, builds, indicator, incidents string) []byte {
	return []byte(`{"page":{"id":"p","name":"Vercel","url":"https://www.vercel-status.com"},
"components":[
 {"id":"g","name":"Products","status":"major_outage","group":true,"components":["a","b","c"]},
 {"id":"a","name":"AI Gateway","status":"` + gateway + `","group":false,"group_id":"g"},
 {"id":"b","name":"v0","status":"` + v0 + `","group":false,"group_id":"g"},
 {"id":"c","name":"Builds","status":"` + builds + `","group":false,"group_id":"g"},
 {"id":"d","name":"iad1","status":"operational","group":false}
],
"incidents":[` + incidents + `],"scheduled_maintenances":[],
"status":{"indicator":"` + indicator + `","description":"x"}}`)
}

var vercelScope = scope{excluded: []string{"AI Gateway", "v0"}, whole: true}

func openOn(name, impact, component string) string {
	return `{"name":"` + name + `","status":"investigating","impact":"` + impact + `","created_at":"2026-12-22T10:00:00Z","components":[{"name":"` + component + `"}]}`
}

func TestAnExcludedComponentSetsNothing(t *testing.T) {
	page := vercelPage("major_outage", "partial_outage", "operational", "major",
		openOn("Gateway errors", "major", "AI Gateway")+","+openOn("v0 is down", "critical", "v0"))

	st, err := parseSummaryIn(page, "", vercelScope)
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialOperational || st.IncidentTitle != "" || st.OtherTitle != "" || st.Description != "All Systems Operational" {
		t.Errorf("state = %+v, want operational and nothing named", st)
	}
}

func TestEveryOtherComponentCounts(t *testing.T) {
	page := vercelPage("operational", "operational", "partial_outage", "major",
		openOn("Builds are failing", "major", "Builds"))

	st, err := parseSummaryIn(page, "", vercelScope)
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialPartial || st.IncidentTitle != "Builds are failing" || st.Description != "Builds are failing" {
		t.Errorf("state = %+v", st)
	}

	// Never worse than what the page says of itself.
	page = vercelPage("operational", "operational", "major_outage", "minor", "")

	if st, _ = parseSummaryIn(page, "", vercelScope); st.State != probe.OfficialDegraded {
		t.Errorf("state = %s, want the page's own degraded", st.State)
	}
}
