package official

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

// kittest's clock starts here; the fixtures are dated around it.
var now = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

const statuspageOK = `{"page":{"id":"p","name":"Acme"},"components":[{"name":"API","status":"operational"}],
"incidents":[],"scheduled_maintenances":[],"status":{"indicator":"none","description":"All Systems Operational"}}`

const statuspageIncident = `{"page":{"id":"p","name":"Acme"},
"components":[{"name":"API","status":"partial_outage"},{"name":"Docs","status":"operational"}],
"incidents":[
 {"name":"Old trouble","status":"resolved","impact":"major","created_at":"2026-10-01T08:00:00.000Z","started_at":"2026-10-01T08:00:00.000Z","components":[{"name":"API"}]},
 {"name":"Elevated API errors","status":"identified","impact":"major","created_at":"2026-10-04T10:05:00.000Z","started_at":"2026-10-04T10:00:00.000Z","components":[{"name":"API"}]},
 {"name":"Earlier blip","status":"monitoring","impact":"minor","created_at":"2026-10-04T09:00:00.000Z","components":[{"name":"API"}]}
],
"scheduled_maintenances":[],"status":{"indicator":"major","description":"Partial System Outage"}}`

const statuspageMaintenance = `{"page":{"id":"p"},"components":[],"incidents":[],
"scheduled_maintenances":[
 {"name":"Next week","status":"scheduled","scheduled_for":"2026-10-11T00:00:00Z"},
 {"name":"Database upgrade","status":"in_progress","started_at":"2026-10-04T11:00:00.000Z"}
],"status":{"indicator":"none","description":"All Systems Operational"}}`

// incident.io's Statuspage-compatible endpoint, as status.openai.com served it
// on 2026-10-04: no "incidents" key at all when nothing is open.
const incidentioCompatOK = `{"page":{"id":"01J","name":"OpenAI","url":"https://status.openai.com/"},
"status":{"description":"All Systems Operational","indicator":"none"},"components":[{"id":"01K","name":"Chat Completions","status":"operational"}]}`

const incidentioCompatIncident = `{"page":{"id":"01J","name":"OpenAI"},
"status":{"description":"Partially Degraded Service","indicator":"minor"},
"components":[{"name":"Chat Completions","status":"degraded_performance"}],
"incidents":[{"name":"Elevated latency on chat completions","status":"investigating","impact":"minor","created_at":"2026-10-04T11:30:00Z"}]}`

// incident.io's own summary endpoint.
const incidentioNativeOK = `{"page_title":"GCP US","page_url":"https://example.com","ongoing_incidents":[],"in_progress_maintenances":[],"scheduled_maintenances":[]}`

const incidentioNativeIncident = `{"page_title":"GCP US","page_url":"https://example.com",
"ongoing_incidents":[{"id":"01","name":"Trace ingestion delayed","status":"investigating","current_worst_impact":"partial_outage","created_at":"2026-10-04T09:15:00Z"}],
"in_progress_maintenances":[],"scheduled_maintenances":[]}`

const incidentioNativeMaintenance = `{"page_title":"GCP US","ongoing_incidents":[],
"in_progress_maintenances":[{"name":"Storage migration","status":"maintenance_in_progress","started_at":"2026-10-04T08:00:00Z"}],"scheduled_maintenances":[]}`

const instatusOK = `{"page":{"name":"fal","url":"https://status.fal.ai","status":"UP"}}`

const instatusIncident = `{"page":{"name":"fal","url":"https://status.fal.ai","status":"HASISSUES"},
"activeIncidents":[{"name":"Queue delays","started":"2026-10-04T07:45:00.000Z","status":"INVESTIGATING","impact":"PARTIALOUTAGE","url":"https://status.fal.ai/x"}]}`

const instatusMaintenance = `{"page":{"name":"fal","status":"UNDERMAINTENANCE"},
"activeMaintenances":[{"name":"Network work","start":"2026-10-04T06:00:00.000Z","status":"INPROGRESS"}]}`

const rssEmpty = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel>
<title><![CDATA[Amazon Bedrock (N. Virginia) Service Status]]></title><link>https://status.aws.amazon.com/</link></channel></rss>`

