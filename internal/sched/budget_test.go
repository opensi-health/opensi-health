package sched

import (
	"context"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// greedy answers every call with the most it can have cost, and holds each
// one open long enough for the others of its minute to start beside it.
type greedy struct{ paid atomic.Int64 }

func (*greedy) Kind() string { return "llm.openai" }

func (g *greedy) Probe(_ context.Context, m *catalog.Monitor) probe.Result {
	r := probe.Result{Class: probe.OK, HTTP: 200}
	if m.Mode == catalog.ModeInference {
		g.paid.Add(1)
		time.Sleep(20 * time.Millisecond)
		r.Charge(m, probe.Usage{}, false)
	}

	return r
}

// wholeDay runs a whole day of dispatches and returns the paid calls and the spend.
func wholeDay(t *testing.T, budget string) (calls int64, usd float64) {
	t.Helper()

	b := bundle(t, strings.Replace(costYAML, "daily_budget_usd: 1.00", "daily_budget_usd: "+budget, 1))
	now := time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC)
	g := &greedy{}

	s := New(Options{
		Config: config.Static(b), Probers: map[string]probe.Prober{"llm.openai": g, "official": g}, Workers: 8,
		Getenv: func(string) string { return "k" }, Now: func() time.Time { return now },
		Sleep: func(context.Context, time.Duration) {}, Jitter: func() time.Duration { return 0 },
	})

	for range 24*60 - 1 {
		s.Dispatch(context.Background())
		s.Wait()

		now = now.Add(time.Minute)
	}

	usd, _ = s.Guard().Today(now)

	return g.paid.Load(), usd
}

func TestI13ADayNeverCostsMoreThanTheBudget(t *testing.T) {
	// One call costs at most 64 in at $1/M and 5 out at $4/M: $0.000084. Three
	// models are due in the first minute, side by side.
	for _, tc := range []struct {
		budget string
		limit  float64
		calls  int64
	}{
		{"0.000084", 0.000084, 1},
		{"0.0001", 0.0001, 1},
		{"0.00017", 0.00017, 2},
		{"0.000083", 0.000083, 0}, // less than one call: none is made
		{"0", 0, 0},
	} {
		calls, usd := wholeDay(t, tc.budget)
		if calls != tc.calls || usd > tc.limit+1e-12 {
			t.Errorf("budget $%s: %d calls for $%.6f, want %d calls", tc.budget, calls, usd, tc.calls)
		}
	}
}

func TestReserveHoldsWhatRunningCallsCanCost(t *testing.T) {
	b := bundle(t, costYAML) // $1 a day
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	g := NewGuard()

	release, ok := g.Reserve(0.6, b.Cost, now)
	if !ok {
		t.Fatal("the first call fits")
	}

	if _, ok := g.Reserve(0.6, b.Cost, now); ok {
		t.Fatal("two running calls could pass the budget together")
	}

	release()
	release() // a second release gives nothing back

	if _, ok := g.Reserve(1, b.Cost, now); !ok {
		t.Fatal("the released share is free again")
	}

	if g.Fits(0.01, b.Cost, now) {
		t.Fatal("the budget is held in full")
	}
}

func TestAReportedPriceWinsOverOurs(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	g := NewGuard()

	g.Record(monitor(b, "acme", catalog.ModeInference, "small"), probe.Result{At: now, TokensIn: 12, TokensOut: 5, USD: 0.25}, b.Cost)

	if usd, _ := g.Today(now); usd != 0.25 {
		t.Errorf("spend = %v, want the 0.25 the provider named", usd)
	}
}

// shipped is the configuration in the repository.
func shipped(t *testing.T) *config.Bundle {
	t.Helper()

	h, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: map[string]bool{
		"llm.openai": true, "llm.anthropic": true, "llm.gemini": true, "llm.bedrock": true, "official": true, "http": true,
	}})
	if err != nil {
		t.Fatal(err)
	}

	return h.Get()
}

// The shipped budget holds a day of the one model we call, at the most each
// call can cost, below the point where the guard slows the calls down. No other
// model fits, and no month costs more than 15 cents.
func TestI167TheShippedBudgetCallsOneModelEveryFiveMinutes(t *testing.T) {
	b := shipped(t)
	budget := b.Cost.Cost.DailyBudgetUSD

	if budget*31 > 0.15 {
		t.Errorf("$%.4f a day is $%.3f in a month of 31 days, more than 15 cents", budget, budget*31)
	}

	var held []string

	for _, m := range b.Catalog.Monitors {
		if m.Mode != catalog.ModeInference || !Affordable(m, b.Cost) {
			continue
		}

		held = append(held, m.Service+"/"+m.Target)

		if every := b.Interval(m); every != 5*time.Minute {
			t.Errorf("%s is called every %s", m.Target, every)
		}

		day := Ceiling(m, b.Cost) * float64(24*time.Hour/b.Interval(m))
		if day > ThrottleAt*budget {
			t.Errorf("a day of calls costs up to $%.6f, past %.0f%% of the $%.6f budget", day, 100*ThrottleAt, budget)
		}

		if month := day * 31; month > 0.08 {
			t.Errorf("the regular calls cost up to $%.4f in a month of 31 days, more than 8 cents", month)
		}
	}

	if strings.Join(held, " ") != "anthropic/claude-haiku-5-5" {
		t.Errorf("models that can be called: %v", held)
	}

	// A price we do not know must not be taken for a low one.
	def := b.Cost.Prices["default"]
	for name, p := range b.Cost.Prices {
		if p.In > def.In || p.Out > def.Out || math.Min(p.In, p.Out) <= 0 {
			t.Errorf("price of %s: %+v against the default %+v", name, p, def)
		}
	}
}

