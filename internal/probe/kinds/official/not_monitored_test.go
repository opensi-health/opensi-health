package official

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// A part that the page does not monitor says nothing of how it is. The names
// are those of real pages, the rest is made up.
func TestAPartThatIsNotMonitoredIsNotReadAsWorking(t *testing.T) {
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	page := func(state, more string, parts ...string) string {
		var list []string
		for _, p := range parts {
			name, st, _ := strings.Cut(p, "=")
			list = append(list, `{"id":"`+name+`","type":"status_page_resource","attributes":{"public_name":"`+name+`","status":"`+st+`"}}`)
		}

		return `{"data":{"id":"1","type":"status_page","attributes":{"aggregate_state":"` + state + `"}},"included":[` + strings.Join(list, ",") + more + `]}`
	}
	none := []string{"smithery.ai=not_monitored", "Smithery API=not_monitored", "Smithery Gateway=not_monitored"}
	report := func(title string) string {
		return `,{"id":"9","type":"status_report","attributes":{"title":"` + title + `","starts_at":"2026-12-23T08:00:00Z","aggregate_state":"degraded"}}`
	}

	for _, c := range []struct {
		name, body, state, words string
	}{
		{"none is monitored", page("operational", "", none...), probe.OfficialUnknown, "This status page doesn’t monitor the parts it lists"},
		{"none is monitored, a test entry", page("degraded", report("Test incident"), none...), probe.OfficialUnknown, "This status page doesn’t monitor the parts it lists"},
		{"none is monitored, a report is open", page("degraded", report("API errors"), none...), probe.OfficialDegraded, "API errors"},
		{"none is monitored, maintenance is planned", page("operational", `,{"id":"9","type":"status_report","attributes":{"title":"Database upgrade","starts_at":"2026-12-30T08:00:00Z","aggregate_state":"maintenance"}}`, none...), probe.OfficialUnknown, "This status page doesn’t monitor the parts it lists"},
		{"none is monitored, maintenance runs", page("maintenance", `,{"id":"9","type":"status_report","attributes":{"title":"Database upgrade","starts_at":"2026-12-30T08:00:00Z","aggregate_state":"maintenance"}}`, none...), probe.OfficialUnknown, "This status page doesn’t monitor the parts it lists"},
		{"none is monitored, a report the page calls operational", page("operational", report("API errors"), none...), probe.OfficialUnknown, "This status page doesn’t monitor the parts it lists"},
		{"some are not", page("operational", "", "Vapi API=operational", "Vapi SIP=not_monitored"), probe.OfficialOperational, "No problem in the parts this page monitors"},
		{"every monitored one is down", page("downtime", "", "Vapi API=downtime", "Vapi SIP=not_monitored"), probe.OfficialMajor, "Major outage"},
		{"all are monitored", page("operational", "", "Vapi API=operational"), probe.OfficialOperational, "All Systems Operational"},
		{"no parts", page("operational", ""), probe.OfficialOperational, "All Systems Operational"},
	} {
		st, err := parse("betterstack", []byte(c.body), "", now)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}

		if st.State != c.state || st.Description != c.words || st.Unmonitored != (c.state == probe.OfficialUnknown) {
			t.Errorf("%s: %s, %q, unmonitored %v", c.name, st.State, st.Description, st.Unmonitored)
		}
	}
}
