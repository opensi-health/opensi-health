// Package sched decides which checks run in a given minute, spreads them
// across that minute, and runs them through a bounded worker pool. It also
// owns the two things that change how often a check runs: the cost guard and
// adaptive bursts.
package sched

import (
	"sort"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// GuardState is what the cost guard currently allows.
type GuardState uint8

const (
	// GuardNormal: every check runs at its configured interval.
	GuardNormal GuardState = iota
	// GuardThrottled: spend passed 80% of the budget; inference intervals double.
	GuardThrottled
	// GuardLivenessOnly: the budget is spent; only liveness and official
	// checks run until midnight UTC.
	GuardLivenessOnly
)

func (s GuardState) String() string {
	switch s {
	case GuardThrottled:
		return "throttled"
	case GuardLivenessOnly:
		return "liveness-only"
	}

	return "normal"
}

// Thresholds of the cost guard, as fractions of the daily budget.
const (
	ThrottleAt = 0.80
	StopAt     = 1.00
)

// Spend is the cost of one service's calls of one kind on one day.
type Spend struct {
	Day     string // YYYY-MM-DD, UTC
	Service uint32
	Kind    string
	Calls   uint32
	USD     float64
}

type spendKey struct {
	service uint32
	kind    string
}

// Guard keeps today's spend and holds it under the daily budget. Spend is
// what each provider says a call used, at the prices in cost.yaml (or at the
// price the provider names). A call that gave no count is charged the most it
// can have cost. No call starts unless its highest possible cost still fits:
// see Reserve.
type Guard struct {
	mu    sync.Mutex
	day   string
	total float64
	// held is the highest possible cost of the calls running now.
	held  float64
	by    map[spendKey]*Spend
	dirty map[spendKey]bool
	// carry holds the rows of the day before that had not been drained when
	// the day rolled over.
	carry []Spend
}

// NewGuard returns an empty guard.
func NewGuard() *Guard {
	return &Guard{by: map[spendKey]*Spend{}, dirty: map[spendKey]bool{}}
}

func dayOf(t time.Time) string { return t.UTC().Format("2006-01-02") }

// roll resets the counters at midnight UTC. g.mu held. The day only moves
// forward: a result is stamped with the time its probe started, so one from
// just before midnight is recorded after the day has rolled over, and is
// counted in the day it arrived in.
func (g *Guard) roll(now time.Time) {
	d := dayOf(now)
	if d <= g.day {
		return
	}

	for k := range g.dirty {
		g.carry = append(g.carry, *g.by[k])
	}

	g.day, g.total = d, 0
	g.by = map[spendKey]*Spend{}
	g.dirty = map[spendKey]bool{}
}

// Estimate prices one call.
func Estimate(p config.Price, tokensIn, tokensOut int) float64 {
	return (float64(tokensIn)*p.In + float64(tokensOut)*p.Out) / 1e6
}

// Ceiling is the most one inference probe of m can cost.
func Ceiling(m *catalog.Monitor, cost *config.Cost) float64 {
	return Estimate(cost.PriceFor(m.Target), probe.PromptCeiling, probe.TokenLimit(m))
}

// Affordable reports whether one call to m fits a whole day's budget and the
// limit of a single call. If it does not, m is never called.
func Affordable(m *catalog.Monitor, cost *config.Cost) bool {
	usd := Ceiling(m, cost)

	return cost.Cost.DailyBudgetUSD > 0 && usd <= cost.Cost.DailyBudgetUSD+rounding && Allowed(usd, cost)
}

// Allowed reports whether a single call that can cost usd is within
// cost.max_call_usd. The daily budget alone doesn't choose the models: one
// that holds a day of calls to a cheap model also holds a few to a dear one.
func Allowed(usd float64, cost *config.Cost) bool {
	return cost.Cost.MaxCallUSD <= 0 || usd <= cost.Cost.MaxCallUSD+rounding
}

// rounding absorbs the inexact sums of prices; it is a billionth of a cent.
const rounding = 1e-11

// fits reports whether usd more stays inside the budget. g.mu held. A budget
// of zero has room for nothing.
func (g *Guard) fits(usd float64, cost *config.Cost, now time.Time) bool {
	g.roll(now)

	return cost.Cost.DailyBudgetUSD > 0 && g.total+g.held+usd <= cost.Cost.DailyBudgetUSD+rounding
}

// spare reports whether a call that can cost usd leaves enough for the calls
// still to come today, each at the most it can cost, below the point where the
// guard slows them down.
func (g *Guard) spare(usd, toCome float64, cost *config.Cost, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.roll(now)

	return g.total+g.held+usd+toCome <= ThrottleAt*cost.Cost.DailyBudgetUSD+rounding
}

// Fits reports whether a call that can cost usd could start now.
func (g *Guard) Fits(usd float64, cost *config.Cost, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.fits(usd, cost, now)
}

// Reserve holds usd, the most a call can cost, before it starts. ok is false
// when that would pass the budget: the call must not be made. release gives
// the hold back; call it after the real cost has been recorded.
func (g *Guard) Reserve(usd float64, cost *config.Cost, now time.Time) (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if !g.fits(usd, cost, now) {
		return func() {}, false
	}

	g.held += usd

	var once sync.Once

	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()

			g.held = max(0, g.held-usd)
		})
	}, true
}

