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

// The shapes below are the rows a live deployment stored over one day with an
// OpenRouter key that had no credit (43,001 rows):
//
//	inference through the gateway  class 7 http 402, 40-150 ms, no first token   17,584 rows
//	the same monitors              class 1 http 0, 30,001 ms (timeout)             202 rows
//	the same monitors              class 6 http 0, 1-2 ms (no connection)           77 rows
//	the gateway's model list       class 0 http 200                              1,123 of 1,143
//	the gateway's website          class 0 http 200; class 1 http 0 30,001 ms      521 of 574
//	a provider's status page       class 0 http 200 (the page was read)
//
// Class 7 is how a 402 was stored before it was read as a refused key.
const deadKeyCost = `
cost: { profile: lean, daily_budget_usd: 1 }
profiles: { lean: { liveness: 60s, inference: 5m, flagship: 15m, drift: weekly, official: 2m, http: 2m } }
adaptive: { enabled: true, burst_every: 60s, calm_after: 30m, triggers: [liveness_fail, inference_fail, official_incident, crowd_spike] }
prices: { default: { in: 1, out: 4 } }
flags: { drift: true, crowd: true, social_posting: false }
`

// alpha is the OpenAI shape: API monitors of its own with no key, a status
// page, and models that are reached through the gateway.
const deadKeyCatalog = `
- slug: alpha
  name: Alpha
  category: llm-api
  official: { format: statuspage, url: "https://status.alpha.test/api/v2/summary.json" }
  monitors:
    - { kind: llm.openai, base_url: "https://api.alpha.test/v1", key_env: ALPHA_KEY, models: [{ id: a1, tier: flagship, name: A1 }] }
- slug: bravo
  name: Bravo
  category: llm-api
  official: { format: statuspage, url: "https://status.bravo.test/api/v2/summary.json" }
- slug: router
  name: Router
  category: gateway
  http:
    - { name: Website, url: "https://router.test/" }
  monitors:
    - kind: llm.openai
      base_url: https://router.test/api/v1
      key_env: ROUTER_KEY
      models:
        - { id: alpha/a-small, tier: cheap, name: A Small, provider: alpha }
        - { id: alpha/a-big, tier: flagship, name: A Big, provider: alpha }
        - { id: bravo/b-small, tier: cheap, name: B Small, provider: bravo }
`

type deadKey struct {
	t      *testing.T
	b      *config.Bundle
	eng    *Engine
	events []incident.Event
	fired  map[string]int
	// every, when set, is what the scheduler would answer.
	every func(*catalog.Monitor) time.Duration
}

