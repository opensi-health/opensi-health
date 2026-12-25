package myservices

import (
	"cmp"
	"context"
	"hash/fnv"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The runner's bounds.
const (
	// Workers is how many checks run side by side. A site that hangs holds
	// one for ten seconds, and MaxPerMinute of those need forty.
	Workers = 64
	// PerTeam is how many of them one team holds at once, so that nobody's
	// slow sites hold up another team's checks.
	PerTeam = 4
	// MaxPerMinute is the room for private checks of all teams together.
	MaxPerMinute = 240
	// PerDomain is how many checks a minute one registered domain gets from
	// all teams together, so that nobody can aim us at somebody's site.
	PerDomain = 6

	// reloadEvery is how old the runner's view of the plans, the services
	// changed elsewhere and the owners' noes may get.
	reloadEvery = time.Minute
	// saveEvery is how often counts are written. A state that changes is
	// written at once.
	saveEvery = 5 * time.Minute
	// tickEvery is how often the runner looks for what is due.
	tickEvery = 2 * time.Second
	// proofEvery is how old a proof of a domain may get.
	proofEvery = 7 * 24 * time.Hour
	// Keep is how long days and failures are kept.
	Keep = 90 * 24 * time.Hour
)

// Repo is the storage of the runner and the manager. *store.Store
// implements it.
type Repo interface {
	Services(ctx context.Context, teamID uint64) ([]store.Service, error)
	WatchedServices(ctx context.Context) ([]store.WatchedService, error)
	CreateService(ctx context.Context, v store.Service, limit int, models bool, now time.Time) (uint64, error)
	UpdateService(ctx context.Context, v store.Service) (bool, error)
	SetServiceChannels(ctx context.Context, teamID uint64, ids, picks []uint64) error
	PauseServices(ctx context.Context, teamID uint64, ids []uint64, why string, now time.Time) error
	ResumeServices(ctx context.Context, teamID uint64, ids []uint64) error
	DeleteServices(ctx context.Context, teamID uint64, ids []uint64) (int, error)
	SaveServiceLive(ctx context.Context, live map[uint64]store.ServiceLive) error
	SaveServiceDays(ctx context.Context, days []store.ServiceDay) error
	OpenServiceOutage(ctx context.Context, o store.ServiceOutage) error
	CloseServiceOutage(ctx context.Context, id uint64, at time.Time, cut bool) error
	CutServiceOutages(ctx context.Context, teamID uint64, ids []uint64, at time.Time) error
	ServiceDays(ctx context.Context, teamID, id uint64, since time.Time) ([]store.ServiceDay, error)
	ServiceDaysOn(ctx context.Context, day time.Time) ([]store.ServiceDay, error)
	ServiceOutages(ctx context.Context, teamID, id uint64, since time.Time, limit int) ([]store.ServiceOutage, error)
	PruneServices(ctx context.Context, before time.Time) error
	SiteOptOuts(ctx context.Context) ([]string, error)
	TeamDomains(ctx context.Context) ([]store.TeamDomain, error)
	SaveTeamDomain(ctx context.Context, d store.TeamDomain) error
	DropTeamDomain(ctx context.Context, teamID uint64, domain string) error
}

var _ Repo = (*store.Store)(nil)

// Limits is what a plan includes of this.
type Limits struct {
	// Services is how many private services a team may have; negative is no
	// limit.
	Services int
	// Models says that the plan also runs checks of model calls, which count
	// in the same allowance. Where it does not, those rows take no place.
	Models bool
	// Fastest is the shortest interval.
	Fastest time.Duration
	// HistoryDays is how far back the team sees.
	HistoryDays int
}

// Checker asks a website. *netguard.Client implements it.
type Checker interface {
	Get(ctx context.Context, address string, ask netguard.Ask) netguard.Answer
	Resolve(ctx context.Context, address string) netguard.Reason
}

// Logger is the part of a logger this package uses.
type Logger interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// Event is what an alert is about.
type Event uint8

// The events.
const (
	Failing Event = iota
	Recovered
	GaveUp
)

// Alert says that a team's service stopped answering, answers again, or was
// paused because it failed for too long.
type Alert struct {
	Event     Event
	TeamID    uint64
	Plan      string
	ServiceID uint64
	Name      string
	// Why is the reason of the last failure, in words.
	Why string
	// Count is how many failures in a row it took.
	Count int
	Since time.Time
	At    time.Time
}

// Options build a Runner and a Manager.
type Options struct {
	Repo    Repo
	Checker Checker
	Limits  func(plan string) Limits
	Now     func() time.Time
	Log     Logger
	// Trusted reports whether our own connection is fine, so that a failure
	// can be the service's. Nil: it always is.
	Trusted func(now time.Time) bool
	// Alert is told of an event. It must not block.
	Alert func(ctx context.Context, a Alert)
	// Own are our own hosts, which no team may add.
	Own []string
	// Secret makes the values that prove a domain; empty switches that off.
	Secret string
	// TXT reads a name's TXT records; nil is the system's resolver.
	TXT func(ctx context.Context, name string) ([]string, error)
}

// entry is one service in the runner's memory.
type entry struct {
	s     store.WatchedService
	hours hourly
	today today

	every   time.Duration
	domain  string
	owned   bool // the team proved the domain
	refused bool // its owner said no
	off     bool // paused, or beyond the plan
	next    time.Time
	running bool
	dirty   bool // something is not written yet
}

func (e *entry) idle() bool { return e.off || e.refused }

// Runner runs the checks.
type Runner struct {
	o Options

	mu      sync.Mutex
	entries map[uint64]*entry
	loaded  time.Time
	saved   time.Time
	proofs  time.Time
	pruned  time.Time
	reload  bool
	owned   map[uint64]map[string]time.Time
	starts  map[string][]time.Time // recent checks by domain
	all     []time.Time            // recent checks of all
	looks   []time.Time            // recent first checks, before a sign-in
	looked  map[string][]time.Time // the same by domain; never held against a team
	free    int
	busy    map[uint64]int // the checks in progress, by team
	held    bool           // a check that is due waits for one of its team's
	warned  bool
	outbox  []func(ctx context.Context) error

	saving  sync.Mutex
	loading sync.Mutex
	running sync.WaitGroup
	nudge   chan struct{}
}

// NewRunner builds the runner.
func NewRunner(o Options) *Runner {
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}

	if o.Trusted == nil {
		o.Trusted = func(time.Time) bool { return true }
	}

	return &Runner{o: o, entries: map[uint64]*entry{}, starts: map[string][]time.Time{}, looked: map[string][]time.Time{}, free: Workers, busy: map[uint64]int{}, reload: true, nudge: make(chan struct{}, 1)}
}

