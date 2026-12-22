package official

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

// gcloudIncident is one open entry of status.cloud.google.com/incidents.json,
// trimmed, on the first n of a list of products and in the given places.
func gcloudIncident(impact string, n int, current, previous []string) string {
	titled := func(names []string) string {
		out := make([]string, 0, len(names))
		for _, s := range names {
			out = append(out, `{"title":"`+s+`","id":"x"}`)
		}

		return "[" + strings.Join(out, ",") + "]"
	}

	products := []string{"Google Cloud Storage", "BigQuery", "Apigee", "Cloud Run"}
	for i := len(products); i < n; i++ {
		products = append(products, fmt.Sprintf("Product %d", i+1))
	}

	return `{"begin":"2026-12-22T01:00:00+00:00","end":null,"status_impact":"` + impact + `",
	"external_desc":"Elevated error rates on uploads.","affected_products":` + titled(products[:n]) + `,
	"currently_affected_locations":` + titled(current) + `,"previously_affected_locations":` + titled(previous) + `,
	"most_recent_update":{"status":"` + impact + `"}}`
}

const iowa = "Iowa (us-central1)"

func TestGCloudNamesTheProductAndRegionAndWeighsByProducts(t *testing.T) {
	for name, c := range map[string]struct {
		in    string
		state string
		title string
	}{
		"one product, one region": {gcloudIncident("SERVICE_DISRUPTION", 1, []string{iowa}, nil), probe.OfficialDegraded,
			"Elevated error rates on uploads. (Google Cloud Storage in Iowa (us-central1))"},
		"five products disrupted": {gcloudIncident("SERVICE_DISRUPTION", 5, []string{iowa}, nil), probe.OfficialPartial,
			"Elevated error rates on uploads. (Google Cloud Storage, BigQuery, Apigee and 2 more in Iowa (us-central1))"},
		"one product out": {gcloudIncident("SERVICE_OUTAGE", 1, nil, []string{"a", "b", "c", "d"}), probe.OfficialPartial,
			"Elevated error rates on uploads. (Google Cloud Storage in a, b, c and 1 more)"},
		"an outage of 12 products": {gcloudIncident("SERVICE_OUTAGE", 12, nil, nil), probe.OfficialMajor,
			"Elevated error rates on uploads. (Google Cloud Storage, BigQuery, Apigee and 9 more)"},
		"information": {gcloudIncident("SERVICE_INFORMATION", 12, nil, nil), probe.OfficialDegraded,
			"Elevated error rates on uploads. (Google Cloud Storage, BigQuery, Apigee and 9 more)"},
	} {
		st, err := parse("gcloud", []byte("["+c.in+"]"), "", now)
		if err != nil || st.State != c.state || st.IncidentTitle != c.title || st.Description != c.title {
			t.Errorf("%s reads %+v, %v", name, st, err)
		}
	}
}

func TestGCloudClosedIncidentsAndTheWorstOpenOne(t *testing.T) {
	ended := strings.Replace(gcloudIncident("SERVICE_OUTAGE", 12, nil, nil), `"end":null`, `"end":"2026-12-22T02:00:00+00:00"`, 1)
	available := strings.Replace(gcloudIncident("SERVICE_OUTAGE", 12, nil, nil), `"status":"SERVICE_OUTAGE"`, `"status":"AVAILABLE"`, 1)

	st, err := parse("gcloud", []byte("["+ended+","+available+"]"), "", now)
	if err != nil || st.State != probe.OfficialOperational || st.IncidentTitle != "" || st.Description != "No open incidents" {
		t.Errorf("closed incidents read %+v, %v", st, err)
	}

	later := strings.Replace(gcloudIncident("SERVICE_DISRUPTION", 1, []string{iowa}, nil), "T01:00", "T03:00", 1)

	st, err = parse("gcloud", []byte("["+later+","+gcloudIncident("SERVICE_OUTAGE", 12, nil, nil)+"]"), "", now)
	if err != nil || st.State != probe.OfficialMajor || !strings.Contains(st.IncidentTitle, "(Google Cloud Storage in Iowa") ||
		!st.IncidentStarted.Equal(time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("the worst state and the latest-begun title: %+v, %v", st, err)
	}

	long := strings.Replace(gcloudIncident("SERVICE_DISRUPTION", 4, []string{iowa}, nil), "uploads.", strings.Repeat("x", 400), 1)

	st, err = parse("gcloud", []byte("["+long+"]"), "", now)
	if n := len([]rune(st.IncidentTitle)); err != nil || n > titleLimit || !strings.HasSuffix(st.IncidentTitle, "and 1 more in Iowa (us-central1))") {
		t.Errorf("a long headline: %d runes %q, %v", n, st.IncidentTitle, err)
	}

	if _, err := parse("gcloud", []byte(`<html>`), "", now); err == nil {
		t.Error("an HTML page was accepted")
	}
}

