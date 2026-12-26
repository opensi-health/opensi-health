package official

import (
	"fmt"
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Mistral's page on 26 December 2026: the headline and the incident are
// marked critical, six parts are partly out and ten are up.
func TestCriticalBesidePartsThatAreUp(t *testing.T) {
	named := func(first, a, second, b string) []byte {
		return []byte(fmt.Sprintf(`{"status":{"indicator":"critical","description":"Outage"},
"components":[{"name":%q,"status":%q},{"name":%q,"status":%q}],
"incidents":[{"id":"1","name":"Outage","status":"investigating","impact":"critical","started_at":"2026-12-26T00:57:00Z"}]}`, first, a, second, b))
	}
	page := func(a, b, c string) []byte {
		return []byte(fmt.Sprintf(`{"status":{"indicator":"critical","description":"Degraded Performance"},
"components":[{"name":"APIs","status":"major_outage","group":true},{"name":"Completion API","status":%q},{"name":"Embedding API","status":%q},{"name":"Files API","status":%q}],
"incidents":[{"id":"1","name":"Mistral Services Impacted","status":"investigating","impact":"critical","started_at":"2026-12-26T00:57:00Z"}]}`, a, b, c))
	}

	for name, tc := range map[string]struct {
		body []byte
		sc   scope
		want string
	}{
		"some partly out, some up": {page("partial_outage", "partial_outage", "operational"), scope{}, probe.OfficialPartial},
		"some slow, some up":       {page("degraded_performance", "operational", "operational"), scope{}, probe.OfficialPartial},
		"one fully out":            {page("major_outage", "partial_outage", "operational"), scope{}, probe.OfficialMajor},
		"none up":                  {page("partial_outage", "partial_outage", "partial_outage"), scope{}, probe.OfficialMajor},
		"parts not marked":         {page("operational", "operational", "operational"), scope{}, probe.OfficialMajor},
		"only the docs are up":     {named("API", "degraded_performance", "Documentation", "operational"), scope{}, probe.OfficialMajor},
		"only the website is up":   {named("API", "partial_outage", "Homepage", "operational"), scope{}, probe.OfficialMajor},
		"a mark we can't read":     {page("on fire", "partial_outage", "operational"), scope{}, probe.OfficialMajor},
		"one in maintenance":       {page("under_maintenance", "partial_outage", "under_maintenance"), scope{}, probe.OfficialMajor},
		"other companies' parts":   {named("Editor", "partial_outage", "Stripe API", "operational"), scope{mixed: true}, probe.OfficialMajor},
		"ours are not up": {page("partial_outage", "partial_outage", "operational"),
			scope{components: []string{"Completion API", "Embedding API"}}, probe.OfficialMajor},
	} {
		got, err := parseSummaryIn(tc.body, "", tc.sc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if got.State != tc.want {
			t.Errorf("%s: state %q, want %q", name, got.State, tc.want)
		}

		list := probe.UnpackNotices(got.Notices)
		if len(list) != 1 || list[0].State != tc.want || list[0].Impact != markOf("critical") {
			t.Errorf("%s: incident %+v, want state %q with the page's own mark", name, list, tc.want)
		}
	}
}
