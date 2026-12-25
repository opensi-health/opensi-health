package myservices

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The runner's bounds.
const (
	// AtOnce is how many calls may be on their way side by side. Waiting for
	// an answer costs next to nothing, so a site that takes its ten seconds
	// holds nobody up; at most half of them may be calls to sites that were
	// slow or silent the last time.
	AtOnce = 256
	// TeamAtOnce is how many of those one team may have.
	TeamAtOnce = 32
	// MaxPerMinute is the room for calls to private services of all teams
	// together: 10,000 services every five minutes, and a fifth more. Past it
	// no service is added. scripts/loadtest.sh measures what it costs.
	MaxPerMinute = 2400
	// MaxStarts is how many calls a second may start: twice that, so that
	// second looks and what waited after a stop have room of their own.
	MaxStarts = 2 * MaxPerMinute / 60
	// PerDomain is how many calls a minute one registered domain gets from
	// all teams together, so that nobody can aim us at somebody's site.
	PerDomain = 6

	// compareEvery is how often the runner makes sure that it knows the
	// services and the plans the database has.
	compareEvery = time.Minute
	// saveEvery is how often the counts of a service are written. A state
	// that changes is written at once.
	saveEvery = time.Hour
	// writeEvery is how often what is due to be written is, in one go.
	writeEvery = 10 * time.Second
	// tickEvery is how often the runner looks for what is due.
	tickEvery = time.Second
	// proofEvery is how old a proof of a domain may get.
	proofEvery = 7 * 24 * time.Hour
	// Keep is how long days and failures are kept.
	Keep = 90 * 24 * time.Hour

	// lateAt is how late a check may be before we say so, and before no
	// service is added.
	lateAt = time.Minute
	// slowAt is how long a call may take before its site counts as slow.
	slowAt = 3 * time.Second
	// catchUp is the time in which what is overdue after a stop is spread.
	catchUp = 5 * time.Minute
	// stalledAt is how late our own round may be before we stop holding a
	// timeout against a site, and stalledFor for how long we do.
	stalledAt  = 3 * time.Second
	stalledFor = netguard.CheckTimeout + 5*time.Second
	// longFailing is when a service that does not answer is checked every
	// failingEvery at most.
	longFailing  = 24 * time.Hour
	failingEvery = 15 * time.Minute
)

// Repo is the storage of the runner and the manager. *store.Store
// implements it.
type Repo interface {
	Services(ctx context.Context, teamID uint64) ([]store.Service, error)
	EachWatchedService(ctx context.Context, teamID uint64, f func(store.WatchedService)) error
	TeamSums(ctx context.Context) (map[uint64]uint64, error)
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
	OpenServiceOutages(ctx context.Context) ([]uint64, error)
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
	// Ping says that the service reports to us, and Reason is the last
	// failure's, as stored.
	Ping   bool
	Reason string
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
	// Alert tells one team of a change, or of several that came together. It
	// holds up no check and may take its time; it is called for many teams at
	// once, and for one team's alerts in their order. An error says that they
	// were not taken: they come again, or only those that an *Untold names.
	Alert func(ctx context.Context, a []Alert) error
	// Own are our own hosts, which no team may add.
	Own []string
	// Secret makes the values that prove a domain; empty switches that off.
	Secret string
	// TXT reads a name's TXT records; nil is the system's resolver.
	TXT func(ctx context.Context, name string) ([]string, error)
}

// entry is one service in the runner's memory.
type entry struct {
	s     store.WatchedService // Live.Hours is empty here: hours has it
	hours hourly
	today today
	site  *site // nil for a service that pings us

	every   time.Duration
	owned   bool // the team proved the domain
	refused bool // its owner said no
	off     bool // paused, or beyond the plan
	gone    bool // removed

	due, next time.Time
	at        int // its place in the queue, or -1
	turn      int
	free      bool // checked out of turn: a first one, or a second look
	running   bool
	slow      bool

	dirty   bool      // something is not written yet
	queued  bool      // and is in the next write
	giving  bool      // we gave it up, and its team is not told yet
	untold  time.Time // the start of a failure whose alert has not gone yet
	owed    time.Time // the start of one whose end is still to be told
	owedTo  time.Time // it was taken, and is stored as owed until then
	mailed  time.Time // the start of one whose end has gone by email
	raised  raised    // the newest alert about it
	stray   bool      // the database has an open outage that its state knows nothing of
	saveAt  time.Time
	round   uint64 // the read that saw it last
	waiting []chan struct{}
}

