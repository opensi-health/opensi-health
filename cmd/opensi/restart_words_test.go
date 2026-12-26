package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/official"
)

const pagesCatalog = `
- slug: vapi
  name: Vapi
  category: app
  official: { format: betterstack, url: "https://status.vapi.test/index.json" }
- slug: inst
  name: Inst
  category: app
  official: { format: instatus, url: "https://status.inst.test/summary.json" }
- slug: coder
  name: Coder
  category: app
  official: { format: statuspage, url: "https://status.coder.test/api/v2/summary.json#component=Coder CLI" }
- slug: zop
  name: Zop
  category: app
  official: { format: rhealth, url: "https://rhealth.test/api/v1/public/status/zop" }
`

type pagesRig struct {
	t      *testing.T
	b      *config.Bundle
	eng    *engine.Engine
	now    time.Time
	events []incident.Event
}

func newPagesRig(t *testing.T, at time.Time) *pagesRig {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(noteCost)}, "catalog/c.yaml": {Data: []byte(pagesCatalog)},
	}, Kinds: map[string]bool{"official": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	r := &pagesRig{t: t, b: b, now: at}
	r.eng = engine.New(engine.Options{
		Config: config.Static(b), Region: "bom", Heartbeat: func() time.Time { return r.now },
		OnIncident: func(ev incident.Event) { r.events = append(r.events, ev) },
	})

	return r
}

// run gives the engine that state of the page once a minute.
func (r *pagesRig) run(slug string, st probe.OfficialState, minutes int) *engine.Service {
	m := r.b.Catalog.Service(slug).Monitors[0]

	for range minutes {
		r.eng.Ingest(probe.Result{MonitorID: m.ID, At: r.now, Class: probe.OK, Official: &st})
		r.eng.Step(r.now)
		r.eng.Build(r.now)
		r.now = r.now.Add(time.Minute)
	}

	return r.eng.Build(r.now).Service(slug)
}

// read is what our reader makes of that body of the service's status page.
func (r *pagesRig) read(slug, body string) probe.OfficialState {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()

	m := *r.b.Catalog.Service(slug).Monitors[0]
	_, component, _ := strings.Cut(m.Target, "#")
	m.Target = srv.URL + "/summary.json#" + component

	deps := probe.Deps{Client: probe.NewClient(nil), Getenv: func(string) string { return "" }, Now: func() time.Time { return r.now }}
	got := official.New(deps).Probe(context.Background(), &m)
	if got.Official == nil {
		r.t.Fatalf("%s: not read: %+v", slug, got)
	}

	return *got.Official
}

// restored is what the next run takes the page to have said, from a row that
// holds that title.
func (r *pagesRig) restored(slug string, st probe.OfficialState, title string) probe.OfficialState {
	m := r.b.Catalog.Service(slug).Monitors[0]
	open := map[string]probe.OfficialState{slug: {State: st.State, IncidentTitle: title, Description: title, IncidentStarted: r.now}}

	return restoredState(open, r.b.Catalog.Service(slug), m, r.now)
}

// said is every text of an incident that the pages show of it.
func said(inc *incident.Incident) string {
	out := inc.Detail.OfficialTitle + "\n" + inc.Summary
	for _, e := range inc.Detail.Timeline {
		out += "\n" + e.Text
	}

	return out
}

func unquoted(t *testing.T, when string, inc *incident.Incident) {
	t.Helper()

	if inc.Detail.OfficialTitle != "" || strings.Contains(said(inc), "“") || strings.Contains(said(inc), "lists an incident") {
		t.Errorf("%s: quoted as naming an incident: %s", when, said(inc))
	}

	// Nor was a start given.
	if !inc.Detail.VendorStarted.IsZero() || strings.Contains(said(inc), "as the start") {
		t.Errorf("%s: our reading is given as the start: %v, %s", when, inc.Detail.VendorStarted, said(inc))
	}
}