// Run checks until ctx ends, then waits for the checks in progress and
// writes what they saw.
func (r *Runner) Run(ctx context.Context) {
	t := time.NewTicker(tickEvery)
	defer t.Stop()

	for {
		r.Tick(ctx)

		select {
		case <-ctx.Done():
			r.running.Wait()
			r.Save(context.WithoutCancel(ctx))

			return
		case <-t.C:
		case <-r.nudge:
		}
	}
}

// Tick does one round: read what changed, start what is due, write what is
// old enough. It does not wait for the checks it starts.
func (r *Runner) Tick(ctx context.Context) {
	now := r.o.Now()

	r.mu.Lock()
	load := r.reload || now.Sub(r.loaded) >= reloadEvery
	save := now.Sub(r.saved) >= saveEvery
	prove := now.Sub(r.proofs) >= time.Hour
	prune := now.Sub(r.pruned) >= dayHours*time.Hour
	r.reload = false
	r.mu.Unlock()

	if load {
		if err := r.load(ctx, now); err != nil {
			// What is known keeps running; the read is tried again.
			r.o.Log.Errorf("my services: reading the services: %v", err)
		}
	}

	for _, e := range r.due(now) {
		r.running.Add(1)

		go func() {
			defer r.running.Done()

			r.check(ctx, e)
		}()
	}

	if save {
		r.Save(ctx)
	}

	if prove {
		r.mu.Lock()
		r.proofs = now
		r.mu.Unlock()

		r.running.Add(1)

		go func() {
			defer r.running.Done()

			r.reprove(ctx, now)
		}()
	}

	if prune {
		r.mu.Lock()
		r.pruned = now
		r.mu.Unlock()

		if err := r.o.Repo.PruneServices(ctx, now.Add(-Keep)); err != nil {
			r.o.Log.Errorf("my services: removing old days: %v", err)
		}
	}
}

// changed takes in what a team just changed, and makes the services among
// fresh start over. It is the runner's to retry: a read that fails now is made
// again at the next round.
func (r *Runner) changed(ctx context.Context, fresh ...uint64) {
	if err := r.load(ctx, r.o.Now()); err != nil {
		r.o.Log.Errorf("my services: reading the services: %v", err)

		r.mu.Lock()
		r.reload = true
		r.mu.Unlock()
	}

	if len(fresh) > 0 {
		r.restart(fresh)
		r.Save(ctx)
	}

	select {
	case r.nudge <- struct{}{}:
	default:
	}
}

