package sched

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

const costYAML = `
cost: { profile: lean, daily_budget_usd: 1.00 }
profiles:
  lean: { liveness: 60s, inference: 5m, flagship: 15m, drift: weekly, official: 2m, http: 2m }
  full: { liveness: 30s, inference: 60s, flagship: 3m, drift: daily, official: 1m, http: 1m }
adaptive: { enabled: true, burst_every: 60s, calm_after: 30m, triggers: [liveness_fail, inference_fail, official_incident, crowd_spike] }
prices: { default: { in: 1.0, out: 4.0 } }
flags: { drift: true, crowd: true, social_posting: false }
`

const catalogYAML = `
- slug: acme
  name: Acme
  category: llm-api
  official: { format: statuspage, url: "https://status.acme.test/api/v2/summary.json" }
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.test/v1
      key_env: ACME_KEY
      models:
        - { id: small, tier: cheap }
        - { id: big, tier: flagship }
- slug: nokey
  name: NoKey
  category: llm-api
  monitors:
    - kind: llm.openai
      base_url: https://api.nokey.test/v1
      key_env: NOKEY_KEY
      models: [{ id: m1, tier: cheap }]
`

var kinds = map[string]bool{"llm.openai": true, "official": true, "http": true}

func bundle(t *testing.T, cost string) *config.Bundle {
	t.Helper()

	l := &config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(cost)},
		"catalog/test.yaml": {Data: []byte(catalogYAML)},
	}, Kinds: kinds}

	b, err := l.Load()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func monitor(b *config.Bundle, slug, mode, target string) *catalog.Monitor {
	for _, m := range b.Catalog.Service(slug).Monitors {
		if m.Mode == mode && (target == "" || m.Target == target) {
			return m
		}
	}

	return nil
}