func newDeadKey(t *testing.T) *deadKey {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(deadKeyCost)}, "catalog/c.yaml": {Data: []byte(deadKeyCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	f := &deadKey{t: t, b: b, fired: map[string]int{}}
	f.eng = New(Options{
		Config: config.Static(b), Region: "bom",
		Getenv:     func(k string) string { return map[string]string{"ROUTER_KEY": "sk-or-v1-secret"}[k] },
		OnTrigger:  func(svc uint32, name string, _ time.Time) { f.fired[b.Catalog.ServiceByID(svc).Slug+"/"+name]++ },
		OnIncident: func(ev incident.Event) { f.events = append(f.events, ev) },
		Every: func(m *catalog.Monitor) time.Duration {
			if f.every != nil {
				return f.every(m)
			}

			return b.Interval(m)
		},
	})

	return f
}

func (f *deadKey) monitor(slug, mode, target string) *catalog.Monitor {
	for _, m := range f.b.Catalog.Service(slug).Monitors {
		if m.Mode == mode && (target == "" || m.Target == target) {
			return m
		}
	}

	f.t.Fatalf("no monitor %s/%s/%s", slug, mode, target)

	return nil
}

// take ingests one result and rolls it up the way the batch writer does: a
// result that is ours, or that the engine excuses, is in no bucket.
func (f *deadKey) take(m *catalog.Monitor, at time.Time, class probe.ErrClass, code uint16, total time.Duration, official string) {
	r := probe.Result{MonitorID: m.ID, At: at, Region: "bom", Class: class, HTTP: code, Total: total}
	if official != "" {
		r.Official = &probe.OfficialState{State: official, Description: official}
	}

	f.eng.Ingest(r)

	if r.Class.Ours() || f.eng.Excused(r) {
		return
	}

	b := Bucket{At: at.Truncate(time.Minute), N: 1, T95: uint32(total.Milliseconds())}
	if class == probe.OK && (official == "" || official == probe.OfficialOperational) {
		b.OK = 1
	}

	f.eng.History().AddMinute(m.ID, b)
}

const (
	storedInconclusive = probe.Inconclusive // class 7: how the 402 rows were stored
	timeout30s         = 30001 * time.Millisecond
)

// day feeds 24 hours ending at end and returns the snapshot at end.
func (f *deadKey) day(end time.Time) *Snapshot {
	live := f.monitor("router", catalog.ModeLiveness, "")
	site := f.monitor("router", catalog.ModeHTTP, "")
	page := f.monitor("alpha", catalog.ModeOfficial, "")

	var models []*catalog.Monitor

	for _, m := range f.b.Catalog.Service("router").Monitors {
		if m.Mode == catalog.ModeInference {
			models = append(models, m)
		}
	}

	start := end.Add(-24 * time.Hour)

	for i := range 24 * 60 {
		t := start.Add(time.Duration(i) * time.Minute)

		f.take(live, t.Add(2*time.Second), probe.OK, 200, 300*time.Millisecond, "")

		if i%2 == 0 {
			// The website check timed out about every 25 minutes.
			if i%50 == 14 {
				f.take(site, t.Add(5*time.Second), probe.Timeout, 0, timeout30s, "")
			} else {
				f.take(site, t.Add(5*time.Second), probe.OK, 200, 400*time.Millisecond, "")
			}

			state := probe.OfficialOperational
			if i >= 20*60 {
				state = probe.OfficialDegraded
			}

			f.take(page, t.Add(7*time.Second), probe.OK, 200, 200*time.Millisecond, state)
		}

		// The burst called every model once a minute; each answer was 402,
		// with a timeout or a failed connection now and then.
		for k, m := range models {
			at := t.Add(time.Duration(10+k) * time.Second)

			switch {
			case i%110 == 13:
				f.take(m, at, probe.Timeout, 0, timeout30s, "")
			case i%400 == 77:
				f.take(m, at, probe.Network, 0, 2*time.Millisecond, "")
			default:
				f.take(m, at, storedInconclusive, 402, 50*time.Millisecond, "")
			}
		}

		f.eng.Step(t.Add(time.Minute))
	}

	return f.eng.Build(end)
}

func TestADeadKeyShowsNoFiguresAndBlamesNobody(t *testing.T) {
	f := newDeadKey(t)
	end := time.Date(2026, 10, 5, 19, 14, 0, 0, time.UTC)

	// What the rollups table already held: before the key ran dry the
	// models answered; after it, the only results that were counted were
	// the timeouts, so each day and hour reads as 0 of N.
	for _, m := range f.b.Catalog.Service("router").Monitors {
		if m.Mode != catalog.ModeInference {
			continue
		}

		h := f.eng.History()
		h.Load(m.ID, Grain1d, Bucket{At: end.Add(-48 * time.Hour).Truncate(24 * time.Hour), N: 8, OK: 8, P50: 400, P95: 900})
		h.Load(m.ID, Grain1d, Bucket{At: end.Truncate(24 * time.Hour), N: 11, OK: 0})

		for i := 1; i <= 11; i++ {
			at := end.Add(-time.Duration(i) * 100 * time.Minute).Add(30 * time.Second)
			h.Load(m.ID, Grain1m, Bucket{At: at, N: 1, OK: 0, T95: 30001})
			h.Load(m.ID, Grain1h, Bucket{At: at.Truncate(time.Hour), N: 1, OK: 0, T95: 30001})
		}
	}

	snap := f.day(end)

	// The gateway: its model list answers, so it is operational on that,
	// and it says that is all it is measured on.
	router := snap.Service("router")
	if router.Status != status.Operational || router.Source != SourceMeasured || !router.EndpointOnly {
		t.Errorf("router: status %s from %s, endpoint only %v; want operational, measured, endpoint checks only",
			router.Status.Label(), router.Source, router.EndpointOnly)
	}

	// Its figures are those of the endpoint check, which never failed:
	// never the "0 of N" of calls that could not have succeeded, and never
	// the website check, which timed out about one time in fifty.
	if !router.HasUptime || router.Uptime24h != 1 {
		t.Errorf("router: uptime 24h %v (has %v), want 1: the model list answered every time", router.Uptime24h, router.HasUptime)
	}

	if router.P95Hour != 0 || router.P95Now != 0 || router.SparkKind == "ttft" {
		t.Errorf("router: p95 %s / %s, sparkline of %s: want no inference figure at all", router.P95Hour, router.P95Now, router.SparkKind)
	}

	// The failed checks that are listed are the website's, not the models'.
	for _, x := range router.Failures {
		if x.Check != "router.test/" {
			t.Errorf("router lists a failed check of %q at %s: a call on a refused key is not the provider failing", x.Check, x.At)
		}
	}

	if len(router.Failures) == 0 {
		t.Error("the website timeouts are real and must stay listed")
	}

	for _, m := range router.Models {
		if m.Present() || m.HasUptime || m.Has90d || m.SparkPoints != 0 || m.P95Hour != 0 || m.Status != status.NoData {
			t.Errorf("model %s: status %s, uptime %v/%v, %d spark points, p95 %s: a model on a refused key has nothing to show",
				m.Name, m.Status.Label(), m.HasUptime, m.Has90d, m.SparkPoints, m.P95Hour)
		}

		if m.Window.Ours == 0 || m.Window.N != 0 {
			t.Errorf("model %s: window %+v, want only results that are ours", m.Name, m.Window)
		}
	}

	if got := len(snap.Public().Service("router").Models); got != 0 {
		t.Errorf("the public page lists %d models of the router, want none", got)
	}

	// The provider behind it has no measurement at all: only its page.
	alpha := snap.Service("alpha")
	if alpha.Status != status.Degraded || alpha.Source != SourceOfficial || alpha.Measured != status.NoData || alpha.MeasuredVia != "" {
		t.Errorf("alpha: %s from %s, measured %s via %q; want degraded from its official page and nothing measured",
			alpha.Status.Label(), alpha.Source, alpha.Measured.Label(), alpha.MeasuredVia)
	}

	if alpha.HasUptime || alpha.Has90d || alpha.SparkPoints != 0 || alpha.P95Hour != 0 || len(alpha.Series[Range24h]) != 0 || len(alpha.Failures) != 0 {
		t.Errorf("alpha: uptime %v (%v), 90d %v, %d spark points, p95 %s, %d failures: a service known only through its page has no figure",
			alpha.Uptime24h, alpha.HasUptime, alpha.Has90d, alpha.SparkPoints, alpha.P95Hour, len(alpha.Failures))
	}

	for _, d := range alpha.Days {
		if d.Status != status.NoData {
			t.Fatalf("alpha: the uptime strip has a bar for %s", d.Date.Format("2 Jan"))
		}
	}

	// Bravo's page says operational and nothing is measured: nothing wrong.
	if bravo := snap.Service("bravo"); bravo.HasUptime || bravo.Status.Bad() {
		t.Errorf("bravo: %s, uptime %v", bravo.Status.Label(), bravo.HasUptime)
	}

	// Nobody was blamed: no incident from a measurement, no burst.
	for _, ev := range f.events {
		if ev.Incident.Service != "alpha" {
			t.Errorf("incident on %s: %s", ev.Incident.Service, ev.Incident.Summary)
		}
	}

	for k, n := range f.fired {
		if k != "alpha/official_incident" {
			t.Errorf("burst trigger %s fired %d times", k, n)
		}
	}
}

// Stored rows keep their class: a 402 written as inconclusive is read as a
// refused key when it is loaded, from the HTTP status next to it.
func TestAStored402IsReadAsARefusedKey(t *testing.T) {
	f := newDeadKey(t)
	m := f.monitor("router", catalog.ModeInference, "alpha/a-small")
	now := time.Date(2026, 10, 5, 19, 0, 0, 0, time.UTC)

	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now, Region: "bom", Class: probe.Inconclusive, HTTP: 402, Total: 50 * time.Millisecond})
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now.Add(time.Second), Region: "bom", Class: probe.BadResponse, HTTP: 402})
	// A reply the model cut short is inconclusive and stays so.
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now.Add(2 * time.Second), Region: "bom", Class: probe.Inconclusive, HTTP: 200})

	ring := f.eng.rings[m.ID]
	if len(ring) != 3 || ring[0].Class != probe.AuthError || ring[1].Class != probe.AuthError || ring[2].Class != probe.Inconclusive {
		t.Fatalf("classes read back: %v %v %v, want auth_error auth_error inconclusive", ring[0].Class, ring[1].Class, ring[2].Class)
	}
}

