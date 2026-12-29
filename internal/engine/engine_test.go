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

const testCost = `
cost: { profile: full, daily_budget_usd: 1 }
profiles: { full: { liveness: 30s, inference: 60s, flagship: 3m, drift: daily, official: 1m, http: 1m } }
adaptive: { enabled: true, burst_every: 60s, calm_after: 30m, triggers: [liveness_fail, inference_fail, official_incident, crowd_spike] }
prices: { default: { in: 1, out: 4 } }
flags: { drift: true, crowd: true, social_posting: false }
`

const testCatalog = `
- slug: acme
  name: Acme
  category: llm-api
  official: { format: statuspage, url: "https://status.acme.test/api/v2/summary.json" }
  monitors:
    - { kind: llm.openai, base_url: "https://api.acme.test/v1", key_env: K, models: [{ id: small, tier: cheap, name: Small }, { id: big, tier: flagship, name: Big }] }
- slug: beta
  name: Beta
  category: llm-api
  monitors:
    - { kind: llm.openai, base_url: "https://api.beta.test/v1", key_env: NOKEY, models: [{ id: b1, tier: cheap }] }
- slug: quiet
  name: Quiet
  category: llm-api
  hide_comparisons: true
  monitors:
    - { kind: llm.openai, base_url: "https://api.quiet.test/v1", key_env: K, models: [{ id: q1, tier: cheap }] }
- slug: gate
  name: Gate
  category: gateway
  monitors:
    - kind: llm.openai
      base_url: https://gate.test/v1
      key_env: K
      models:
        - { id: acme/small, tier: cheap, provider: acme }
        - { id: beta/b1, tier: cheap, provider: beta }
        - { id: quiet/q1, tier: cheap, provider: quiet }
- slug: app
  name: App
  category: app
  official: { format: statuspage, url: "https://status.app.test/api/v2/summary.json" }
`

type fixture struct {
	t      *testing.T
	b      *config.Bundle
	eng    *Engine
	now    time.Time
	events []incident.Event
	fired  map[string]int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(testCost)}, "catalog/c.yaml": {Data: []byte(testCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	f := &fixture{t: t, b: b, now: time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC), fired: map[string]int{}}
	f.eng = New(Options{
		Config: config.Static(b), Region: "bom",
		Getenv:     func(k string) string { return map[string]string{"K": "key"}[k] },
		Heartbeat:  func() time.Time { return f.now },
		OnTrigger:  func(svc uint32, name string, _ time.Time) { f.fired[b.Catalog.ServiceByID(svc).Slug+"/"+name]++ },
		OnIncident: func(ev incident.Event) { f.events = append(f.events, ev) },
	})

	return f
}

func (f *fixture) monitor(slug, mode, target string) *catalog.Monitor {
	for _, m := range f.b.Catalog.Service(slug).Monitors {
		if m.Mode == mode && (target == "" || m.Target == target) {
			return m
		}
	}

	f.t.Fatalf("no monitor %s/%s/%s", slug, mode, target)

	return nil
}

func (f *fixture) probe(slug, target string, class probe.ErrClass, ttft time.Duration) {
	m := f.monitor(slug, catalog.ModeInference, target)
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Region: "bom", Class: class, TTFT: ttft, Total: ttft + 50*time.Millisecond})
}

func (f *fixture) official(slug, state string, started time.Time) {
	m := f.monitor(slug, catalog.ModeOfficial, "")
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &probe.OfficialState{State: state, IncidentTitle: "Elevated errors", IncidentStarted: started}})
}

// minute advances the clock by one minute and runs the engine's minute logic.
func (f *fixture) minute() *Snapshot {
	f.now = f.now.Add(time.Minute)
	f.eng.Step(f.now)

	return f.eng.Build(f.now)
}

