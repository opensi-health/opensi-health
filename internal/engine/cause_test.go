package engine

import (
	"github.com/opensi-health/opensi-health/internal/catalog"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
)

func TestI76ANamedCauseThatIsHiddenStaysHidden(t *testing.T) {
	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(testCost)},
		"catalog/c.yaml": {Data: []byte(`
- { slug: hub, name: Hub, category: inference, official: { format: statuspage, url: "https://status.hub.test/api/v2/summary.json", page: "https://status.hub.test" } }
- { slug: aws, name: AWS, category: infra, called: [AWS], official: { format: awshealth, url: "https://health.aws.test/e" } }
`)},
	}, Kinds: map[string]bool{"official": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	var events []incident.Event

	eng := New(Options{Config: config.Static(b), OnIncident: func(ev incident.Event) { events = append(events, ev) }})
	m := b.Catalog.Service("hub").Monitors[0]
	words := probe.Words{Title: "Errors", Updates: []probe.Said{{At: now, Text: "This is due to an ongoing AWS outage."}}}.Pack()

	read := func() *Snapshot {
		eng.Ingest(probe.Result{MonitorID: m.ID, At: now, Class: probe.OK, Official: &probe.OfficialState{
			State: probe.OfficialPartial, IncidentTitle: "Errors", IncidentStarted: now.Add(-time.Minute), Said: words,
		}})
		now = now.Add(time.Minute)
		eng.Step(now)

		return eng.Build(now)
	}

	read()
	s := read()

	open := s.Service("hub").Open
	if open == nil || open.Detail.Cause == nil || open.Detail.Cause.Upstream != "aws" {
		t.Fatalf("open = %+v", open)
	}

	// The page's own address where it gave no link to the incident.
	if open.Detail.Cause.URL != "https://status.hub.test" {
		t.Errorf("url = %q", open.Detail.Cause.URL)
	}

	hidden, ok := eng.HideCause(open.ID)
	if !ok || !hidden.Detail.Cause.Hidden {
		t.Fatalf("hide = %v %+v", ok, hidden.Detail.Cause)
	}

	s = read()
	if c := s.Service("hub").Open.Detail.Cause; c == nil || !c.Hidden || !s.Incident(open.ID).Detail.Cause.Hidden {
		t.Errorf("after the next reading: %+v", c)
	}

	if _, ok := eng.HideCause(open.ID); ok {
		t.Error("hidden twice")
	}

	// After a restart.
	after := New(Options{Config: config.Static(b)})
	after.LoadIncidents([]incident.Incident{hidden})

	if c := after.Build(now).Service("hub").Open.Detail.Cause; c == nil || !c.Hidden {
		t.Errorf("after a restart: %+v", c)
	}
}

func TestOnlyProvidersThatOthersUseCanBeNamed(t *testing.T) {
	c, err := catalog.Parse(map[string][]byte{
		"s.yaml":          []byte(`[{slug: continue, name: Continue, category: coding}, {slug: aws, name: AWS, category: infra}, {slug: bolt, name: Bolt, category: coding}, {slug: poe, name: Poe, category: app}]`),
		catalog.LinksFile: []byte(`[{service: bolt, uses: aws, kind: hosting, strength: whole, source: "https://a.example/x", said_by: service, checked: "2026-12-22", quote: q}]`),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	m := (&Engine{}).matcher(c)

	if got := m.Find("Errors due to an AWS outage.", "poe"); got.Slug != "aws" {
		t.Errorf("a provider that others use is named: %+v", got)
	}

	if got := m.Mentions("Continue to retry while we look at this.", "poe"); len(got) != 0 {
		t.Errorf("nobody runs on Continue: %+v", got)
	}
}