func TestOffsets(t *testing.T) {
	tests := []struct {
		name   string
		id     uint32
		every  time.Duration
		minute int64
		never  bool
		want   []time.Duration
	}{
		{"every minute, always due, in its slot", 125, time.Minute, 7, false, []time.Duration{5 * time.Second}},
		{"5 minutes, due in its phase", 125, 5 * time.Minute, 10, false, []time.Duration{5 * time.Second}}, // 125%5 == 0 == 10%5
		{"5 minutes, not due off phase", 125, 5 * time.Minute, 11, false, nil},
		{"never run is due at once", 125, 5 * time.Minute, 11, true, []time.Duration{5 * time.Second}},
		{"30 seconds runs twice", 125, 30 * time.Second, 3, false, []time.Duration{5 * time.Second, 35 * time.Second}},
		{"30 seconds, slot in the second half", 47, 30 * time.Second, 3, false, []time.Duration{17 * time.Second, 47 * time.Second}},
		{"zero interval never runs", 1, 0, 1, true, nil},
		{"90 seconds rounds up to every 2 minutes", 4, 90 * time.Second, 6, false, []time.Duration{4 * time.Second}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Offsets(tc.id, tc.every, tc.minute, tc.never)
			if len(got) != len(tc.want) {
				t.Fatalf("Offsets = %v, want %v", got, tc.want)
			}

			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("Offsets = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestOffsetsSpreadAcrossTheMinute(t *testing.T) {
	seen := map[time.Duration]int{}

	for id := uint32(0); id < 600; id++ {
		seen[Slot(id)]++
	}

	if len(seen) != 60 {
		t.Fatalf("slots used = %d, want 60", len(seen))
	}

	for slot, n := range seen {
		if n != 10 {
			t.Fatalf("slot %v has %d monitors, want 10", slot, n)
		}
	}
}

func TestIntervalAdaptiveAndGuard(t *testing.T) {
	b := bundle(t, costYAML)
	cheap := monitor(b, "acme", catalog.ModeInference, "small")
	flagship := monitor(b, "acme", catalog.ModeInference, "big")
	live := monitor(b, "acme", catalog.ModeLiveness, "")
	official := monitor(b, "acme", catalog.ModeOfficial, "")

	tests := []struct {
		name  string
		m     *catalog.Monitor
		state GuardState
		burst bool
		want  time.Duration
		ok    bool
	}{
		{"cheap at the lean profile", cheap, GuardNormal, false, 5 * time.Minute, true},
		{"flagship at the lean profile", flagship, GuardNormal, false, 15 * time.Minute, true},
		{"a burst runs inference every minute", cheap, GuardNormal, true, time.Minute, true},
		{"a burst covers the flagship too", flagship, GuardNormal, true, time.Minute, true},
		{"at 80% inference intervals double", cheap, GuardThrottled, false, 10 * time.Minute, true},
		{"at 80% a burst is doubled too", cheap, GuardThrottled, true, 2 * time.Minute, true},
		{"at 100% inference stops", cheap, GuardLivenessOnly, true, 0, false},
		{"at 100% liveness keeps running", live, GuardLivenessOnly, false, time.Minute, true},
		{"at 100% the official page keeps being read", official, GuardLivenessOnly, false, 2 * time.Minute, true},
		{"a burst does not speed up liveness", live, GuardNormal, true, time.Minute, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Interval(tc.m, b, tc.state, tc.burst)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Interval = %v %v, want %v %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestStateFor(t *testing.T) {
	tests := []struct {
		spent, budget float64
		want          GuardState
	}{
		{0, 1, GuardNormal}, {0.79, 1, GuardNormal}, {0.80, 1, GuardThrottled}, {0.99, 1, GuardThrottled},
		{1.00, 1, GuardLivenessOnly}, {5, 1, GuardLivenessOnly}, {100, 0, GuardLivenessOnly}, {0, 0, GuardLivenessOnly},
	}

	for _, tc := range tests {
		if got := StateFor(tc.spent, tc.budget); got != tc.want {
			t.Errorf("StateFor(%v, %v) = %s, want %s", tc.spent, tc.budget, got, tc.want)
		}
	}
}

func TestGuardCountsSpendAndResetsAtMidnightUTC(t *testing.T) {
	b := bundle(t, costYAML)
	m := monitor(b, "acme", catalog.ModeInference, "small")
	g := NewGuard()

	day := time.Date(2026, 10, 4, 23, 50, 0, 0, time.UTC)

	// 12 tokens in at $1/M and 5 out at $4/M = $0.000032 a call.
	if got := Estimate(b.Cost.PriceFor("small"), 12, 5); got != 0.000032 {
		t.Fatalf("Estimate = %v", got)
	}

	// A liveness call costs nothing but is still counted.
	g.Record(monitor(b, "acme", catalog.ModeLiveness, ""), probe.Result{At: day}, b.Cost)

	for range 25_000 { // $0.80
		g.Record(m, probe.Result{At: day, TokensIn: 12, TokensOut: 5}, b.Cost)
	}

	if got := g.State(b.Cost, day); got != GuardThrottled {
		t.Fatalf("at 80%%: state = %s", got)
	}

	for range 6_250 { // $1.00
		g.Record(m, probe.Result{At: day, TokensIn: 12, TokensOut: 5}, b.Cost)
	}

	if got := g.State(b.Cost, day); got != GuardLivenessOnly {
		t.Fatalf("at 100%%: state = %s", got)
	}

	total, rows := g.Today(day)
	if len(rows) != 1 || rows[0].Calls != 31_251 || total < 0.999 || total > 1.001 {
		t.Fatalf("today = %v %+v", total, rows)
	}

	if len(g.Drain()) != 1 || len(g.Drain()) != 0 {
		t.Fatal("drain should return the changed row once")
	}

	// Ten minutes later it is tomorrow in UTC: the budget is fresh.
	if got := g.State(b.Cost, day.Add(11*time.Minute)); got != GuardNormal {
		t.Fatalf("after midnight UTC: state = %s", got)
	}

	// Spend survives a restart through Load.
	g2 := NewGuard()
	g2.Load([]Spend{{Day: "2026-10-04", Service: m.ServiceID, Kind: m.Kind, Calls: 9, USD: 0.9}, {Day: "2026-10-03", USD: 50}}, day)

	if got := g2.State(b.Cost, day); got != GuardThrottled {
		t.Fatalf("after Load: state = %s", got)
	}
}

func TestAdaptiveSwitching(t *testing.T) {
	b := bundle(t, costYAML)
	cfg := b.Cost.Adaptive
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	a := NewAdaptive()

	if a.Active(1, t0, cfg) {
		t.Fatal("no trigger yet")
	}

	a.Trigger(1, config.TriggerInference, t0, cfg)

	steps := []struct {
		after time.Duration
		want  bool
	}{
		{0, true}, {29 * time.Minute, true}, {30 * time.Minute, false}, {31 * time.Minute, false},
	}

	for _, s := range steps {
		// A fresh tracker per step, because Active forgets an expired burst.
		a := NewAdaptive()
		a.Trigger(1, config.TriggerInference, t0, cfg)

		if got := a.Active(1, t0.Add(s.after), cfg); got != s.want {
			t.Errorf("after %v: active = %v, want %v", s.after, got, s.want)
		}
	}

	// A new trigger during the burst extends it.
	a.Trigger(1, config.TriggerCrowd, t0.Add(20*time.Minute), cfg)

	if !a.Active(1, t0.Add(45*time.Minute), cfg) {
		t.Fatal("the burst should run until 30 minutes after the last trigger")
	}

	if a.Active(1, t0.Add(50*time.Minute), cfg) {
		t.Fatal("the burst should have ended")
	}

	// Another service is untouched.
	if a.Active(2, t0, cfg) {
		t.Fatal("service 2 was never triggered")
	}

	// A trigger that is switched off does nothing.
	off := cfg
	off.Triggers = []string{config.TriggerOfficial}
	a.Trigger(3, config.TriggerInference, t0, off)

	if a.Active(3, t0, off) {
		t.Fatal("inference_fail is not in the trigger list")
	}

	// Adaptive disabled: never active.
	off.Enabled = false
	a.Trigger(4, config.TriggerOfficial, t0, off)

	if a.Active(4, t0, off) {
		t.Fatal("adaptive is disabled")
	}
}

type fakeProber struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeProber) Kind() string { return "llm.openai" }

func (f *fakeProber) Probe(_ context.Context, m *catalog.Monitor) probe.Result {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, m.Service+"/"+m.Mode+"/"+m.Target)

	return probe.Result{Class: probe.OK, TTFT: 100 * time.Millisecond, TokensIn: 12, TokensOut: 2}
}

func newSched(t *testing.T, b *config.Bundle, now *time.Time, env map[string]string, sink func(probe.Result)) (*Scheduler, *fakeProber) {
	t.Helper()

	fp := &fakeProber{}

	return New(Options{
		Config: config.Static(b), Probers: map[string]probe.Prober{"llm.openai": fp, "official": fp},
		Sink: sink, Workers: 4, Region: "bom",
		Getenv: func(k string) string { return env[k] },
		Now:    func() time.Time { return *now },
		Sleep:  func(context.Context, time.Duration) {},
		Jitter: func() time.Duration { return 0 },
	}), fp
}

func TestDispatchSkipsMonitorsWithoutAKey(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	var (
		mu  sync.Mutex
		got []probe.Result
	)

	s, fp := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, func(r probe.Result) {
		mu.Lock()
		defer mu.Unlock()

		got = append(got, r)
	})

	n := s.Dispatch(context.Background())
	s.Wait()

	// First dispatch: everything keyed has never run, so all of it is due:
	// acme official + liveness + 2 models. nokey has no key: nothing, no error.
	if n != 4 || len(got) != 4 {
		t.Fatalf("dispatched %d, sink got %d, want 4 (calls: %v)", n, len(got), fp.calls)
	}

	for _, c := range fp.calls {
		if c[:5] == "nokey" {
			t.Fatalf("a monitor without a key was probed: %s", c)
		}
	}

	for _, r := range got {
		if r.Region != "bom" || r.MonitorID == 0 || r.At.IsZero() {
			t.Fatalf("result not stamped: %+v", r)
		}
	}

	if !s.Heartbeat().Equal(now) {
		t.Fatalf("heartbeat = %v, want %v", s.Heartbeat(), now)
	}
}

func TestReloadChangesFrequencyAtTheNextMinute(t *testing.T) {
	holder := config.Static(bundle(t, costYAML))
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	fp := &fakeProber{}
	s := New(Options{
		Config: holder, Probers: map[string]probe.Prober{"llm.openai": fp, "official": fp}, Workers: 4,
		Getenv: func(string) string { return "k" }, Now: func() time.Time { return now },
		Sleep: func(context.Context, time.Duration) {}, Jitter: func() time.Duration { return 0 },
	})

	count := func(minutes int) int {
		total := 0

		for range minutes {
			total += len(s.Plan(now))
			now = now.Add(time.Minute)
		}

		return total
	}

	count(1) // the first minute runs everything once; skip it

	lean := count(30)

	// Same holder, new bundle: this is what Reload does on success.
	full := bundle(t, costYAML[:len("\ncost: { profile: ")]+"full"+costYAML[len("\ncost: { profile: lean"):])
	*holder = *config.Static(full)

	// Per 30 minutes, two services with every key set.
	// lean: liveness 2x30, cheap 2x6, flagship 2x1... acme only has one: 60 + 12 + 2 + official 15 = 89
	// full: liveness 2x60, cheap 2x30, flagship 10, official 30 = 220
	if got := count(30); lean != 89 || got != 220 {
		t.Fatalf("checks in 30 min: lean %d (want 89), full %d (want 220)", lean, got)
	}
}

type fakeSim struct{}

// Covers mirrors the real simulator: everything that cannot run without a key
// or a network is generated.
func (fakeSim) Covers(m *catalog.Monitor) bool {
	return m.Service == "nokey" || m.Mode == catalog.ModeOfficial
}
func (fakeSim) Regions() []string { return []string{"bom", "fra"} }
func (fakeSim) Probe(m *catalog.Monitor, at time.Time, region string) probe.Result {
	return probe.Result{MonitorID: m.ID, At: at, Class: probe.OK, TTFT: time.Millisecond}
}

func TestSimulatorCoversKeylessMonitorsAndCostsNothing(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	var (
		mu      sync.Mutex
		regions = map[string]int{}
	)

	s, fp := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, func(r probe.Result) {
		mu.Lock()
		defer mu.Unlock()

		regions[r.Region]++
	})
	s.o.Sim = fakeSim{}

	s.Dispatch(context.Background())
	s.Wait()

	// acme has a key: its liveness and two models run for real.
	if len(fp.calls) != 3 {
		t.Fatalf("real probes = %v, want acme liveness + 2 models", fp.calls)
	}

	for _, c := range fp.calls {
		if c[:5] != "acme/" || c[:13] == "acme/official" {
			t.Fatalf("a simulated monitor was probed for real: %s", c)
		}
	}

	// Real: 3 in bom. Simulated: acme official and nokey liveness in bom,
	// the nokey model in both simulated regions.
	if regions["bom"] != 6 || regions["fra"] != 1 {
		t.Fatalf("regions = %v, want bom 6, fra 1", regions)
	}

	// Only the three real calls are charged (the fake prober reports tokens
	// on every call); the four simulated results cost nothing.
	want := 3 * Estimate(b.Cost.PriceFor("small"), 12, 2)
	if total, _ := s.Guard().Today(now); total != want {
		t.Fatalf("spend = %v, want %v (simulated probes are free)", total, want)
	}
}

// A probe is stamped with the time it started. One that starts just before
// midnight UTC is recorded after the day has rolled over.
func TestAResultFromBeforeMidnightDoesNotResetTheNewDay(t *testing.T) {
	b := bundle(t, costYAML)
	m := monitor(b, "acme", catalog.ModeInference, "small")
	g := NewGuard()

	midnight := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	call := probe.Result{TokensIn: 12, TokensOut: 5} // $0.000032

	for range 25_000 { // $0.80 of the new day
		call.At = midnight.Add(5 * time.Second)
		g.Record(m, call, b.Cost)
	}

	// Started at 23:59:50, timed out thirty seconds later.
	call.At = midnight.Add(-10 * time.Second)
	g.Record(m, call, b.Cost)

	now := midnight.Add(20 * time.Second)

	if got := g.State(b.Cost, now); got != GuardThrottled {
		t.Errorf("state = %s, want throttled: the day's spend was forgotten", got)
	}

	if total, rows := g.Today(now); total < 0.80 || len(rows) != 1 || rows[0].Calls != 25_001 {
		t.Errorf("today = %v %+v, want $0.80 and 25001 calls", total, rows)
	}

	// Nothing may be written back over yesterday's stored row.
	for _, row := range g.Drain() {
		if row.Day != "2026-10-05" {
			t.Errorf("drained a row for %s with %d calls; it would replace that day's stored total", row.Day, row.Calls)
		}
	}
}

// Spend is drained once a minute. What was recorded after the last drain of
// the day must still be written, under the day it belongs to.
func TestTheLastMinuteOfTheDayIsStillDrained(t *testing.T) {
	b := bundle(t, costYAML)
	m := monitor(b, "acme", catalog.ModeInference, "small")
	g := NewGuard()

	midnight := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)

	g.Record(m, probe.Result{At: midnight.Add(-90 * time.Second), TokensIn: 12, TokensOut: 5}, b.Cost)

	if len(g.Drain()) != 1 {
		t.Fatal("the first call should be drained")
	}

	g.Record(m, probe.Result{At: midnight.Add(-30 * time.Second), TokensIn: 12, TokensOut: 5}, b.Cost)

	// The dispatch at midnight asks for the state before the flush drains.
	if got := g.State(b.Cost, midnight); got != GuardNormal {
		t.Fatalf("state = %s", got)
	}

	rows := g.Drain()
	if len(rows) != 1 || rows[0].Day != "2026-10-04" || rows[0].Calls != 2 || rows[0].USD != 2*0.000032 {
		t.Fatalf("drained %+v, want yesterday's row with both calls", rows)
	}

	if len(g.Drain()) != 0 {
		t.Fatal("the carried row should be drained once")
	}
}

func TestGuardStateString(t *testing.T) {
	for state, want := range map[GuardState]string{GuardNormal: "normal", GuardThrottled: "throttled", GuardLivenessOnly: "liveness-only", GuardState(9): "normal"} {
		if got := state.String(); got != want {
			t.Errorf("%d = %q, want %q", state, got, want)
		}
	}
}

func TestBurstsListsTheActiveOnesNewestFirst(t *testing.T) {
	cfg := bundle(t, costYAML).Cost.Adaptive
	a := NewAdaptive()
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	a.Trigger(1, config.TriggerLiveness, t0, cfg)
	a.Trigger(2, config.TriggerInference, t0.Add(10*time.Minute), cfg)
	a.Trigger(3, config.TriggerOfficial, t0.Add(-25*time.Minute), cfg)
	a.Trigger(4, "not_a_trigger", t0, cfg)

	// An older trigger never moves a burst back.
	a.Trigger(2, config.TriggerCrowd, t0, cfg)

	got := a.Bursts(t0.Add(10*time.Minute), cfg)
	if len(got) != 2 || got[0].Service != 2 || got[0].Reason != config.TriggerInference || got[1].Service != 1 {
		t.Fatalf("bursts = %+v, want service 2 then 1 (3 has calmed down, 4 never started)", got)
	}

	// Exactly calm_after later the burst is over.
	if a.Active(1, t0.Add(cfg.CalmAfter.D()), cfg) {
		t.Error("a burst must end at calm_after, not after it")
	}

	if !a.Active(2, t0.Add(cfg.CalmAfter.D()), cfg) {
		t.Error("service 2 was triggered ten minutes later and is still in its burst")
	}

	cfg.Enabled = false

	if got := a.Bursts(t0, cfg); len(got) != 0 {
		t.Errorf("bursts with adaptive off = %+v", got)
	}
}

func TestNewFillsInDefaults(t *testing.T) {
	s := New(Options{Config: config.Static(bundle(t, costYAML))})

	if cap(s.sem) != 32 || s.Guard() == nil || s.Adaptive() == nil || !s.Heartbeat().IsZero() {
		t.Fatalf("defaults: workers %d, guard %v, adaptive %v, heartbeat %v", cap(s.sem), s.Guard(), s.Adaptive(), s.Heartbeat())
	}

	for range 2000 {
		if j := s.o.Jitter(); j < -JitterSpan || j >= JitterSpan {
			t.Fatalf("jitter %s is outside ±%s", j, JitterSpan)
		}
	}

	// No environment: nothing is keyed, so nothing is planned.
	if got := s.Plan(s.o.Now()); len(got) != 0 {
		t.Fatalf("planned %d checks without any key", len(got))
	}

	// The default sleep returns when the context ends, not after the wait.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan struct{})

	go func() {
		s.o.Sleep(ctx, time.Hour)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("sleep ignored the cancelled context")
	}

	start := time.Now()
	s.o.Sleep(context.Background(), 20*time.Millisecond)

	if time.Since(start) < 20*time.Millisecond {
		t.Fatal("sleep returned early")
	}
}

// After a restart the monitors with a recent result are not new: they wait
// for their own minute instead of all being probed in the first one.
func TestMarkRunKeepsARestartFromProbingEverything(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	env := map[string]string{"ACME_KEY": "k"}

	small := monitor(b, "acme", catalog.ModeInference, "small")
	big := monitor(b, "acme", catalog.ModeInference, "big")

	s, fp := newSched(t, b, &now, env, nil)
	s.MarkRun([]uint32{small.ID, big.ID}, now)

	ran := map[uint32][]int64{}

	for i := range 30 {
		at := now.Add(time.Duration(i) * time.Minute)

		for _, j := range s.Plan(at) {
			ran[j.m.ID] = append(ran[j.m.ID], at.Unix()/60)
		}

		if i == 0 && s.LastDispatched() != 2 {
			t.Fatalf("first minute started %d checks, want 2: the official page and liveness, never run", s.LastDispatched())
		}
	}

	_ = fp

	// lean: cheap every 5 minutes, flagship every 15, each in its own phase.
	for _, tc := range []struct {
		m     *catalog.Monitor
		every int64
		want  int
	}{{small, 5, 6}, {big, 15, 2}} {
		got := ran[tc.m.ID]
		if len(got) != tc.want {
			t.Errorf("%s ran %d times in 30 minutes, want %d", tc.m.Target, len(got), tc.want)
		}

		for _, minute := range got {
			if minute%tc.every != int64(tc.m.ID)%tc.every {
				t.Errorf("%s ran in minute %d, outside its phase", tc.m.Target, minute)
			}
		}
	}

	// MarkRun never overwrites what the scheduler already knows.
	s.MarkRun([]uint32{small.ID}, now.Add(-time.Hour))

	if got := s.lastRun[small.ID]; got.Before(now) {
		t.Errorf("MarkRun moved a known monitor back to %s", got)
	}
}

func TestBudgetStopsInferenceButNotLivenessOrStatusPages(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	s, _ := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, nil)

	// Spend the whole budget.
	m := monitor(b, "acme", catalog.ModeInference, "small")
	s.Guard().Record(m, probe.Result{At: now, TokensIn: 1_000_000}, b.Cost)

	modes := map[string]int{}
	for _, j := range s.Plan(now) {
		modes[j.m.Mode]++
	}

	if modes[catalog.ModeInference] != 0 || modes[catalog.ModeLiveness] != 1 || modes[catalog.ModeOfficial] != 1 {
		t.Fatalf("planned %v with the budget spent, want liveness and the status page only", modes)
	}

	// A monitor skipped for the budget has still never run: it is due as
	// soon as the day rolls over, whatever its phase.
	tomorrow := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)

	modes = map[string]int{}
	for _, j := range s.Plan(tomorrow) {
		modes[j.m.Mode]++
	}

	if modes[catalog.ModeInference] != 2 {
		t.Fatalf("planned %v after midnight UTC, want both models", modes)
	}
}