// Two updates of one open incident, newest first, then an older resolved one.
const rssIncident = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom"><channel>
<title>Status updates | Acme</title><atom:link rel="self" type="application/rss+xml" href="https://status.acme.test/feed"/>
<item><title>Elevated error rates on the API</title><link>https://status.acme.test/incident/2</link>
 <pubDate>Sun, 04 Oct 2026 11:20:00 -0000</pubDate><category>Incident</category>
 <description>We have identified the cause and expect this to be resolved shortly.</description></item>
<item><title>Elevated error rates on the API</title><link>https://status.acme.test/incident/2</link>
 <pubDate>Sun, 04 Oct 2026 10:40:00 -0000</pubDate><category>Incident</category>
 <description>We are investigating.</description></item>
<item><title>Slow dashboard</title><link>https://status.acme.test/incident/1</link>
 <pubDate>Fri, 02 Oct 2026 09:00:00 -0000</pubDate><description>This incident has been resolved.</description></item>
</channel></rss>`

const rssResolved = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>DeepSeek</title>
<item><title>API Degraded Performance</title><link>https://status.acme.test/incidents/7</link>
 <description>&lt;p&gt;&lt;strong&gt;Status:&lt;/strong&gt; resolved&lt;/p&gt;&lt;p&gt;The incident has been resolved.&lt;/p&gt;</description>
 <pubDate>Sun, 04 Oct 2026 03:40:05 +0800</pubDate></item></channel></rss>`

// An old entry with no closing update is not an incident today.
const rssStale = `<?xml version="1.0"?><rss version="2.0"><channel><title>Acme</title>
<item><title>Maintenance: Scheduled network maintenance</title><link>https://status.acme.test/maintenance/9</link>
 <pubDate>Thu, 02 Jul 2026 18:21:43 -0000</pubDate><category>Maintenance</category>
 <description>We will be performing scheduled network maintenance.</description></item></channel></rss>`

const rssMaintenance = `<?xml version="1.0"?><rss version="2.0"><channel><title>Acme</title>
<item><title>Maintenance: Scheduled network maintenance</title><link>https://status.acme.test/maintenance/9</link>
 <pubDate>Sun, 04 Oct 2026 09:00:00 -0000</pubDate><category>Maintenance</category>
 <description>We will be performing scheduled network maintenance.</description></item></channel></rss>`

const atomResolved = `<?xml version="1.0" encoding="UTF-8"?><feed xmlns="http://www.w3.org/2005/Atom">
<title>Google Cloud Service Health Updates</title><updated>2026-10-04T10:00:00+00:00</updated>
<entry><title>RESOLVED: Multiple products are experiencing network service degradation.</title>
 <link href="https://status.acme.test/incidents/J5" rel="alternate" type="text/html"></link>
 <id>tag:status.acme.test,2026:feed:J5.a</id><updated>2026-10-04T10:00:00+00:00</updated>
 <summary type="html">&lt;p&gt; Incident began at &lt;strong&gt;2026-10-04 07:44&lt;/strong&gt;&lt;/p&gt;</summary></entry></feed>`

const atomIncident = `<?xml version="1.0" encoding="UTF-8"?><feed xmlns="http://www.w3.org/2005/Atom">
<title>Updates</title>
<entry><title>UPDATE: Vertex AI is unavailable in us-central1</title>
 <link href="https://status.acme.test/incidents/K9" rel="alternate"></link><updated>2026-10-04T11:00:00+00:00</updated>
 <summary type="html">&lt;p&gt;Mitigation is underway.&lt;/p&gt;</summary></entry>
<entry><title>Vertex AI is unavailable in us-central1</title>
 <link href="https://status.acme.test/incidents/K9" rel="alternate"></link><updated>2026-10-04T09:30:00+00:00</updated>
 <summary type="html">&lt;p&gt;Investigating.&lt;/p&gt;</summary></entry></feed>`

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}

	return t
}

