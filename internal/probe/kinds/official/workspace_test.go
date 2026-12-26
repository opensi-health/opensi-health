package official

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Google's Workspace incident list as www.google.com/appsstatus served it,
// trimmed: an open Gemini incident, an open one on a product whose name
// holds the word Gemini, and a closed one.
const workspaceList = `[
 {"begin":"2026-12-22T01:00:00+00:00","end":null,"severity":"medium","status_impact":"SERVICE_DISRUPTION",
  "external_desc":"**Title**\nGemini App users are experiencing \"Something went wrong\" errors.\n**Description**\nWe are investigating.",
  "affected_products":[{"title":"Gemini","id":"npdyhgECDJ6tB66MxXyo"}],"most_recent_update":{"status":"SERVICE_DISRUPTION"}},
 {"begin":"2026-12-22T02:00:00+00:00","end":null,"severity":"high","status_impact":"SERVICE_OUTAGE",
  "external_desc":"**Title**\nAdmin console Gemini settings fail to save.",
  "affected_products":[{"title":"Gemini Admin Console","id":"rs5bhEXXzCTQPv7BsspY"}],"most_recent_update":{"status":"SERVICE_OUTAGE"}},
 {"begin":"2026-05-19T22:29:00+00:00","end":"2026-05-20T04:04:00+00:00","severity":"medium","status_impact":"SERVICE_DISRUPTION",
  "external_desc":"**Summary**\nNotebookLM customers are experiencing an issue where account tiers are being incorrectly downgraded.",
  "affected_products":[{"title":"Gemini Notebook","id":"sqTm5ZmzCmb66kvyzcNS"}],"most_recent_update":{"status":"AVAILABLE"}}
]`

func TestWorkspaceIsReadForOneProductByID(t *testing.T) {
	st, err := parse("gworkspace", []byte(workspaceList), "npdyhgECDJ6tB66MxXyo", now)
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialPartial || st.IncidentTitle != `Gemini App users are experiencing "Something went wrong" errors.` {
		t.Errorf("the Gemini app reads %+v", st)
	}

	if want := time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC); !st.IncidentStarted.Equal(want) {
		t.Errorf("the incident began %v, want %v", st.IncidentStarted, want)
	}

	// The closed NotebookLM incident leaves NotebookLM operational.
	st, err = parse("gworkspace", []byte(workspaceList), "sqTm5ZmzCmb66kvyzcNS", now)
	if err != nil || st.State != probe.OfficialOperational || st.IncidentTitle != "" {
		t.Errorf("NotebookLM reads %+v, %v", st, err)
	}

	// Without a product the list is no one's.
	if _, err := parse("gworkspace", []byte(workspaceList), "", now); err == nil {
		t.Error("a list read for no product was accepted")
	}

	if _, err := parse("gworkspace", []byte(`{"not":"a list"}`), "x", now); err == nil {
		t.Error("a document that is not the list was accepted")
	}
}

