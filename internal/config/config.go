// Package config loads the embedded defaults, lays CONFIG_DIR over them,
// validates the result and holds it behind an atomic pointer so that a reload
// never needs a restart. A reload that fails validation keeps the running
// config and reports why.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// Profile is one row of `profiles:` in cost.yaml.
type Profile struct {
	Liveness  catalog.Duration `yaml:"liveness"`
	Inference catalog.Duration `yaml:"inference"`
	Flagship  catalog.Duration `yaml:"flagship"`
	Drift     string           `yaml:"drift"` // weekly | daily
	Official  catalog.Duration `yaml:"official"`
	HTTP      catalog.Duration `yaml:"http"`
}

// Price is USD per one million tokens.
type Price struct {
	In  float64 `yaml:"in"`
	Out float64 `yaml:"out"`
}

// Adaptive controls the burst schedule that follows a trigger.
type Adaptive struct {
	Enabled    bool             `yaml:"enabled"`
	BurstEvery catalog.Duration `yaml:"burst_every"`
	CalmAfter  catalog.Duration `yaml:"calm_after"`
	Triggers   []string         `yaml:"triggers"`
}

// Trigger names accepted in adaptive.triggers.
const (
	TriggerLiveness  = "liveness_fail"
	TriggerInference = "inference_fail"
	TriggerOfficial  = "official_incident"
	TriggerCrowd     = "crowd_spike"
)

// Has reports whether a trigger is switched on.
func (a Adaptive) Has(name string) bool {
	if !a.Enabled {
		return false
	}

	for _, t := range a.Triggers {
		if t == name {
			return true
		}
	}

	return false
}

// Flags are the feature switches.
type Flags struct {
	Drift         bool `yaml:"drift"`
	Crowd         bool `yaml:"crowd"`
	SocialPosting bool `yaml:"social_posting"`
}

// Cost is configs/cost.yaml.
type Cost struct {
	Cost struct {
		Profile        string  `yaml:"profile"`
		DailyBudgetUSD float64 `yaml:"daily_budget_usd"`
		// MaxCallUSD is the most one call may cost; 0 sets no such limit.
		MaxCallUSD float64 `yaml:"max_call_usd"`
	} `yaml:"cost"`
	Profiles map[string]Profile `yaml:"profiles"`
	Adaptive Adaptive           `yaml:"adaptive"`
	Prices   map[string]Price   `yaml:"prices"`
	Flags    Flags              `yaml:"flags"`
}

// Active is the profile named by cost.profile.
func (c *Cost) Active() Profile { return c.Profiles[c.Cost.Profile] }

// PriceFor returns the price of a model, falling back to prices.default.
func (c *Cost) PriceFor(model string) Price {
	if p, ok := c.Prices[model]; ok {
		return p
	}

	return c.Prices["default"]
}

func (c *Cost) validate() error {
	var errs []error

	if _, ok := c.Profiles[c.Cost.Profile]; !ok {
		errs = append(errs, fmt.Errorf("cost.profile %q is not defined under profiles", c.Cost.Profile))
	}

	if c.Cost.DailyBudgetUSD < 0 {
		errs = append(errs, errors.New("cost.daily_budget_usd is negative"))
	}

	if c.Cost.MaxCallUSD < 0 {
		errs = append(errs, errors.New("cost.max_call_usd is negative"))
	}

	for name, p := range c.Profiles {
		for field, d := range map[string]catalog.Duration{
			"liveness": p.Liveness, "inference": p.Inference, "flagship": p.Flagship,
			"official": p.Official, "http": p.HTTP,
		} {
			if d.D() < catalog.MinInterval {
				errs = append(errs, fmt.Errorf("profile %s: %s interval %s is under %s", name, field, d.D(), catalog.MinInterval))
			}
		}

		if p.Drift != "weekly" && p.Drift != "daily" {
			errs = append(errs, fmt.Errorf("profile %s: drift must be weekly or daily, got %q", name, p.Drift))
		}
	}

	if c.Adaptive.Enabled {
		if c.Adaptive.BurstEvery.D() < catalog.MinInterval {
			errs = append(errs, fmt.Errorf("adaptive.burst_every %s is under %s", c.Adaptive.BurstEvery.D(), catalog.MinInterval))
		}

		if c.Adaptive.CalmAfter.D() <= 0 {
			errs = append(errs, errors.New("adaptive.calm_after must be positive"))
		}

		for _, t := range c.Adaptive.Triggers {
			switch t {
			case TriggerLiveness, TriggerInference, TriggerOfficial, TriggerCrowd:
			default:
				errs = append(errs, fmt.Errorf("adaptive.triggers: unknown trigger %q", t))
			}
		}
	}

	if _, ok := c.Prices["default"]; !ok {
		errs = append(errs, errors.New("prices.default is required"))
	}

	return errors.Join(errs...)
}

// Bundle is one consistent, validated configuration.
type Bundle struct {
	Cost     *Cost
	Catalog  *catalog.Catalog
	LoadedAt time.Time
	Source   string // "embedded" or the CONFIG_DIR that was layered on top
}