// One rate-limited call is not a dead key: the figures stay until the
// answers have been about us RefusedAfter times in a row.
func TestOneRefusalDoesNotHideAMonitor(t *testing.T) {
	f := newDeadKey(t)
	m := f.monitor("router", catalog.ModeInference, "alpha/a-small")
	now := time.Date(2026, 10, 5, 19, 0, 0, 0, time.UTC)

	for i := range 120 {
		at := now.Add(-time.Duration(120-i) * time.Minute)
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: at, Region: "bom", Class: probe.OK, HTTP: 200, TTFT: 300 * time.Millisecond, Total: 400 * time.Millisecond})
		f.eng.History().AddMinute(m.ID, Bucket{At: at, N: 1, OK: 1, P50: 300, P95: 300})
	}

	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now, Region: "bom", Class: probe.RateLimited, HTTP: 429})

	timeout := probe.Result{MonitorID: m.ID, At: now.Add(10 * time.Second), Region: "bom", Class: probe.Timeout, Total: timeout30s}
	if f.eng.Excused(timeout) {
		t.Error("a timeout after one 429 is excused: one refusal is not a dead key")
	}

	if v := f.eng.Build(now.Add(time.Minute)).Service("router"); !v.HasUptime || v.Uptime24h != 1 || v.EndpointOnly {
		t.Errorf("after one 429: uptime %v (has %v), endpoint only %v; want the figures kept", v.Uptime24h, v.HasUptime, v.EndpointOnly)
	}

	for i := 1; i < RefusedAfter; i++ {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now.Add(time.Duration(i) * time.Minute), Region: "bom", Class: probe.AuthError, HTTP: 402})
	}

	late := now.Add(RefusedAfter * time.Minute)
	timeout.At = late

	if !f.eng.Excused(timeout) {
		t.Errorf("a timeout after %d refusals in a row is counted against the provider", RefusedAfter)
	}

	f.eng.Invalidate()

	if v := f.eng.Build(late).Service("router"); v.HasUptime {
		t.Errorf("after %d refusals the router still shows uptime %v from a model it cannot call", RefusedAfter, v.Uptime24h)
	}

	// The first answer that is about the provider ends it.
	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: late.Add(time.Minute), Region: "bom", Class: probe.OK, HTTP: 200, TTFT: 300 * time.Millisecond})

	timeout.At = late.Add(2 * time.Minute)
	if f.eng.Excused(timeout) {
		t.Error("a timeout after the key works again must count")
	}

	f.eng.Invalidate()

	if v := f.eng.Build(late.Add(2 * time.Minute)).Service("router"); !v.HasUptime || v.EndpointOnly {
		t.Errorf("after an OK the figures are back: has uptime %v, endpoint only %v", v.HasUptime, v.EndpointOnly)
	}
}

