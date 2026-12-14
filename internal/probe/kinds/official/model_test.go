package official

import (
	"context"
	"net/http"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

func TestI21TheModelIsReadFromTheTitle(t *testing.T) {
	for title, want := range map[string]string{
		"Service Degradation for DeepSeek V4.1 Flash 1017 Flex": "DeepSeek V4.1 Flash 1017 Flex",
		"Elevated latency on Kimi K3.":                          "Kimi K3",
		"Increased errors for the GLM 5.3 Flash deployment":     "GLM 5.3 Flash deployment",
		"Elevated errors for multiple models":                   "",
		"Elevated errors for all models since 3.2 release":      "",
		"Dashboard slow for some users":                         "",
		"Errors on the dashboard":                               "",
		"Kimi K3 degraded":                                      "",
	} {
		if got := modelOf(title); got != want {
			t.Errorf("modelOf(%q) = %q, want %q", title, got, want)
		}
	}
}

// Fireworks as its page read with one model degraded: the headline is the
// incident's "major".
const fireworksOneModel = `{"page":{"id":"f","name":"Fireworks AI"},
"status":{"description":"Partial System Outage","indicator":"major"},
"components":[{"name":"Serverless inference","status":"operational"}],
"incidents":[{"name":"Service Degradation for DeepSeek V4.1 Flash 1017 Flex","status":"investigating","impact":"major","created_at":"2026-10-04T11:30:00Z"}]}`

const fireworksTwoIncidents = `{"page":{"id":"f","name":"Fireworks AI"},
"status":{"description":"Partial System Outage","indicator":"major"},
"components":[{"name":"Serverless inference","status":"partial_outage"}],
"incidents":[
 {"name":"Service Degradation for DeepSeek V4.1 Flash 1017 Flex","status":"investigating","impact":"major","created_at":"2026-10-04T11:30:00Z"},
 {"name":"Elevated errors for multiple models","status":"investigating","impact":"major","created_at":"2026-10-04T11:00:00Z"}
]}`

// I21 in docs/INVARIANTS.md: on a page that files an incident per model,
// one model's incident makes the service degraded at most, and names the
// model.
func TestI21OneModelsIncidentIsDegradedAtMost(t *testing.T) {
	per := scope{perModel: true}

	st, err := parseSummaryIn([]byte(fireworksOneModel), "", per)
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialDegraded || st.IncidentModel != "DeepSeek V4.1 Flash 1017 Flex" {
		t.Errorf("state = %s, model %q; want degraded on DeepSeek V4.1 Flash 1017 Flex", st.State, st.IncidentModel)
	}

	// An incident beside it that is not one model's is the page's word on
	// the service: nothing is capped.
	if st, err = parseSummaryIn([]byte(fireworksTwoIncidents), "", per); err != nil || st.State != probe.OfficialPartial {
		t.Errorf("with a broad incident open: state = %s, %v; want partial outage", st.State, err)
	}

	// A provider without the flag reads as before.
	if st, err = parseSummary([]byte(fireworksOneModel), ""); err != nil || st.State != probe.OfficialPartial || st.IncidentModel != "" {
		t.Errorf("without the flag: %+v, %v", st, err)
	}
}

// The flag reaches the reading through the monitor, for a feed too.
func TestI21TheProbeAppliesTheCatalogsFlag(t *testing.T) {
	for format, body := range map[string]string{"incidentio": fireworksOneModel, "rss": rssPerModel} {
		srv, _ := kittest.Server(t, func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
			_, _ = w.Write([]byte(body))
		})

		m := &catalog.Monitor{ID: 9, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL + "/summary.json", Format: format, PerModel: true}

		got := New(kittest.Deps(nil)).Probe(context.Background(), m)
		if got.Official == nil || got.Official.State != probe.OfficialDegraded || got.Official.IncidentModel == "" {
			t.Errorf("%s: official = %+v", format, got.Official)
		}
	}
}

const rssPerModel = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Acme</title>
<item><title>Outage for Llama 4.1 70B</title><link>https://status.acme.test/incident/3</link>
 <pubDate>Sun, 04 Oct 2026 11:20:00 -0000</pubDate><category>Incident</category>
 <description>We are investigating a major outage.</description></item>
</channel></rss>`