// Interval is how often a monitor runs under this bundle, before the cost
// guard and adaptive bursts are applied. A per-service override wins over the
// profile.
// SparseFrom is the interval from which an inference check counts as one
// that runs rarely on purpose, because each call costs money.
const SparseFrom = time.Hour

// Sparse reports whether a check is set to run rarely on purpose: an
// inference check with an interval of SparseFrom or more. Such a check is
// never burst and is retried on a fixed ladder after a failure.
func (b *Bundle) Sparse(m *catalog.Monitor) bool {
	return m.Mode == catalog.ModeInference && !m.Off() && b.Interval(m) >= SparseFrom
}

func (b *Bundle) Interval(m *catalog.Monitor) time.Duration {
	if m.Every > 0 {
		return m.Every
	}

	p := b.Cost.Active()

	switch m.Mode {
	case catalog.ModeLiveness:
		return p.Liveness.D()
	case catalog.ModeOfficial:
		return p.Official.D()
	case catalog.ModeHTTP:
		return p.HTTP.D()
	}

	if m.Tier == catalog.TierFlagship {
		return p.Flagship.D()
	}

	return p.Inference.D()
}

// Loader reads configuration from an embedded tree and an optional directory.
type Loader struct {
	Embedded fs.FS           // holds catalog/*.yaml and configs/cost.yaml
	Dir      string          // CONFIG_DIR; "" for none
	Kinds    map[string]bool // registered prober kinds
	Now      func() time.Time
	// Intervals is the operator's PROBE_INTERVALS: see applyIntervals.
	Intervals string
}

// Load reads, merges and validates. Files in Dir replace embedded files of the
// same name; extra catalog files in Dir are added.
func (l *Loader) Load() (*Bundle, error) {
	costRaw, err := fs.ReadFile(l.Embedded, "configs/cost.yaml")
	if err != nil {
		return nil, fmt.Errorf("embedded cost.yaml: %w", err)
	}

	files := map[string][]byte{}

	names, err := fs.Glob(l.Embedded, "catalog/*.yaml")
	if err != nil {
		return nil, err
	}

	for _, n := range names {
		b, err := fs.ReadFile(l.Embedded, n)
		if err != nil {
			return nil, err
		}

		files[filepath.Base(n)] = b
	}

	source := "embedded"

	if l.Dir != "" {
		source = l.Dir

		for _, p := range []string{filepath.Join(l.Dir, "config", "cost.yaml"), filepath.Join(l.Dir, "cost.yaml")} {
			if b, err := os.ReadFile(p); err == nil {
				costRaw = b
				break
			}
		}

		over, _ := filepath.Glob(filepath.Join(l.Dir, "catalog", "*.yaml"))
		for _, p := range over {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}

			files[filepath.Base(p)] = b
		}
	}

	cost := &Cost{}

	dec := yaml.NewDecoder(strings.NewReader(string(costRaw)))
	dec.KnownFields(true)

	if err := dec.Decode(cost); err != nil {
		return nil, fmt.Errorf("cost.yaml: %w", err)
	}

	if err := cost.validate(); err != nil {
		return nil, fmt.Errorf("cost.yaml: %w", err)
	}

	cat, err := catalog.Parse(files, l.Kinds)
	if err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}

	if err := applyIntervals(cat, l.Intervals); err != nil {
		return nil, fmt.Errorf("PROBE_INTERVALS: %w", err)
	}

	now := time.Now
	if l.Now != nil {
		now = l.Now
	}

	return &Bundle{Cost: cost, Catalog: cat, LoadedAt: now().UTC(), Source: source}, nil
}

// Holder owns the running configuration.
type Holder struct {
	loader *Loader
	cur    atomic.Pointer[Bundle]

	mu      sync.Mutex
	lastErr error
	lastTry time.Time
	subs    []func(*Bundle)
}

// NewHolder loads the first bundle. Boot fails on an invalid config: there is
// nothing older to keep.
func NewHolder(l *Loader) (*Holder, error) {
	b, err := l.Load()
	if err != nil {
		return nil, err
	}

	h := &Holder{loader: l}
	h.cur.Store(b)

	return h, nil
}

// Static wraps a fixed bundle; used by tests and the seed command.
func Static(b *Bundle) *Holder {
	h := &Holder{}
	h.cur.Store(b)

	return h
}

// Get returns the running configuration.
func (h *Holder) Get() *Bundle { return h.cur.Load() }

// OnChange registers a callback run after every successful reload.
func (h *Holder) OnChange(fn func(*Bundle)) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.subs = append(h.subs, fn)
}

// Reload re-reads the config. On failure the running config is kept and the
// error is returned and remembered for /admin.
func (h *Holder) Reload() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.loader == nil {
		return errors.New("config is static")
	}

	b, err := h.loader.Load()
	h.lastTry = time.Now().UTC()
	h.lastErr = err

	if err != nil {
		return err
	}

	h.cur.Store(b)

	for _, fn := range h.subs {
		fn(b)
	}

	return nil
}

// LastReload reports when a reload was last tried and how it went.
func (h *Holder) LastReload() (time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.lastTry, h.lastErr
}