func TestEngineEndToEnd(t *testing.T) {
	f := newFixture(t)

	// Minute 0: everything healthy.
	f.probe("acme", "small", probe.OK, 300*time.Millisecond)
	f.probe("acme", "big", probe.OK, 500*time.Millisecond)
	f.probe("quiet", "q1", probe.OK, 100*time.Millisecond)
	f.probe("gate", "acme/small", probe.OK, 350*time.Millisecond)
	f.probe("gate", "beta/b1", probe.OK, 400*time.Millisecond)
	f.probe("gate", "quiet/q1", probe.OK, 150*time.Millisecond)
	f.official("acme", probe.OfficialOperational, time.Time{})
	f.official("app", probe.OfficialOperational, time.Time{})

	s := f.minute()

	want := map[string]status.Status{
		"acme": status.Operational, "gate": status.Operational, "quiet": status.Operational,
		"beta": status.Operational, // no key of its own: measured through the gateway
		"app":  status.Operational, // official page only
	}
	for slug, st := range want {
		if got := s.Service(slug).Status; got != st {
			t.Errorf("%s = %s, want %s", slug, got.Label(), st.Label())
		}
	}

	if v := s.Service("beta"); v.Source != SourceMeasured || v.MeasuredVia != "Gate" || v.NotMonitored {
		t.Errorf("beta: source %s via %q notMonitored %v; want measured via Gate", v.Source, v.MeasuredVia, v.NotMonitored)
	}

	if v := s.Service("app"); v.Source != SourceOfficial || v.HasM {
		t.Errorf("app: source %s hasM %v; want official only", v.Source, v.HasM)
	}

	if got := len(s.Service("acme").Models); got != 3 {
		t.Errorf("acme shows %d models, want 2 of its own plus 1 via the gateway", got)
	}

	if s.Totals.Monitored != 5 || s.Totals.Operational != 5 || s.Totals.Worst != nil || s.MonitoringDegraded {
		t.Errorf("totals = %+v degraded=%v", s.Totals, s.MonitoringDegraded)
	}

	// "Fastest right now" ranks providers on their own endpoints: a provider
	// that forbids comparisons is left out (quiet, although it is the
	// fastest here), and a route through a gateway is not ranked at all,
	// because its latency is the gateway's plus the upstream's.
	fast := s.Fastest["bom"]
	if len(fast) != 1 || fast[0].Service.Slug != "acme" {
		t.Errorf("fastest = %+v", fast)
	}

	// Minute 1: one failed call on acme's big model. One call is not a status.
	f.probe("acme", "big", probe.ServerError, 0)

	if f.fired["acme/inference_fail"] != 1 {
		t.Errorf("a failed inference call must start an adaptive burst: %v", f.fired)
	}

	if s = f.minute(); s.Service("acme").Status != status.Operational || len(f.events) != 0 {
		t.Fatalf("one failed call changed the status to %s", s.Service("acme").Status.Label())
	}

	// A rejected key is our problem: it must not count against the provider.
	f.probe("acme", "small", probe.AuthError, 0)
	f.probe("acme", "small", probe.RateLimited, 0)

	if f.fired["acme/inference_fail"] != 1 {
		t.Errorf("our own 401/429 started a burst: %v", f.fired)
	}

	// Minutes 2-3: big keeps failing, small stays up → partial outage, and an
	// incident after two bad windows.
	f.probe("acme", "big", probe.ServerError, 0)
	f.probe("acme", "small", probe.OK, 300*time.Millisecond)

	if s = f.minute(); s.Service("acme").Status != status.Partial {
		t.Fatalf("acme = %s, want partial outage (only some models failing)", s.Service("acme").Status.Label())
	}

	if len(f.events) != 0 {
		t.Fatalf("an incident opened after one bad window")
	}

	f.probe("acme", "big", probe.ServerError, 0)
	f.probe("acme", "small", probe.OK, 300*time.Millisecond)

	s = f.minute()

	if len(f.events) != 1 || f.events[0].Kind != incident.Opened || f.events[0].Incident.Service != "acme" {
		t.Fatalf("events = %+v, want one opened incident for acme", f.events)
	}

	v := s.Service("acme")
	if v.Open == nil || len(s.Incidents) != 1 || s.Incident(v.Open.ID) == nil || s.Totals.Worst != v {
		t.Fatalf("the open incident is not on the snapshot: open=%v incidents=%d", v.Open, len(s.Incidents))
	}

	if got := v.Open.Detail.Models; len(got) != 1 || got[0] != "Big" {
		t.Errorf("affected models = %v, want [Big]", got)
	}

	// The gateway is not blamed: only acme's models behind it could fail, and
	// they did not.
	if s.Service("gate").Status != status.Operational {
		t.Errorf("gate = %s", s.Service("gate").Status.Label())
	}

	// Minute 4: the vendor's page admits it, three minutes after we opened.
	opened := v.Open.StartedAt
	f.official("acme", probe.OfficialPartial, f.now)

	if f.fired["acme/official_incident"] != 1 {
		t.Errorf("an official incident must trigger a burst: %v", f.fired)
	}

	f.probe("acme", "big", probe.ServerError, 0)
	s = f.minute()

	v = s.Service("acme")
	if lead, ok := v.Open.Lead(); !ok || lead <= 0 || !v.Open.OfficialStartedAt.After(opened) {
		t.Fatalf("lead = %v %v (official %v, ours %v)", lead, ok, v.Open.OfficialStartedAt, opened)
	}

	if v.Official != status.Partial || v.Status != status.Partial || v.Source != SourceMeasured {
		t.Errorf("signals: official %s headline %s from %s", v.Official.Label(), v.Status.Label(), v.Source)
	}

	// Recovery: operational for ten minutes resolves it.
	f.official("acme", probe.OfficialOperational, time.Time{})

	for range 16 {
		f.probe("acme", "big", probe.OK, 500*time.Millisecond)
		f.probe("acme", "small", probe.OK, 300*time.Millisecond)
		f.official("acme", probe.OfficialOperational, time.Time{})
		s = f.minute()
	}

	last := f.events[len(f.events)-1]
	if last.Kind != incident.Resolved || last.Incident.Open() {
		t.Fatalf("last event = %s, want resolved (events: %d)", last.Kind, len(f.events))
	}

	v = s.Service("acme")
	if v.Open != nil || v.Status != status.Operational || len(v.Recent) != 1 || v.Recent[0].Open() {
		t.Fatalf("after recovery: open=%v status=%s recent=%d", v.Open, v.Status.Label(), len(v.Recent))
	}
}