// awsEventJSON is one entry of /public/currentevents, trimmed. It began an
// hour before now, plus date seconds: a recent event, not a long-running one.
func awsEventJSON(date int, region, status, logStatus string) string {
	return fmt.Sprintf(`{"date":"%d","region_name":%q,"status":%q,"service_name":"Amazon EC2","summary":"Region Availability",
	"event_log":[{"summary":"Older","status":3,"timestamp":1},{"summary":"Increased Error Rates","message":"m","status":%s,"timestamp":2}]}`,
		int(now.Add(-time.Hour).Unix())+date, region, status, logStatus)
}

func awsList(events ...string) []byte { return []byte("[" + strings.Join(events, ",") + "]") }

// awsRegions is one event of the status in each of n regions.
func awsRegions(n int, status string) []string {
	var out []string
	for i := range n {
		out = append(out, awsEventJSON(1000+i, fmt.Sprintf("Region %d", i), status, status))
	}

	return out
}

func TestAWSStateGoesByHowManyRegionsAreDisrupted(t *testing.T) {
	for name, c := range map[string]struct {
		in    []string
		state string
	}{
		"one region disrupted":            {awsRegions(1, "3"), probe.OfficialDegraded},
		"two regions disrupted":           {awsRegions(2, "3"), probe.OfficialDegraded},
		"three regions disrupted":         {awsRegions(3, "3"), probe.OfficialPartial},
		"nine regions disrupted":          {awsRegions(9, "3"), probe.OfficialPartial},
		"ten regions disrupted":           {awsRegions(10, "3"), probe.OfficialMajor},
		"ten regions degraded":            {awsRegions(10, "2"), probe.OfficialDegraded},
		"information":                     {awsRegions(1, "1"), probe.OfficialDegraded},
		"global disrupted":                {[]string{awsEventJSON(1, "Global", "3", "3")}, probe.OfficialPartial},
		"global degraded":                 {[]string{awsEventJSON(1, "Global", "2", "2")}, probe.OfficialDegraded},
		"two services of the same region": {[]string{awsEventJSON(1, "A", "3", "3"), awsEventJSON(2, "A", "3", "3"), awsEventJSON(3, "A", "3", "3")}, probe.OfficialDegraded},
	} {
		st, err := parse("awshealth", awsList(c.in...), "", now)
		if err != nil || st.State != c.state {
			t.Errorf("%s reads %+v, %v, want %s", name, st, err, c.state)
		}
	}
}