func (e *entry) idle() bool { return e.gone || e.off || e.refused }

func (e *entry) key() string { return strconv.FormatUint(e.s.ID, 10) }

// raised names an alert about a service.
type raised struct {
	event Event
	since time.Time
}

// Watches says whether the runner knows a service as the team's: one that was
// removed is not.
func (r *Runner) Watches(teamID, id uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	e := r.entries[id]

	return e != nil && e.s.TeamID == teamID
}

// Runner runs the checks.
type Runner struct {
	o Options

	mu      sync.Mutex
	entries map[uint64]*entry
	sites   map[string]*site
	queue   queue
	ready   []*entry // due, and waiting for room
	starts  map[string][]time.Time
	looks   []time.Time            // recent first checks, before a sign-in
	looked  map[string][]time.Time // the same by domain; never held against a team
	sum     load

	busy, slowBusy int
	teams          map[uint64]int // calls on their way by team
	tokens         float64
	filled         time.Time
	behind         time.Duration // how long the first in line has waited for room
	round          uint64

	stalled, loaded, compared time.Time
	written, proofs, pruned   time.Time
	away                      time.Time // until when the database is left alone
	sums                      map[uint64]uint64
	reload, hurry             bool
	alerts                    []Alert // of pings, for the next round
	owned                     map[uint64]map[string]time.Time
	no                        netguard.OptOuts
	noes                      []string
	warned, warnedLate        bool

	outbox []func(ctx context.Context) error
	days   []store.ServiceDay
	writes []*entry
	told   map[uint64]*telling

	saving  sync.Mutex
	loading sync.Mutex
	running sync.WaitGroup
	sending sync.WaitGroup
	senders chan struct{} // the teams being told that hold nobody up
	tellers chan struct{} // all of them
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

	return &Runner{
		o: o, entries: map[uint64]*entry{}, sites: map[string]*site{}, starts: map[string][]time.Time{}, looked: map[string][]time.Time{}, teams: map[uint64]int{},
		told: map[uint64]*telling{}, tokens: AtOnce, reload: true, nudge: make(chan struct{}, 1),
		senders: make(chan struct{}, sendersAtOnce),
		tellers: make(chan struct{}, tellersAtOnce),
	}
}

// Run checks until ctx ends, then waits for the checks in progress and
// writes what they saw.
func (r *Runner) Run(ctx context.Context) {
	t := time.NewTicker(tickEvery)
	defer t.Stop()

	for {
		r.Tick(ctx)

		idle := time.Now()

		select {
		case <-ctx.Done():
			r.finish(context.WithoutCancel(ctx))

			return
		case <-t.C:
		case <-r.nudge:
		}

		// A round that comes late means that the processor was not ours, and
		// a site we asked then may have answered in time without our reading
		// it.
		if time.Since(idle) > tickEvery+stalledAt {
			r.mu.Lock()
			r.stalled = r.o.Now()
			r.mu.Unlock()
		}
	}
}

// finish ends the runner in order: the checks on their way, what they saw,
// the alerts, and that they have gone.
func (r *Runner) finish(ctx context.Context) {
	r.running.Wait()

	r.mu.Lock()
	alerts := r.alerts
	r.alerts = nil
	r.mu.Unlock()

	r.pass(ctx, alerts)
	r.tell(ctx, true)
	r.Save(ctx)

	sent := make(chan struct{})

	go func() {
		defer close(sent)

		r.sending.Wait()
	}()

	select {
	case <-sent:
	case <-time.After(lastWords):
		r.o.Log.Errorf("my services: some alerts had not gone when we stopped; they go after the start")
	}

	r.Save(ctx)
}