func TestOfficialOnlyServiceFollowsItsStatusPage(t *testing.T) {
	f := newFixture(t)

	f.official("app", probe.OfficialMajor, f.now)
	s := f.minute()

	if v := s.Service("app"); v.Status != status.Major || v.Source != SourceOfficial {
		t.Fatalf("app = %s from %s, want major outage from the official page", v.Status.Label(), v.Source)
	}

	// The page goes unread for a long time: we no longer know what it says.
	f.now = f.now.Add(20 * time.Minute)

	if v := f.eng.Build(f.now).Service("app"); v.Status != status.NoData {
		t.Fatalf("a stale official reading is still shown as %s", v.Status.Label())
	}
}

func TestMonitoringDegradedWhenTheSchedulerStops(t *testing.T) {
	f := newFixture(t)
	beat := f.now

	f.eng.o.Heartbeat = func() time.Time { return beat }

	if f.eng.Build(f.now.Add(3 * time.Minute)).MonitoringDegraded {
		t.Fatal("three minutes is still within the limit")
	}

	if !f.eng.Build(f.now.Add(3*time.Minute + time.Second)).MonitoringDegraded {
		t.Fatal("a heartbeat older than three minutes must mark monitoring as degraded")
	}
}

func TestCrowdSpikeFlagsButNeverDeclaresAnOutage(t *testing.T) {
	f := newFixture(t)
	f.probe("acme", "small", probe.OK, 300*time.Millisecond)

	id := f.b.Catalog.Service("acme").ID
	for range 40 {
		f.eng.Report(id, f.now)
	}

	if f.fired["acme/crowd_spike"] == 0 {
		t.Errorf("a spike in reports must start a burst: %v", f.fired)
	}

	s := f.minute()

	v := s.Service("acme")
	if !v.Crowd.Spike || v.Crowd.LastHour != 40 {
		t.Fatalf("crowd = %+v", v.Crowd)
	}

	if v.Status != status.Operational || len(f.events) != 0 {
		t.Fatalf("user reports alone changed the status to %s", v.Status.Label())
	}
}

