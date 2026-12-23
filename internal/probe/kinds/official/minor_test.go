package official

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Where a format has a field for how bad the vendor says an incident is, the
// reading carries its lowest mark as "minor".
func TestTheVendorsOwnImpactMarkIsRead(t *testing.T) {
	statuspage := func(incidents string) string {
		return `{"page":{"id":"p"},"components":[],"scheduled_maintenances":[],"status":{"indicator":"minor"},"incidents":[` + incidents + `]}`
	}
	sp := func(impact string) string {
		return `{"name":"x","status":"identified","impact":"` + impact + `","created_at":"2026-10-04T10:00:00Z"}`
	}
	instatus := func(impact string) string {
		return `{"page":{"status":"HASISSUES"},"activeIncidents":[{"name":"x","started":"2026-10-04T10:00:00Z","impact":"` + impact + `"}]}`
	}
	google := func(impact string) string {
		return `[{"begin":"2026-10-04T10:00:00Z","external_desc":"x","status_impact":"` + impact + `","affected_products":[{"id":"gm","title":"Gemini"}]}]`
	}
	better := func(state string) string {
		return `{"data":{"attributes":{"aggregate_state":"degraded"}},"included":[{"type":"status_report","attributes":{"title":"x","aggregate_state":"` + state + `"}}]}`
	}
	aws := func(status string) string {
		return `[{"date":"1791108000","region_name":"Ohio","status":"` + status + `","service_name":"EC2","summary":"x"}]`
	}
	rss := func(category string) string {
		return `<rss><channel><item><title>Errors</title><link>u</link><pubDate>Sun, 04 Oct 2026 10:00:00 GMT</pubDate><category>` + category + `</category></item></channel></rss>`
	}

	for name, tc := range map[string]struct {
		read func() (probe.OfficialState, error)
		want string
	}{
		"statuspage minor": {func() (probe.OfficialState, error) { return parseSummary([]byte(statuspage(sp("minor"))), "") }, probe.ImpactMinor},
		"statuspage major": {func() (probe.OfficialState, error) { return parseSummary([]byte(statuspage(sp("major"))), "") }, probe.ImpactHigher},
		"statuspage one of two": {func() (probe.OfficialState, error) {
			return parseSummary([]byte(statuspage(sp("minor")+","+sp("critical"))), "")
		}, probe.ImpactHigher},
		"statuspage unmarked": {func() (probe.OfficialState, error) { return parseSummary([]byte(statuspage(sp(""))), "") }, ""},
		"incidentio": {func() (probe.OfficialState, error) {
			return parseSummary([]byte(`{"page_title":"a","ongoing_incidents":[{"name":"x","status":"identified","current_worst_impact":"degraded_performance"}]}`), "")
		}, probe.ImpactMinor},
		"instatus minor":   {func() (probe.OfficialState, error) { return parseInstatus([]byte(instatus("DEGRADEDPERFORMANCE"))) }, probe.ImpactMinor},
		"instatus partial": {func() (probe.OfficialState, error) { return parseInstatus([]byte(instatus("PARTIALOUTAGE"))) }, probe.ImpactHigher},
		"workspace information": {func() (probe.OfficialState, error) {
			return parseWorkspace([]byte(google("SERVICE_INFORMATION")), "gm")
		}, probe.ImpactMinor},
		"workspace disruption": {func() (probe.OfficialState, error) { return parseWorkspace([]byte(google("SERVICE_DISRUPTION")), "gm") }, probe.ImpactHigher},
		"gcloud information":   {func() (probe.OfficialState, error) { return parseGCloud([]byte(google("SERVICE_INFORMATION")), now) }, probe.ImpactMinor},
		"betterstack degraded": {func() (probe.OfficialState, error) { return parseBetterStack([]byte(better("degraded")), now) }, probe.ImpactMinor},
		"betterstack downtime": {func() (probe.OfficialState, error) { return parseBetterStack([]byte(better("downtime")), now) }, probe.ImpactHigher},
		"aws information":      {func() (probe.OfficialState, error) { return parseAWSHealth([]byte(aws("1")), now) }, probe.ImpactMinor},
		"aws disruption":       {func() (probe.OfficialState, error) { return parseAWSHealth([]byte(aws("3")), now) }, probe.ImpactHigher},
		"feed info":            {func() (probe.OfficialState, error) { return parseFeed([]byte(rss("info")), "", now) }, probe.ImpactMinor},
		"feed outage":          {func() (probe.OfficialState, error) { return parseFeed([]byte(rss("outage")), "", now) }, probe.ImpactHigher},
		"feed unmarked":        {func() (probe.OfficialState, error) { return parseFeed([]byte(rss("api")), "", now) }, ""},
	} {
		got, err := tc.read()
		if err != nil || got.IncidentImpact != tc.want {
			t.Errorf("%s: impact %q (state %q, %v), want %q", name, got.IncidentImpact, got.State, err, tc.want)
		}
	}
}

// The parts an open incident names are read with it, each once.
func TestTheIncidentsPartsAreRead(t *testing.T) {
	page := `{"page":{"id":"p"},"components":[],"status":{"indicator":"minor"},"incidents":[` +
		`{"name":"x","status":"identified","components":[{"name":"API"},{"name":"Exports"}]},` +
		`{"name":"y","status":"monitoring","components":[{"name":"API"}]},` +
		`{"name":"z","status":"resolved","components":[{"name":"Billing"}]}]}`

	got, err := parseSummary([]byte(page), "")
	if err != nil || got.IncidentParts != "API\nExports" {
		t.Errorf("parts %q, %v", got.IncidentParts, err)
	}
}