func TestAWSTitleNamesTheServiceAndRegion(t *testing.T) {
	st, err := parse("awshealth", awsList(awsEventJSON(0, "UAE", "3", "3")), "", now)
	want := "Amazon EC2 in UAE: Increased Error Rates"

	if err != nil || st.State != probe.OfficialDegraded || st.IncidentTitle != want || st.Description != want ||
		!st.IncidentStarted.Equal(now.Add(-time.Hour)) {
		t.Errorf("one region reads %+v, %v", st, err)
	}

	st, err = parse("awshealth", awsList(awsEventJSON(1, "UAE", "3", "3"), awsEventJSON(2, "Bahrain", "3", "3")), "", now)
	if err != nil || st.IncidentTitle != "Amazon EC2 in Bahrain: Increased Error Rates (and 1 more event)" {
		t.Errorf("two events read %+v, %v", st, err)
	}

	st, err = parse("awshealth", awsList(awsRegions(3, "3")...), "", now)
	if err != nil || st.IncidentTitle != "Amazon EC2 in Region 2: Increased Error Rates (and 2 more events)" {
		t.Errorf("three events read %+v, %v", st, err)
	}
}

func TestAWSSkipsAnEventItsLogCloses(t *testing.T) {
	for _, body := range [][]byte{awsList(), awsList(awsEventJSON(1, "UAE", "3", "0"))} {
		st, err := parse("awshealth", body, "", now)
		if err != nil || st.State != probe.OfficialOperational || st.IncidentTitle != "" || st.Description != "No open events" {
			t.Errorf("%s reads %+v, %v", body, st, err)
		}
	}
}

func TestAWSReadsUTF16AndUTF8(t *testing.T) {
	text := string(awsList(awsEventJSON(1, "UAE", "3", "3")))

	encode := func(order binary.AppendByteOrder) []byte {
		out := order.AppendUint16(nil, 0xFEFF)
		for _, u := range utf16.Encode([]rune(text)) {
			out = order.AppendUint16(out, u)
		}

		return out
	}

	for name, body := range map[string][]byte{
		"UTF-16 BE": encode(binary.BigEndian), "UTF-16 LE": encode(binary.LittleEndian),
		"UTF-8": []byte(text), "UTF-8 with a mark": append([]byte{0xEF, 0xBB, 0xBF}, text...),
	} {
		st, err := parse("awshealth", body, "", now)
		if err != nil || st.State != probe.OfficialDegraded || !strings.Contains(st.IncidentTitle, "in UAE") {
			t.Errorf("%s reads %+v, %v", name, st, err)
		}
	}

	for _, bad := range []string{"<html>", `{}`, `null`, `[{"a":1}]`, "\xfe\xff\x00"} {
		if _, err := parse("awshealth", []byte(bad), "", now); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// cloudflarePage is Cloudflare's summary, trimmed: thirty places in partial
// outage, one product and the headline given.
func cloudflarePage(indicator, incidents string) []byte {
	parts := []string{`{"name":"WARP","status":"major_outage"}`}
	for i := range 30 {
		parts = append(parts, fmt.Sprintf(`{"name":"City %d - (C%02d)","status":"partial_outage"}`, i, i))
	}

	return []byte(`{"status":{"indicator":"` + indicator + `","description":"Partially Degraded Service"},"components":[` +
		strings.Join(parts, ",") + `],"incidents":[` + incidents + `],
	"scheduled_maintenances":[{"name":"City 1 maintenance","status":"in_progress","components":[{"name":"City 1 - (C01)"}]}]}`)
}

func cfIncident(name string, components ...string) string {
	var list []string
	for _, c := range components {
		list = append(list, `{"name":"`+c+`"}`)
	}

	return `{"name":"` + name + `","status":"investigating","impact":"minor","started_at":"2026-12-22T01:00:00Z","components":[` +
		strings.Join(list, ",") + `]}`
}

func TestAWholePlatformGoesByItsHeadlineNotItsParts(t *testing.T) {
	read := func(indicator, incidents string) probe.OfficialState {
		st, err := parseSummaryIn(cloudflarePage(indicator, incidents), "", scope{whole: true})
		if err != nil {
			t.Fatal(err)
		}

		return st
	}

	const warp = "Incorrect geo location for some Cloudflare WARP users"

	// The name already holds the product: it is left as it is.
	if st := read("minor", cfIncident(warp, "WARP")); st.State != probe.OfficialDegraded || st.IncidentTitle != warp {
		t.Errorf("a minor incident reads %+v", st)
	}

	if st := read("minor", cfIncident("Events are delayed", "Workers", "Queues")); st.IncidentTitle != "Workers, Queues: Events are delayed" {
		t.Errorf("the components are not named: %q", st.IncidentTitle)
	}

	if st := read("minor", cfIncident("Errors", "A", "B", "C", "D", "E")); st.IncidentTitle != "A, B, C and 2 more: Errors" {
		t.Errorf("five components: %q", st.IncidentTitle)
	}

	if st := read("minor", cfIncident("Errors")); st.IncidentTitle != "Errors" {
		t.Errorf("no components: %q", st.IncidentTitle)
	}

	// Places down or under maintenance with a quiet headline change nothing.
	if st := read("none", ""); st.State != probe.OfficialOperational || st.IncidentTitle != "" {
		t.Errorf("places in partial outage read %+v", st)
	}

	for indicator, want := range map[string]string{"major": probe.OfficialPartial, "critical": probe.OfficialMajor} {
		if st := read(indicator, ""); st.State != want {
			t.Errorf("%s reads %s, want %s", indicator, st.State, want)
		}
	}
}

// The end of an incident is found in the page's list though the title we
// showed opens with the components.
func TestAWholePlatformsClosedIncidentIsFoundByItsName(t *testing.T) {
	body := []byte(`{"incidents":[{"name":"Events are delayed","status":"resolved","started_at":"2026-12-22T01:00:00Z","resolved_at":"2026-12-22T02:00:00Z"}]}`)

	_, end, _, ok := resolvedIn(body, "Workers, Queues: Events are delayed", time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC))
	if !ok || !end.Equal(time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)) {
		t.Errorf("resolvedIn = %v, %v", end, ok)
	}
}