type slowProber struct {
	mu          sync.Mutex
	running, hi int
	started     chan struct{}
	release     chan struct{}
}

func (*slowProber) Kind() string { return "llm.openai" }

func (p *slowProber) Probe(ctx context.Context, _ *catalog.Monitor) probe.Result {
	p.mu.Lock()
	p.running++
	p.hi = max(p.hi, p.running)
	p.mu.Unlock()

	p.started <- struct{}{}

	select {
	case <-p.release:
	case <-ctx.Done():
	}

	p.mu.Lock()
	p.running--
	p.mu.Unlock()

	return probe.Result{Class: probe.OK}
}

// A tick that runs long does not hold the next one up, and the worker pool
// bounds how many checks are in flight across both.
func TestOverlappingTicksShareTheWorkerPool(t *testing.T) {
	b := bundle(t, costYAML[:len("\ncost: { profile: ")]+"full"+costYAML[len("\ncost: { profile: lean"):])
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	sp := &slowProber{started: make(chan struct{}, 64), release: make(chan struct{})}

	var (
		mu   sync.Mutex
		sunk int
	)

	s := New(Options{
		Config: config.Static(b), Probers: map[string]probe.Prober{"llm.openai": sp, "official": sp}, Workers: 2,
		Getenv: func(string) string { return "k" }, Now: func() time.Time { return now },
		Sleep: func(context.Context, time.Duration) {}, Jitter: func() time.Duration { return 0 },
		Sink: func(probe.Result) {
			mu.Lock()
			defer mu.Unlock()

			sunk++
		},
	})

	first := s.Dispatch(context.Background())

	// Two workers are busy; the rest of the first tick is queued.
	<-sp.started
	<-sp.started

	now = now.Add(time.Minute)

	done := make(chan int)
	go func() { done <- s.Dispatch(context.Background()) }()

	var second int

	select {
	case second = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the second dispatch waited for the first tick's checks")
	}

	if first == 0 || second == 0 {
		t.Fatalf("dispatched %d then %d checks", first, second)
	}

	close(sp.release)
	s.Wait()

	if sp.hi > 2 {
		t.Errorf("%d checks ran at once with 2 workers", sp.hi)
	}

	if sunk != first+second {
		t.Errorf("sink got %d results, want %d", sunk, first+second)
	}
}