func TestMajorOutageNeedsTwoRegionsWhenThereAreSeveral(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("acme", catalog.ModeInference, "small")

	ingest := func(region string, class probe.ErrClass) {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Region: region, Class: class, TTFT: 100 * time.Millisecond})
	}

	// bom fails every time; fra is fine. Three windows running.
	for range 4 {
		ingest("bom", probe.ServerError)
		ingest("bom", probe.ServerError)
		ingest("bom", probe.ServerError)
		ingest("fra", probe.OK)
		f.minute()
	}

	if got := f.eng.Snapshot().Service("acme").Models[0].Status; got != status.Partial {
		t.Fatalf("one region failing = %s, want partial outage, not major", got.Label())
	}

	// Now both regions fail.
	for range 6 {
		ingest("bom", probe.ServerError)
		ingest("bom", probe.ServerError)
		ingest("fra", probe.ServerError)
		ingest("fra", probe.ServerError)
		f.minute()
	}

	if got := f.eng.Snapshot().Service("acme").Models[0].Status; got != status.Major {
		t.Fatalf("both regions failing for several windows = %s, want major outage", got.Label())
	}
}

func TestHistoryFeedsTheSlowView(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("acme", catalog.ModeInference, "small")

	// 20 hours of minute buckets: 2 failures out of 1200 calls.
	for i := range 1200 {
		b := Bucket{At: f.now.Add(-time.Duration(1200-i) * time.Minute), N: 1, OK: 1, P50: 300, P95: 320}
		if i == 100 || i == 900 {
			b.OK = 0
		}

		f.eng.History().AddMinute(m.ID, b)
	}

	f.eng.SetBaselines(f.eng.History().Baselines(f.now))
	f.eng.SetDrift(map[uint32]DriftScore{m.ID: {Score: 90, Avg14: 93, Delta: -3}})

	v := f.eng.Build(f.now).Service("acme")

	if !v.HasUptime || v.Uptime24h < 0.998 || v.Uptime24h > 0.9984 {
		t.Fatalf("uptime 24h = %v, want 1198/1200", v.Uptime24h)
	}

	if v.P95Hour != 320*time.Millisecond || len(v.Days) != DaySlots || len(v.Spark) != 24 || v.SparkKind != "ttft" {
		t.Fatalf("p95 %v, days %d, spark %d (%s)", v.P95Hour, len(v.Days), len(v.Spark), v.SparkKind)
	}

	if len(v.Series[Range24h]) < 30 {
		t.Fatalf("24h chart has %d points", len(v.Series[Range24h]))
	}

	if md := v.Models[0]; !md.HasDrift || md.Drift.Score != 90 {
		t.Fatalf("drift not attached to the model: %+v", md.Drift)
	}

	if got := f.eng.Snapshot().Drift; len(got) != 1 || got[0].Delta != -3 {
		t.Fatalf("drift leaders = %+v", got)
	}

	// Latency judged against the baseline: 320 ms normal, 900 ms is degraded.
	f.probe("acme", "small", probe.OK, 900*time.Millisecond)
	f.probe("acme", "small", probe.OK, 900*time.Millisecond)

	if got := f.eng.Build(f.now).Service("acme").Models[0].Status; got != status.Degraded {
		t.Fatalf("p95 at nearly 3x the 7-day baseline = %s, want degraded", got.Label())
	}
}

// feed ingests ok passing and bad failing calls for one model in the current
// minute, spread over it so each has its own timestamp.
func (f *fixture) feed(slug, target string, ok, bad int, class probe.ErrClass) {
	m := f.monitor(slug, catalog.ModeInference, target)

	for i := range ok + bad {
		r := probe.Result{MonitorID: m.ID, At: f.now.Add(time.Duration(i) * time.Second), Region: "bom", Class: probe.OK,
			HTTP: 200, TTFT: 200 * time.Millisecond, Total: 250 * time.Millisecond}
		if i >= ok {
			r.Class, r.HTTP, r.TTFT = class, 503, 0
		}

		f.eng.Ingest(r)
	}
}