func TestFormats(t *testing.T) {
	cases := []struct {
		name, format, body, fragment string
		want                         probe.OfficialState
	}{
		{name: "statuspage operational", format: "statuspage", body: statuspageOK,
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}},
		{name: "statuspage unresolved incident", format: "statuspage", body: statuspageIncident,
			want: probe.OfficialState{State: probe.OfficialPartial, Description: "Partial System Outage",
				IncidentParts: "API", IncidentImpact: probe.ImpactHigher, IncidentTitle: "Elevated API errors", IncidentStarted: ts("2026-10-04T10:00:00Z")}},
		{name: "statuspage maintenance in progress", format: "statuspage", body: statuspageMaintenance,
			want: probe.OfficialState{State: probe.OfficialMaintenance, Description: "Database upgrade",
				IncidentTitle: "Database upgrade", IncidentStarted: ts("2026-10-04T11:00:00Z")}},
		{name: "statuspage one component, affected", format: "statuspage", body: statuspageIncident, fragment: "#component=API",
			want: probe.OfficialState{State: probe.OfficialPartial, Description: "API: partial outage",
				IncidentParts: "API", IncidentImpact: probe.ImpactHigher, IncidentTitle: "Elevated API errors", IncidentStarted: ts("2026-10-04T10:00:00Z")}},
		{name: "statuspage one component, unaffected", format: "statuspage", body: statuspageIncident, fragment: "#component=docs",
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "docs: operational"}},
		{name: "statuspage component gone", format: "statuspage", body: statuspageIncident, fragment: "#component=Billing",
			want: probe.OfficialState{State: probe.OfficialUnknown, Description: "component not listed: Billing"}},

		{name: "incidentio compat operational", format: "incidentio", body: incidentioCompatOK,
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}},
		{name: "incidentio compat incident", format: "incidentio", body: incidentioCompatIncident,
			want: probe.OfficialState{State: probe.OfficialDegraded, Description: "Partially Degraded Service",
				IncidentImpact: probe.ImpactMinor, IncidentTitle: "Elevated latency on chat completions", IncidentStarted: ts("2026-10-04T11:30:00Z")}},
		{name: "incidentio native operational", format: "incidentio", body: incidentioNativeOK,
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}},
		{name: "incidentio native incident", format: "incidentio", body: incidentioNativeIncident,
			want: probe.OfficialState{State: probe.OfficialPartial, Description: "Trace ingestion delayed",
				IncidentImpact: probe.ImpactHigher, IncidentTitle: "Trace ingestion delayed", IncidentStarted: ts("2026-10-04T09:15:00Z")}},
		{name: "incidentio native maintenance", format: "incidentio", body: incidentioNativeMaintenance,
			want: probe.OfficialState{State: probe.OfficialMaintenance, Description: "Storage migration",
				IncidentTitle: "Storage migration", IncidentStarted: ts("2026-10-04T08:00:00Z")}},

		{name: "instatus operational", format: "instatus", body: instatusOK,
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}},
		{name: "instatus incident", format: "instatus", body: instatusIncident,
			want: probe.OfficialState{State: probe.OfficialPartial, Description: "Queue delays",
				IncidentImpact: probe.ImpactHigher, IncidentTitle: "Queue delays", IncidentStarted: ts("2026-10-04T07:45:00Z")}},
		{name: "instatus maintenance", format: "instatus", body: instatusMaintenance,
			want: probe.OfficialState{State: probe.OfficialMaintenance, Description: "Network work",
				IncidentTitle: "Network work", IncidentStarted: ts("2026-10-04T06:00:00Z")}},

		{name: "rss empty feed", format: "rss", body: rssEmpty,
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents"}},
		{name: "rss unresolved incident", format: "rss", body: rssIncident,
			want: probe.OfficialState{State: probe.OfficialPartial, Description: "Elevated error rates on the API",
				IncidentTitle: "Elevated error rates on the API", IncidentStarted: ts("2026-10-04T10:40:00Z")}},
		{name: "rss resolved", format: "rss", body: rssResolved,
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents"}},
		{name: "rss stale entry", format: "rss", body: rssStale,
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents"}},
		{name: "rss maintenance today", format: "rss", body: rssMaintenance,
			want: probe.OfficialState{State: probe.OfficialMaintenance, Description: "Maintenance: Scheduled network maintenance",
				IncidentTitle: "Maintenance: Scheduled network maintenance", IncidentStarted: ts("2026-10-04T09:00:00Z")}},
		{name: "atom resolved", format: "rss", body: atomResolved,
			want: probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents"}},
		{name: "atom unresolved incident", format: "rss", body: atomIncident,
			want: probe.OfficialState{State: probe.OfficialPartial, Description: "UPDATE: Vertex AI is unavailable in us-central1",
				IncidentTitle: "UPDATE: Vertex AI is unavailable in us-central1", IncidentStarted: ts("2026-10-04T09:30:00Z")}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := kittest.Server(t, func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
				if r.URL.Fragment != "" || r.URL.RawQuery != "" {
					t.Errorf("fragment or query sent to the server: %s", r.URL)
				}

				_, _ = w.Write([]byte(tc.body))
			})

			m := &catalog.Monitor{ID: 9, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL + "/summary.json" + tc.fragment, Format: tc.format}

			got := New(kittest.Deps(nil)).Probe(context.Background(), m)

			if got.Class != probe.OK || got.HTTP != 200 || got.Official == nil {
				t.Fatalf("result = %+v", got)
			}

			if !got.Official.IncidentStarted.Equal(tc.want.IncidentStarted) {
				t.Errorf("IncidentStarted = %v, want %v", got.Official.IncidentStarted, tc.want.IncidentStarted)
			}

			got.Official.IncidentStarted = tc.want.IncidentStarted
			// The page's words are tested in said_test.go.
			got.Official.Said, got.Official.ClosedSaid = "", ""
			// So are its lists of incidents, in notices_test.go.
			got.Official.Listed, got.Official.Notices, got.Official.OtherNotices = false, "", ""
			got.Official.Ended, got.Official.Headline = "", ""

			if *got.Official != tc.want {
				t.Errorf("state =\n %+v\nwant\n %+v", *got.Official, tc.want)
			}

			if got.MonitorID != 9 || got.Total <= 0 || got.TTFT != 0 || got.TokensIn != 0 || got.TokensOut != 0 {
				t.Errorf("result = %+v", got)
			}

			// An open problem on a summary page also reads the incident list.
			want := int64(1)
			if (tc.format == "statuspage" || tc.format == "incidentio") && got.Official.IncidentTitle != "" &&
				severity[got.Official.State] >= severity[probe.OfficialDegraded] {
				want = 2
			}

			if hits.Load() != want {
				t.Errorf("requests = %d, want %d", hits.Load(), want)
			}
		})
	}
}

