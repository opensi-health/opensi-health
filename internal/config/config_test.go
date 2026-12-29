package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

const cost = `
cost: { profile: lean, daily_budget_usd: 1.00 }
profiles:
  lean: { liveness: 60s, inference: 5m, flagship: 15m, drift: weekly, official: 2m, http: 2m }
  full: { liveness: 30s, inference: 60s, flagship: 3m, drift: daily, official: 1m, http: 1m }
adaptive: { enabled: true, burst_every: 60s, calm_after: 30m, triggers: [liveness_fail, crowd_spike] }
prices: { default: { in: 1.0, out: 4.0 }, big: { in: 3.0, out: 15.0 } }
flags: { drift: true, crowd: true, social_posting: false }
`

const cat = `
- slug: acme
  name: Acme
  category: llm-api
  aliases: [acme-ai]
  intervals: { flagship: 10m }
  official: { format: statuspage, url: "https://status.acme.test/api/v2/summary.json" }
  http: [{ url: "https://acme.test/", expect: "Acme" }]
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.test/v1
      key_env: ACME_KEY
      models: [{ id: small, tier: cheap }, { id: big, tier: flagship }]
`

var kinds = map[string]bool{"llm.openai": true, "official": true, "http": true}

func loader(costYAML, catYAML, dir string) *Loader {
	return &Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(costYAML)},
		"catalog/main.yaml": {Data: []byte(catYAML)},
	}, Dir: dir, Kinds: kinds}
}

func TestLoadAndIntervals(t *testing.T) {
	b, err := loader(cost, cat, "").Load()
	if err != nil {
		t.Fatal(err)
	}

	if b.Source != "embedded" || len(b.Catalog.Services) != 1 || len(b.Catalog.Monitors) != 5 {
		t.Fatalf("bundle = %s, %d services, %d monitors", b.Source, len(b.Catalog.Services), len(b.Catalog.Monitors))
	}

	want := map[string]time.Duration{
		"liveness/models": time.Minute, "inference/small": 5 * time.Minute,
		"inference/big": 10 * time.Minute, // the per-service override beats the profile's 15m
		"official/https://status.acme.test/api/v2/summary.json": 2 * time.Minute, "http/https://acme.test/": 2 * time.Minute,
	}

	for _, m := range b.Catalog.Monitors {
		if got := b.Interval(m); got != want[m.Mode+"/"+m.Target] {
			t.Errorf("Interval(%s/%s) = %v, want %v", m.Mode, m.Target, got, want[m.Mode+"/"+m.Target])
		}
	}

	if b.Catalog.Resolve("acme-ai") != b.Catalog.Service("acme") {
		t.Fatal("alias does not resolve")
	}

	if p := b.Cost.PriceFor("big"); p.In != 3 || p.Out != 15 {
		t.Fatalf("PriceFor(big) = %+v", p)
	}

	if p := b.Cost.PriceFor("unknown"); p.In != 1 || p.Out != 4 {
		t.Fatalf("PriceFor(unknown) = %+v, want the default", p)
	}

	if !b.Cost.Adaptive.Has(TriggerCrowd) || b.Cost.Adaptive.Has(TriggerInference) {
		t.Fatal("trigger list not honoured")
	}
}

func TestMissingKeyIsNotAnError(t *testing.T) {
	b, err := loader(cost, cat, "").Load()
	if err != nil {
		t.Fatal(err)
	}

	env := map[string]string{}
	getenv := func(k string) string { return env[k] }

	for _, m := range b.Catalog.Monitors {
		keyed := m.Keyed(getenv)
		if wantKeyed := !m.NeedsKey(); keyed != wantKeyed {
			t.Errorf("%s/%s without a key: Keyed = %v, want %v", m.Mode, m.Target, keyed, wantKeyed)
		}
	}

	env["ACME_KEY"] = "sk-test"

	for _, m := range b.Catalog.Monitors {
		if !m.Keyed(getenv) {
			t.Errorf("%s/%s with a key should be keyed", m.Mode, m.Target)
		}
	}
}

