package myservices

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// How the runner learns of the services. What a team changes on this process
// is read for that team alone, at once. Once a minute the runner holds a
// checksum of each team, and the short lists (the owners' noes, the proofs),
// against what it saw last, and reads the services of the teams that differ:
// what changed on another process, or beside My services, is found there.

// dbPatience is how long a round waits for the database.
var dbPatience = 10 * time.Second

const (
	// dbAgain is how long it then leaves it alone, so that a database that
	// hangs does not stop the checks.
	dbAgain = 30 * time.Second
	// loadPatience is for the read of everything.
	loadPatience = time.Minute
	// manyTeams is how many teams that differ are read one by one.
	manyTeams = 50
)

// changed takes in what a team just changed. It is the runner's to retry: a
// read that fails now is made again at the next round.
func (r *Runner) changed(ctx context.Context, teamID uint64) {
	ctx, cancel := context.WithTimeout(ctx, loadPatience)
	defer cancel()

	if err := r.load(ctx, teamID, r.o.Now()); err != nil {
		r.o.Log.Errorf("my services: reading the services: %v", err)

		r.mu.Lock()
		r.reload = true
		r.mu.Unlock()
	}

	r.poke()
}

// poke has the next round come now.
func (r *Runner) poke() {
	select {
	case r.nudge <- struct{}{}:
	default:
	}
}

// patient runs a round's own work on the database, and leaves the database
// alone for a while where it took too long.
func (r *Runner) patient(ctx context.Context, most time.Duration, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, most)
	defer cancel()

	err := f(ctx)

	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		r.mu.Lock()
		r.away = r.o.Now().Add(dbAgain)
		r.mu.Unlock()
	}

	return err
}

// compare makes sure that the runner knows what the database has, and reads
// what it does not know.
func (r *Runner) compare(ctx context.Context, now time.Time) error {
	r.mu.Lock()
	all, most := r.reload || r.loaded.IsZero(), dbPatience
	r.compared, r.reload = now, false
	r.mu.Unlock()

	if all {
		most = loadPatience
	}

	err := r.patient(ctx, most, func(ctx context.Context) error {
		// Before the rows: what changes in between differs the next time.
		sums, err := r.o.Repo.TeamSums(ctx)
		if err != nil {
			return err
		}

		teams := r.differ(sums)

		switch {
		case all || len(teams) > manyTeams:
			if err := r.load(ctx, 0, now); err != nil {
				return err
			}
		default:
			if err := r.listsAlone(ctx); err != nil {
				return err
			}

			for _, id := range teams {
				if err := r.load(ctx, id, now); err != nil {
					return err
				}
			}
		}

		r.mu.Lock()
		r.sums = sums
		r.mu.Unlock()

		return nil
	})

	if err != nil && all {
		r.mu.Lock()
		r.reload = true
		r.mu.Unlock()
	}

	return err
}

// differ is the teams whose services or plan are not what they were at the
// last comparison.
func (r *Runner) differ(sums map[uint64]uint64) []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []uint64

	for id, sum := range sums {
		if was, ok := r.sums[id]; !ok || was != sum {
			out = append(out, id)
		}
	}

	for id := range r.sums {
		if _, ok := sums[id]; !ok {
			out = append(out, id)
		}
	}

	return out
}

// lists reads the owners' noes and the proofs of domains.
func (r *Runner) lists(ctx context.Context) error {
	noes, err := r.o.Repo.SiteOptOuts(ctx)
	if err != nil {
		return err
	}

	proved, err := r.o.Repo.TeamDomains(ctx)
	if err != nil {
		return err
	}

	owned := map[uint64]map[string]time.Time{}

	for _, d := range proved {
		if owned[d.TeamID] == nil {
			owned[d.TeamID] = map[string]time.Time{}
		}

		owned[d.TeamID][d.Domain] = d.ProvedAt
	}

	slices.Sort(noes)

	now := r.o.Now()

	r.mu.Lock()
	defer r.mu.Unlock()

	same := slices.Equal(noes, r.noes) && maps.EqualFunc(owned, r.owned, func(a, b map[string]time.Time) bool {
		return maps.EqualFunc(a, b, func(time.Time, time.Time) bool { return true })
	})

	r.owned = owned

	if same {
		return nil
	}

	r.noes, r.no = noes, netguard.NewOptOuts(noes)

	for _, e := range r.entries {
		r.settle(e, now)
	}

	return nil
}

// listsAlone keeps an older read of the lists from replacing a newer one.
func (r *Runner) listsAlone(ctx context.Context) error {
	r.loading.Lock()
	defer r.loading.Unlock()

	return r.lists(ctx)
}

