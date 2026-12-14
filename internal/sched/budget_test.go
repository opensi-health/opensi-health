package sched

import (
	"context"
	"math"
	"strings"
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

// The shipped budget is the lowest that lets one model be checked once a day
// with the three retries of a failed check.
func TestTheShippedBudgetHoldsOneCheapCheck(t *testing.T) {
	h, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: map[string]bool{
		"llm.openai": true, "llm.anthropic": true, "llm.gemini": true, "llm.bedrock": true, "official": true, "http": true,
	}})
	if err != nil {
		t.Fatal(err)
	}

	b := h.Get()

	var held []string

	for _, m := range b.Catalog.Monitors {
		if m.Mode != catalog.ModeInference || !Affordable(m, b.Cost) {
			continue
		}

		held = append(held, m.Service+"/"+m.Target)

		need := Ceiling(m, b.Cost) * float64(1+len(RetryAfter))
		if budget := b.Cost.Cost.DailyBudgetUSD; need > budget || budget > 1.2*need {
			t.Errorf("budget $%.6f; one check and its retries cost at most $%.6f", budget, need)
		}
	}

	if strings.Join(held, " ") != "anthropic/claude-haiku-5-5" {
		t.Errorf("models the budget can hold: %v", held)
	}

	// A price we do not know must not be taken for a low one.
	def := b.Cost.Prices["default"]
	for name, p := range b.Cost.Prices {
		if p.In > def.In || p.Out > def.Out || math.Min(p.In, p.Out) <= 0 {
			t.Errorf("price of %s: %+v against the default %+v", name, p, def)
		}
	}
}