func TestAzuresFeedEmptyAndWithAnItem(t *testing.T) {
	channel := func(items string) []byte {
		return []byte(`<?xml version="1.0" encoding="utf-8"?><rss xmlns:a10="http://www.w3.org/2005/Atom" version="2.0">
<channel><title>Azure Status</title><link>https://azure.status.microsoft/en-us/status/</link>` + items + `</channel></rss>`)
	}

	st, err := parse("rss", channel(""), "", now)
	if err != nil || st.State != probe.OfficialOperational || st.IncidentTitle != "" {
		t.Errorf("an empty channel reads %+v, %v", st, err)
	}

	const title = "Azure Virtual Machines outage - West Europe"

	st, err = parse("rss", channel(`<item><title>`+title+`</title><description>We are investigating.</description>
<pubDate>`+now.Add(-time.Hour).UTC().Format("Mon, 02 Jan 2006 15:04:05")+` Z</pubDate></item>`), "", now)
	if err != nil || st.State == probe.OfficialOperational || st.IncidentTitle != title {
		t.Errorf("an open item reads %+v, %v", st, err)
	}
}

// Through the prober: a whole platform's feed never reads as all of it being
// down, and the same feed read for one product is as it was.
func TestAWholePlatformsFeedIsPartialAtMost(t *testing.T) {
	// Dated by kittest's clock, which starts at now.
	body := `<rss version="2.0"><channel><item><title>Azure Virtual Machines outage - West Europe</title>
<pubDate>` + now.Add(-time.Hour).Format(time.RFC1123Z) + `</pubDate></item></channel></rss>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()

	for whole, want := range map[bool]string{true: probe.OfficialPartial, false: probe.OfficialMajor} {
		m := &catalog.Monitor{ID: 9, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL + "/feed", Format: "rss", Whole: whole}

		got := New(kittest.Deps(nil)).Probe(context.Background(), m)
		if got.Official == nil || got.Official.State != want {
			t.Errorf("whole=%v: official = %+v, want %s", whole, got.Official, want)
		}
	}
}