// load reads the services of a team, or with 0 all of them. What the checks
// have seen is taken from memory where it is there.
func (r *Runner) load(ctx context.Context, teamID uint64, now time.Time) error {
	// One at a time, so that an older read never replaces a newer one.
	r.loading.Lock()
	defer r.loading.Unlock()

	if err := r.lists(ctx); err != nil {
		return err
	}

	r.mu.Lock()
	first, unwritten := r.loaded.IsZero(), len(r.outbox) > 0
	r.mu.Unlock()

	// A pause of ours that is not written yet would be read as none.
	if unwritten {
		r.write(ctx)
	}

	var (
		days = map[uint64]store.ServiceDay{}
		open []uint64
	)

	if first {
		// A team's change can come before the first round: everything is read
		// then, since the days are read only once.
		teamID = 0

		list, err := r.o.Repo.ServiceDaysOn(ctx, now)
		if err != nil {
			return err
		}

		for _, d := range list {
			days[d.ServiceID] = d
		}

		if open, err = r.o.Repo.OpenServiceOutages(ctx); err != nil {
			return err
		}
	}

	r.mu.Lock()
	r.round++
	round := r.round
	r.mu.Unlock()

	var anew []uint64

	err := r.o.Repo.EachWatchedService(ctx, teamID, func(row store.WatchedService) {
		r.mu.Lock()
		defer r.mu.Unlock()

		if r.know(row, days[row.ID], round, now) {
			anew = append(anew, row.ID)
		}
	})
	if err != nil {
		return err
	}

	if len(anew) > 0 {
		r.restart(anew)
		r.write(ctx)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for id, e := range r.entries {
		if e.round != round && (teamID == 0 || e.s.TeamID == teamID) {
			r.forget(e)
			delete(r.entries, id)
		}
	}

	if first {
		r.expectAll(now)
		r.owing(now)

		for _, id := range open {
			if e := r.entries[id]; e != nil {
				e.stray = State(e.s.Live.State) != NotAnswering
			}
		}
	}

	if teamID == 0 {
		r.loaded = now
	}

	r.warn()

	return nil
}

// owing raises what the last process had seen and not told, once all are read:
// the next reading can be a month away, or be of something else.
func (r *Runner) owing(now time.Time) {
	for _, e := range r.entries {
		l, c := &e.s.Live, change{}

		switch {
		case e.idle():
			continue
		case State(l.State) == NotAnswering && l.ToldSince.IsZero():
			c.failing, c.started, l.ToldSince = true, l.Since, l.Since
		case State(l.State) == Answering && !l.ToldSince.IsZero():
			c.recovered, c.started, c.ended = true, l.ToldSince, l.Since
			l.ToldSince = time.Time{}
		default:
			continue
		}

		r.alerts = append(r.alerts, *r.effects(e, c, e.s.FailAfter, now))
	}
}

// know takes in one service as the database has it. It says whether the
// service starts over: it was paused or runs again, or its address or what
// counts as an answer is another.
func (r *Runner) know(row store.WatchedService, day store.ServiceDay, round uint64, now time.Time) (anew bool) {
	e := r.entries[row.ID]
	fresh := e == nil

	if !fresh {
		if e.giving && row.PausedAt.IsZero() {
			// We gave it up, and that is stored once its team was told.
			row.PausedAt, row.PausedWhy = e.s.PausedAt, e.s.PausedWhy
		}

		anew = row.PausedAt.IsZero() != e.s.PausedAt.IsZero() || row.Address != e.s.Address ||
			row.ExpectStatus != e.s.ExpectStatus || row.ExpectText != e.s.ExpectText
	}

	if fresh {
		e = &entry{at: -1, hours: parseHours(row.Live.Hours)}
		e.today = resume(day, e.hours, now)
		e.s.Live = row.Live
		e.s.Live.Hours = ""
		e.saveAt = slot(e.key(), saveEvery, now)
		r.entries[row.ID] = e
	}

	live := e.s.Live
	e.s = row
	e.s.Live, e.round = live, round

	if fresh {
		e.saveAt = slot(e.key(), saveEvery, now)
	}

	if (e.site == nil) != (row.Address == "") || (e.site != nil && e.site.address != row.Address) {
		r.detach(e)
		r.attach(e)
	}

	r.settle(e, now)

	return anew
}

func (r *Runner) attach(e *entry) {
	if e.s.Address == "" {
		return
	}

	s := r.sites[e.s.Address]
	if s == nil {
		s = &site{address: e.s.Address, domain: domainOf(e.s.Address)}
		r.sites[s.address] = s
	}

	s.watchers = append(s.watchers, e)
	e.site, r.sum = s, load{}
}

func (r *Runner) detach(e *entry) {
	s := e.site
	if s == nil {
		return
	}

	s.watchers = slices.DeleteFunc(s.watchers, func(w *entry) bool { return w == e })
	if len(s.watchers) == 0 && r.sites[s.address] == s {
		delete(r.sites, s.address)
	}

	e.site, r.sum = nil, load{}
}

func (r *Runner) forget(e *entry) {
	e.gone = true
	r.leave(e)
	r.detach(e)
}

// settle works out what a service's row, its team's plan and its owner allow
// now, and when it is checked. The plan is asked here, at run time, and not
// only when the service was saved: a team that went back to Free keeps its
// rows, and only what Free includes runs, no faster than Free allows.
func (r *Runner) settle(e *entry, now time.Time) {
	lim := r.o.Limits(e.s.Plan)

	pos := e.s.Position
	if !lim.Models {
		pos = e.s.ServicePosition
	}

	before, idle, owned := e.every, e.idle(), e.owned

	e.off = !e.s.PausedAt.IsZero() || (lim.Services >= 0 && pos > lim.Services)

	if e.site == nil {
		// A ping costs us next to nothing, so no plan makes it slower.
		e.every, e.refused, e.owned = max(time.Duration(e.s.EveryS)*time.Second, time.Minute), false, false
	} else {
		e.every = max(time.Duration(e.s.EveryS)*time.Second, lim.Fastest, time.Minute)
		e.refused = r.no.CoversAddress(e.site.address)
		_, e.owned = r.owned[e.s.TeamID][e.site.domain]
	}

	if before == e.every && idle == e.idle() && owned == e.owned {
		return
	}

	r.sum = load{}

	if idle && before != 0 && !e.idle() && e.site != nil && e.s.PausedAt.IsZero() {
		// Nobody looked while its plan or its owner left it out: that time is
		// neither a failure nor part of a streak.
		id, team, last := e.s.ID, e.s.TeamID, later(e.s.Live.LastAt, e.s.Live.Since)
		e.s.Live, e.dirty = store.ServiceLive{LastAt: e.s.Live.LastAt}, true
		e.untold, e.owed = time.Time{}, time.Time{}
		r.enqueue(e, now)
		r.outbox = append(r.outbox, func(ctx context.Context) error {
			return r.o.Repo.CutServiceOutages(ctx, team, []uint64{id}, last)
		})
	}

	if e.site == nil && before != 0 && before != e.every && State(e.s.Live.State) == Answering {
		// Another interval counts from now: the last ping was sent under the
		// old one.
		e.s.Live.FirstFail, e.dirty = now, true
		r.enqueue(e, now)
	}

	switch {
	case e.idle():
		r.leave(e)
	case e.running:
		// It is given its next time when the answer is in.
	default:
		r.start(e, now)
	}
}

// start gives a service its first time after it was read, or after its
// interval changed or it runs again.
func (r *Runner) start(e *entry, now time.Time) {
	l := e.s.Live

	if e.site == nil {
		// After a start they wait until all are read: see expectAll.
		if !r.loaded.IsZero() {
			r.expect(e, now, now)
		}

		return
	}

	switch {
	case l.LastAt.IsZero():
		e.free = true
		r.wait(e, now)
	case l.Fails > 0 || l.Oks > 0:
		// In the middle of a second look: it goes on where it was.
		e.free = true

		if at := l.LastAt.Add(RetryEvery); at.After(now) {
			r.wait(e, at)
		} else {
			r.wait(e, now.Add(place(e.key(), RetryEvery/2)))
		}
	case now.Sub(l.LastAt) >= e.every:
		// Overdue after a stop, and maybe all of them are: spread.
		r.wait(e, slot(e.site.address, min(e.every, spread(now.Sub(l.LastAt)-e.every)), now))
	default:
		r.wait(e, r.turn(e, now))
	}
}

// spread is the time over which services this late are asked: about twice as
// long as we were away, so that a restart costs nobody a check, and a long
// stop does not have us ask everybody at once.
func spread(late time.Duration) time.Duration {
	w := 10 * time.Second
	for w < 2*late && w < catchUp {
		w *= 2
	}

	return min(w, catchUp)
}

func domainOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}

	d, _ := netguard.Domain(u.Hostname())

	return d
}

// restart makes services start over: no state, no streak, due now. Their
// counts and the time of the last check stay.
func (r *Runner) restart(ids []uint64) {
	now := r.o.Now()

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, id := range ids {
		e := r.entries[id]
		if e == nil {
			continue
		}

		e.s.Live = store.ServiceLive{LastAt: e.s.Live.LastAt}
		e.untold, e.owed, e.giving, e.dirty = time.Time{}, time.Time{}, false, true
		r.enqueue(e, now)

		// After a failure of it that is still to be written: it is over too.
		team := e.s.TeamID
		r.outbox = append(r.outbox, func(ctx context.Context) error {
			return r.o.Repo.CutServiceOutages(ctx, team, []uint64{id}, now)
		})

		switch {
		case e.idle() || e.running:
		case e.site == nil:
			r.expect(e, now, now)
		default:
			e.free = true
			r.wait(e, now)
		}
	}
}
