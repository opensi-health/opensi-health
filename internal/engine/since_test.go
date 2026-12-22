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

const sinceCatalog = `
- slug: cloud
  name: Cloud
  category: infra
  official: { format: awshealth, url: "https://health.cloud.test/currentevents" }
- slug: acme
  name: Acme
  category: llm-api
  official: { format: statuspage, url: "https://status.acme.test/api/v2/summary.json" }
  monitors:
    - { kind: llm.openai, base_url: "https://api.acme.test/v1", key_env: K, models: [{ id: small, tier: cheap, name: Small }] }
  http:
    - { name: Website, url: "https://acme.test/" }
- slug: routed
  name: Routed
  category: llm-api
- slug: gate
  name: Gate
  category: gateway
  monitors:
    - { kind: llm.openai, base_url: "https://gate.test/v1", key_env: K, models: [{ id: routed/r1, tier: cheap, provider: routed }] }
`

// sinceStart is the first reading in these tests.
var sinceStart = time.Date(2026, 12, 22, 9, 20, 0, 0, time.UTC)

// bahrainBegan is the provider's start of the long event.
var bahrainBegan = time.Date(2026, 3, 2, 12, 51, 0, 0, time.UTC)

const bahrainTitle = "Amazon EC2 in Bahrain: Increased Error Rates"

type sinceFixture struct {
	t      *testing.T
	b      *config.Bundle
	eng    *Engine
	now    time.Time
	events []incident.Event
}

