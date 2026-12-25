package official

import (
	"context"
	"net/http"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
	"github.com/opensi-health/opensi-health/internal/status"
)

func TestI41TheRouteIsReadFromAGatewayTitle(t *testing.T) {
	for title, want := range map[string]string{
		"Elevated errors on Meta Provider":               "Meta",
		"Increased latency for the DeepInfra provider":   "DeepInfra",
		"Anthropic provider degraded":                    "Anthropic",
		"Errors on Google Vertex provider":               "Google Vertex",
		"Elevated errors on multiple providers":          "",
		"Elevated errors affecting several upstream":     "",
		"Errors on some provider requests":               "",
		"API outage":                                     "",
		"Elevated errors on the dashboard":               "",
		"Degraded performance on all upstream providers": "",
		// Real titles of status.openrouter.ai, June to December 2026.
		"Elevated errors on inclusionAI: Ling 3.0 Flash":                           "",
		"Elevated errors on Google Gemini models":                                  "",
		"Increased API request errors for some regions in Asia":                    "",
		"Errors on some requests routed to DeepSeek's own API":                     "DeepSeek",
		"Errors on requests to Meta models":                                        "",
		"Microsoft Azure is down on OpenRouter":                                    "Microsoft Azure",
		"Failing inference requests":                                               "",
		"Video webhooks are not being called":                                      "",
		"Activity logs, usage metrics reporting are experiencing delays":           "",
		"Increased errors and latency on API requests in the US Pacific Northwest": "",
		"Usage Reporting Delays in Web App":                                        "",
		"Meta Provider API calls are failing on OpenRouter with error 401.":        "Meta",
		"Sign-in and sign-up failures on openrouter.ai":                            "",
		"Degraded video generation API":                                            "",
		"Web application degraded":                                                 "",
		"Elevated 429s on Anthropic and OpenAI":                                    "",
		"Backfill":                                                                 "",

		"The API is down on OpenRouter":         "",
		"Requests routed to Meta and DeepSeek":  "",
		"Errors on requests routed to Together": "Together",
	} {
		if got := routeOf(title); got != want {
			t.Errorf("routeOf(%q) = %q, want %q", title, got, want)
		}
	}
}

// OpenRouter's notice of one upstream provider is one route of many: it
// makes the gateway degraded at most, never a major outage, even when the
// notice's words ("unavailable", "down") would otherwise read as one.
func TestI41OneRoutesIncidentCapsTheGatewayAtDegraded(t *testing.T) {
	cases := map[string]struct {
		body     string
		perRoute bool
		want     string
	}{
		"one provider, flagged":        {rssOneRoute, true, probe.OfficialDegraded},
		"one model, flagged":           {rssPerModel, true, probe.OfficialDegraded},
		"whole gateway, flagged":       {rssWholeGateway, true, probe.OfficialMajor},
		"one provider, not flagged":    {rssOneRoute, false, probe.OfficialPartial},
		"elevated errors reads plural": {rssElevatedErrors, false, probe.OfficialPartial},
	}

	for name, c := range cases {
		srv, _ := kittest.Server(t, func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
			_, _ = w.Write([]byte(c.body))
		})

		m := &catalog.Monitor{ID: 9, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL + "/history.rss", Format: "rss", PerRoute: c.perRoute}

		got := New(kittest.Deps(nil)).Probe(context.Background(), m)
		if got.Official == nil || got.Official.State != c.want {
			t.Errorf("%s: official = %+v, want %s", name, got.Official, c.want)

			continue
		}

		// What the site shows: the page's word, fused with calls that pass.
		if c.want == probe.OfficialDegraded {
			if h, _ := engine.Fuse(status.Operational, engine.OfficialStatus(got.Official.State)); h != status.Degraded {
				t.Errorf("%s: headline = %v, want Degraded", name, h)
			}
		}
	}
}

// A summary page flagged per route caps a one-route incident the same way.
func TestI41OneRoutesIncidentOnASummaryPage(t *testing.T) {
	st, err := parseSummaryIn([]byte(summaryOneRoute), "", scope{perRoute: true})
	if err != nil || st.State != probe.OfficialDegraded {
		t.Errorf("per route: %+v, %v; want degraded", st, err)
	}

	if st, err = parseSummaryIn([]byte(summaryOneRoute), "", scope{}); err != nil || st.State != probe.OfficialMajor {
		t.Errorf("not flagged: %+v, %v; want major outage", st, err)
	}
}

const rssOneRoute = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>OpenRouter</title>
<item><title>Elevated errors on Meta Provider</title><link>https://status.openrouter.ai/incident/7</link>
 <pubDate>Sun, 04 Oct 2026 11:20:00 -0000</pubDate>
 <description>Requests routed to Meta are failing; Meta models are unavailable while we investigate the outage.</description></item>
</channel></rss>`

const rssWholeGateway = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>OpenRouter</title>
<item><title>API outage</title><link>https://status.openrouter.ai/incident/8</link>
 <pubDate>Sun, 04 Oct 2026 11:20:00 -0000</pubDate>
 <description>The API is down for all requests.</description></item>
</channel></rss>`

const rssElevatedErrors = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Acme</title>
<item><title>Elevated errors</title><link>https://status.acme.test/incident/9</link>
 <pubDate>Sun, 04 Oct 2026 11:20:00 -0000</pubDate>
 <description>Some requests are down.</description></item>
</channel></rss>`

const summaryOneRoute = `{"page_title":"Gateway","ongoing_incidents":[
 {"name":"Elevated errors on Meta Provider","status":"investigating","current_worst_impact":"full_outage","started_at":"2026-10-04T11:20:00Z"}
]}`

// Where a title says only that something is down on the gateway, or that
// requests were routed somewhere, it names a route when that is a provider we
// know: a part of the gateway itself is the gateway's.
func TestI41APartOfTheGatewayIsNoRoute(t *testing.T) {
	for title, want := range map[string]string{
		"Authentication is down on OpenRouter":       "",
		"Login is down on OpenRouter":                "",
		"Checkout is down on OpenRouter":             "",
		"Billing is down on OpenRouter":              "",
		"Streaming is down on OpenRouter":            "",
		"Search is down on OpenRouter":               "",
		"Embeddings is down on OpenRouter":           "",
		"Errors for requests routed to our backend":  "",
		"Requests routed to backup":                  "",
		"Amazon Bedrock is down on OpenRouter":       "Amazon Bedrock",
		"Microsoft Azure is down on OpenRouter":      "Microsoft Azure",
		"Fireworks is failing on OpenRouter":         "Fireworks",
		"Errors on requests routed to Together AI":   "Together AI",
		"Elevated errors on the Acme Cloud provider": "",
		"Login upstream is failing":                  "",
		"Login provider errors":                      "",
		"Elevated errors on the Login upstream":      "",
	} {
		if got := routeOf(title); got != want {
			t.Errorf("routeOf(%q) = %q, want %q", title, got, want)
		}
	}
}
