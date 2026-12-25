package myservices

import (
	"cmp"
	"container/heap"
	"hash/fnv"
	"slices"
	"time"
)

// When a service is checked.
//
// Each address has a place of its own in the interval, worked out from the
// address alone: a hash of it, modulo the interval. So ten thousand services
// are spread evenly over their five minutes with nobody keeping a list of
// places, a restart changes nothing about it, and everybody who watches one
// address is due at the same moment, which makes one call do for all of them.
//
// What waits is a heap by time: a round looks at the services that are due
// and at no other.

// place is where in an interval an address or a number is checked or saved.
func place(key string, every time.Duration) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))

	return time.Duration(h.Sum64()%uint64(every/time.Millisecond)) * time.Millisecond
}

// slot is the first time after t at the key's place in the interval.
func slot(key string, every time.Duration, t time.Time) time.Time {
	at := place(key, every)
	since := time.Duration(t.UnixMilli()) * time.Millisecond % every

	wait := at - since
	if wait <= 0 {
		wait += every
	}

	return t.Truncate(time.Millisecond).Add(wait)
}

// queue is the heap of the services by the time to look at them again.
type queue []*entry

func (q queue) Len() int           { return len(q) }
func (q queue) Less(i, j int) bool { return q[i].next.Before(q[j].next) }

func (q queue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].at, q[j].at = i, j
}

func (q *queue) Push(x any) {
	e := x.(*entry)
	e.at = len(*q)
	*q = append(*q, e)
}

func (q *queue) Pop() any {
	old := *q
	e := old[len(old)-1]
	old[len(old)-1] = nil
	*q = old[:len(old)-1]
	e.at = -1

	return e
}

// wait puts a service in the queue, or moves it there. due is when its check
// was promised, and what its lateness is counted from.
func (r *Runner) wait(e *entry, due time.Time) {
	e.due = due
	r.look(e, due)
}

// look sets when a service is looked at again, and leaves its lateness.
func (r *Runner) look(e *entry, at time.Time) {
	e.next = at

	if e.at >= 0 {
		heap.Fix(&r.queue, e.at)
	} else {
		heap.Push(&r.queue, e)
	}
}

func (r *Runner) leave(e *entry) {
	if e.at >= 0 {
		heap.Remove(&r.queue, e.at)
	}
}

// site is one address, whoever watches it.
type site struct {
	address, domain string
	watchers        []*entry
	busy            bool // it is being asked
}

// flight is one call and the services it is for.
type flight struct {
	site *site
	team uint64
	slow bool
	// asked are the watchers with their settings as they were when it left.
	asked []asked
	body  bool
}

// due takes what is to be asked now. It gives each team a turn before any
// team gets a second one, the longest waiting first; what finds no room waits
// in r.ready, and stays due.
func (r *Runner) take(now time.Time) []*flight {
	for len(r.queue) > 0 && !r.queue[0].next.After(now) {
		r.ready = append(r.ready, heap.Pop(&r.queue).(*entry))
	}

	r.refill(now)

	r.behind = 0

	if len(r.ready) == 0 {
		return nil
	}

	if r.busy >= AtOnce || r.tokens < 1 {
		// No room for anybody: whose turn it is can wait too.
		for _, e := range r.ready {
			if !e.idle() {
				r.behind = max(r.behind, now.Sub(e.due))
			}
		}

		return nil
	}

	for d, s := range r.starts {
		if s = recent(s, now); len(s) == 0 {
			delete(r.starts, d)
		} else {
			r.starts[d] = s
		}
	}

	r.line()

	var (
		out  []*flight
		left = r.ready[:0]
	)

	for _, e := range r.ready {
		switch {
		case e.gone || e.idle() || e.running || e.at >= 0:
			// Removed, paused, or on its way with somebody else's call.
			continue
		case e.site == nil:
			r.missed(e, now)

			continue
		case e.site.busy || r.busy >= AtOnce || r.tokens < 1,
			e.slow && r.slowBusy >= AtOnce/2, r.teams[e.s.TeamID] >= TeamAtOnce:
			r.behind = max(r.behind, now.Sub(e.due))
			left = append(left, e)

			continue
		}

		// A team that proved the domain is its own is not held to the cap,
		// and does not use up anybody else's share of it.
		if !e.owned {
			if s := r.starts[e.site.domain]; len(s) >= PerDomain {
				r.look(e, s[0].Add(time.Minute))

				continue
			}

			r.starts[e.site.domain] = append(r.starts[e.site.domain], now)
		}

		out = append(out, r.leaves(e, now))
	}

	clear(r.ready[len(left):])
	r.ready = left

	return out
}