func TestFailuresLeaveOfficialNil(t *testing.T) {
	reply := func(status int, body string) func(http.ResponseWriter, *http.Request, <-chan struct{}) {
		return func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}

	cases := []struct {
		name, format string
		handler      func(http.ResponseWriter, *http.Request, <-chan struct{})
		deadline     time.Duration
		want         probe.ErrClass
	}{
		{name: "html instead of json", format: "statuspage", handler: reply(200, "<html>Just a moment...</html>"), want: probe.BadResponse},
		{name: "json without a status", format: "statuspage", handler: reply(200, `{"page":null,"status":null,"components":[]}`), want: probe.BadResponse},
		{name: "instatus without a page", format: "instatus", handler: reply(200, `{}`), want: probe.BadResponse},
		{name: "html instead of a feed", format: "rss", handler: reply(200, "<html><body>hi</body></html>"), want: probe.BadResponse},
		{name: "json instead of a feed", format: "rss", handler: reply(200, statuspageOK), want: probe.BadResponse},
		{name: "unknown format", format: "carrier-pigeon", handler: reply(200, statuspageOK), want: probe.BadResponse},
		{name: "403 bot wall", format: "statuspage", handler: reply(403, "denied"), want: probe.AuthError},
		{name: "429", format: "statuspage", handler: reply(429, ""), want: probe.RateLimited},
		{name: "500", format: "rss", handler: reply(500, ""), want: probe.ServerError},
		{name: "404", format: "instatus", handler: reply(404, ""), want: probe.BadResponse},
		{name: "hung", format: "statuspage", handler: func(_ http.ResponseWriter, r *http.Request, stop <-chan struct{}) {
			select {
			case <-stop:
			case <-r.Context().Done():
			}
		}, deadline: 80 * time.Millisecond, want: probe.Timeout},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := kittest.Server(t, tc.handler)
			m := &catalog.Monitor{Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL, Format: tc.format}

			ctx := context.Background()

			if tc.deadline > 0 {
				var cancel context.CancelFunc

				ctx, cancel = context.WithTimeout(ctx, tc.deadline)
				defer cancel()
			}

			got := New(kittest.Deps(nil)).Probe(ctx, m)
			if got.Class != tc.want || got.Official != nil {
				t.Fatalf("got %s (official %v), want %s and nil", got.Class, got.Official, tc.want)
			}
		})
	}
}