// Tick does one round: read what changed, start what is due, write what is
// to be written. It does not wait for the checks it starts.
func (r *Runner) Tick(ctx context.Context) {
	now := r.o.Now()

	r.mu.Lock()

	there := !now.Before(r.away)
	compare := there && (r.reload || now.Sub(r.compared) >= compareEvery)
	write := now.Sub(r.written) >= writeEvery && (len(r.writes) > 0 || len(r.outbox) > 0 || len(r.days) > 0)
	prove := there && now.Sub(r.proofs) >= time.Hour
	prune := there && now.Sub(r.pruned) >= dayHours*time.Hour
	r.mu.Unlock()

	if compare {
		if err := r.compare(ctx, now); err != nil {
			// What is known keeps running; the read is tried again.
			r.o.Log.Errorf("my services: reading the services: %v", err)
		}
	}

	// Reading takes time, and it is not the sites' fault.
	now = r.o.Now()

	r.mu.Lock()

	flights := r.take(now)
	r.warn()

	alerts := r.alerts
	write = write || r.hurry
	r.alerts, r.hurry = nil, false
	r.mu.Unlock()

	for _, f := range flights {
		r.running.Add(1)

		go func() {
			defer r.running.Done()

			r.fly(ctx, f)
		}()
	}

	r.pass(ctx, alerts)
	r.tell(ctx, false)

	// Not where another write is on its way: that one may be waiting for a
	// database that hangs.
	if write && there && r.saving.TryLock() {
		r.store(ctx)
		r.saving.Unlock()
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

		err := r.patient(ctx, dbPatience, func(ctx context.Context) error { return r.o.Repo.PruneServices(ctx, now.Add(-Keep)) })
		if err != nil {
			r.o.Log.Errorf("my services: removing old days: %v", err)
		}
	}
}

// fly asks one address once and takes in what it answered, for everybody who
// was due.
func (r *Runner) fly(ctx context.Context, f *flight) {
	a := r.o.Checker.Get(ctx, f.site.address, f.ask())

	if alerts, urgent := r.answered(f, a); urgent {
		r.write(context.WithoutCancel(ctx))
		r.pass(context.WithoutCancel(ctx), alerts)
	}
}

func (f *flight) ask() netguard.Ask {
	if f.body {
		return netguard.Ask{Body: netguard.MaxBody}
	}

	return netguard.Ask{}
}

// asked is a service as it was when its check left.
type asked struct {
	e      *entry
	status int
	text   string
}

// silent says that no answer came at all, which can be our own trouble. What
// a site answered, whatever it says, is the site's.
func silent(v netguard.Verdict, a netguard.Answer) bool {
	return v == netguard.Failed && a.Reason != netguard.Answered
}

// answered records one answer for each service it is for, and returns the
// alerts it raises and whether something is to be written at once.
func (r *Runner) answered(f *flight, a netguard.Answer) (alerts []Alert, urgent bool) {
	now := r.o.Now()
	ours := !r.o.Trusted(now)

	r.mu.Lock()
	defer r.mu.Unlock()

	r.lands(f)

	ours = ours || now.Sub(r.stalled) < stalledFor

	for _, x := range f.asked {
		e := x.e
		e.running = false
		e.slow = a.Took >= slowAt || a.Reason == netguard.TooSlow

		alert, soon := r.reading(x, f.site, a, ours, now)
		if alert != nil {
			alerts = append(alerts, *alert)
		}

		urgent = urgent || soon

		e.heard()
	}

	return alerts, urgent
}

// heard wakes who waits for this service's check.
func (e *entry) heard() {
	for _, c := range e.waiting {
		close(c)
	}

	e.waiting = nil
}

func (r *Runner) reading(x asked, from *site, a netguard.Answer, ours bool, now time.Time) (*Alert, bool) {
	e := x.e

	switch {
	case e.idle():
		// Removed or paused while it was being asked.
		return nil, false
	case e.site != from || e.s.ExpectStatus != x.status || e.s.ExpectText != x.text:
		// Edited: what came back is about something else.
		r.wait(e, now)

		return nil, false
	}

	v, reason := judge(e.s.Service, a)

	if reason == netguard.Stopped || (ours && silent(v, a)) {
		// We are stopping, or our own connection may be the trouble: nothing
		// is held against the service, and it is asked again in its turn. Not
		// sooner: while no site can be reached, asking all of them again
		// every minute would be the next trouble.
		r.wait(e, r.turn(e, now))

		return nil, false
	}

	return r.count(e, v, reason, a, e.s.FailAfter, AnswersToEnd, now)
}

