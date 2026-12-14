package config

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

const ivCost = `
cost: { profile: lean, daily_budget_usd: 1.00 }
profiles:
  lean: { liveness: 60s, inference: 5m, flagship: 15m, drift: weekly, official: 2m, http: 2m }
adaptive: { enabled: true, burst_every: 60s, calm_after: 30m, triggers: [liveness_fail] }
prices: { default: { in: 1.0, out: 4.0 } }
flags: { drift: true, crowd: true, social_posting: false }
`

const ivCatalog = `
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
- slug: other
  name: Other
  category: llm-api
  monitors:
    - kind: llm.openai
      base_url: https://api.other.test/v1
      key_env: OTHER_KEY
      models: [{ id: m1, tier: cheap }]
`

func ivLoad(t *testing.T, set string) (*Bundle, error) {
	t.Helper()

	return (&Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(ivCost)},
		"catalog/test.yaml": {Data: []byte(ivCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true}, Intervals: set}).Load()
}

// PROBE_INTERVALS is how the operator of one instance says how often a
// provider's paid calls run, without a change to the catalog everyone shares:
// "one call a day on the cheap model, none on the flagship".
func TestProbeIntervalsSetHowOftenOneProvidersChecksRun(t *testing.T) {
	b, err := ivLoad(t, " acme.inference=24h , acme.flagship=off ")
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]time.Duration{}
	off := map[string]bool{}

	for _, m := range b.Catalog.Monitors {
		key := m.Service + "/" + m.Mode + "/" + m.Target
		got[key], off[key] = b.Interval(m), m.Off()
	}

	if got["acme/inference/small"] != 24*time.Hour || off["acme/inference/small"] {
		t.Errorf("acme cheap model: every %v, off %v; want 24h and on", got["acme/inference/small"], off["acme/inference/small"])
	}

	if !off["acme/inference/big"] {
		t.Error("acme flagship model is not off")
	}

	// Nothing else moved: the liveness check, the status page, the other provider.
	for key, want := range map[string]time.Duration{
		"acme/liveness/models": 60 * time.Second, "other/inference/m1": 5 * time.Minute,
	} {
		if got[key] != want || off[key] {
			t.Errorf("%s: every %v, off %v; want %v and on", key, got[key], off[key], want)
		}
	}

	var small, big *catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		switch m.Service + "/" + m.Target {
		case "acme/small":
			small = m
		case "acme/big":
			big = m
		}
	}

	if !b.Sparse(small) || b.Sparse(big) {
		t.Errorf("sparse: small %v, big %v; want true and false (a check that is off is not a sparse one)", b.Sparse(small), b.Sparse(big))
	}

	// With nothing set, nothing changes.
	plain, err := ivLoad(t, "")
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range plain.Catalog.Monitors {
		if m.Off() || (m.Mode == catalog.ModeInference && plain.Interval(m) > 15*time.Minute) {
			t.Errorf("%s/%s changed with PROBE_INTERVALS empty", m.Service, m.Target)
		}
	}
}

// A setting that cannot be read stops the load. The other choice is to run
// paid calls at a rate nobody chose.
func TestABadProbeIntervalsStopsTheLoad(t *testing.T) {
	for set, want := range map[string]string{
		"nosuch.inference=24h":  "nosuch",
		"acme.speed=24h":        "speed",
		"acme.inference=often":  "often",
		"acme.inference":        "acme.inference",
		"acme.inference=-5m":    "-5m",
		"acme.inference=10s":    "10s",
		"acmeinference=24h":     "acmeinference",
		"acme.inference=24h,,x": "x",
	} {
		_, err := ivLoad(t, set)
		if err == nil || !strings.Contains(err.Error(), "PROBE_INTERVALS") || !strings.Contains(err.Error(), want) {
			t.Errorf("PROBE_INTERVALS=%q: error = %v, want one that names PROBE_INTERVALS and %q", set, err, want)
		}
	}
}

// PROBE_INTERVALS wins over a model's own every in the catalog: the operator
// of an instance has the last word on what it spends.
func TestProbeIntervalsWinOverAModelsOwnInterval(t *testing.T) {
	load := func(set string) (*Bundle, error) {
		return (&Loader{Embedded: fstest.MapFS{
			"configs/cost.yaml": {Data: []byte(ivCost)},
			"catalog/test.yaml": {Data: []byte(strings.Replace(ivCatalog, "{ id: big, tier: flagship }", "{ id: daily, tier: cheap, every: 24h }", 1))},
		}, Kinds: map[string]bool{"llm.openai": true, "official": true}, Intervals: set}).Load()
	}

	b, err := load("")
	if err != nil {
		t.Fatal(err)
	}

	daily := func(b *Bundle) *catalog.Monitor {
		for _, m := range b.Catalog.Service("acme").Monitors {
			if m.Target == "daily" {
				return m
			}
		}

		t.Fatal("no daily model")

		return nil
	}

	if got := b.Interval(daily(b)); got != 24*time.Hour {
		t.Fatalf("without PROBE_INTERVALS the daily model runs every %s", got)
	}

	if b, err = load("acme.inference=2h"); err != nil {
		t.Fatal(err)
	}

	if got := b.Interval(daily(b)); got != 2*time.Hour {
		t.Fatalf("with acme.inference=2h the daily model runs every %s", got)
	}
}