func TestACancelledDispatchStartsNothing(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	sunk := 0
	s, fp := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, func(probe.Result) { sunk++ })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if n := s.Dispatch(ctx); n != 4 {
		t.Fatalf("planned %d", n)
	}

	s.Wait()

	if len(fp.calls) != 0 || sunk != 0 {
		t.Fatalf("a cancelled dispatch still ran %v and reported %d results", fp.calls, sunk)
	}
}

// Checks are placed in the minute by their slot, less the time the cron was
// late, and never in the past.
func TestDispatchWaitsForEachSlot(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 20, 0, time.UTC) // the cron fired 20 s late

	var (
		mu    sync.Mutex
		waits []time.Duration
	)

	fp := &fakeProber{}
	s := New(Options{
		Config: config.Static(b), Probers: map[string]probe.Prober{"llm.openai": fp, "official": fp},
		Getenv: func(string) string { return "k" }, Now: func() time.Time { return now },
		Jitter: func() time.Duration { return 2 * time.Second },
		Sleep: func(_ context.Context, d time.Duration) {
			mu.Lock()
			defer mu.Unlock()

			waits = append(waits, d)
		},
	})

	jobs := s.Plan(now.Truncate(time.Minute))
	s.lastRun = map[uint32]time.Time{} // plan again below, as a first run

	want := map[time.Duration]int{}

	for _, j := range jobs {
		w := j.offset + 2*time.Second - 20*time.Second
		if w < 0 {
			w = 0
		}

		want[w]++
	}

	s.Dispatch(context.Background())
	s.Wait()

	got := map[time.Duration]int{}
	for _, w := range waits {
		got[w]++
	}

	if len(got) != len(want) {
		t.Fatalf("waits = %v, want %v", got, want)
	}

	for w, n := range want {
		if got[w] != n {
			t.Fatalf("waits = %v, want %v", got, want)
		}
	}
}