// count adds one reading to a service's day and state.
func (r *Runner) count(e *entry, v netguard.Verdict, reason netguard.Reason, a netguard.Answer, failAfter, toEnd int, now time.Time) (*Alert, bool) {
	ok, unread := v == netguard.OK, v == netguard.NoReading

	e.hours.add(now, ok, unread)

	// Not where the clock went back: a day that is over stays as it is.
	if d := dayOf(now); d.After(e.today.day) {
		if e.today.checks > 0 {
			r.days = append(r.days, dayRow(e))
		}

		e.today = today{day: d}
	}

	e.today.add(ok, unread, int(a.Took/time.Millisecond))

	l := &e.s.Live
	before, streak := l.State, l.Fails
	c := step(l, failAfter, toEnd, v, reason, a, now)
	e.dirty = true

	if e.stray && State(l.State) == Answering {
		// The last process ended between the outage and the state.
		id := e.s.ID
		r.outbox = append(r.outbox, func(ctx context.Context) error { return r.o.Repo.CloseServiceOutage(ctx, id, now, true) })
	}

	if State(l.State) != NoReading {
		e.stray = false
	}

	switch {
	case e.site == nil:
		r.wait(e, now.Add(e.every+grace(e.every)))
	case c.retry:
		e.free = true
		r.wait(e, now.Add(min(RetryEvery, e.every)))
	default:
		r.wait(e, r.turn(e, now))
	}

	// The first failure of a streak is written too, so that a crash does not
	// make a service start counting again.
	urgent := before != l.State || c.failing || c.recovered || c.giveUp || (streak == 0) != (l.Fails == 0)
	if urgent || !now.Before(e.saveAt) {
		r.enqueue(e, now)
	}

	return r.effects(e, c, failAfter, now), urgent
}

// interval is how often a service is checked: as its team chose and its plan
// allows, and seldom once it has failed for a day.
func (e *entry) interval(now time.Time) time.Duration {
	if State(e.s.Live.State) == NotAnswering && now.Sub(e.s.Live.Since) >= longFailing {
		return max(e.every, failingEvery)
	}

	return e.every
}

// turn is a service's next place in the interval. After a check out of turn,
// a place that comes within half a minute is passed over.
func (r *Runner) turn(e *entry, now time.Time) time.Time {
	from := now
	if e.free {
		from, e.free = now.Add(RetryEvery/2), false
	}

	return slot(e.site.address, e.interval(now), from)
}

// effects queues the writes of a change and words its alert.
func (r *Runner) effects(e *entry, c change, count int, now time.Time) *Alert {
	id, l := e.s.ID, e.s.Live

	alert := &Alert{
		TeamID: e.s.TeamID, Plan: e.s.Plan, ServiceID: id, Name: e.s.Name, Why: Why(l.Reason, l.Code), Count: count, At: now, Since: c.started,
		Ping: e.site == nil, Reason: l.Reason,
	}

	switch {
	case c.opened:
		o := store.ServiceOutage{ServiceID: id, StartedAt: c.started, Reason: l.Reason, Code: l.Code}
		r.outbox = append(r.outbox, func(ctx context.Context) error { return r.o.Repo.OpenServiceOutage(ctx, o) })
	case c.closed:
		r.outbox = append(r.outbox, func(ctx context.Context) error { return r.o.Repo.CloseServiceOutage(ctx, id, c.ended, c.cut) })
	}

	switch {
	case c.giveUp:
		// Stored once the team was told: see gone.
		e.s.PausedAt, e.s.PausedWhy, e.off, e.giving = now, PausedFailing, true, true
		r.leave(e)
		r.sum = load{}
		alert.Event, alert.Since = GaveUp, l.Since
	case c.failing:
		alert.Event, e.untold = Failing, c.started
	case c.recovered:
		alert.Event, alert.At, e.owed, e.owedTo = Recovered, c.ended, c.started, time.Time{}
	default:
		return nil
	}

	e.raised = raised{alert.Event, alert.Since}

	return alert
}

func dayRow(e *entry) store.ServiceDay {
	return store.ServiceDay{
		ServiceID: e.s.ID, Day: e.today.day, Checks: e.today.checks, Answered: e.today.answered, NoReading: e.today.noReading, MedianMS: e.today.median(),
	}
}

// ---- writing ----

// enqueue has a service written with the next write, and says when after
// that: once an hour, each at a time of its own.
func (r *Runner) enqueue(e *entry, now time.Time) {
	if !e.queued {
		e.queued = true
		r.writes = append(r.writes, e)
	}

	e.saveAt = slot(e.key(), saveEvery, now)
}

// Save writes everything that is not written yet.
func (r *Runner) Save(ctx context.Context) {
	now := r.o.Now()

	r.mu.Lock()

	for _, e := range r.entries {
		if e.dirty {
			r.enqueue(e, now)
		}
	}

	r.mu.Unlock()
	r.write(ctx)
}