// load reads the services, the plans, the owners' noes and the proofs. What
// the checks have seen is taken from memory where it is there.
func (r *Runner) load(ctx context.Context, now time.Time) error {
	// One at a time, so that an older read never replaces a newer one.
	r.loading.Lock()
	defer r.loading.Unlock()

	rows, err := r.o.Repo.WatchedServices(ctx)
	if err != nil {
		return err
	}

	outs, err := r.o.Repo.SiteOptOuts(ctx)
	if err != nil {
		return err
	}

	proved, err := r.o.Repo.TeamDomains(ctx)
	if err != nil {
		return err
	}

	r.mu.Lock()
	first := r.loaded.IsZero()
	r.mu.Unlock()

	days := map[uint64]store.ServiceDay{}

	if first {
		list, err := r.o.Repo.ServiceDaysOn(ctx, now)
		if err != nil {
			return err
		}

		for _, d := range list {
			days[d.ServiceID] = d
		}
	}

	owned := map[uint64]map[string]time.Time{}

	for _, d := range proved {
		if owned[d.TeamID] == nil {
			owned[d.TeamID] = map[string]time.Time{}
		}

		owned[d.TeamID][d.Domain] = d.ProvedAt
	}

	no := netguard.NewOptOuts(outs)

	r.mu.Lock()
	defer r.mu.Unlock()

	r.owned, r.loaded = owned, now
	seen := make(map[uint64]bool, len(rows))

	for _, row := range rows {
		seen[row.ID] = true

		e := r.entries[row.ID]
		if e == nil {
			e = &entry{hours: parseHours(row.Live.Hours), today: resume(days[row.ID], now), next: firstCheck(row, now)}
			e.s.Live = row.Live
			r.entries[row.ID] = e
		}

		live := e.s.Live
		e.s = row
		e.s.Live = live

		r.settle(e, no, now)
	}

	for id := range r.entries {
		if !seen[id] {
			delete(r.entries, id)
		}
	}

	r.warn()

	return nil
}

// settle works out what a service's row, its team's plan and its owner allow
// now. The plan is asked here, at run time, and not only when the service
// was saved: a team that went back to Free keeps its rows, and only what Free
// includes runs, no faster than Free allows.
func (r *Runner) settle(e *entry, no netguard.OptOuts, now time.Time) {
	lim := r.o.Limits(e.s.Plan)

	pos := e.s.Position
	if !lim.Models {
		pos = e.s.ServicePosition
	}

	e.every = max(time.Duration(e.s.EveryS)*time.Second, lim.Fastest, time.Minute)
	e.off = !e.s.PausedAt.IsZero() || (lim.Services >= 0 && pos > lim.Services)
	e.refused = no.CoversAddress(e.s.Address)
	e.domain = domainOf(e.s.Address)
	_, e.owned = r.owned[e.s.TeamID][e.domain]

	// A shorter interval, or a start, is felt now.
	if latest := now.Add(e.every); e.next.After(latest) {
		e.next = latest
	}
}

func domainOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}

	d, _ := netguard.Domain(u.Hostname())

	return d
}

// firstCheck is when a service just read is due. After a restart, those
// overdue are spread over a minute.
func firstCheck(w store.WatchedService, now time.Time) time.Time {
	if w.Live.LastAt.IsZero() {
		return now
	}

	next := w.Live.LastAt.Add(time.Duration(w.EveryS) * time.Second)
	if w.Live.Fails > 0 {
		next = w.Live.LastAt.Add(RetryEvery)
	}

	if next.After(now) {
		return next
	}

	h := fnv.New32a()
	_, _ = h.Write([]byte(strconv.FormatUint(w.ID, 10)))

	return now.Add(time.Duration(h.Sum32()%60) * time.Second)
}

// resume takes up the day in progress where the last process left it. Its
// answer times were not kept, only their median, which stands for them.
func resume(d store.ServiceDay, now time.Time) today {
	t := today{day: dayOf(now), checks: d.Checks, answered: d.Answered, noReading: d.NoReading}
	for range d.Answered {
		t.ms = append(t.ms, int32(d.MedianMS))
	}

	return t
}