type recMetrics struct {
	mu       sync.Mutex
	counters map[string]int
	lag      []float64
}

func (m *recMetrics) IncrementCounter(_ context.Context, name string, labels ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.counters[name+" "+strings.Join(labels, ",")]++
}

func (m *recMetrics) RecordHistogram(_ context.Context, _ string, v float64, _ ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.lag = append(m.lag, v)
}

func (*recMetrics) SetGauge(string, float64, ...string) {}

type failProber struct{}

func (failProber) Kind() string { return "llm.openai" }
func (failProber) Probe(context.Context, *catalog.Monitor) probe.Result {
	return probe.Result{Class: probe.ServerError, HTTP: 503}
}

func TestDispatchCountsProbesAndErrorsByKindAndClass(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 7, 0, time.UTC)
	rm := &recMetrics{counters: map[string]int{}}

	s := New(Options{
		Config: config.Static(b), Probers: map[string]probe.Prober{"llm.openai": failProber{}}, Metrics: rm,
		Getenv: func(string) string { return "k" }, Now: func() time.Time { return now },
		Sleep: func(context.Context, time.Duration) {}, Jitter: func() time.Duration { return 0 },
	})

	// The status page has no prober here: it is left out, not failed.
	if n := s.Dispatch(context.Background()); n != 5 {
		t.Fatalf("dispatched %d, want 5: two liveness checks and three models", n)
	}

	s.Wait()

	if rm.counters[MetricProbes+" kind,llm.openai"] != 5 || rm.counters[MetricProbeErrors+" kind,llm.openai,class,server_error"] != 5 {
		t.Errorf("counters = %v", rm.counters)
	}

	if len(rm.lag) != 1 || rm.lag[0] != 7 {
		t.Errorf("dispatch lag = %v, want 7 s into the minute", rm.lag)
	}
}