// One service, one model, through every level and back: the status follows
// the five-minute window, a major outage needs three bad windows running,
// and the incident opens once, follows the severity and closes once.
func TestStatusWalksThroughEveryLevelAndBack(t *testing.T) {
	f := newFixture(t)

	var walk []status.Status

	run := func(minutes, ok, bad int) status.Status {
		var got status.Status

		for range minutes {
			f.feed("quiet", "q1", ok, bad, probe.ServerError)
			got = f.minute().Service("quiet").Status

			if len(walk) == 0 || walk[len(walk)-1] != got {
				walk = append(walk, got)
			}
		}

		return got
	}

	if got := run(5, 20, 0); got != status.Operational {
		t.Fatalf("healthy: %s", got.Label())
	}

	// 19 of 20 a minute: 95% over the window.
	if got := run(5, 19, 1); got != status.Degraded {
		t.Fatalf("95%% success: %s, want degraded", got.Label())
	}

	// 14 of 20: 70%.
	if got := run(5, 14, 6); got != status.Partial {
		t.Fatalf("70%% success: %s, want partial outage", got.Label())
	}

	// Nothing gets through. The window drops under 50% and stays there.
	if got := run(8, 0, 20); got != status.Major {
		t.Fatalf("0%% success for eight minutes: %s, want major outage", got.Label())
	}

	open := f.eng.Snapshot().Service("quiet").Open
	if open == nil || open.Severity != status.Major {
		t.Fatalf("open incident = %+v, want one at major", open)
	}

	// One good minute is not a recovery: the window still holds the failures.
	if got := run(1, 20, 0); !got.Bad() {
		t.Fatalf("one good minute after an outage: %s", got.Label())
	}

	// Five clean minutes clear the window; the incident waits ten more.
	if got := run(5, 20, 0); got != status.Operational {
		t.Fatalf("after five clean minutes: %s", got.Label())
	}

	if v := f.eng.Snapshot().Service("quiet"); v.Open == nil {
		t.Fatal("the incident closed the moment the status turned operational; it must wait out a relapse")
	}

	run(int(incident.ResolveAfter/time.Minute)+1, 20, 0)

	want := []status.Status{status.Operational, status.Degraded, status.Partial, status.Major}
	for i, st := range want {
		if i >= len(walk) || walk[i] != st {
			t.Fatalf("on the way down the status went %v, want %v first", labels(walk), labels(want))
		}
	}

	if last := walk[len(walk)-1]; last != status.Operational {
		t.Fatalf("the walk ended at %s: %v", last.Label(), labels(walk))
	}

	var opened, resolved int

	ids := map[uint64]bool{}

	for _, ev := range f.events {
		if ev.Incident.Service != "quiet" {
			t.Fatalf("an incident for %s: only quiet was failing", ev.Incident.Service)
		}

		ids[ev.Incident.ID] = true

		switch ev.Kind {
		case incident.Opened:
			opened++
		case incident.Resolved:
			resolved++
		}
	}

	if opened != 1 || resolved != 1 || len(ids) != 1 {
		t.Fatalf("incidents: %d opened, %d resolved, %d distinct; want one of each", opened, resolved, len(ids))
	}

	v := f.eng.Snapshot().Service("quiet")
	if v.Open != nil || len(v.Recent) != 1 || v.Recent[0].Severity != status.Major || v.Recent[0].Open() {
		t.Fatalf("after recovery: open %v, recent %+v", v.Open, v.Recent)
	}
}

func labels(ss []status.Status) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = s.Label()
	}

	return out
}