func newSince(t *testing.T) *sinceFixture {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(testCost)}, "catalog/c.yaml": {Data: []byte(sinceCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	f := &sinceFixture{t: t, b: b, now: sinceStart}
	f.boot()

	return f
}

// boot starts a new engine, as a restart does.
func (f *sinceFixture) boot() {
	f.events = nil
	f.eng = New(Options{
		Config: config.Static(f.b), Getenv: func(string) string { return "key" },
		OnIncident: func(ev incident.Event) { f.events = append(f.events, ev) },
	})
}

func (f *sinceFixture) id(slug string) uint32 { return f.b.Catalog.Service(slug).ID }

func (f *sinceFixture) monitor(slug, mode string) *catalog.Monitor {
	for _, m := range f.b.Catalog.Service(slug).Monitors {
		if m.Mode == mode {
			return m
		}
	}

	f.t.Fatalf("no %s monitor on %s", mode, slug)

	return nil
}

func (f *sinceFixture) result(slug, mode string, at time.Time, class probe.ErrClass, st *probe.OfficialState) {
	f.eng.Ingest(probe.Result{MonitorID: f.monitor(slug, mode).ID, At: at, Class: class, Total: 300 * time.Millisecond, Official: st})
}

// read takes a reading of the cloud's page and runs the minute after it.
func (f *sinceFixture) read(st probe.OfficialState) *Snapshot {
	f.result("cloud", catalog.ModeOfficial, f.now, probe.OK, &st)
	f.eng.Step(f.now)
	s := f.eng.Build(f.now)
	f.now = f.now.Add(time.Minute)

	return s
}

func (f *sinceFixture) since(slug string) time.Time {
	return f.eng.Build(f.now).Service(slug).Since
}

func (f *sinceFixture) load(slug, mode, grain string, b Bucket) {
	f.eng.History().Load(f.monitor(slug, mode).ID, grain, b)
}

// onlyLong is the page once the long event is set apart.
func onlyLong() probe.OfficialState {
	return probe.OfficialState{
		State: probe.OfficialOperational, Description: "No open events",
		LongTitle: bahrainTitle, LongRegions: "Bahrain", LongStarted: bahrainBegan, LongState: probe.OfficialDegraded,
	}
}

func degraded(title string, started time.Time) probe.OfficialState {
	return probe.OfficialState{State: probe.OfficialDegraded, IncidentTitle: title, IncidentStarted: started}
}

func operational() probe.OfficialState {
	return probe.OfficialState{State: probe.OfficialOperational}
}

func TestSinceIsTheFirstReadingOfEachService(t *testing.T) {
	f := newSince(t)

	if at := f.since("cloud"); !at.IsZero() {
		t.Fatalf("never read, since = %v", at)
	}

	// A page read today, not yet rolled up, though another service was
	// watched long before.
	f.load("acme", catalog.ModeInference, Grain1d, Bucket{At: sinceStart.Add(-96 * time.Hour).Truncate(24 * time.Hour), N: 5, OK: 5})
	st := operational()
	f.result("cloud", catalog.ModeOfficial, sinceStart, probe.OK, &st)

	if at := f.since("cloud"); !at.Equal(sinceStart) {
		t.Errorf("official only: %v", at)
	}

	// Measured: the finest grain that still holds the first bucket.
	f = newSince(t)
	day := sinceStart.Add(-96 * time.Hour).Truncate(24 * time.Hour)
	f.load("acme", catalog.ModeInference, Grain1d, Bucket{At: day, N: 5, OK: 5})
	f.load("acme", catalog.ModeInference, Grain1h, Bucket{At: day.Add(14 * time.Hour), N: 5, OK: 0})

	if at := f.since("acme"); !at.Equal(day.Add(14 * time.Hour)) {
		t.Errorf("measured: %v", at)
	}

	// Through a gateway only.
	f = newSince(t)
	f.load("gate", catalog.ModeInference, Grain1h, Bucket{At: sinceStart.Truncate(time.Hour), N: 3, OK: 3})

	if at := f.since("routed"); !at.Equal(sinceStart.Truncate(time.Hour)) {
		t.Errorf("through a gateway: %v", at)
	}

	// A website check is no reading.
	f = newSince(t)
	f.load("acme", catalog.ModeHTTP, Grain1m, Bucket{At: sinceStart, N: 1, OK: 1})
	f.result("acme", catalog.ModeHTTP, sinceStart, probe.OK, nil)

	if at := f.since("acme"); !at.IsZero() {
		t.Errorf("website only: %v", at)
	}

	// The start of an incident of ours is a reading too.
	f = newSince(t)
	f.eng.LoadIncidents([]incident.Incident{{ID: 1, ServiceID: f.id("acme"), StartedAt: sinceStart.Add(-time.Hour), ResolvedAt: sinceStart}})

	if at := f.since("acme"); !at.Equal(sinceStart.Add(-time.Hour)) {
		t.Errorf("from an incident: %v", at)
	}
}

func TestSinceSkipsAPageWeCouldNotFetch(t *testing.T) {
	f := newSince(t)
	f.result("cloud", catalog.ModeOfficial, sinceStart, probe.Timeout, nil)

	if at := f.since("cloud"); !at.IsZero() {
		t.Fatalf("a failed fetch is a reading: %v", at)
	}

	st := degraded("x", time.Time{})
	f.result("cloud", catalog.ModeOfficial, sinceStart.Add(time.Minute), probe.OK, &st)

	if at := f.since("cloud"); !at.Equal(sinceStart.Add(time.Minute)) {
		t.Errorf("ring: %v", at)
	}

	// The same in history: a failed fetch is timed, a page that reported a
	// problem is not, and neither counts as OK.
	f = newSince(t)
	f.load("cloud", catalog.ModeOfficial, Grain1m, Bucket{At: sinceStart, N: 1, T50: 900, T95: 900, T99: 900})
	f.load("cloud", catalog.ModeOfficial, Grain1m, Bucket{At: sinceStart.Add(time.Minute), N: 1})

	if at := f.since("cloud"); !at.Equal(sinceStart.Add(time.Minute)) {
		t.Errorf("history: %v", at)
	}
}

func TestAnIncidentAtTheFirstReadingWasAlreadyOpen(t *testing.T) {
	f := newSince(t)
	st := degraded(bahrainTitle, bahrainBegan)

	f.read(st)
	s := f.read(st)

	v := s.Service("cloud")
	if v.Open == nil || !v.Open.Detail.AlreadyOpen || !v.Open.Detail.VendorStarted.Equal(bahrainBegan) || !v.Since.Equal(sinceStart) {
		t.Fatalf("open %+v since %v", v.Open, v.Since)
	}
}

func TestAnIncidentAfterAGoodReadingOrARestartWasNotAlreadyOpen(t *testing.T) {
	f := newSince(t)
	f.read(operational())
	f.read(degraded("x", bahrainBegan))

	if o := f.read(degraded("x", bahrainBegan)).Service("cloud").Open; o == nil || o.Detail.AlreadyOpen {
		t.Errorf("after a good reading: %+v", o)
	}

	// Restarted on a service watched for days.
	f = newSince(t)
	f.load("cloud", catalog.ModeOfficial, Grain1d, Bucket{At: sinceStart.Add(-96 * time.Hour).Truncate(24 * time.Hour), N: 1440, OK: 1440})
	f.eng.LoadIncidents(nil)
	f.read(degraded("x", bahrainBegan))

	if o := f.read(degraded("x", bahrainBegan)).Service("cloud").Open; o == nil || o.Detail.AlreadyOpen {
		t.Errorf("after a restart: %+v", o)
	}
}

// stored is the incident as v0.1.9 saved it.
func (f *sinceFixture) stored() incident.Incident {
	at := sinceStart.Add(2 * time.Minute)

	return incident.Incident{
		ID: incident.ID(f.id("cloud"), at), ServiceID: f.id("cloud"), Service: "cloud", ServiceName: "Cloud",
		Severity: status.Degraded, Current: status.Degraded, StartedAt: at, OfficialStartedAt: bahrainBegan,
		Detail: incident.Detail{
			Source: incident.SourceOfficial, OfficialTitle: bahrainTitle, MinSuccess: 1,
			Timeline: []incident.Entry{
				{At: at, Text: "The official status page reports degraded: " + bahrainTitle + ".", Tone: incident.ToneBad},
				{At: at.Add(time.Minute), Text: "Incident opened: the official status page reported a problem on 2 readings in a row.", Tone: incident.ToneBad},
			},
		},
	}
}

func TestAStoredIncidentIsPutRightFromTheFirstBucket(t *testing.T) {
	for grain, width := range map[string]time.Duration{Grain1m: time.Minute, Grain1h: time.Hour, Grain1d: 24 * time.Hour} {
		f := newSince(t)
		inc := f.stored()
		first := inc.StartedAt.Truncate(width)

		f.load("cloud", catalog.ModeOfficial, grain, Bucket{At: first, N: 3})
		changed := f.eng.LoadIncidents([]incident.Incident{inc})

		if len(changed) != 1 || !changed[0].Detail.AlreadyOpen || !changed[0].Detail.VendorStarted.Equal(bahrainBegan) ||
			changed[0].ID != inc.ID || len(changed[0].Detail.Timeline) != 2 {
			t.Errorf("%s: changed %+v", grain, changed)
		}

		if o, ok := f.eng.o.Incidents.Open(inc.ServiceID); !ok || !o.Detail.AlreadyOpen {
			t.Errorf("%s: the open one is %+v", grain, o.Detail)
		}

		// Loaded again, there is nothing more to put right.
		if again := f.eng.LoadIncidents(changed); len(again) != 0 {
			t.Errorf("%s: put right twice", grain)
		}

		// Begun well after the first bucket: we saw the service before it.
		f = newSince(t)
		f.load("cloud", catalog.ModeOfficial, grain, Bucket{At: first.Add(-3 * width).Add(-time.Hour).Truncate(width), N: 3})

		if changed := f.eng.LoadIncidents([]incident.Incident{inc}); len(changed) != 0 {
			t.Errorf("%s: a later incident was marked", grain)
		}

		// No vendor start before the bucket.
		f = newSince(t)
		late := f.stored()
		late.OfficialStartedAt = first
		f.load("cloud", catalog.ModeOfficial, grain, Bucket{At: first, N: 3})

		if changed := f.eng.LoadIncidents([]incident.Incident{late}); len(changed) != 0 {
			t.Errorf("%s: marked with no earlier vendor start", grain)
		}
	}
}

// The AWS incident v0.1.9 stored, after a restart on this version.
func TestAStoredLongRunningIncidentIsMovedAfterARestart(t *testing.T) {
	f := newSince(t)
	inc := f.stored()
	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: inc.StartedAt.Truncate(time.Hour), N: 40})

	f.now = sinceStart.Add(24 * time.Hour)
	f.eng.LoadIncidents([]incident.Incident{inc})

	// The state rebuilt at boot says nothing of long-running events.
	f.read(probe.OfficialState{State: probe.OfficialUnknown, Restored: true})

	if o, _ := f.eng.o.Incidents.Open(inc.ServiceID); o.Recovering() {
		t.Fatal("recovering on a state from boot")
	}

	s := f.read(onlyLong())
	for range 20 {
		s = f.read(onlyLong())
	}

	v := s.Service("cloud")
	if v.Status != status.Operational || v.Open != nil || len(v.Recent) != 0 || len(s.Incidents) != 0 || s.Totals.Bad() != 0 {
		t.Fatalf("cloud = %s, open %v, incidents %d", v.Status.Label(), v.Open, len(s.Incidents))
	}

	if len(s.LongRunning) != 1 || v.LongRunning == nil || v.LongRunningMsg != bahrainTitle || s.Incident(inc.ID) == nil {
		t.Fatalf("long running %d, %+v, %q", len(s.LongRunning), v.LongRunning, v.LongRunningMsg)
	}

	long := v.LongRunning
	if long.ID != inc.ID || !long.Open() || !long.Detail.AlreadyOpen || !long.Detail.LongRunning || !long.Detail.VendorStarted.Equal(bahrainBegan) {
		t.Fatalf("%+v", long)
	}

	if len(f.events) != 1 || f.events[0].Kind != incident.Updated || !f.events[0].Incident.Detail.LongRunning {
		t.Fatalf("events %+v", f.events)
	}

	// A new event elsewhere degrades the cloud and opens an incident of its
	// own, which alerts are sent for.
	both := onlyLong()
	both.State, both.IncidentTitle, both.IncidentStarted = probe.OfficialDegraded, "Amazon EC2 in N. Virginia: errors", f.now

	f.events = nil
	f.read(both)
	s = f.read(both)

	v = s.Service("cloud")
	if v.Status != status.Degraded || v.Open == nil || v.Open.ID == inc.ID || len(s.LongRunning) != 1 {
		t.Fatalf("cloud = %s, open %+v", v.Status.Label(), v.Open)
	}

	if len(f.events) != 1 || f.events[0].Kind != incident.Opened || f.events[0].Incident.Detail.LongRunning ||
		f.events[0].Incident.Detail.Other != "" || f.events[0].Incident.Detail.AlreadyOpen {
		t.Fatalf("events %+v", f.events)
	}

	// Restarted again: each stays in its lane, and the state from boot does
	// not close the long one.
	stored := []incident.Incident{*v.Open, *v.LongRunning}
	f.boot()
	f.eng.LoadIncidents(stored)
	f.read(probe.OfficialState{State: probe.OfficialOperational, Restored: true})

	if o, ok := f.eng.o.Incidents.OpenLong(inc.ServiceID); !ok || o.ID != inc.ID || o.Recovering() {
		t.Errorf("after a restart the long one is %+v", o)
	}
}