// due takes the services whose time has come and that the bounds let start
// now, the longest waiting first. Those held back stay due.
func (r *Runner) due(now time.Time) []*entry {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.all = recent(r.all, now)

	for d, s := range r.starts {
		if s = recent(s, now); len(s) == 0 {
			delete(r.starts, d)
		} else {
			r.starts[d] = s
		}
	}

	var ready []*entry

	for _, e := range r.entries {
		if !e.running && !e.idle() && !e.next.After(now) {
			ready = append(ready, e)
		}
	}

	slices.SortFunc(ready, func(a, b *entry) int { return cmp.Or(a.next.Compare(b.next), cmp.Compare(a.s.ID, b.s.ID)) })

	r.held = false

	var out []*entry

	for _, e := range ready {
		if r.free == 0 || len(r.all) >= MaxPerMinute {
			break
		}

		if r.busy[e.s.TeamID] >= PerTeam {
			r.held = true

			continue
		}

		// A team that proved the domain is its own is not held to the cap,
		// and does not use up anybody else's share of it.
		if !e.owned {
			if len(r.starts[e.domain]) >= PerDomain {
				continue
			}

			r.starts[e.domain] = append(r.starts[e.domain], now)
		}

		r.all = append(r.all, now)
		r.free--
		r.busy[e.s.TeamID]++
		e.running = true
		out = append(out, e)
	}

	return out
}