// Probes that could not be judged (a refused request, a reply cut off at our
// token limit, our key rejected or throttled) are not failures of the
// provider: no status, no incident, no burst, nothing in the failed checks.
func TestProbesThatCouldNotBeJudgedAreNotAnOutage(t *testing.T) {
	for _, class := range []probe.ErrClass{probe.Inconclusive, probe.AuthError, probe.RateLimited} {
		t.Run(class.String(), func(t *testing.T) {
			f := newFixture(t)

			var s *Snapshot

			for range 10 {
				f.feed("quiet", "q1", 0, 5, class)
				s = f.minute()
			}

			v := s.Service("quiet")
			if v.Status != status.NoData || v.Open != nil || len(f.events) != 0 || len(v.Failures) != 0 || len(f.fired) != 0 {
				t.Fatalf("status %s, open %v, events %d, failures %d, bursts %v", v.Status.Label(), v.Open, len(f.events), len(v.Failures), f.fired)
			}

			if w := v.Models[0].Window; w.N != 0 || w.Ours == 0 || w.Success != 0 {
				t.Errorf("window = %+v, want nothing counted and the calls set aside as ours", w)
			}

			// Mixed with real answers they are simply left out of the rate.
			f.feed("quiet", "q1", 10, 5, class)

			if v = f.minute().Service("quiet"); v.Status != status.Operational || v.Models[0].Window.Success != 1 {
				t.Errorf("ten good calls beside five of ours: %s at %v", v.Status.Label(), v.Models[0].Window.Success)
			}
		})
	}
}

// A restart: the open incident and the last half hour of results come back
// from the store, and the engine carries on with the same incident.
func TestARestartCarriesOnWithTheOpenIncident(t *testing.T) {
	f := newFixture(t)

	var fed []probe.Result

	m := f.monitor("quiet", catalog.ModeInference, "q1")

	for range 6 {
		for i := range 10 {
			r := probe.Result{MonitorID: m.ID, At: f.now.Add(time.Duration(i) * time.Second), Region: "bom", Class: probe.ServerError, HTTP: 503, Total: time.Second}
			fed = append(fed, r)
			f.eng.Ingest(r)
		}

		f.minute()
	}

	before := f.eng.Snapshot().Service("quiet")
	if before.Open == nil || before.Status != status.Major {
		t.Fatalf("before the restart: %s, open %v", before.Status.Label(), before.Open)
	}

	// A new process. What MySQL would hand back: the incident and the rows.
	g := newFixture(t)
	g.now = f.now
	g.eng.LoadIncidents([]incident.Incident{*before.Open})

	for _, r := range fed {
		g.eng.Ingest(r)
	}

	if seen := g.eng.Seen(); len(seen) != 1 || seen[0] != m.ID {
		t.Fatalf("Seen = %v, want only the monitor with recent results", seen)
	}

	after := g.eng.Build(g.now).Service("quiet")
	if after.Open == nil || after.Open.ID != before.Open.ID || !after.Open.StartedAt.Equal(before.Open.StartedAt) {
		t.Fatalf("after the restart: open %+v, want incident %d", after.Open, before.Open.ID)
	}

	// Still down: no second incident is opened.
	for range 3 {
		g.feed("quiet", "q1", 0, 10, probe.ServerError)
		g.minute()
	}

	for _, ev := range g.events {
		if ev.Kind == incident.Opened {
			t.Fatalf("the restart opened a second incident: %+v", ev.Incident)
		}
	}

	// Recovery closes the incident that was open before the restart.
	for range 5 + int(incident.ResolveAfter/time.Minute) + 2 {
		g.feed("quiet", "q1", 10, 0, probe.OK)
		g.minute()
	}

	if len(g.events) == 0 {
		t.Fatal("no event after recovery")
	}

	last := g.events[len(g.events)-1]
	if last.Kind != incident.Resolved || last.Incident.ID != before.Open.ID {
		t.Fatalf("last event %s for incident %d, want %d resolved", last.Kind, last.Incident.ID, before.Open.ID)
	}

	if v := g.eng.Snapshot().Service("quiet"); v.Open != nil || len(v.Recent) != 1 || v.Recent[0].ID != before.Open.ID {
		t.Errorf("after recovery: open %v, recent %d", v.Open, len(v.Recent))
	}
}