var pagesNamingNoIncident = map[string]struct{ fine, bad string }{
	"vapi": {
		`{"data":{"attributes":{"aggregate_state":"operational"}},"included":[{"type":"status_page_resource","attributes":{"public_name":"Calls","status":"operational"}}]}`,
		`{"data":{"attributes":{"aggregate_state":"downtime"}},"included":[{"type":"status_page_resource","attributes":{"public_name":"Calls","status":"downtime"}},
		  {"type":"status_page_resource","attributes":{"public_name":"Chat","status":"operational"}}]}`,
	},
	"inst": {`{"page":{"status":"UP"}}`, `{"page":{"status":"HASISSUES"}}`},
	"coder": {
		`{"status":{"indicator":"none","description":"All Systems Operational"},"components":[{"name":"Coder CLI","status":"operational"}]}`,
		`{"status":{"indicator":"none","description":"All Systems Operational"},"components":[{"name":"Coder CLI","status":"partial_outage"}]}`,
	},
	"zop": {
		`{"data":{"groups":[{"monitors":[{"name":"API","status":"up"},{"name":"Web","status":"up"}]}]}}`,
		`{"data":{"groups":[{"monitors":[{"name":"API","status":"down"},{"name":"Web","status":"up"}]}]}}`,
	},
}

// A page that shows a problem and names no incident is not quoted as naming
// one, before a restart or after it: neither from the row stored now nor from
// one that holds our own words where a title goes.
func TestARestartPutsNoTitleInAPagesMouth(t *testing.T) {
	for slug, page := range pagesNamingNoIncident {
		first := newPagesRig(t, testNow)
		fine, bad := first.read(slug, page.fine), first.read(slug, page.bad)
		first.run(slug, fine, 20)

		v := first.run(slug, bad, 4)
		if v.Open == nil {
			t.Fatalf("%s: no incident opened", slug)
		}

		unquoted(t, slug+" before the restart", v.Open)

		// What is stored now, and what was stored before.
		for _, title := range []string{bad.IncidentTitle, bad.Description} {
			again := newPagesRig(t, first.now)
			again.eng.LoadIncidents([]incident.Incident{*v.Open})

			st := again.restored(slug, bad, title)
			if st.Description == "" || st.IncidentTitle != "" {
				t.Errorf("%s: %q came back as %+v", slug, title, st)
			}

			again.run(slug, st, 4)
			after := again.run(slug, bad, 3)

			if after.Open == nil || after.Open.ID != v.Open.ID {
				t.Fatalf("%s: after the restart: %+v", slug, after.Open)
			}

			unquoted(t, slug+" after a restart", after.Open)

			// One that opens from the stored row alone.
			fresh := newPagesRig(t, first.now)
			fresh.run(slug, fine, 20)

			if got := fresh.run(slug, fresh.restored(slug, bad, title), 4); got.Open == nil {
				t.Errorf("%s: nothing opened from the stored row", slug)
			} else {
				unquoted(t, slug+" opened after a restart", got.Open)
			}
		}
	}
}

// A title that the page did give comes back as it was.
func TestARestartKeepsATitleThePageGave(t *testing.T) {
	r := newPagesRig(t, testNow)

	for slug, title := range map[string]string{
		"vapi": "Calls fail", "inst": "Partial outage of search", "coder": "Coder CLI: Partial Outage of logins",
	} {
		st := r.restored(slug, probe.OfficialState{State: probe.OfficialPartial}, title)
		if st.IncidentTitle != title || st.Description != title {
			t.Errorf("%s: %q came back as %+v", slug, title, st)
		}
	}
}

