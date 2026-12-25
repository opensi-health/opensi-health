package sim

import (
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

const simCost = `
cost: { profile: full, daily_budget_usd: 1 }
profiles: { full: { liveness: 30s, inference: 60s, flagship: 3m, drift: daily, official: 1m, http: 1m } }
adaptive: { enabled: true, burst_every: 60s, calm_after: 30m, triggers: [liveness_fail, inference_fail, official_incident, crowd_spike] }
prices: { default: { in: 1, out: 4 } }
flags: { drift: true, crowd: true, social_posting: false }
`

const simCatalog = `
- slug: acme
  name: Acme
  category: llm-api
  official: { format: statuspage, url: "https://status.acme.test/api/v2/summary.json" }
  monitors:
    - { kind: llm.openai, base_url: "https://api.acme.test/v1", key_env: ACME_KEY, models: [{ id: small, tier: cheap, name: Small }, { id: big, tier: flagship, name: Big }] }
- slug: keyed
  name: Keyed
  category: llm-api
  monitors:
    - { kind: llm.openai, base_url: "https://api.keyed.test/v1", key_env: REAL_KEY, models: [{ id: k1, tier: cheap }] }
- slug: gate
  name: Gate
  category: gateway
  monitors:
    - { kind: llm.openai, base_url: "https://gate.test/v1", key_env: GATE_KEY, models: [{ id: acme/small, tier: cheap, provider: acme }] }
- slug: app
  name: App
  category: app
  official: { format: statuspage, url: "https://status.app.test/api/v2/summary.json" }
  http:
    - { name: Web app, url: "https://app.test/" }
`

var t0 = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

func simBundle(t *testing.T) *config.Bundle {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(simCost)}, "catalog/c.yaml": {Data: []byte(simCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func newSim(b *config.Bundle) *Sim {
	return &Sim{
		Catalog: func() *catalog.Catalog { return b.Catalog },
		Getenv:  func(k string) string { return map[string]string{"REAL_KEY": "sk"}[k] },
	}
}

func pick(t *testing.T, b *config.Bundle, slug, mode, target string) *catalog.Monitor {
	t.Helper()

	for _, m := range b.Catalog.Service(slug).Monitors {
		if m.Mode == mode && (target == "" || m.Target == target) {
			return m
		}
	}

	t.Fatalf("no monitor %s/%s/%s", slug, mode, target)

	return nil
}

func TestCoversWhatCannotRunWithoutAKeyOrANetwork(t *testing.T) {
	b := simBundle(t)
	s := newSim(b)

	tests := []struct {
		slug, mode string
		want       bool
	}{
		{"acme", catalog.ModeInference, true},   // no key: generated
		{"acme", catalog.ModeLiveness, true},    // no key: generated
		{"acme", catalog.ModeOfficial, true},    // needs the network
		{"keyed", catalog.ModeInference, false}, // has a real key: measured for real
		{"keyed", catalog.ModeLiveness, false},
		{"app", catalog.ModeHTTP, true},
		{"app", catalog.ModeOfficial, true},
	}

	for _, tc := range tests {
		if got := s.Covers(pick(t, b, tc.slug, tc.mode, "")); got != tc.want {
			t.Errorf("Covers(%s %s) = %v, want %v", tc.slug, tc.mode, got, tc.want)
		}
	}

	if s.Regions() != nil {
		t.Errorf("regions = %v, want none configured", s.Regions())
	}

	s.RegionList = []string{"bom", "fra"}

	if got := s.Regions(); len(got) != 2 || got[1] != "fra" {
		t.Errorf("regions = %v", got)
	}
}

func TestTheSameInputGivesTheSameResult(t *testing.T) {
	b := simBundle(t)
	m := pick(t, b, "acme", catalog.ModeInference, "small")

	a, again := newSim(b).Probe(m, t0, "bom"), newSim(b).Probe(m, t0, "bom")
	if a != again {
		t.Fatalf("two generators disagree:\n %+v\n %+v", a, again)
	}

	if a.MonitorID != m.ID || !a.At.Equal(t0) || a.Region != "bom" {
		t.Errorf("result not stamped: %+v", a)
	}

	// Another region is another draw; within ten seconds it is the same one.
	if fra := newSim(b).Probe(m, t0, "fra"); fra.TTFT == a.TTFT {
		t.Errorf("fra and bom drew the same latency %s", a.TTFT)
	}

	if later := newSim(b).Probe(m, t0.Add(9*time.Second), "bom"); later.TTFT != a.TTFT {
		t.Errorf("the same ten-second slot drew %s then %s", a.TTFT, later.TTFT)
	}
}

// Every generated result has to look like one a prober could return: the
// engine and the writer treat them alike.
func TestGeneratedResultsAreWellFormed(t *testing.T) {
	b := simBundle(t)
	s := newSim(b)
	classes := map[probe.ErrClass]int{}

	for _, m := range b.Catalog.Monitors {
		for i := range 20_000 {
			at := t0.Add(time.Duration(i) * 37 * time.Second)
			r := s.Probe(m, at, "bom")
			classes[r.Class]++

			switch {
			case m.Mode == catalog.ModeOfficial:
				if r.Class != probe.OK || r.Official == nil || r.TTFT != 0 || r.Total <= 0 || r.HTTP != 200 {
					t.Fatalf("official %s at %s: %+v", m.Service, at, r)
				}

				if bad := engine.OfficialStatus(r.Official.State).Bad(); bad != (r.Official.IncidentTitle != "") || bad != !r.Official.IncidentStarted.IsZero() {
					t.Fatalf("official %s at %s: state %q with title %q since %s", m.Service, at, r.Official.State, r.Official.IncidentTitle, r.Official.IncidentStarted)
				}
			case r.Official != nil:
				t.Fatalf("%s %s carries a vendor state", m.Service, m.Mode)
			case m.Mode != catalog.ModeInference:
				if r.TTFT != 0 || r.TokensIn != 0 || r.Total <= 0 || (r.Class != probe.OK && r.Class != probe.ServerError) {
					t.Fatalf("%s %s at %s: %+v", m.Service, m.Mode, at, r)
				}
			case r.Class == probe.OK:
				if r.TTFT <= 0 || r.Total <= r.TTFT || r.HTTP != 200 || r.TokensIn != probe.PromptTokens || r.TokensOut <= 0 {
					t.Fatalf("inference ok %s at %s: %+v", m.Target, at, r)
				}
			case r.Class == probe.Timeout:
				if r.HTTP != 0 || r.Total != probe.ProbeTimeout || r.TTFT != 0 {
					t.Fatalf("timeout %s at %s: %+v", m.Target, at, r)
				}
			case r.Class == probe.ServerError:
				if r.HTTP < 500 || r.TTFT != 0 || r.Total <= 0 {
					t.Fatalf("server error %s at %s: %+v", m.Target, at, r)
				}
			default:
				t.Fatalf("%s: unexpected class %s", m.Target, r.Class)
			}
		}
	}

	// Mostly healthy, with every failure kind present over eight days.
	total := classes[probe.OK] + classes[probe.Timeout] + classes[probe.ServerError]
	if ok := float64(classes[probe.OK]) / float64(total); ok < 0.97 || classes[probe.Timeout] == 0 || classes[probe.ServerError] == 0 {
		t.Errorf("classes = %v", classes)
	}
}

func TestEpisodesStayInsideTheirDayAndThereIsAtMostOne(t *testing.T) {
	b := simBundle(t)
	s := newSim(b)

	for _, svc := range b.Catalog.Services {
		found := 0

		for d := range 2000 {
			day := t0.Truncate(24 * time.Hour).Add(time.Duration(d) * 24 * time.Hour)

			var first *Episode

			for h := range 24 * 4 {
				at := day.Add(time.Duration(h) * 15 * time.Minute)

				ep := s.Episode(svc, at)
				if ep == nil {
					continue
				}

				if first == nil {
					first = ep
					found++
				} else if *ep != *first {
					t.Fatalf("%s has two episodes on %s", svc.Slug, day.Format("2006-01-02"))
				}

				if ep.Start.Before(day) || ep.End.After(day.Add(24*time.Hour)) || !ep.End.After(ep.Start) {
					t.Fatalf("%s: episode %s to %s leaves its day", svc.Slug, ep.Start, ep.End)
				}

				if ep.FailProb <= 0 || ep.FailProb >= 1 || ep.LatencyX < 1 {
					t.Fatalf("%s: episode %+v", svc.Slug, ep)
				}
			}
		}

		// About 3 to 4.5 days in a hundred.
		if found < 30 || found > 150 {
			t.Errorf("%s had %d episodes in 2000 days", svc.Slug, found)
		}
	}

	if (*Episode)(nil).active(t0) {
		t.Error("no episode is never active")
	}
}

func TestAForcedEpisodeHitsTheFlagshipAndThePageAdmitsItLate(t *testing.T) {
	b := simBundle(t)
	s := newSim(b)
	s.Force, s.ForceFrom = "acme", t0

	acme := b.Catalog.Service("acme")
	big := pick(t, b, "acme", catalog.ModeInference, "big")
	small := pick(t, b, "acme", catalog.ModeInference, "small")
	page := pick(t, b, "acme", catalog.ModeOfficial, "")

	if ep := s.Episode(acme, t0.Add(-time.Second)); ep != nil && ep.Start.Equal(t0) {
		t.Error("the forced episode is reported before it starts")
	}

	ep := s.Episode(acme, t0.Add(time.Minute))
	if ep == nil || !ep.Start.Equal(t0) || !ep.FlagshipOnly || ep.Ack != 9*time.Minute {
		t.Fatalf("forced episode = %+v", ep)
	}

	count := func(m *catalog.Monitor, from time.Time, n int) (fails int) {
		for i := range n {
			if s.Probe(m, from.Add(time.Duration(i)*10*time.Second), "bom").Class != probe.OK {
				fails++
			}
		}

		return fails
	}

	// 240 draws over the 40 minutes: about 42% of the flagship's fail, the
	// cheap model's stay at the background rate.
	if got := count(big, t0, 240); got < 70 || got > 130 {
		t.Errorf("flagship failed %d of 240 during the episode, want about 100", got)
	}

	if got := count(small, t0, 240); got > 3 {
		t.Errorf("the cheap model failed %d of 240 during a flagship-only episode", got)
	}

	if got := count(big, t0.Add(time.Hour), 240); got > 3 {
		t.Errorf("flagship failed %d of 240 after the episode", got)
	}

	state := func(at time.Time) string { return s.Probe(page, at, "bom").Official.State }

	for at, want := range map[time.Duration]string{
		8 * time.Minute:  probe.OfficialOperational, // not admitted yet
		9 * time.Minute:  probe.OfficialPartial,     // the acknowledgement
		39 * time.Minute: probe.OfficialPartial,
		45 * time.Minute: probe.OfficialPartial, // the page lags the recovery
		46 * time.Minute: probe.OfficialOperational,
	} {
		if got := state(t0.Add(at)); got != want {
			t.Errorf("status page %s in: %s, want %s", at, got, want)
		}
	}

	if got := s.Probe(page, t0.Add(20*time.Minute), "bom").Official.IncidentStarted; !got.Equal(t0.Add(9 * time.Minute)) {
		t.Errorf("the page dates the incident %s, want its own acknowledgement", got)
	}

	// Reports flood in during the episode.
	var during, before uint32

	for i := range 8 {
		during += s.Reports(acme, t0.Add(time.Duration(i)*5*time.Minute))
		before += s.Reports(acme, t0.Add(-time.Duration(i+1)*5*time.Minute))
	}

	if during < 40 || before > 6 {
		t.Errorf("reports: %d during the episode, %d in the 40 minutes before", during, before)
	}
}

func TestAProviderEpisodeShowsThroughTheGateway(t *testing.T) {
	b := simBundle(t)
	s := newSim(b)
	s.Force, s.ForceFrom = "acme", t0

	via := pick(t, b, "gate", catalog.ModeInference, "acme/small")
	direct := pick(t, b, "acme", catalog.ModeInference, "small")

	// The gateway hop makes the same model slower than calling it directly.
	before := t0.Add(-time.Hour)

	var slower int

	for i := range 200 {
		at := before.Add(time.Duration(i) * 10 * time.Second)
		if v, d := s.Probe(via, at, "bom"), s.Probe(direct, at, "bom"); v.Class == probe.OK && d.Class == probe.OK && v.TTFT > d.TTFT {
			slower++
		}
	}

	if slower < 150 {
		t.Errorf("the gateway route was slower in only %d of 200 draws", slower)
	}

	// A monitor that is not in the catalog any more gets a plain OK.
	gone := &catalog.Monitor{ID: 1, ServiceID: 424242, Mode: catalog.ModeInference}
	if r := s.Probe(gone, t0, "bom"); r.Class != probe.OK || r.TTFT != 0 {
		t.Errorf("unknown service: %+v", r)
	}
}

// The chain the seed and local development rely on: generated results, fed
// through the real engine, become a status, an incident and a recovery.
func TestAGeneratedEpisodeBecomesAnIncidentAndRecovers(t *testing.T) {
	b := simBundle(t)
	s := newSim(b)
	s.Force, s.ForceFrom = "acme", t0.Add(5*time.Minute)

	var events []incident.Event

	eng := engine.New(engine.Options{
		Config: config.Static(b), Region: "bom", Getenv: s.Getenv,
		Simulated:  s.Covers,
		OnIncident: func(ev incident.Event) { events = append(events, ev) },
	})

	seen := map[status.Status]bool{}

	for minute := range 120 {
		now := t0.Add(time.Duration(minute) * time.Minute)

		for _, m := range b.Catalog.Monitors {
			if !s.Covers(m) {
				continue
			}

			// Bursting: every model every ten seconds.
			for i := range 6 {
				eng.Ingest(s.Probe(m, now.Add(time.Duration(i)*10*time.Second), "bom"))
			}
		}

		at := now.Add(time.Minute)
		eng.Step(at)

		v := eng.Build(at).Service("acme")
		seen[v.Status] = true

		if minute < 5 && v.Status != status.Operational {
			t.Fatalf("minute %d, before the episode: acme is %s", minute, v.Status.Label())
		}

		if !v.Sample {
			t.Fatalf("minute %d: generated data is not labelled as sample data", minute)
		}
	}

	if !seen[status.Partial] {
		t.Errorf("a 42%% failure rate on the flagship never showed as a partial outage: saw %v", seen)
	}

	if seen[status.Major] {
		t.Error("a flagship-only episode was called a major outage")
	}

	var opened, resolved int

	for _, ev := range events {
		if ev.Incident.Service != "acme" {
			continue
		}

		switch ev.Kind {
		case incident.Opened:
			opened++

			if ev.Incident.StartedAt.Before(s.ForceFrom) || !ev.Incident.Detail.Sample {
				t.Errorf("incident opened %s, before the episode began, or not marked as sample: %+v", ev.Incident.StartedAt, ev.Incident.Detail)
			}
		case incident.Resolved:
			resolved++
		}
	}

	if opened == 0 || resolved != opened {
		t.Errorf("acme: %d incidents opened, %d resolved", opened, resolved)
	}

	if final := eng.Snapshot().Service("acme"); final.Status != status.Operational || final.Open != nil {
		t.Errorf("an hour after the episode acme is %s with open incident %v", final.Status.Label(), final.Open)
	}
}

// SIMULATE_DEAD_KEY_OF stages what a live server saw with a key that had no
// credit: the model list answers, every model call is HTTP 402 in 40 to
// 150 ms with no first token. The smoke server uses it for one service.
func TestADeadKeyCanBeStaged(t *testing.T) {
	b := simBundle(t)
	s := newSim(b)
	s.DeadKey, s.DeadFrom = "acme", t0

	small := pick(t, b, "acme", catalog.ModeInference, "small")
	live := pick(t, b, "acme", catalog.ModeLiveness, "")
	via := pick(t, b, "gate", catalog.ModeInference, "acme/small")

	for i := range 200 {
		at := t0.Add(time.Duration(i) * time.Minute)

		r := s.Probe(small, at, "bom")
		if r.Class != probe.AuthError || r.HTTP != 402 || r.TTFT != 0 || r.Total < 40*time.Millisecond || r.Total > 150*time.Millisecond || !r.Class.Ours() {
			t.Fatalf("minute %d: a model call on the dead key = %s http %d ttft %s total %s, want auth_error 402 in 40-150 ms", i, r.Class, r.HTTP, r.TTFT, r.Total)
		}

		// The model list of the same service still answers.
		if l := s.Probe(live, at, "bom"); l.Class != probe.OK || l.HTTP != 200 {
			t.Fatalf("minute %d: the model list = %s http %d, want ok 200", i, l.Class, l.HTTP)
		}

		// Another service's key is not the dead one, even on a route to
		// the same provider.
		if v := s.Probe(via, at, "bom"); v.HTTP == 402 {
			t.Fatalf("minute %d: the gateway's own key was refused too", i)
		}
	}

	// Before the key ran dry the model answered.
	if r := s.Probe(small, t0.Add(-time.Minute), "bom"); r.HTTP == 402 {
		t.Error("a call before DeadFrom was refused")
	}

	// Off by default.
	if r := newSim(b).Probe(small, t0, "bom"); r.HTTP == 402 {
		t.Error("a simulator without the switch refused a call")
	}
}

// Whatever the day, a service whose key is refused has no episode of chance
// besides, and has them as before where the key still works.
func TestADeadKeyIsTheOnlyTrouble(t *testing.T) {
	b := simBundle(t)
	s := newSim(b)
	s.DeadKey = "acme"
	acme := b.Catalog.Service("acme")

	episodes := func(dead time.Time) (n int) {
		s.DeadFrom = dead

		for at := t0; at.Before(t0.AddDate(0, 0, 200)); at = at.Add(10 * time.Minute) {
			if s.Episode(acme, at) != nil {
				n++
			}
		}

		return n
	}

	if n := episodes(t0.AddDate(1, 0, 0)); n == 0 {
		t.Fatal("no episode in 200 days: this test shows nothing")
	}

	if n := episodes(t0); n != 0 {
		t.Errorf("%d readings of a service whose key is refused are in an episode", n)
	}
}