// A failed fetch of a service's website starts no burst: a burst speeds up
// the paid model calls, not the website check, and on the live server one
// website timeout every 25 minutes kept twenty models at one call a minute.
func TestAWebsiteCheckFailingStartsNoBurst(t *testing.T) {
	f := newDeadKey(t)
	now := time.Date(2026, 10, 5, 19, 0, 0, 0, time.UTC)

	site := f.monitor("router", catalog.ModeHTTP, "")
	f.eng.Ingest(probe.Result{MonitorID: site.ID, At: now, Region: "bom", Class: probe.Timeout, Total: timeout30s})

	if len(f.fired) != 0 {
		t.Errorf("a website timeout fired %v", f.fired)
	}

	// The API's own liveness check still does.
	live := f.monitor("router", catalog.ModeLiveness, "")
	f.eng.Ingest(probe.Result{MonitorID: live.ID, At: now, Region: "bom", Class: probe.ServerError, HTTP: 503})

	if f.fired["router/liveness_fail"] != 1 {
		t.Errorf("a failed model list fired %v, want one liveness_fail", f.fired)
	}
}

// DECISIONS: "a monitor probed less often than the window is long keeps its
// last result for one interval + 2 minutes". The interval that counts is the
// one the scheduler is using: the cost guard doubles it at 80% of the budget
// and the refusal back-off stretches it to an hour.
func TestAResultIsKeptForTheIntervalInEffect(t *testing.T) {
	f := newDeadKey(t)
	big := f.monitor("router", catalog.ModeInference, "alpha/a-big") // flagship: every 15 minutes
	now := time.Date(2026, 10, 5, 19, 0, 0, 0, time.UTC)

	f.eng.Ingest(probe.Result{MonitorID: big.ID, At: now, Region: "bom", Class: probe.OK, HTTP: 200, TTFT: 300 * time.Millisecond, Total: 400 * time.Millisecond})

	model := func(at time.Time) *Model {
		return f.eng.Build(at).ModelByMonitor(big.ID)
	}

	if got := model(now.Add(16 * time.Minute)).Status; got != status.Operational {
		t.Fatalf("16 minutes after a 15-minute monitor's result: %s, want operational", got.Label())
	}

	if got := model(now.Add(18 * time.Minute)).Status; got != status.NoData {
		t.Fatalf("18 minutes after: %s, want no data (one interval + 2 minutes has passed)", got.Label())
	}

	// The cost guard has doubled the interval: the next call is 30 minutes
	// after the last one, and the result must hold until then.
	f.every = func(m *catalog.Monitor) time.Duration { return 2 * f.b.Interval(m) }

	for _, after := range []time.Duration{18 * time.Minute, 25 * time.Minute, 31 * time.Minute} {
		if got := model(now.Add(after)).Status; got != status.Operational {
			t.Errorf("throttled to 30 minutes, %s after the last result: %s, want operational", after, got.Label())
		}
	}

	if got := model(now.Add(33 * time.Minute)).Status; got != status.NoData {
		t.Errorf("33 minutes after: %s, want no data", got.Label())
	}

	// Backed off to an hour: the refusal is still the latest thing known
	// about the monitor 50 minutes later.
	f.every = func(*catalog.Monitor) time.Duration { return time.Hour }

	for i := range RefusedAfter {
		f.eng.Ingest(probe.Result{MonitorID: big.ID, At: now.Add(time.Duration(40+i) * time.Minute), Region: "bom", Class: probe.AuthError, HTTP: 402})
	}

	if w := model(now.Add(95 * time.Minute)).Window; w.Ours == 0 {
		t.Errorf("50 minutes after the last refusal of a monitor on a one-hour back-off the window is %+v, want the refusal still in it", w)
	}
}