func TestValidation(t *testing.T) {
	tests := []struct {
		name, cost, cat, want string
	}{
		{"unknown kind", cost, strings.Replace(cat, "llm.openai", "llm.nope", 1), `unknown kind "llm.nope"`},
		{"duplicate slug", cost, cat + cat, "duplicate slug or alias"},
		{"alias equal to another slug", cost, cat + "\n- { slug: acme-ai, name: X, category: app }\n", "duplicate slug or alias"},
		{"bad official URL", cost, strings.Replace(cat, "https://status.acme.test/api/v2/summary.json", "not a url", 1), "bad URL"},
		{"bad base URL", cost, strings.Replace(cat, "https://api.acme.test/v1", "ftp://x", 1), "bad URL"},
		{"service interval under 30s", cost, strings.Replace(cat, "flagship: 10m", "flagship: 10s", 1), "is under 30s"},
		{"profile interval under 30s", strings.Replace(cost, "liveness: 60s", "liveness: 5s", 1), cat, "is under 30s"},
		{"unknown profile", strings.Replace(cost, "profile: lean", "profile: turbo", 1), cat, `"turbo" is not defined`},
		{"unknown category", cost, strings.Replace(cat, "category: llm-api", "category: robots", 1), "unknown category"},
		{"unknown official format", cost, strings.Replace(cat, "format: statuspage", "format: carrier-pigeon", 1), "unknown official format"},
		{"negative limit of one call", strings.Replace(cost, "profile: lean", "max_call_usd: -1, profile: lean", 1), cat, "max_call_usd is negative"},
		{"unknown trigger", strings.Replace(cost, "crowd_spike", "full_moon", 1), cat, "unknown trigger"},
		{"unknown field in cost.yaml", cost + "\nsurprise: true\n", cat, "surprise"},
		{"empty catalog", cost, "[]", "catalog is empty"},
		{"bad slug", cost, strings.Replace(cat, "slug: acme", "slug: Acme_1", 1), "may only contain"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loader(tc.cost, tc.cat, "").Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestConfigDirOverridesAndHotReload(t *testing.T) {
	dir := t.TempDir()

	h, err := NewHolder(loader(cost, cat, dir))
	if err != nil {
		t.Fatal(err)
	}

	if got := h.Get().Cost.Cost.Profile; got != "lean" {
		t.Fatalf("profile = %s", got)
	}

	var notified int

	h.OnChange(func(*Bundle) { notified++ })

	// Switch lean -> full in CONFIG_DIR and add a service; reload picks both up.
	write(t, filepath.Join(dir, "cost.yaml"), strings.Replace(cost, "profile: lean", "profile: full", 1))
	write(t, filepath.Join(dir, "catalog", "extra.yaml"), "- { slug: extra, name: Extra, category: app, http: [{ url: \"https://extra.test/\" }] }\n")

	if err := h.Reload(); err != nil {
		t.Fatal(err)
	}

	b := h.Get()
	if b.Cost.Cost.Profile != "full" || b.Catalog.Service("extra") == nil || b.Source != dir || notified != 1 {
		t.Fatalf("after reload: profile=%s extra=%v source=%s notified=%d", b.Cost.Cost.Profile, b.Catalog.Service("extra") != nil, b.Source, notified)
	}

	var cheap *catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		if m.Target == "small" {
			cheap = m
		}
	}

	if got := b.Interval(cheap); got != time.Minute {
		t.Fatalf("cheap interval under full = %v, want 1m", got)
	}

	// A broken file must not replace the running config.
	write(t, filepath.Join(dir, "cost.yaml"), strings.Replace(cost, "profile: lean", "profile: nope", 1))

	err = h.Reload()
	if err == nil {
		t.Fatal("reload of a broken config should fail")
	}

	if got := h.Get(); got != b {
		t.Fatal("a failed reload replaced the running config")
	}

	if _, lastErr := h.LastReload(); lastErr == nil || notified != 1 {
		t.Fatalf("failed reload: lastErr=%v notified=%d", lastErr, notified)
	}

	// Same for a catalog that no longer validates.
	write(t, filepath.Join(dir, "cost.yaml"), cost)
	write(t, filepath.Join(dir, "catalog", "extra.yaml"), "- { slug: acme, name: Dup, category: app }\n")

	if err := h.Reload(); err == nil || h.Get() != b {
		t.Fatalf("a duplicate slug must fail the reload and keep the old config (err=%v)", err)
	}
}

func TestBootFailsOnInvalidConfig(t *testing.T) {
	if _, err := NewHolder(loader("cost: {", cat, "")); err == nil {
		t.Fatal("boot with unparsable cost.yaml should fail")
	}
}