func TestSnapshotLookupsAndTotals(t *testing.T) {
	f := newFixture(t)

	f.feed("quiet", "q1", 10, 0, probe.OK)
	f.feed("acme", "small", 4, 6, probe.ServerError)

	s := f.minute()
	m := f.monitor("quiet", catalog.ModeInference, "q1")

	if got := s.ModelByMonitor(m.ID); got == nil || got.Monitor != m || got.Status != status.Operational {
		t.Errorf("ModelByMonitor = %+v", got)
	}

	if s.ModelByMonitor(1) != nil || s.Service("nobody") != nil || s.Incident(1) != nil {
		t.Error("lookups of things that do not exist must return nil")
	}

	if s.Catalog() != f.b.Catalog {
		t.Error("the snapshot does not carry the catalog it was built from")
	}

	v := s.Service("quiet")
	if got := v.Model(v.Models[0].Slug); got != v.Models[0] || v.Model("nope") != nil {
		t.Errorf("Service.Model = %+v", got)
	}

	// acme is at 40%: a partial outage until three windows confirm more.
	if s.Totals.Bad() != 1 || s.Totals.Partial != 1 || s.Totals.Worst == nil || s.Totals.Worst.Def.Slug != "acme" {
		t.Errorf("totals = %+v", s.Totals)
	}

	if got := s.Totals.Monitored + s.Totals.NoData; got != len(f.b.Catalog.Services) {
		t.Errorf("monitored + no data = %d, want every service once (%d)", got, len(f.b.Catalog.Services))
	}

	if f.eng.Crowd() == nil || f.eng.History() == nil {
		t.Error("the engine must hand out its crowd counter and history")
	}
}

// A reload changes the catalog and the intervals; the slow part of the view
// has to be rebuilt at once, not at the next minute.
func TestInvalidateRebuildsTheSlowViewInTheSameMinute(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("quiet", catalog.ModeInference, "q1")

	if f.eng.Build(f.now).Service("quiet").HasUptime {
		t.Fatal("uptime before any history")
	}

	f.eng.History().AddMinute(m.ID, Bucket{At: f.now.Add(-time.Minute), N: 400, OK: 300})

	if f.eng.Build(f.now.Add(time.Second)).Service("quiet").HasUptime {
		t.Fatal("the slow view was rebuilt inside the minute without being asked")
	}

	f.eng.Invalidate()

	v := f.eng.Build(f.now.Add(2 * time.Second)).Service("quiet")
	if !v.HasUptime || v.Uptime24h != 0.75 || v.Errors24h != 0.25 {
		t.Errorf("after Invalidate: hasUptime %v uptime %v errors %v", v.HasUptime, v.Uptime24h, v.Errors24h)
	}
}

// A result that arrives late or out of order (another region's batch, a slow
// probe) is kept in its place in time and does not push newer ones out.
func TestALateResultDoesNotDisturbTheWindow(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("quiet", catalog.ModeInference, "q1")

	f.feed("quiet", "q1", 10, 0, probe.OK)

	// Forty minutes old: outside the ring, and it must not count.
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now.Add(-40 * time.Minute), Region: "fra", Class: probe.ServerError, HTTP: 500})
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now.Add(-41 * time.Minute), Region: "fra", Class: probe.ServerError, HTTP: 500})

	v := f.minute().Service("quiet")
	if w := v.Models[0].Window; v.Status != status.Operational || w.N != 10 || w.OK != 10 {
		t.Fatalf("status %s, window %+v: results from forty minutes ago leaked in", v.Status.Label(), w)
	}

	if !v.LastCheck.After(f.now.Add(-2 * time.Minute)) {
		t.Errorf("last check = %s: an old result moved it back", v.LastCheck)
	}

	// The ring does not grow without bound either.
	for i := range 200 {
		f.now = f.now.Add(time.Minute)
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, HTTP: 200})

		if i%10 == 0 {
			f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now.Add(-45 * time.Minute), Class: probe.Timeout, Total: time.Second})
		}
	}

	f.eng.mu.Lock()
	ring, conn := len(f.eng.rings[m.ID]), len(f.eng.conn)
	f.eng.mu.Unlock()

	if ring > 60 || conn > 60 {
		t.Errorf("after 200 minutes the ring holds %d results and %d reachability events, want about 30 minutes' worth", ring, conn)
	}
}
