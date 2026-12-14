package config

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	opensi "github.com/opensi-health/opensi-health"
)

// The rules of cost.yaml that TestValidation does not reach.
func TestCostRules(t *testing.T) {
	tests := []struct {
		name, cost, want string
	}{
		{"negative budget", strings.Replace(cost, "daily_budget_usd: 1.00", "daily_budget_usd: -1", 1), "cost.daily_budget_usd is negative"},
		{"drift cadence", strings.Replace(cost, "drift: weekly", "drift: hourly", 1), `drift must be weekly or daily, got "hourly"`},
		{"burst faster than the minimum", strings.Replace(cost, "burst_every: 60s", "burst_every: 10s", 1), "adaptive.burst_every 10s is under 30s"},
		{"no calm-down", strings.Replace(cost, "calm_after: 30m", "calm_after: 0s", 1), "adaptive.calm_after must be positive"},
		{"no default price", strings.Replace(cost, "default: { in: 1.0, out: 4.0 }, ", "", 1), "prices.default is required"},
		{"not YAML", "cost: [", "cost.yaml:"},
		{"a duration that is not one", strings.Replace(cost, "liveness: 60s", "liveness: often", 1), `bad duration "often"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loader(tc.cost, cat, "").Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}

	// Every problem at once, so one reload attempt shows them all.
	_, err := loader(strings.NewReplacer("daily_budget_usd: 1.00", "daily_budget_usd: -1", "drift: weekly", "drift: hourly").Replace(cost), cat, "").Load()
	if err == nil || !strings.Contains(err.Error(), "negative") || !strings.Contains(err.Error(), "drift must be") {
		t.Errorf("err = %v, want both problems", err)
	}

	// With adaptive off its other fields are not judged: they are not used.
	off := strings.Replace(cost, "enabled: true, burst_every: 60s, calm_after: 30m, triggers: [liveness_fail, crowd_spike]",
		"enabled: false, burst_every: 1s, calm_after: 0s, triggers: [full_moon]", 1)
	if _, err := loader(off, cat, "").Load(); err != nil {
		t.Errorf("adaptive switched off: %v", err)
	}

	// A budget of zero is allowed: it means no cap.
	if _, err := loader(strings.Replace(cost, "daily_budget_usd: 1.00", "daily_budget_usd: 0", 1), cat, "").Load(); err != nil {
		t.Errorf("zero budget: %v", err)
	}
}

func TestAdaptiveHas(t *testing.T) {
	on := Adaptive{Enabled: true, Triggers: []string{TriggerLiveness, TriggerCrowd}}

	for name, want := range map[string]bool{TriggerLiveness: true, TriggerCrowd: true, TriggerInference: false, TriggerOfficial: false, "": false} {
		if got := on.Has(name); got != want {
			t.Errorf("Has(%q) = %v, want %v", name, got, want)
		}
	}

	// Switched off, nothing triggers, whatever the list says.
	off := Adaptive{Enabled: false, Triggers: []string{TriggerLiveness}}
	if off.Has(TriggerLiveness) {
		t.Error("a trigger fired with adaptive switched off")
	}
}

func TestPricesAndIntervalsOfEveryMode(t *testing.T) {
	b, err := loader(cost, cat, "").Load()
	if err != nil {
		t.Fatal(err)
	}

	if p := b.Cost.PriceFor("big"); p.In != 3 || p.Out != 15 {
		t.Errorf("price of a listed model = %+v", p)
	}

	if p := b.Cost.PriceFor("never-heard-of-it"); p.In != 1 || p.Out != 4 {
		t.Errorf("price of an unlisted model = %+v, want the default", p)
	}

	active := b.Cost.Active()

	for _, m := range b.Catalog.Monitors {
		want := map[string]int64{
			"liveness": int64(active.Liveness.D()), "official": int64(active.Official.D()), "http": int64(active.HTTP.D()),
		}[m.Mode]

		switch {
		case m.Mode == "inference" && m.Tier == "flagship":
			want = int64(m.Every) // the service overrides flagship
		case m.Mode == "inference":
			want = int64(active.Inference.D())
		}

		if got := int64(b.Interval(m)); got != want || got == 0 {
			t.Errorf("%s %s: every %d, want %d", m.Mode, m.Target, got, want)
		}
	}
}

func TestAStaticHolderCannotReload(t *testing.T) {
	b, err := loader(cost, cat, "").Load()
	if err != nil {
		t.Fatal(err)
	}

	h := Static(b)
	if h.Get() != b {
		t.Fatal("Static does not hand back its bundle")
	}

	called := false
	h.OnChange(func(*Bundle) { called = true })

	if err := h.Reload(); err == nil || called || h.Get() != b {
		t.Fatalf("a static holder reloaded: err %v, subscribers called %v", err, called)
	}

	if at, err := h.LastReload(); !at.IsZero() || err != nil {
		t.Errorf("LastReload of a holder that never tried = %s, %v", at, err)
	}
}

func TestLoaderProblems(t *testing.T) {
	// No embedded cost.yaml: a broken build, said plainly.
	_, err := (&Loader{Embedded: fstest.MapFS{"catalog/main.yaml": {Data: []byte(cat)}}, Kinds: kinds}).Load()
	if err == nil || !strings.Contains(err.Error(), "embedded cost.yaml") {
		t.Errorf("missing embedded cost.yaml: %v", err)
	}

	// A CONFIG_DIR that does not exist changes nothing but the label.
	b, err := loader(cost, cat, "/no/such/dir").Load()
	if err != nil || b.Source != "/no/such/dir" || len(b.Catalog.Services) != 1 {
		t.Errorf("missing CONFIG_DIR: %+v %v", b, err)
	}
}

// The cost profiles compiled into the binary must validate on their own.
func TestTheEmbeddedCostFileLoads(t *testing.T) {
	raw, err := fs.ReadFile(opensi.ConfigFS, "configs/cost.yaml")
	if err != nil {
		t.Fatal(err)
	}

	b, err := loader(string(raw), cat, "").Load()
	if err != nil {
		t.Fatalf("the embedded cost.yaml does not validate: %v", err)
	}

	if _, ok := b.Cost.Profiles[b.Cost.Cost.Profile]; !ok || len(b.Cost.Profiles) < 2 {
		t.Errorf("active profile %q of %d", b.Cost.Cost.Profile, len(b.Cost.Profiles))
	}

	for name, p := range b.Cost.Profiles {
		if p.Liveness.D() > p.Inference.D() || p.Inference.D() > p.Flagship.D() {
			t.Errorf("profile %s probes the expensive checks more often than the cheap ones: %s / %s / %s",
				name, p.Liveness.D(), p.Inference.D(), p.Flagship.D())
		}
	}
}