// --- remote workers ---

func TestWireRoundTripKeepsWhatTheEngineReads(t *testing.T) {
	at := time.Date(2026, 10, 4, 17, 30, 0, 250e6, time.FixedZone("IST", 5*3600+1800))
	in := probe.Result{
		MonitorID: 77, At: at, Region: "fra", Class: probe.Timeout, TTFT: 420 * time.Millisecond, Total: 30 * time.Second, HTTP: 504,
		Official: &probe.OfficialState{State: probe.OfficialPartial, IncidentTitle: "Errors", IncidentStarted: at.Add(-time.Hour)},
		TokensIn: 12, TokensOut: 5,
	}

	raw, err := json.Marshal(Batch{Results: []Wire{ToWire(in)}})
	if err != nil {
		t.Fatal(err)
	}

	var back Batch
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}

	out := back.Results[0].Result()

	if out.MonitorID != in.MonitorID || out.Region != in.Region || out.Class != in.Class || out.TTFT != in.TTFT ||
		out.Total != in.Total || out.HTTP != in.HTTP || *out.Official != *in.Official && !out.Official.IncidentStarted.Equal(in.Official.IncidentStarted) {
		t.Fatalf("round trip changed the result:\n in  %+v\n out %+v", in, out)
	}

	// The same instant, in UTC whatever zone the worker used.
	if !out.At.Equal(at) || out.At.Location() != time.UTC {
		t.Errorf("At = %s, want %s in UTC", out.At, at.UTC())
	}

	// Token counts stay with the worker: spend is counted where the call is made.
	if out.TokensIn != 0 || out.TokensOut != 0 {
		t.Errorf("tokens crossed the wire: %d/%d", out.TokensIn, out.TokensOut)
	}
}