// Where the page shows which parts have the problem, the incident names them
// from its opening to after its end. A list that changes is no news, and a
// report written later is taken up by the same incident.
func TestAnIncidentOfNoNameNamesItsParts(t *testing.T) {
	const (
		part   = `{"type":"status_page_resource","attributes":{"public_name":"%","status":"downtime"}}`
		report = `{"id":"7","type":"status_report","attributes":{"title":"Calls fail","starts_at":"2026-12-18T15:50:00.000Z","aggregate_state":"downtime"}}`
	)

	body := func(items ...string) string {
		return `{"data":{"attributes":{"aggregate_state":"downtime"}},"included":[` + strings.Join(items, ",") + `]}`
	}
	named := func(name string) string { return strings.Replace(part, "%", name, 1) }

	r := newPagesRig(t, testNow)
	r.run("vapi", r.read("vapi", pagesNamingNoIncident["vapi"].fine), 20)

	v := r.run("vapi", r.read("vapi", body(named("Calls"))), 3)
	if v.Open == nil || !slices.Equal(v.Open.Detail.Parts, []string{"Calls"}) {
		t.Fatalf("at the opening: %+v", v.Open)
	}

	lines, events := len(v.Open.Detail.Timeline), len(r.events)
	v = r.run("vapi", r.read("vapi", body(named("Calls"), named("Chat"))), 3)

	if v.Open == nil || !slices.Equal(v.Open.Detail.Parts, []string{"Calls", "Chat"}) || len(v.Open.Detail.Timeline) != lines {
		t.Fatalf("with a second part: %+v", v.Open)
	}

	for _, ev := range r.events[events:] {
		if ev.Kind != incident.Noted {
			t.Errorf("a changed list was news: %+v", ev.Kind)
		}
	}

	later := *r

	v = r.run("vapi", r.read("vapi", pagesNamingNoIncident["vapi"].fine), 20)
	all := r.eng.Build(r.now).Incidents

	if v.Open != nil || len(all) != 1 || !slices.Equal(all[0].Detail.Parts, []string{"Calls", "Chat"}) {
		t.Fatalf("after the end: %d incidents, %+v", len(all), all[0].Detail)
	}

	// The same page writes a report while it is open.
	r = newPagesRig(t, later.now)
	r.run("vapi", r.read("vapi", pagesNamingNoIncident["vapi"].fine), 20)
	open := r.run("vapi", r.read("vapi", body(named("Calls"))), 3).Open
	v = r.run("vapi", r.read("vapi", body(named("Calls"), report)), 3)

	if v.Open == nil || v.Open.ID != open.ID || v.Open.Detail.OfficialTitle != "Calls fail" || len(r.eng.Build(r.now).Incidents) != 1 {
		t.Errorf("with a report: %+v", v.Open)
	}
}

// A page may list any number of parts: so many are kept, and the rest counted.
func TestThePartsOfAnIncidentAreLimited(t *testing.T) {
	r := newPagesRig(t, testNow)
	r.run("zop", r.read("zop", pagesNamingNoIncident["zop"].fine), 20)

	names := make([]string, 0, probe.PartsMax+5)
	for i := range probe.PartsMax + 5 {
		names = append(names, "P"+strings.Repeat("x", i))
	}

	st := probe.OfficialState{State: probe.OfficialPartial, IncidentParts: strings.Join(names, "\n")}

	v := r.run("zop", st, 5)
	if v.Open == nil || len(v.Open.Detail.Parts) != probe.PartsMax || v.Open.Detail.MoreParts != 5 {
		t.Fatalf("kept %+v", v.Open)
	}
}

// An rhealth title stored by an older version is made of the names of parts,
// which its words do not show: it is taken back when incidents are loaded.
func TestAStoredRHealthTitleIsTakenBack(t *testing.T) {
	r := newPagesRig(t, testNow)
	id := r.b.Catalog.Service("zop").ID

	changed := r.eng.LoadIncidents([]incident.Incident{{
		ID: 1, ServiceID: id, Service: "zop", StartedAt: testNow.Add(-2 * time.Hour), ResolvedAt: testNow.Add(-time.Hour),
		Summary: "The official Zop status page listed an incident: “API down”. We showed it as a partial outage.",
		Detail: incident.Detail{
			Source: incident.SourceOfficial, OfficialTitle: "API down",
			Timeline: []incident.Entry{{At: testNow, Text: "The official status page lists an incident: “API down”. We show it as a partial outage."}},
		},
	}})

	if len(changed) != 1 {
		t.Fatalf("%d put right", len(changed))
	}

	unquoted(t, "a stored rhealth incident", &changed[0])

	if want := "The official status page reports a problem. We show it as a partial outage."; changed[0].Detail.Timeline[0].Text != want {
		t.Errorf("the first line says %q", changed[0].Detail.Timeline[0].Text)
	}
}

// A row of an older version may hold the page's headline where a title goes. An
// incident the page did not name takes no title from what was stored.
func TestAStoredHeadlineNamesNoIncident(t *testing.T) {
	page := pagesNamingNoIncident["coder"]
	first := newPagesRig(t, testNow)
	bad := first.read("coder", page.bad)
	first.run("coder", first.read("coder", page.fine), 20)
	v := first.run("coder", bad, 4)

	again := newPagesRig(t, first.now)
	again.eng.LoadIncidents([]incident.Incident{*v.Open})

	after := again.run("coder", again.restored("coder", bad, "Partial System Outage"), 4)
	if after.Open == nil {
		t.Fatal("no incident after the restart")
	}

	unquoted(t, "after a restart", after.Open)
}