// write writes what is queued. Changes that come while another write is in
// progress go together into the next one, so that a thousand services that
// fail at once are a few statements. What fails is kept for the next time.
func (r *Runner) write(ctx context.Context) {
	r.saving.Lock()
	defer r.saving.Unlock()

	r.store(ctx)
}

// store does it, with r.saving held.
func (r *Runner) store(ctx context.Context) {
	_ = r.patient(ctx, dbPatience, r.put) // logged there
}

func (r *Runner) put(ctx context.Context) error {
	r.mu.Lock()

	box, days, list := r.outbox, r.days, r.writes
	r.outbox, r.days, r.writes, r.written = nil, nil, nil, r.o.Now()

	live, now := make(map[uint64]store.ServiceLive, len(list)), make([]store.ServiceDay, 0, len(list))

	for _, e := range list {
		e.queued = false

		if !e.owedTo.IsZero() && !r.written.Before(e.owedTo) {
			e.owed, e.owedTo = time.Time{}, time.Time{}
		}

		if !e.gone {
			l := e.s.Live
			l.Hours = e.hours.encode(r.written)

			// Stored as not told until it is, so that a stop in between does
			// not swallow the alert.
			switch {
			case State(l.State) == NotAnswering && !e.untold.IsZero():
				l.ToldSince = time.Time{}
			case State(l.State) != NotAnswering && !e.owed.IsZero():
				l.ToldSince = e.owed
			}

			live[e.s.ID] = l

			if e.today.checks > 0 {
				now = append(now, dayRow(e))
			}
		}

		e.dirty = false
	}

	r.mu.Unlock()

	var (
		left   []func(context.Context) error
		boxErr error
	)

	for i, f := range box {
		if err := f(ctx); err != nil {
			r.o.Log.Errorf("my services: writing a change: %v", err)

			// In order: a failure's end is not written before its start.
			left, boxErr = box[i:], err

			break
		}
	}

	var liveErr, daysErr error

	if len(live) > 0 {
		liveErr = r.o.Repo.SaveServiceLive(ctx, live)
	}

	if len(days)+len(now) > 0 {
		daysErr = r.o.Repo.SaveServiceDays(ctx, slices.Concat(days, now))
	}

	err := cmp.Or(liveErr, daysErr)
	if err != nil {
		r.o.Log.Errorf("my services: writing %d services: %v", len(live), err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	r.outbox = append(slices.Clone(left), r.outbox...)

	if daysErr != nil {
		r.days = append(days, r.days...)
	}

	if err != nil {
		for _, e := range list {
			e.dirty = true

			if !e.queued && !e.gone {
				e.queued = true
				r.writes = append(r.writes, e)
			}
		}
	}

	return cmp.Or(err, boxErr)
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
	// Ping says that the service reports to us, and we do not ask it.
	Ping bool
	// Late is how long its check is overdue, and 0 while it is on time.
	Late time.Duration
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

	now := r.o.Now()
	l := Live{ServiceLive: e.s.Live, Every: e.interval(now), OwnerRefused: e.refused, Proved: e.owned, OverPlan: e.off && e.s.PausedAt.IsZero(), Ping: e.site == nil}
	l.Hours = e.hours.encode(now)

	if late := now.Sub(e.due); !e.idle() && !e.running && e.site != nil && late > lateAt {
		l.Late = late
	}

	if e.today.checks > 0 {
		d := dayRow(e)
		l.Today = &d
	}

	return l, true
}

// Load is how many calls a minute the running services ask for.
func (r *Runner) Load() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.asks().all
}

// Behind is how long the first in line has waited for room, and 0 while
// every check is made in its time.
func (r *Runner) Behind() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.behind
}

// warn says once in the log that the room is nearly used up, and that checks
// run late.
func (r *Runner) warn() {
	if late := r.behind > lateAt; late != r.warnedLate {
		if r.warnedLate = late; late {
			r.o.Log.Errorf("my services: checks run %v late, %d are waiting; no service is added until they are on time", r.behind.Round(time.Second), len(r.ready))
		}
	}

	full := r.asks().all >= 0.8*MaxPerMinute
	if full && !r.warned {
		r.o.Log.Errorf("my services: over 80%% of the %d private checks a minute are in use; at 100%% new services are refused", MaxPerMinute)
	}

	r.warned = full
}