// line orders what is ready: first everybody's longest waiting one, then
// everybody's second.
func (r *Runner) line() {
	slices.SortFunc(r.ready, func(a, b *entry) int { return cmp.Or(a.due.Compare(b.due), cmp.Compare(a.s.ID, b.s.ID)) })

	if len(r.ready) <= AtOnce-r.busy && r.tokens >= float64(len(r.ready)) {
		return
	}

	n := make(map[uint64]int, len(r.ready))
	for _, e := range r.ready {
		e.turn = n[e.s.TeamID]
		n[e.s.TeamID]++
	}

	slices.SortStableFunc(r.ready, func(a, b *entry) int { return cmp.Compare(a.turn, b.turn) })
}

// leaves starts the call for a service, and takes everybody along who waits
// for the same address.
func (r *Runner) leaves(e *entry, now time.Time) *flight {
	f := &flight{site: e.site, team: e.s.TeamID, slow: e.slow}
	f.site.busy = true

	for _, w := range f.site.watchers {
		if w != e && (w.idle() || w.running || w.due.After(now)) {
			continue
		}

		r.leave(w)
		w.running = true
		f.asked = append(f.asked, asked{w, w.s.ExpectStatus, w.s.ExpectText})
		f.body = f.body || w.s.ExpectText != ""
	}

	r.busy++
	r.tokens--
	r.teams[f.team]++

	if f.slow {
		r.slowBusy++
	}

	return f
}

func (r *Runner) lands(f *flight) {
	f.site.busy = false
	r.busy--

	if r.teams[f.team]--; r.teams[f.team] <= 0 {
		delete(r.teams, f.team)
	}

	if f.slow {
		r.slowBusy--
	}
}

// refill lets time give back the room for calls that MaxStarts takes.
func (r *Runner) refill(now time.Time) {
	if !r.filled.IsZero() {
		r.tokens = min(AtOnce, r.tokens+max(0, now.Sub(r.filled).Seconds())*MaxStarts)
	}

	r.filled = now
}

func recent(s []time.Time, now time.Time) []time.Time {
	return slices.DeleteFunc(s, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
}

// ---- how much is asked of us ----

// load is what the running services ask for, in calls a minute.
type load struct {
	all    float64
	domain map[string]float64 // of those who have not shown it is theirs
}

func perMinute(every time.Duration) float64 {
	return float64(time.Minute) / float64(max(every, time.Minute))
}

// rate is how often a site is called for all who watch it: as often as the
// one who asks for it most. open leaves out those who own its domain.
func (s *site) rate(except uint64, open bool) float64 {
	most := 0.0

	for _, e := range s.watchers {
		if !e.idle() && e.s.ID != except && (!open || !e.owned) {
			most = max(most, perMinute(e.every))
		}
	}

	return most
}

// asks adds it all up, when something has changed since the last time.
func (r *Runner) asks() load {
	if r.sum.domain != nil {
		return r.sum
	}

	l := load{domain: map[string]float64{}}

	for _, s := range r.sites {
		l.all += s.rate(0, false)

		if n := s.rate(0, true); n > 0 {
			l.domain[s.domain] += n
		}
	}

	r.sum = l

	return l
}

// fits says whether a service at an address finds room beside what runs. id
// is the service itself where it is there already, and beside the calls a
// minute that the same step already asks of its domain.
func (r *Runner) fits(teamID, id uint64, address string, every time.Duration, beside float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	var (
		l            = r.asks()
		need, open   = perMinute(every), perMinute(every)
		domain       = domainOf(address)
		_, owned     = r.owned[teamID][domain]
		freed, freeO float64
	)

	if s := r.sites[address]; s != nil {
		need, open = max(0, need-s.rate(id, false)), max(0, open-s.rate(id, true))
	}

	if e := r.entries[id]; e != nil && e.site != nil {
		freed = e.site.rate(0, false) - e.site.rate(id, false)

		if e.site.domain == domain {
			freeO = e.site.rate(0, true) - e.site.rate(id, true)
		}
	}

	if need > freed && (l.all-freed+need > MaxPerMinute || r.behind > lateAt) {
		return ErrFull
	}

	if !owned && open > freeO && l.domain[domain]-freeO+beside+open > PerDomain {
		return ErrBusySite
	}

	return nil
}