func TestRHealthSaysWhichPartsAreDown(t *testing.T) {
	page := func(statuses ...string) []byte {
		b := `{"data":{"name":"zopdev","groups":[{"name":"","monitors":[`
		for i, s := range statuses {
			if i > 0 {
				b += ","
			}

			b += `{"name":"Part` + string(rune('A'+i)) + `","status":"` + s + `"}`
		}

		return []byte(b + `]}]}}`)
	}

	for _, c := range []struct {
		in    []string
		state string
		title string
	}{
		{[]string{"up", "up"}, probe.OfficialOperational, "All Systems Operational"},
		{[]string{"up", "down"}, probe.OfficialPartial, "PartB down"},
		{[]string{"down", "down"}, probe.OfficialMajor, "Every part is down"},
		{[]string{"up", "pending"}, probe.OfficialDegraded, "PartB degraded"},
	} {
		st, err := parse("rhealth", page(c.in...), "", now)
		// What we say of it is no title: the page gave none.
		if err != nil || st.State != c.state || st.Description != c.title || st.IncidentTitle != "" {
			t.Errorf("%v reads %+v, %v", c.in, st, err)
		}
	}

	for _, bad := range []string{`{"data":{"groups":[]}}`, `{}`, `<html>`} {
		if _, err := parse("rhealth", []byte(bad), "", now); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// A Better Stack /index.json, trimmed. The feed of this page closed its
// incident with "operations have resumed", which no keyword reads as over:
// the JSON says resolved.
const betterStackResolved = `{"data":{"id":"1","type":"status_page","attributes":{"aggregate_state":"operational"}},
"included":[
 {"type":"status_page_resource","attributes":{"public_name":"Dashboard","status":"operational"}},
 {"type":"status_page_resource","attributes":{"public_name":"Sandboxes","status":"operational"}},
 {"type":"status_report","attributes":{"title":"Dashboard is unavailable","report_type":"manual","starts_at":"2026-12-18T15:50:00.000Z","aggregate_state":"resolved"}}
]}`

const betterStackOpen = `{"data":{"id":"1","type":"status_page","attributes":{"aggregate_state":"downtime"}},
"included":[
 {"type":"status_page_resource","attributes":{"public_name":"Dashboard","status":"downtime"}},
 {"type":"status_page_resource","attributes":{"public_name":"Sandboxes","status":"operational"}},
 {"type":"status_report","attributes":{"title":"Dashboard is unavailable","report_type":"manual","starts_at":"2026-12-18T15:50:00.000Z","aggregate_state":"downtime"}}
]}`

func TestBetterStackReadsTheStateNotTheProse(t *testing.T) {
	st, err := parse("betterstack", []byte(betterStackResolved), "", now)
	if err != nil || st.State != probe.OfficialOperational || st.IncidentTitle != "" {
		t.Errorf("a resolved report reads %+v, %v", st, err)
	}

	st, err = parse("betterstack", []byte(betterStackOpen), "", now)
	if err != nil || st.State != probe.OfficialPartial || st.IncidentTitle != "Dashboard is unavailable" {
		t.Errorf("one part of two down reads %+v, %v", st, err)
	}

	if want := time.Date(2026, 12, 18, 15, 50, 0, 0, time.UTC); !st.IncidentStarted.Equal(want) {
		t.Errorf("the incident began %v, want %v", st.IncidentStarted, want)
	}

	if _, err := parse("betterstack", []byte(`<!DOCTYPE html>`), "", now); err == nil {
		t.Error("an HTML page was accepted")
	}
}

const betterStackParts = `{"data":{"attributes":{"aggregate_state":"downtime"}},"included":[
 {"type":"status_page_resource","attributes":{"public_name":"Cloud API","status":"operational"}},
 {"type":"status_page_resource","attributes":{"public_name":"Inference - GLM-5.3","status":"downtime"}},
 {"type":"status_page_resource","attributes":{"public_name":"Inference - Qwen3-VL","status":"degraded"}}`

// A page that shows a part down and wrote no report of it named no incident:
// the parts are what it says.
func TestBetterStackNamesThePartsWhereItWroteNoReport(t *testing.T) {
	const report = `,{"type":"status_report","attributes":{"title":"Slow","starts_at":"2026-12-18T15:50:00.000Z","aggregate_state":"downtime"}}`

	for name, c := range map[string]struct{ body, title, parts string }{
		"no report": {betterStackParts + `]}`, "", "Inference - GLM-5.3\nInference - Qwen3-VL"},
		"a report":  {betterStackParts + report + `]}`, "Slow", ""},
	} {
		st, err := parse("betterstack", []byte(c.body), "", now)
		if err != nil || st.State != probe.OfficialPartial || st.IncidentTitle != c.title || st.IncidentParts != c.parts {
			t.Errorf("%s reads %+v, %v", name, st, err)
		}
	}

	if st, err := parse("betterstack", []byte(betterStackResolved), "", now); err != nil || st.IncidentParts != "" {
		t.Errorf("a resolved one names parts: %+v, %v", st, err)
	}
}