// The feed heuristics, away from HTTP: "will be resolved" does not close an
// incident, and age does.
func TestFeedAging(t *testing.T) {
	got, err := parseFeed([]byte(rssIncident), "", now.Add(8*24*time.Hour))
	if err != nil || got.State != probe.OfficialOperational {
		t.Errorf("week-old incident: %+v, %v", got, err)
	}

	got, err = parseFeed([]byte(rssMaintenance), "", now.Add(30*time.Hour))
	if err != nil || got.State != probe.OfficialOperational {
		t.Errorf("day-old maintenance: %+v, %v", got, err)
	}

	got, err = parseFeed([]byte(rssIncident), "", now)
	if err != nil || got.State != probe.OfficialPartial {
		t.Errorf("open incident: %+v, %v", got, err)
	}
}

// Pages write times in whatever zone they like. They are compared as
// instants, never as text: here the entry whose date reads later is the
// older one.
func TestDatesAreComparedAsInstantsNotAsText(t *testing.T) {
	// 01:00 +0530 on the 4th is 19:30 UTC on the 3rd; 22:00 -0000 on the 3rd is later.
	feed := `<?xml version="1.0"?><rss version="2.0"><channel><title>x</title>
<item><title>Elevated error rates</title><link>https://s.test/i/1</link><pubDate>Sun, 04 Oct 2026 01:00:00 +0530</pubDate>
 <description>We are investigating.</description></item>
<item><title>Elevated error rates</title><link>https://s.test/i/1</link><pubDate>Sat, 03 Oct 2026 22:00:00 -0000</pubDate>
 <description>This incident has been resolved.</description></item>
</channel></rss>`

	got, err := parseFeed([]byte(feed), "", now)
	if err != nil || got.State != probe.OfficialOperational {
		t.Errorf("feed: %+v, %v; the resolved entry is the newer one", got, err)
	}

	// The same pair with the update newest: open, and it began with the
	// oldest entry of the incident, given in UTC.
	feed = strings.Replace(feed, "Sat, 03 Oct 2026 22:00:00 -0000", "Sat, 03 Oct 2026 19:00:00 -0000", 1)

	got, err = parseFeed([]byte(feed), "", now)
	want := time.Date(2026, 10, 3, 19, 0, 0, 0, time.UTC)

	if err != nil || got.State != probe.OfficialPartial || !got.IncidentStarted.Equal(want) || got.IncidentStarted.Location() != time.UTC {
		t.Errorf("feed: %+v, %v; want a partial outage that began %s", got, err, want)
	}

	// Statuspage: two open incidents; "2026-10-04T08:00:00+09:00" is 23:00
	// UTC the day before, so the other one is the latest.
	page := `{"status":{"indicator":"minor","description":"Minor"},"incidents":[
 {"name":"Tokyo","status":"investigating","started_at":"2026-10-04T08:00:00+09:00"},
 {"name":"Virginia","status":"identified","started_at":"2026-10-03T21:00:00-04:00"}]}`

	st, err := parseSummary([]byte(page), "")
	want = time.Date(2026, 10, 4, 1, 0, 0, 0, time.UTC)

	if err != nil || st.IncidentTitle != "Virginia" || !st.IncidentStarted.Equal(want) || st.IncidentStarted.Location() != time.UTC {
		t.Errorf("summary: %+v, %v; want Virginia from %s", st, err, want)
	}

	// A date that cannot be read is no date: the incident is still reported.
	st, err = parseSummary([]byte(`{"status":{"indicator":"major","description":"x"},"incidents":[{"name":"Odd","status":"investigating","started_at":"yesterday"}]}`), "")
	if err != nil || st.State != probe.OfficialPartial || st.IncidentTitle != "Odd" || !st.IncidentStarted.IsZero() {
		t.Errorf("unreadable date: %+v, %v", st, err)
	}
}

func TestSplitComponent(t *testing.T) {
	tests := []struct{ in, target, component string }{
		{"https://s.test/api/v2/summary.json", "https://s.test/api/v2/summary.json", ""},
		{"https://s.test/summary.json#component=API", "https://s.test/summary.json", "API"},
		{"https://s.test/summary.json#component=Git%20Operations", "https://s.test/summary.json", "Git Operations"},
		{"https://s.test/summary.json#section", "https://s.test/summary.json", ""}, // some other fragment: dropped, not a component
		{"://bad", "://bad", ""},
	}

	for _, tc := range tests {
		if target, component := splitComponent(tc.in); target != tc.target || component != tc.component {
			t.Errorf("splitComponent(%q) = %q, %q; want %q, %q", tc.in, target, component, tc.target, tc.component)
		}
	}
}