func recent(s []time.Time, now time.Time) []time.Time {
	return slices.DeleteFunc(s, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
}

// check asks one service once and takes in what it answered.
func (r *Runner) check(ctx context.Context, e *entry) {
	r.mu.Lock()
	s := e.s.Service
	r.mu.Unlock()

	a := r.o.Checker.Get(ctx, s.Address, ask(s))
	v, reason := judge(s, a)

	alert, urgent := r.take(e, s, v, reason, a)
	if urgent {
		r.Save(context.WithoutCancel(ctx))
	}

	if alert != nil && r.o.Alert != nil {
		r.o.Alert(context.WithoutCancel(ctx), *alert)
	}
}

// take records one answer, and returns the alert it raises and whether the
// service's state changed, which is written at once.
func (r *Runner) take(e *entry, asked store.Service, v netguard.Verdict, reason netguard.Reason, a netguard.Answer) (*Alert, bool) {
	now := r.o.Now()

	r.mu.Lock()
	defer r.mu.Unlock()

	r.free++
	e.running = false

	if r.busy[asked.TeamID]--; r.busy[asked.TeamID] <= 0 {
		delete(r.busy, asked.TeamID)
	}

	// Somebody's next check waited for this one.
	if r.held {
		select {
		case r.nudge <- struct{}{}:
		default:
		}
	}

	// Removed, paused or edited while it was being asked: what came back is
	// about something else.
	if r.entries[asked.ID] != e || !e.s.PausedAt.IsZero() || e.s.Address != asked.Address ||
		e.s.ExpectStatus != asked.ExpectStatus || e.s.ExpectText != asked.ExpectText {
		return nil, false
	}

	switch {
	case reason == netguard.Stopped:
		// We are stopping, not the service.
		return nil, false
	case v == netguard.Failed && !r.o.Trusted(now):
		// Our own connection may be the trouble: it is asked again, and
		// nothing is held against the service.
		e.next = now.Add(RetryEvery)

		return nil, false
	}

	ms := int(a.Took / time.Millisecond)
	ok, unread := v == netguard.OK, v == netguard.NoReading

	e.hours = e.hours.add(now, ok, unread)
	if d := dayOf(now); !e.today.day.Equal(d) {
		r.closeDay(e)
		e.today = today{day: d}
	}

	e.today.add(ok, unread, ms)

	l := &e.s.Live
	before := l.State
	c := step(l, e.s.FailAfter, v, reason, a, now)

	l.Hours, e.dirty = e.hours.encode(), true

	e.next = e.next.Add(e.every)
	if e.next.Before(now) {
		e.next = now.Add(e.every)
	}

	if c.retry {
		e.next = now.Add(min(RetryEvery, e.every))
	}

	return r.effects(e, c, now), before != l.State || c.failing || c.recovered || c.giveUp
}

// effects queues the writes of a change and words its alert.
func (r *Runner) effects(e *entry, c change, now time.Time) *Alert {
	id, l := e.s.ID, e.s.Live

	alert := &Alert{TeamID: e.s.TeamID, Plan: e.s.Plan, ServiceID: id, Name: e.s.Name, Why: Why(l.Reason, l.Code), Count: e.s.FailAfter, At: now, Since: c.started}

	switch {
	case c.opened:
		o := store.ServiceOutage{ServiceID: id, StartedAt: c.started, Reason: l.Reason, Code: l.Code}
		r.outbox = append(r.outbox, func(ctx context.Context) error { return r.o.Repo.OpenServiceOutage(ctx, o) })
	case c.closed:
		r.outbox = append(r.outbox, func(ctx context.Context) error { return r.o.Repo.CloseServiceOutage(ctx, id, c.ended, c.cut) })
	}

	switch {
	case c.giveUp:
		team := e.s.TeamID
		e.s.PausedAt, e.s.PausedWhy, e.off = now, PausedFailing, true
		r.outbox = append(r.outbox, func(ctx context.Context) error {
			return r.o.Repo.PauseServices(ctx, team, []uint64{id}, PausedFailing, now)
		})
		alert.Event, alert.Since = GaveUp, l.Since
	case c.failing:
		alert.Event = Failing
	case c.recovered:
		alert.Event, alert.At = Recovered, c.ended
	default:
		return nil
	}

	return alert
}

// closeDay queues the last counts of a day that is over.
func (r *Runner) closeDay(e *entry) {
	if e.today.checks == 0 {
		return
	}

	d := dayRow(e)
	r.outbox = append(r.outbox, func(ctx context.Context) error { return r.o.Repo.SaveServiceDays(ctx, []store.ServiceDay{d}) })
}

func dayRow(e *entry) store.ServiceDay {
	return store.ServiceDay{
		ServiceID: e.s.ID, Day: e.today.day, Checks: e.today.checks, Answered: e.today.answered, NoReading: e.today.noReading, MedianMS: e.today.median(),
	}
}

// Save writes what is not written yet. What fails is kept for the next time.
func (r *Runner) Save(ctx context.Context) {
	r.saving.Lock()
	defer r.saving.Unlock()

	r.mu.Lock()

	box := r.outbox
	r.outbox = nil

	live := map[uint64]store.ServiceLive{}

	var (
		days    []store.ServiceDay
		written []*entry
	)

	for id, e := range r.entries {
		if !e.dirty {
			continue
		}

		live[id] = e.s.Live
		written = append(written, e)

		if e.today.checks > 0 {
			days = append(days, dayRow(e))
		}

		e.dirty = false
	}

	r.saved = r.o.Now()
	r.mu.Unlock()

	var left []func(context.Context) error

	for i, f := range box {
		if err := f(ctx); err != nil {
			r.o.Log.Errorf("my services: writing a change: %v", err)

			// In order: a failure's end is not written before its start.
			left = box[i:]

			break
		}
	}

	err := r.o.Repo.SaveServiceLive(ctx, live)
	if err == nil {
		err = r.o.Repo.SaveServiceDays(ctx, days)
	}

	if err != nil {
		r.o.Log.Errorf("my services: writing %d services: %v", len(live), err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	r.outbox = append(slices.Clone(left), r.outbox...)

	if err != nil {
		for _, e := range written {
			e.dirty = true
		}
	}
}

// restart makes services start over: no state, no streak, due now. Their
// counts and the time of the last check stay.
func (r *Runner) restart(ids []uint64) {
	r.mu.Lock()

	for _, id := range ids {
		if e := r.entries[id]; e != nil {
			e.s.Live = store.ServiceLive{Hours: e.s.Live.Hours, LastAt: e.s.Live.LastAt}
			e.next, e.dirty = r.o.Now(), true
		}
	}

	r.mu.Unlock()
}

// Live is what the runner knows of a service, newer than what is stored.
type Live struct {
	store.ServiceLive
	// Every is the interval in force: the service's own, or the plan's
	// fastest when that is slower.
	Every time.Duration
	// OverPlan: the plan no longer includes it.
	OverPlan bool
	// OwnerRefused: the website's owner asked us not to check it.
	OwnerRefused bool
	// Proved: the team showed that the domain is its own.
	Proved bool
	// Today is the day in progress, when it has a check.
	Today *store.ServiceDay
}

// live returns it, for a service the runner has read.
func (r *Runner) live(id uint64) (Live, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	e := r.entries[id]
	if e == nil {
		return Live{}, false
	}

	l := Live{ServiceLive: e.s.Live, Every: e.every, OwnerRefused: e.refused, Proved: e.owned, OverPlan: e.off && e.s.PausedAt.IsZero()}
	if e.today.checks > 0 {
		d := dayRow(e)
		l.Today = &d
	}

	return l, true
}

// Load is how many checks a minute the running services ask for.
func (r *Runner) Load() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.asked()
}

func (r *Runner) asked() float64 {
	sum := 0.0

	for _, e := range r.entries {
		if !e.idle() {
			sum += float64(time.Minute) / float64(e.every)
		}
	}

	return sum
}

// warn says once in the log that the room is nearly used up.
func (r *Runner) warn() {
	full := r.asked() >= 0.8*MaxPerMinute
	if full && !r.warned {
		r.o.Log.Errorf("my services: over 80%% of the %d private checks a minute are in use; at 100%% new services are refused", MaxPerMinute)
	}

	r.warned = full
}