// Record adds the cost of one result. Calls that use no tokens are counted
// but cost nothing.
func (g *Guard) Record(m *catalog.Monitor, r probe.Result, cost *config.Cost) {
	usd := r.USD
	if usd <= 0 {
		usd = Estimate(cost.PriceFor(m.Target), r.TokensIn, r.TokensOut)
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.roll(r.At)

	k := spendKey{m.ServiceID, m.Kind}

	s := g.by[k]
	if s == nil {
		s = &Spend{Day: g.day, Service: m.ServiceID, Kind: m.Kind}
		g.by[k] = s
	}

	s.Calls++
	s.USD += usd
	g.total += usd
	g.dirty[k] = true
}

// Load restores today's spend after a restart.
func (g *Guard) Load(rows []Spend, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.roll(now)

	for _, r := range rows {
		if r.Day != g.day {
			continue
		}

		row := r
		g.by[spendKey{r.Service, r.Kind}] = &row
		g.total += r.USD
	}
}

// Drain returns the rows changed since the last call, as absolute values.
func (g *Guard) Drain() []Spend {
	g.mu.Lock()
	defer g.mu.Unlock()

	out := make([]Spend, 0, len(g.carry)+len(g.dirty))
	out = append(out, g.carry...)

	for k := range g.dirty {
		out = append(out, *g.by[k])
	}

	g.carry, g.dirty = nil, map[spendKey]bool{}

	return out
}

// Today returns today's total and its breakdown, largest first.
func (g *Guard) Today(now time.Time) (total float64, rows []Spend) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.roll(now)

	for _, s := range g.by {
		rows = append(rows, *s)
	}

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].USD != rows[j].USD {
			return rows[i].USD > rows[j].USD
		}

		return rows[i].Calls > rows[j].Calls
	})

	return g.total, rows
}

// State applies the thresholds. A budget of zero stops every model call.
func (g *Guard) State(cost *config.Cost, now time.Time) GuardState {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.roll(now)

	return StateFor(g.total, cost.Cost.DailyBudgetUSD)
}

// StateFor is the threshold rule on its own.
func StateFor(spent, budget float64) GuardState {
	switch {
	case budget <= 0, spent >= StopAt*budget:
		return GuardLivenessOnly
	case spent >= ThrottleAt*budget:
		return GuardThrottled
	}

	return GuardNormal
}

// Adaptive remembers which services are being looked at more closely. A
// trigger starts (or extends) a burst; the burst ends once the service has
// gone calm_after without another trigger.
type Adaptive struct {
	mu     sync.Mutex
	last   map[uint32]time.Time
	reason map[uint32]string
}

// NewAdaptive returns an empty burst tracker.
func NewAdaptive() *Adaptive {
	return &Adaptive{last: map[uint32]time.Time{}, reason: map[uint32]string{}}
}

// Trigger starts or extends a burst, if the trigger is switched on.
func (a *Adaptive) Trigger(service uint32, name string, at time.Time, cfg config.Adaptive) {
	if !cfg.Has(name) {
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if at.After(a.last[service]) {
		a.last[service] = at
		a.reason[service] = name
	}
}

// Active reports whether a service is in a burst at now.
func (a *Adaptive) Active(service uint32, now time.Time, cfg config.Adaptive) bool {
	if !cfg.Enabled {
		return false
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	last, ok := a.last[service]
	if !ok {
		return false
	}

	if now.Sub(last) >= cfg.CalmAfter.D() {
		delete(a.last, service)
		delete(a.reason, service)

		return false
	}

	return true
}

// Burst is one service being probed faster, for /admin.
type Burst struct {
	Service uint32
	Reason  string
	Since   time.Time
}

// Bursts lists the active bursts.
func (a *Adaptive) Bursts(now time.Time, cfg config.Adaptive) []Burst {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []Burst

	for id, last := range a.last {
		if cfg.Enabled && now.Sub(last) < cfg.CalmAfter.D() {
			out = append(out, Burst{Service: id, Reason: a.reason[id], Since: last})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Since.After(out[j].Since) })

	return out
}