// A model that cannot be called has no page, so nothing may link to one: the
// drift leaderboard listed a refused model and the link answered 404.
func TestARefusedModelIsNotOnTheDriftLeaderboard(t *testing.T) {
	f := newDeadKey(t)
	now := time.Date(2026, 10, 5, 19, 0, 0, 0, time.UTC)

	// A directly called model, as the leaderboard only ranks those.
	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(deadKeyCost)},
		"catalog/c.yaml": {Data: []byte(`
- slug: solo
  name: Solo
  category: llm-api
  monitors:
    - { kind: llm.openai, base_url: "https://api.solo.test/v1", key_env: ROUTER_KEY, models: [{ id: s1, tier: cheap, name: S1 }] }
`)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	f.b = b
	f.eng = New(Options{Config: config.Static(b), Region: "bom", Getenv: func(string) string { return "k" }})

	m := f.monitor("solo", catalog.ModeInference, "s1")
	f.eng.SetDrift(map[uint32]DriftScore{m.ID: {Score: 80, Avg14: 90, Delta: -10}})

	for i := range 60 {
		at := now.Add(-time.Duration(60-i) * time.Minute)
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: at, Region: "bom", Class: probe.OK, HTTP: 200, TTFT: 300 * time.Millisecond})
		f.eng.History().AddMinute(m.ID, Bucket{At: at, N: 1, OK: 1, P50: 300, P95: 300})
	}

	if snap := f.eng.Build(now); len(snap.Drift) != 1 || !snap.Drift[0].Model.Present() {
		t.Fatalf("a measured model with a score: leaderboard %+v", snap.Drift)
	}

	for i := range RefusedAfter {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now.Add(time.Duration(i) * time.Minute), Region: "bom", Class: probe.AuthError, HTTP: 402})
	}

	f.eng.Invalidate()

	snap := f.eng.Build(now.Add(10 * time.Minute))
	if md := snap.ModelByMonitor(m.ID); md.Present() {
		t.Fatalf("the refused model is still shown: %+v", md.Window)
	}

	if len(snap.Drift) != 0 {
		t.Errorf("the drift leaderboard lists %s, a model with no page", snap.Drift[0].Model.Name)
	}
}