func TestALongRunningIncidentColoursNoDayAndIsListedNinetyDays(t *testing.T) {
	f := newSince(t)
	yesterday := sinceStart.Truncate(24 * time.Hour).Add(-24 * time.Hour)
	f.load("acme", catalog.ModeInference, Grain1d, Bucket{At: yesterday, N: 10, OK: 10})
	f.eng.LoadIncidents([]incident.Incident{
		{ID: 1, ServiceID: f.id("acme"), Severity: status.Major, StartedAt: yesterday.Add(-200 * 24 * time.Hour), ResolvedAt: yesterday.Add(5 * time.Hour),
			Detail: incident.Detail{LongRunning: true}},
		{ID: 2, ServiceID: f.id("acme"), Severity: status.Major, StartedAt: yesterday.Add(-200 * 24 * time.Hour), ResolvedAt: yesterday.Add(-100 * 24 * time.Hour),
			Detail: incident.Detail{LongRunning: true}},
	})

	s := f.eng.Build(sinceStart)
	for _, d := range s.Service("acme").Days {
		if d.Status.Bad() {
			t.Fatalf("%s is coloured by a long-running event", d.Date.Format("2 Jan"))
		}
	}

	if len(s.LongRunning) != 1 || s.LongRunning[0].ID != 1 || len(s.Incidents) != 0 {
		t.Errorf("long running %d, incidents %d", len(s.LongRunning), len(s.Incidents))
	}
}

func TestTheDayTipGivesNoDurationForAnIncidentAlreadyOpen(t *testing.T) {
	f := newSince(t)
	day := sinceStart.Truncate(24 * time.Hour)
	f.load("acme", catalog.ModeInference, Grain1d, Bucket{At: day, N: 10, OK: 10})
	f.eng.LoadIncidents([]incident.Incident{{ID: 1, ServiceID: f.id("acme"), Severity: status.Degraded, StartedAt: sinceStart,
		Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true}}})

	days := f.eng.Build(sinceStart.Add(2 * time.Hour)).Service("acme").Days
	if got := days[len(days)-1].Tip; got != "22 Dec · Degraded, already open when we started watching" {
		t.Errorf("tip = %q", got)
	}
}