// ledger answers every call in one way and keeps what was called and when.
type ledger struct {
	kind string
	now  *time.Time
	fail bool
	at   map[string][]time.Time
	mu   sync.Mutex
}

func (l *ledger) Kind() string { return l.kind }

func (l *ledger) Probe(_ context.Context, m *catalog.Monitor) probe.Result {
	r := probe.Result{Class: probe.OK, HTTP: 200, At: *l.now}
	if m.Mode != catalog.ModeInference {
		return r
	}

	l.mu.Lock()
	l.at[m.Target] = append(l.at[m.Target], *l.now)
	l.mu.Unlock()

	if l.fail {
		r.Class, r.HTTP = probe.Timeout, 0
	}

	// The dearest there is: every call is charged the most it can cost.
	r.Charge(m, probe.Usage{}, false)

	return r
}

// With every key in the catalog set, and an outage all day long that asks for a
// closer look every minute, only the one model is called, the day stays inside
// the budget, and no regular call is left out for want of money.
func TestI167AnOutageAllDayLeavesTheRegularCallsTheirMoney(t *testing.T) {
	for _, fail := range []bool{false, true} {
		b := shipped(t)
		now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
		l := &ledger{now: &now, fail: fail, at: map[string][]time.Time{}}
		probers := map[string]probe.Prober{}

		for _, k := range []string{"llm.openai", "llm.anthropic", "llm.gemini", "llm.bedrock"} {
			probers[k] = l
		}

		s := New(Options{
			Config: config.Static(b), Probers: probers, Workers: 8, Getenv: func(string) string { return "k" },
			Now: func() time.Time { return now }, Sleep: func(context.Context, time.Duration) {}, Jitter: func() time.Duration { return 0 },
		})

		start := now

		for i := range 24*60 - 1 {
			now = start.Add(time.Duration(i) * time.Minute)

			for _, svc := range b.Catalog.Services {
				if fail {
					s.Adaptive().Trigger(svc.ID, config.TriggerInference, now, b.Cost.Adaptive)
				}
			}

			s.Dispatch(context.Background())
			s.Wait()

			if s.Guard().State(b.Cost, now) != GuardNormal {
				t.Fatalf("failing %v: the calls were slowed down after %d minutes", fail, i)
			}
		}

		usd, _ := s.Guard().Today(now)
		at := l.at["claude-haiku-5-5"]

		if len(l.at) != 1 || usd > b.Cost.Cost.DailyBudgetUSD {
			t.Errorf("failing %v: %d models called for $%.6f", fail, len(l.at), usd)
		}

		if !fail && (len(at) < 288 || len(at) > 289) {
			t.Errorf("%d calls on a day without trouble, want 288", len(at))
		}

		if fail && len(at) < 400 {
			t.Errorf("%d calls in a day of trouble: no closer look", len(at))
		}

		for i := 1; i < len(at); i++ {
			if gap := at[i].Sub(at[i-1]); gap > 10*time.Minute {
				t.Errorf("failing %v: no call from %s for %s", fail, at[i-1].Format("15:04"), gap)
			}
		}

		if end := start.Add(24 * time.Hour).Sub(at[len(at)-1]); end > 10*time.Minute {
			t.Errorf("failing %v: the last call was %s before midnight", fail, end)
		}
	}
}

// The limit of one call keeps a dear model out whatever the budget, and a
// config without the limit has only the budget.
func TestACallDearerThanOneMayBeIsNeverMade(t *testing.T) {
	limit := func(l string) *config.Bundle {
		return bundle(t, strings.Replace(costYAML, "daily_budget_usd: 1.00", "daily_budget_usd: 1.00"+l, 1))
	}

	for l, want := range map[string]bool{"": true, ", max_call_usd: 0": true, ", max_call_usd: 0.000084": true, ", max_call_usd: 0.00008": false} {
		b := limit(l)
		m := monitor(b, "acme", catalog.ModeInference, "small")
		now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
		s, _ := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, nil)

		if _, ok := s.Effective(m, now); ok != want || Affordable(m, b.Cost) != want {
			t.Errorf("limit %q: called %v, want %v", l, ok, want)
		}
	}
}
