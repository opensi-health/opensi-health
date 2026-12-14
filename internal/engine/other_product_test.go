package engine

import (
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

const componentsCatalog = `
- slug: acme
  name: Acme
  category: llm-api
  official: { format: statuspage, url: "https://status.acme.test/api/v2/summary.json", components: [API] }
`

// I20 in docs/INVARIANTS.md: an incident on another product of the
// provider's page is listed, and counts for nothing of the service's: not
// its status, its incidents, nor anything that counts them.
func TestI20AnotherProductsIncidentIsListedButNeverCounts(t *testing.T) {
	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(testCost)}, "catalog/c.yaml": {Data: []byte(componentsCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	var events []incident.Event

	eng := New(Options{Config: config.Static(b), OnIncident: func(ev incident.Event) { events = append(events, ev) }})

	svc := b.Catalog.Service("acme")
	if got := svc.Monitors[0].Components; len(got) != 1 || got[0] != "API" {
		t.Fatalf("the official monitor carries components %v", got)
	}

	read := func(st probe.OfficialState) *Snapshot {
		eng.Ingest(probe.Result{MonitorID: svc.Monitors[0].ID, At: now, Class: probe.OK, Official: &st})
		now = now.Add(time.Minute)
		eng.Step(now)

		return eng.Build(now)
	}

	add := probe.OfficialState{State: probe.OfficialOperational, OtherTitle: "Add-in missing for some users",
		OtherStarted: now.Add(-time.Hour), OtherState: probe.OfficialPartial}

	var s *Snapshot
	for range 3 {
		s = read(add)
	}

	if v := s.Service("acme"); v.Status != status.Operational || v.Open != nil || len(v.Recent) != 0 {
		t.Fatalf("acme = %s, open %v, recent %d; another product's incident must not count", v.Status.Label(), v.Open, len(v.Recent))
	}

	if len(s.Incidents) != 0 || s.Totals.Bad() != 0 {
		t.Fatalf("incidents = %d, bad services = %d; want none", len(s.Incidents), s.Totals.Bad())
	}

	if len(s.Others) != 1 {
		t.Fatalf("others = %d, want the add-in incident listed", len(s.Others))
	}

	other := s.Others[0]
	if other.OtherLabel() != "Other Acme product" || other.Detail.OfficialTitle != "Add-in missing for some users" ||
		other.Severity != status.Partial || s.Incident(other.ID) != other {
		t.Errorf("other = %q %q %s", other.OtherLabel(), other.Detail.OfficialTitle, other.Severity.Label())
	}

	if incident.Title(other) != "Other Acme product partial outage" {
		t.Errorf("title = %q", incident.Title(other))
	}

	// The service's own incident opens beside it, in the same reading, and
	// keeps an ID of its own.
	both := add
	both.State, both.IncidentTitle, both.IncidentStarted = probe.OfficialMajor, "API down", now

	for range 3 {
		s = read(both)
	}

	if v := s.Service("acme"); v.Status != status.Major || v.Open == nil || len(s.Incidents) != 1 || len(s.Others) != 1 {
		t.Fatalf("acme = %s, incidents %d, others %d", v.Status.Label(), len(s.Incidents), len(s.Others))
	}

	if s.Incidents[0].ID == s.Others[0].ID {
		t.Fatal("the two incidents share an ID")
	}

	// The other product recovers; its incident closes on its own.
	calm := both
	calm.OtherTitle, calm.OtherState = "", ""

	for range 12 {
		s = read(calm)
	}

	if s.Others[0].Open() || !s.Incidents[0].Open() {
		t.Errorf("other open = %v, own open = %v; want the other closed and the own still open", s.Others[0].Open(), s.Incidents[0].Open())
	}

	// A restart puts it back in its own lane: it does not become the
	// service's open incident.
	// The store keeps the last word on each incident.
	last := map[uint64]incident.Incident{}
	for _, ev := range events {
		last[ev.Incident.ID] = ev.Incident
	}

	var stored []incident.Incident
	for _, inc := range last {
		stored = append(stored, inc)
	}

	again := New(Options{Config: config.Static(b)})
	again.LoadIncidents(stored)

	s = again.Build(now)
	if v := s.Service("acme"); v.Open == nil || v.Open.Detail.Other != "" {
		t.Errorf("after a restart the open incident is %+v", v.Open)
	}

	if _, ok := again.o.Incidents.OpenOther(svc.ID); ok {
		t.Error("the closed incident of the other product was reopened")
	}

}

// I20: another product's incident colours no day of the service's strip.
func TestI20AnotherProductsIncidentColoursNoDayOfTheStrip(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("acme", catalog.ModeInference, "small")
	yesterday := f.now.Truncate(24 * time.Hour).Add(-24 * time.Hour)

	for d := 0; d < 3; d++ {
		f.eng.History().Load(m.ID, Grain1d, Bucket{At: yesterday.Add(time.Duration(d-1) * 24 * time.Hour), N: 10, OK: 10})
	}

	svc := f.b.Catalog.Service("acme").ID
	f.eng.LoadIncidents([]incident.Incident{
		{ID: 1, ServiceID: svc, Severity: status.Major, StartedAt: yesterday.Add(3 * time.Hour), ResolvedAt: yesterday.Add(5 * time.Hour),
			Detail: incident.Detail{Source: incident.SourceOfficial, Other: "Acme", OfficialTitle: "Elevated error rates affecting Acme Bot"}},
	})

	v := f.eng.Build(f.now).Service("acme")

	for _, d := range v.Days {
		if d.Date.Equal(yesterday) && d.Status != status.Operational {
			t.Fatalf("yesterday reads %s on acme's strip; another product's incident must not colour it", d.Status.Label())
		}
	}
}