func TestVerify(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"results":[]}`)
	ts := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).Unix(), 10) }
	sig := func(secret string, d time.Duration, b []byte) string { return Sign(secret, now.Add(d).Unix(), b) }

	tests := []struct {
		name            string
		secret, ts, sig string
		body            []byte
		ok              bool
	}{
		{"a fresh signed request", "s3cret", ts(0), sig("s3cret", 0, body), body, true},
		{"exactly at the edge of the window, late", "s3cret", ts(-SignatureWindow), sig("s3cret", -SignatureWindow, body), body, true},
		{"exactly at the edge of the window, early", "s3cret", ts(SignatureWindow), sig("s3cret", SignatureWindow, body), body, true},
		{"one second too old", "s3cret", ts(-SignatureWindow - time.Second), sig("s3cret", -SignatureWindow-time.Second, body), body, false},
		{"one second too far ahead", "s3cret", ts(SignatureWindow + time.Second), sig("s3cret", SignatureWindow+time.Second, body), body, false},
		{"no secret configured never verifies", "", ts(0), sig("", 0, body), body, false},
		{"signed with another secret", "s3cret", ts(0), sig("other", 0, body), body, false},
		{"the body was changed", "s3cret", ts(0), sig("s3cret", 0, body), []byte(`{"results":[{}]}`), false},
		{"the timestamp was changed", "s3cret", ts(time.Second), sig("s3cret", 0, body), body, false},
		{"a timestamp that is not a number", "s3cret", "yesterday", sig("s3cret", 0, body), body, false},
		{"no signature", "s3cret", ts(0), "", body, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := Verify(tc.secret, tc.ts, tc.sig, tc.body, now); (err == nil) != tc.ok {
				t.Errorf("Verify = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestRemotePostsASignedBatchAndKeepsItWhenTheMainInstanceIsAway(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	var (
		mu       sync.Mutex
		status   = http.StatusServiceUnavailable
		accepted []Wire
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		body, _ := io.ReadAll(r.Body)

		if r.URL.Path != "/internal/ingest" || r.Method != http.MethodPost {
			t.Errorf("request to %s %s", r.Method, r.URL.Path)
		}

		if err := Verify("s3cret", r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderSignature), body, now); err != nil {
			t.Errorf("the batch does not verify: %v", err)
		}

		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}

		var b Batch
		if err := json.Unmarshal(body, &b); err != nil {
			t.Errorf("body: %v", err)
		}

		accepted = append(accepted, b.Results...)
	}))
	defer srv.Close()

	r := &Remote{URL: srv.URL, Secret: "s3cret", Now: func() time.Time { return now }}
	ctx := context.Background()

	if err := r.Flush(ctx); err != nil {
		t.Fatalf("an empty flush made a request: %v", err)
	}

	r.Add(probe.Result{MonitorID: 1, At: now})
	r.Add(probe.Result{MonitorID: 2, At: now})

	if err := r.Flush(ctx); err == nil {
		t.Fatal("a 503 from the main instance must be an error")
	}

	// A result measured while the first post was failing goes after the kept ones.
	r.Add(probe.Result{MonitorID: 3, At: now})

	mu.Lock()
	status = http.StatusOK
	mu.Unlock()

	if err := r.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	if len(accepted) != 3 || accepted[0].MonitorID != 1 || accepted[1].MonitorID != 2 || accepted[2].MonitorID != 3 {
		t.Fatalf("accepted %+v, want monitors 1, 2, 3 once each and in order", accepted)
	}

	if err := r.Flush(ctx); err != nil || len(accepted) != 3 {
		t.Fatalf("a delivered batch was posted again: %v, %d results", err, len(accepted))
	}

	// Unreachable: a transport error, and the batch is kept.
	srv.Close()
	r.Add(probe.Result{MonitorID: 4, At: now})

	if err := r.Flush(ctx); err == nil || len(r.buf) != 1 {
		t.Fatalf("flush to a closed server: err %v, %d kept", err, len(r.buf))
	}
}

func TestRemoteKeepsTheNewestHalfWhenItsBufferIsFull(t *testing.T) {
	r := &Remote{}

	for i := range 20_001 {
		r.Add(probe.Result{MonitorID: uint32(i)})
	}

	if len(r.buf) != 10_001 || r.buf[0].MonitorID != 10_000 || r.buf[len(r.buf)-1].MonitorID != 20_000 {
		t.Fatalf("buffer holds %d results from %d to %d", len(r.buf), r.buf[0].MonitorID, r.buf[len(r.buf)-1].MonitorID)
	}
}

// deadKey answers the way an OpenRouter key without credit did on the live
// server: the model list is 200, every inference call is HTTP 402 in about
// 50 ms, with no first token.
type deadKey struct {
	mu    sync.Mutex
	calls map[string]int
	fixed bool // credit was added: inference answers again
}

func (*deadKey) Kind() string { return "llm.openai" }

func (p *deadKey) Probe(_ context.Context, m *catalog.Monitor) probe.Result {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.calls[m.Target]++

	if m.Mode != catalog.ModeInference || p.fixed {
		return probe.Result{Class: probe.OK, HTTP: 200, Total: 300 * time.Millisecond}
	}

	return probe.Result{Class: probe.ClassifyStatus(402), HTTP: 402, Total: 50 * time.Millisecond, TokensIn: 12}
}

func (p *deadKey) count(target string) int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.calls[target]
}

// day runs the scheduler for n minutes from *now, one dispatch a minute, and
// calls each with the minute's index before it.
func day(s *Scheduler, now *time.Time, n int, each func(i int, at time.Time)) {
	start := *now

	for i := range n {
		*now = start.Add(time.Duration(i) * time.Minute)

		if each != nil {
			each(i, *now)
		}

		s.Dispatch(context.Background())
		s.Wait()
	}

	*now = start.Add(time.Duration(n) * time.Minute)
}

// On the live server each OpenRouter model was called 860 to 1,040 times in
// a day at the lean profile (288 for a cheap model, 96 for a flagship): a
// timeout of the gateway's website check every 20 to 30 minutes kept an
// adaptive burst alive, and the burst called every model once a minute
// although each call could only answer 402.
func TestADeadKeyIsNeitherBurstNorCalledAtFullRate(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	p := &deadKey{calls: map[string]int{}}
	acme := b.Catalog.Service("acme")

	s := New(Options{
		Config: config.Static(b), Probers: map[string]probe.Prober{"llm.openai": p},
		Workers: 4, Region: "bom", Getenv: func(k string) string { return map[string]string{"ACME_KEY": "k"}[k] },
		Now: func() time.Time { return now }, Sleep: func(context.Context, time.Duration) {}, Jitter: func() time.Duration { return 0 },
	})

	// The trigger pattern of the live day: one failed website check every
	// 25 minutes, each good for calm_after (30 minutes) of burst.
	day(s, &now, 24*60, func(i int, at time.Time) {
		if i%25 == 0 {
			s.Adaptive().Trigger(acme.ID, config.TriggerLiveness, at, b.Cost.Adaptive)
		}
	})

	small, big := p.count("small"), p.count("big")
	t.Logf("a day with a dead key: cheap model %d calls, flagship %d calls, model list %d", small, big, p.count("models"))

	// 3 calls at the normal interval, then the interval doubles up to an
	// hour: about one call an hour for the rest of the day.
	for target, got := range map[string]int{"small": small, "big": big} {
		if got < 24 || got > 30 {
			t.Errorf("%s was called %d times in a day with a dead key, want 24 to 30 (one an hour after the back-off)", target, got)
		}
	}

	// The model list answers 200 and keeps its interval.
	if got := p.count("models"); got != 24*60 {
		t.Errorf("the model list was called %d times, want %d", got, 24*60)
	}

	sm := monitor(b, "acme", catalog.ModeInference, "small")

	if every, ok := s.Effective(sm, now); !ok || every != BackoffMax {
		t.Errorf("effective interval of a dead-key monitor = %s, %v; want %s", every, ok, BackoffMax)
	}

	// What /admin shows: the name of the key, never its value.
	probs := s.KeyProblems(now)
	if len(probs) != 1 {
		t.Fatalf("key problems = %+v, want one", probs)
	}

	if k := probs[0]; k.KeyEnv != "ACME_KEY" || k.HTTP != 402 || k.Class != probe.AuthError || k.Monitors != 2 || k.Every != BackoffMax || !k.Backoff ||
		k.Since.Before(time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)) || k.Since.After(time.Date(2026, 10, 5, 0, 15, 0, 0, time.UTC)) {
		t.Errorf("key problem = %+v", k)
	}

	// One good answer restores the normal interval at once.
	p.mu.Lock()
	p.fixed = true
	p.mu.Unlock()

	before := p.count("small")

	day(s, &now, 2*60, nil)

	if every, _ := s.Effective(sm, now); every != 5*time.Minute {
		t.Errorf("after an OK the interval is %s, want 5m", every)
	}

	// At most an hour until the first call, then one every 5 minutes.
	if got := p.count("small") - before; got < 12 || got > 24 {
		t.Errorf("after the key was fixed the cheap model ran %d times in 2 hours, want 12 to 24", got)
	}

	if len(s.KeyProblems(now)) != 0 {
		t.Errorf("key problems after recovery = %+v", s.KeyProblems(now))
	}
}

func TestBackoff(t *testing.T) {
	for _, tc := range []struct {
		every  time.Duration
		streak int
		want   time.Duration
	}{
		{5 * time.Minute, 0, 5 * time.Minute}, {5 * time.Minute, 2, 5 * time.Minute},
		{5 * time.Minute, 3, 10 * time.Minute}, {5 * time.Minute, 4, 20 * time.Minute}, {5 * time.Minute, 5, 40 * time.Minute},
		{5 * time.Minute, 6, time.Hour}, {5 * time.Minute, 5000, time.Hour},
		{15 * time.Minute, 3, 30 * time.Minute}, {15 * time.Minute, 4, time.Hour},
		{time.Minute, 3, 2 * time.Minute}, {time.Minute, 9, time.Hour},
		// An interval that is already longer than the ceiling is kept.
		{2 * time.Hour, 10, 2 * time.Hour},
	} {
		if got := Backoff(tc.every, tc.streak); got != tc.want {
			t.Errorf("Backoff(%s, %d) = %s, want %s", tc.every, tc.streak, got, tc.want)
		}
	}
}

// A result that never reached the provider says nothing about the key: it
// neither counts towards the back-off nor ends it. Only an answer does.
func TestOnlyAnAnswerMovesTheRefusalStreak(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	s, _ := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, nil)
	m := monitor(b, "acme", catalog.ModeInference, "small")

	feed := func(class probe.ErrClass, code uint16) {
		s.emit(context.Background(), m, probe.Result{MonitorID: m.ID, At: now, Class: class, HTTP: code}, b, true)
	}

	for range 4 {
		feed(probe.AuthError, 402)
	}

	feed(probe.Timeout, 0)
	feed(probe.Network, 0)

	if every, _ := s.Effective(m, now); every != 20*time.Minute {
		t.Errorf("after 4 refusals and 2 timeouts the interval is %s, want 20m", every)
	}

	// A 5xx is an answer about the provider: the key got past the door.
	feed(probe.ServerError, 503)

	if every, _ := s.Effective(m, now); every != 5*time.Minute {
		t.Errorf("after a 503 the interval is %s, want 5m", every)
	}

	// A refused monitor is not burst, whatever its service is doing.
	feed(probe.RateLimited, 429)
	s.Adaptive().Trigger(m.ServiceID, config.TriggerInference, now, b.Cost.Adaptive)

	if every, _ := s.Effective(m, now); every != 5*time.Minute {
		t.Errorf("a monitor that is being refused runs every %s in a burst, want its normal 5m", every)
	}

	big := monitor(b, "acme", catalog.ModeInference, "big")
	if every, _ := s.Effective(big, now); every != time.Minute {
		t.Errorf("a healthy monitor of the same service runs every %s in a burst, want 1m", every)
	}
}

// Scheduling was by minute phase alone: a 15-minute monitor whose minute was
// missed (the cron skipped a tick, the machine slept) waited for the next
// phase, a whole interval later.
func TestAMissedTickIsCaughtUpAtTheNextOne(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	s, _ := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, nil)

	big := monitor(b, "acme", catalog.ModeInference, "big") // flagship: every 15 minutes
	s.MarkRun([]uint32{big.ID}, now)

	var ran []int

	for i := 1; i <= 45; i++ {
		at := now.Add(time.Duration(i) * time.Minute)

		due := (at.Unix()/60)%15 == int64(big.ID)%15
		if due && len(ran) == 1 {
			// The second due minute is missed: nothing is dispatched in it.
			ran = append(ran, -1)
			continue
		}

		for _, j := range s.Plan(at) {
			if j.m == big {
				ran = append(ran, i)
			}
		}
	}

	// first run in phase, the missed one, the catch-up one minute later,
	// then back in phase.
	if len(ran) != 4 || ran[2] != ran[0]+16 || ran[3] != ran[0]+30 {
		t.Errorf("runs at minutes %v: want the missed run made up one minute late (first+16) and the next in phase (first+30)", ran)
	}
}
