package sites

import (
	"context"
	"hash/fnv"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// How often a site is checked.
const (
	BusyEvery = 5 * time.Minute  // opened in the last 7 days, or confirmed by its owner
	HourEvery = time.Hour        // every other one
	PageEvery = 10 * time.Minute // a status page

	workers     = 8
	tickEvery   = 2 * time.Second
	flushEvery  = 5 * time.Minute
	retryFilter = time.Hour

	// While a new version starts, the one before it still writes.
	catchUpFor = 15 * time.Minute
	// rereadAfter is when the review list is read once more.
	rereadAfter = 5 * time.Minute
)

// KeepDays is how many days of a site its page shows, and are kept.
const KeepDays = 90

// Event is a change people asked to be told about.
type Event struct {
	Kind     string // SiteDown, SiteUp or SiteUnclear
	SiteID   uint32
	OutageID uint64
	Host     string
	Official bool // read from its status page, not by our own check
	State    State
	Worst    State // of this time of trouble so far
	Worse    bool  // SiteDown again: the trouble goes on and got worse
	Switched bool  // SiteUnclear: our own check ended, as its owner showed us its status page
	Reason   string
	Since    time.Time // when the trouble began
	At       time.Time // when this happened
}

// The kinds of Event, as webhooks name them.
const (
	SiteDown    = "site.down"
	SiteUp      = "site.up"
	SiteUnclear = "site.unclear"
)

// Run checks sites and answers submissions until ctx ends.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup

	for range submitters {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case j := <-s.queue:
					s.work(ctx, j)
				}
			}
		})
	}

	due := make(chan *site)

	for range workers {
		wg.Go(func() {
			for st := range due {
				s.check(ctx, st)
			}
		})
	}

	t := time.NewTicker(tickEvery)
	defer t.Stop()

	var minute, flushed time.Time

	flushed = s.now()
	began := flushed

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-t.C:
		}

		now := s.now()

		for _, st := range s.dueNow(now) {
			select {
			case due <- st:
			case <-ctx.Done():
				break loop
			}
		}

		if m := now.Truncate(time.Minute); !m.Equal(minute) {
			minute = m

			if now.Sub(began) < catchUpFor {
				s.catchUp(ctx)
			}

			s.tidy(ctx, now)
		}

		if now.Sub(flushed) >= flushEvery {
			flushed = now

			s.Flush(ctx)
		}
	}

	close(due)
	wg.Wait()
}

// catchUp takes in what another copy of the program has written since this one
// read the database: owners' answers, and pages that came or went.
func (s *Service) catchUp(ctx context.Context) {
	read := s.now()

	nos, err := s.o.Repo.SiteNos(ctx)
	if err != nil {
		s.o.Errorf("sites: what owners said could not be read again: %v", err)

		return
	}

	rows, err := s.o.Repo.LoadSites(ctx)
	if err != nil {
		s.o.Errorf("sites: the pages could not be read again: %v", err)

		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.ready {
		return
	}

	for host, source := range nos {
		if _, ok := s.nos[host]; !ok {
			s.nos[host] = source
		}
	}

	there := make(map[uint32]bool, len(rows))
	added := false

	for _, r := range rows {
		there[r.ID] = true

		if s.sites[r.Host] == nil {
			s.sites[r.Host] = &site{Site: r, h: health{State: State(r.State), Since: r.StateSince, worst: State(r.State)}, due: read.Add(spread(r.Host, BusyEvery))}
			delete(s.results, r.Host)

			added = true
		}
	}

	for host, st := range s.sites {
		if !there[st.ID] && st.CreatedAt.Before(read) {
			s.drop(host)
		}
	}

	if added {
		s.rank(read)
	}
}

// rereads are when, after the start, the review list is read again.
var rereads = [...]time.Duration{rereadAfter, catchUpFor}

// readReviewsAgain reads the review list again, some minutes after the start,
// and takes in what another copy of the program has written since.
func (s *Service) readReviewsAgain(ctx context.Context, now time.Time) {
	s.mu.Lock()
	due := s.ready && s.reread < len(rereads) && now.Sub(s.loaded) >= rereads[s.reread]
	s.mu.Unlock()

	if !due {
		return
	}

	rows, err := s.o.Repo.SiteReviews(ctx)
	if err != nil {
		s.o.Errorf("sites: the review list could not be read again: %v", err)

		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.reread++

	for i := range rows {
		k := reviewKey{rows[i].Host, rows[i].Why}

		if was := s.reviews[k]; newer(was, &rows[i]) {
			s.reviews[k] = &rows[i]
			delete(s.results, k.host)
		}
	}
}

// newer reports whether an entry as another copy stored it says more than ours:
// it is new, was closed or opened again there, or waits for something else.
// What waits for a person goes on waiting.
func newer(was, there *store.SiteReview) bool {
	switch {
	case was == nil:
		return true
	case !there.ClosedAt.IsZero():
		return was.ClosedAt.IsZero()
	case !was.ClosedAt.IsZero():
		return there.CreatedAt.After(was.ClosedAt)
	}

	return there.Said != was.Said && was.Said != waitOwner
}

// dueNow picks the sites whose turn it is, the longest overdue first, and
// marks them as running.
func (s *Service) dueNow(now time.Time) []*site {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.ready {
		return nil
	}

	var out []*site

	for _, st := range s.sites {
		if !st.running && st.StoppedAt.IsZero() && !st.due.After(now) {
			out = append(out, st)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].due.Before(out[j].due) })

	// What is left over is still due at the next tick.
	out = out[:min(len(out), 4*workers)]
	for _, st := range out {
		st.running = true
	}

	return out
}

// every is the usual interval of a site. The lock is held.
func (s *Service) every(st *site) time.Duration {
	switch {
	case st.Source == store.SiteOfficial:
		return PageEvery
	case st.busy:
		return BusyEvery
	}

	return HourEvery
}

// rank decides which sites are checked often: those an owner confirmed, then those
// opened last, MaxBusy at most. The lock is held.
func (s *Service) rank(now time.Time) {
	var list []*site

	for _, st := range s.sites {
		st.busy = false

		if st.Source == store.SiteOwn && st.StoppedAt.IsZero() && s.used(st, now) {
			list = append(list, st)
		}
	}

	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if x, y := a.owned(), b.owned(); x != y {
			return x
		}

		if !a.OpenedOn.Equal(b.OpenedOn) {
			return a.OpenedOn.After(b.OpenedOn)
		}

		return a.ID < b.ID
	})

	for _, st := range list[:min(len(list), MaxBusy)] {
		st.busy = true

		// One that was checked hourly until now starts at its new pace.
		if soon := now.Add(BusyEvery); st.h.State != NotAnswering && st.due.After(soon) {
			st.due = soon
		}
	}
}

// spread is a fixed place of a host inside an interval.
func spread(host string, every time.Duration) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(host))

	return time.Duration(h.Sum32()%uint32(every/time.Second)) * time.Second
}

// check asks one site once and applies what it says.
func (s *Service) check(ctx context.Context, st *site) {
	s.mu.Lock()
	host, ask, own, address, format := st.Host, st.CheckHost, st.Source == store.SiteOwn, st.StatusURL, st.Format
	// An owner's no is read before every check, whenever it was said.
	stop := s.said(host) != ""
	// The no can be that of whoever runs the status page.
	lost := !own && s.said(hostOf(address)) != ""
	s.mu.Unlock()

	switch {
	case stop:
		s.remove(ctx, st)

		return
	case lost:
		s.ownCheck(ctx, st)

		return
	}

	var (
		change Change
		at     time.Time
		reason string
		took   time.Duration
		r      Reading
		heard  State
	)

	if own {
		a := s.o.Asker.Get(ctx, "https://"+ask+"/", netguard.Ask{})
		r, reason = reading(a)
		took = a.Took
	} else {
		heard = s.readPage(ctx, address, format)
	}

	if ctx.Err() != nil {
		s.mu.Lock()
		st.running = false
		s.mu.Unlock()

		return
	}

	now := s.now()
	trusted := s.o.Trusted(now)

	s.mu.Lock()

	// Its source changed while it was asked: the answer is to another question.
	if own != (st.Source == store.SiteOwn) || !own && address != st.StatusURL {
		st.running = false
		s.mu.Unlock()

		return
	}

	st.running, st.last = false, now

	if own {
		change, at = st.h.see(r, now, trusted)

		// A failure that may be our own is not held against the site.
		if r != DidFail || trusted {
			st.count(r, took, now)
		}

		if r == DidFail && trusted {
			st.why = reason
		}
	} else {
		change, at = st.h.hear(heard, now, trusted)
	}

	if change != NoChange {
		st.State, st.StateSince, st.dirty = uint8(st.h.State), st.h.Since, true
		delete(s.pages, host)
	}

	if st.Fails != st.h.fails {
		st.Fails = min(st.h.fails, 255)
	}

	st.due = now.Add(st.h.wait(s.every(st), now))
	state, outage, owed, began := st.h.State, st.outage, st.owed, st.began
	worse := Event{Kind: SiteDown, SiteID: st.ID, OutageID: outage, Host: host, Official: !own, State: state, Worst: state, Worse: true,
		Reason: state.Slug(), Since: began, At: now}
	s.mu.Unlock()

	switch change {
	case Began:
		if !own {
			reason = state.Slug()
		}

		s.begin(ctx, st, at, reason, true)
	case Worsened:
		if outage != 0 {
			// The worst of it is what the record keeps.
			if err := s.o.Repo.WorsenSiteOutage(ctx, outage, state.Slug()); err != nil {
				s.o.Errorf("sites: an outage could not be saved: %v", err)
			}

			s.o.Alert(worse)
		}
	case Ended, EndedUnseen:
		s.end(ctx, st, outage, at, change == Ended)
	default:
		// The beginning could not be written then.
		if owed && state.Bad() {
			if !own {
				reason = state.Slug()
			}

			s.begin(ctx, st, began, reason, true)
		}
	}

	if change != NoChange {
		s.save(ctx, st)
	}
}

// ownCheck puts our own check in place of a status page that we are not to
// read. What the page said last is not known to go on.
func (s *Service) ownCheck(ctx context.Context, st *site) {
	now := s.now()

	s.mu.Lock()
	outage := st.outage
	ended := Event{Kind: SiteUnclear, SiteID: st.ID, OutageID: outage, Host: st.Host, Official: true, Worst: st.h.worst, Since: st.began, At: now}
	st.outage, st.owed, st.running = 0, false, false
	st.Source, st.StatusURL, st.Format = store.SiteOwn, "", ""
	st.h = health{State: Unknown, Since: now}
	st.State, st.StateSince, st.Fails, st.due = uint8(Unknown), now, 0, now
	delete(s.pages, st.Host)
	s.mu.Unlock()

	if outage != 0 {
		s.close(ctx, outage, now)
		s.o.Alert(ended)
	}

	s.save(ctx, st)
}

// begin records a time of trouble and tells who asked, unless it was there
// before we first looked.
func (s *Service) begin(ctx context.Context, st *site, since time.Time, reason string, tell bool) {
	id, err := s.o.Repo.BeginSiteOutage(ctx, st.ID, since, reason)
	if err != nil {
		s.o.Errorf("sites: an outage could not be saved: %v", err)
	}

	s.mu.Lock()
	st.outage, st.began, st.owed, s.broken[st.ID] = id, since, id == 0 && tell, true
	delete(s.pages, st.Host)
	ev := Event{Kind: SiteDown, SiteID: st.ID, OutageID: id, Host: st.Host, Official: st.Source == store.SiteOfficial,
		State: st.h.State, Worst: st.h.State, Reason: reason, Since: since, At: s.now()}
	s.mu.Unlock()

	// An alert is told apart by its outage: without one it could go twice.
	if tell && id != 0 {
		s.o.Alert(ev)
	}
}

func (s *Service) end(ctx context.Context, st *site, outage uint64, at time.Time, seen bool) {
	s.mu.Lock()
	st.owed = false
	s.mu.Unlock()

	if outage == 0 {
		return
	}

	s.close(ctx, outage, at)

	kind := SiteUp
	if !seen {
		kind = SiteUnclear
	}

	s.mu.Lock()
	st.outage = 0
	delete(s.pages, st.Host)
	ev := Event{Kind: kind, SiteID: st.ID, OutageID: outage, Host: st.Host, Official: st.Source == store.SiteOfficial,
		State: st.h.State, Worst: st.h.worst, Since: st.began, At: at}
	s.mu.Unlock()

	s.o.Alert(ev)
}

// close writes the end of an outage, now or at a later flush.
func (s *Service) close(ctx context.Context, outage uint64, at time.Time) {
	if err := s.o.Repo.EndSiteOutage(ctx, outage, at); err != nil {
		s.o.Errorf("sites: the end of an outage could not be saved: %v", err)

		s.mu.Lock()
		s.unended = append(s.unended, store.SiteOutage{ID: outage, EndedAt: at})
		s.mu.Unlock()
	}
}

// save writes a site's row. The row is copied when its turn has come, so what
// is written last is what was true last.
func (s *Service) save(ctx context.Context, st *site) {
	st.saving.Lock()
	defer st.saving.Unlock()

	s.mu.Lock()
	row := st.Site
	st.dirty = false
	s.mu.Unlock()

	if err := s.o.Repo.SaveSite(ctx, row); err != nil {
		s.o.Errorf("sites: a site could not be saved: %v", err)

		s.mu.Lock()
		st.dirty = true
		s.mu.Unlock()
	}
}

// Flush writes what is only in memory: the counts of the days and the rows
// that changed. It runs every few minutes and once more at the end.
func (s *Service) Flush(ctx context.Context) {
	var (
		days  []store.SiteDay
		dirty []*site
		from  []*day
	)

	s.mu.Lock()

	for _, st := range s.sites {
		for _, d := range st.days {
			if d != nil && d.dirty {
				days, from = append(days, d.row(st.ID)), append(from, d)
				d.dirty = false
			}
		}

		if st.dirty {
			dirty = append(dirty, st)
		}
	}
	unended := s.unended
	s.unended = nil
	s.mu.Unlock()

	for _, o := range unended {
		s.close(ctx, o.ID, o.EndedAt)
	}

	if err := s.o.Repo.SaveSiteDays(ctx, days); err != nil {
		s.o.Errorf("sites: the days could not be saved: %v", err)

		s.mu.Lock()
		for _, d := range from {
			d.dirty = true
		}
		s.mu.Unlock()
	}

	for _, st := range dirty {
		s.save(ctx, st)
	}
}

// tidy runs once a minute: it stops and removes what nobody uses, looks at
// each site's name and robots.txt once a day, those that stopped included,
// lets held names lapse and asks the filter again about names it did not answer
// for. It looks again at pages that were reported. A report is not settled by
// time: what that look leaves open waits for a person.
func (s *Service) tidy(ctx context.Context, now time.Time) {
	s.readReviewsAgain(ctx, now)

	var (
		gone, sweep []*site
		ended       []uint64
		old         []store.SiteReview
		retry       []string
		again       []job
	)

	today := now.Truncate(24 * time.Hour)
	c := s.o.Catalog()

	s.mu.Lock()

	if !s.ready {
		s.mu.Unlock()

		return
	}

	for _, st := range s.sites {
		stopped := !st.StoppedAt.IsZero()

		switch {
		case s.said(st.Host) != "", stopped && now.Sub(st.StoppedAt) >= goneAfter:
			gone = append(gone, st)

			continue
		case stopped:
		case st.h.State == NotAnswering && now.Sub(st.h.Since) >= giveUp,
			!st.owned() && now.Sub(st.OpenedOn) >= giveUp+24*time.Hour:
			st.StoppedAt, st.dirty = now, true
			delete(s.pages, st.Host)

			// A failure nobody watches any more ends in our record here.
			if st.outage != 0 {
				ended = append(ended, st.outage)
				st.outage = 0
			}

			st.owed = false

			continue
		}

		// The name and robots.txt, once a day, each site at its own minute.
		if st.SweptOn.Before(today) && now.Sub(today) >= spread(st.Host, 24*time.Hour) {
			st.SweptOn, st.dirty = today, true
			sweep = append(sweep, st)
		}

		// A status page nobody could read for a week gives way to our check.
		if !stopped && st.Source == store.SiteOfficial && st.h.State == PageUnread && now.Sub(st.h.Since) >= unreadAfter {
			st.Source, st.h, st.dirty = store.SiteOwn, health{State: Unknown, Since: now}, true
			st.State, st.StateSince, st.due = uint8(Unknown), now, now
			delete(s.pages, st.Host)
		}
	}

	var orphans, moot []*store.SiteReview

	for k, v := range s.reviews {
		if !v.ClosedAt.IsZero() {
			if v.Verdict == store.VerdictLapsed && now.Sub(v.ClosedAt) >= lapsedFor {
				old = append(old, *v)
			}

			continue
		}

		if k.why == store.ReviewReport {
			switch {
			case s.said(k.host) != "" || c.ServiceAt(k.host) != nil:
				moot = append(moot, v)
			case s.sites[k.host] == nil:
				orphans = append(orphans, v)
			case s.looked[k.host] != v.N:
				again = append(again, job{host: k.host, system: true, report: true})
			}

			continue
		}

		// Somebody said that it fits, before we read whole pages ourselves.
		if k.why == store.ReviewFit && v.Said != waitUnsure {
			again = append(again, job{host: k.host, system: true, whole: true})

			continue
		}

		if end := s.lapses(v); !end.IsZero() && !now.Before(end) {
			old = append(old, *v)

			continue
		}

		if v.Said == waitFilter && now.Sub(s.retried[k.host]) >= retryFilter && now.Sub(v.CreatedAt) >= retryFilter/4 {
			retry = append(retry, k.host)
		}
	}

	for h := range s.retried {
		if now.Sub(s.retried[h]) > 24*time.Hour {
			delete(s.retried, h)
		}
	}

	for h := range s.looked {
		if v := s.reviews[reviewKey{h, store.ReviewReport}]; v == nil || !v.ClosedAt.IsZero() {
			delete(s.looked, h)
		}
	}

	for h, p := range s.pages {
		if now.Sub(p.at) > pageFor {
			delete(s.pages, h)
		}
	}

	// A page has one report, so those on pages that are there are no more than
	// the pages. Of pages that are gone the latest are kept.
	slices.SortFunc(orphans, func(a, b *store.SiteReview) int { return b.CreatedAt.Compare(a.CreatedAt) })

	if len(orphans) > MaxOpen {
		moot = append(moot, orphans[MaxOpen:]...)
	}

	s.rank(now)
	s.mu.Unlock()

	// Yesterday's counts go also on a day nobody comes.
	s.tally.places("", now)

	for _, v := range moot {
		s.forget(ctx, v.Host, store.ReviewReport)
	}

	for _, id := range ended {
		s.close(ctx, id, now)
	}

	for _, st := range gone {
		s.remove(ctx, st)
	}

	for _, v := range old {
		if v.Verdict == store.VerdictLapsed {
			s.forget(ctx, v.Host, v.Why)

			continue
		}

		s.lapse(ctx, v)
	}

	for _, j := range again {
		if len(s.queue) >= queueDepth/2 {
			break
		}

		s.mu.Lock()
		queued := false

		select {
		case s.queue <- j:
			queued = true

			if v := s.reviews[reviewKey{j.host, store.ReviewReport}]; j.report && v != nil {
				s.looked[j.host] = v.N
			}
		default:
		}
		s.mu.Unlock()

		// The answer takes the place of the entry.
		if queued && j.whole {
			s.forgetClaim(ctx, j.host)
		}
	}

	// Sweeping asks two other servers for each site: it runs beside the
	// checks, a few at a time, and never holds them up.
	if len(sweep) > 0 {
		go s.sweep(ctx, sweep)
	}

	// The longest waiting first, and half of the queue is left to visitors.
	slices.SortFunc(retry, func(a, b string) int { return s.retriedAt(a).Compare(s.retriedAt(b)) })

	for _, host := range retry {
		if len(s.queue) >= queueDepth/2 {
			break
		}

		s.mu.Lock()
		select {
		case s.queue <- job{host: host, system: true}:
			s.retried[host] = now
		default:
		}
		s.mu.Unlock()
	}
}

// retriedAt is when a held name was last asked about again.
func (s *Service) retriedAt(host string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.retried[host]
}

// sweep looks at the names and robots.txt of tracked sites.
func (s *Service) sweep(ctx context.Context, list []*site) {
	for _, st := range list {
		if ctx.Err() != nil {
			return
		}

		// No answer from the filter says nothing against a site we have.
		if s.filter(ctx, st.Host) == filterHarmful {
			s.remove(ctx, st)

			continue
		}

		if refused, _ := s.refusedByRobots(ctx, st.CheckHost); refused {
			s.no(ctx, st.Host, store.OptOutRobots)
		}
	}
}

// settle closes an entry of the review list.
func (s *Service) settle(ctx context.Context, host, why, verdict string) {
	now := s.now()

	if err := s.o.Repo.SettleSiteReview(ctx, host, why, verdict, now); err != nil {
		s.o.Errorf("sites: the review list could not be written: %v", err)

		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	k := reviewKey{host, why}

	v := s.reviews[k]
	if v == nil {
		v = &store.SiteReview{Host: host, Why: why, CreatedAt: now}
		s.reviews[k] = v
	}

	v.ClosedAt, v.Verdict = now, verdict
	delete(s.results, host)
}

// lapse closes a held name that nobody showed to be theirs in time, if it
// still waits as it did when it was read.
func (s *Service) lapse(ctx context.Context, was store.SiteReview) {
	now := s.now()

	closed, err := s.o.Repo.LapseSiteReview(ctx, was.Host, was.Why, was.Said, now)
	if err != nil {
		s.o.Errorf("sites: the review list could not be written: %v", err)
	}

	if !closed {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if v := s.reviews[reviewKey{was.Host, was.Why}]; v != nil && v.ClosedAt.IsZero() && v.Said == was.Said {
		v.ClosedAt, v.Verdict = now, store.VerdictLapsed
		delete(s.results, was.Host)
	}
}

// day is one UTC day of one site.
type day struct {
	on        time.Time
	checks    int
	answered  int
	noReading int
	hours     [24][2]uint8 // checks that gave a reading, and answers
	took      []uint32     // milliseconds, for the median
	dirty     bool
}

// today returns the day of now, moving the pair on. The caller holds the lock
// or owns the site.
func (st *site) today(now time.Time) *day {
	on := now.UTC().Truncate(24 * time.Hour)

	if d := st.days[1]; d != nil {
		if d.on.Equal(on) {
			return d
		}

		// Yesterday's times are not needed once the day is over.
		d.took = slices.Clip([]uint32{uint32(max(d.median(), 0))})
		st.days[0] = d

		if d.answered == 0 {
			d.took = nil
		}
	}

	st.days[1] = &day{on: on}

	return st.days[1]
}

// count adds one check to its day.
func (st *site) count(r Reading, took time.Duration, now time.Time) {
	d := st.today(now)
	h := &d.hours[now.UTC().Hour()]
	d.checks++
	d.dirty = true

	if r == NoReading {
		d.noReading++

		return
	}

	if h[0] < 255 {
		h[0]++
	}

	if r != DidAnswer {
		return
	}

	d.answered++

	if h[1] < 255 {
		h[1]++
	}

	d.took = append(d.took, uint32(took/time.Millisecond))
}

// median is the middle answer time of the day in milliseconds, or -1.
func (d *day) median() int {
	if len(d.took) == 0 {
		return -1
	}

	s := slices.Clone(d.took)
	slices.Sort(s)

	return int(s[len(s)/2])
}

func (d *day) row(id uint32) store.SiteDay {
	b := make([]byte, 0, 48)
	for _, h := range d.hours {
		b = append(b, h[0], h[1])
	}

	return store.SiteDay{SiteID: id, Day: d.on, Checks: d.checks, Answered: d.answered, NoReading: d.noReading, MedianMS: d.median(), Hours: b}
}

// take puts a stored day back in memory. The median stands for the answers
// counted before the restart.
func (st *site) take(v store.SiteDay, now time.Time) {
	d := &day{on: v.Day, checks: v.Checks, answered: v.Answered, noReading: v.NoReading}

	for i := range d.hours {
		if 2*i+1 < len(v.Hours) {
			d.hours[i] = [2]uint8{v.Hours[2*i], v.Hours[2*i+1]}
		}
	}

	if v.MedianMS >= 0 {
		for range min(v.Answered, 300) {
			d.took = append(d.took, uint32(v.MedianMS))
		}
	}

	switch today := now.UTC().Truncate(24 * time.Hour); {
	case d.on.Equal(today):
		st.days[1] = d
	case d.on.Equal(today.Add(-24 * time.Hour)):
		st.days[0] = d

		if st.days[1] == nil {
			st.days[1] = &day{on: today}
		}
	}
}

// last24 adds up the last 24 hours, the hour in progress included.
func (st *site) last24(now time.Time) (checks, answered int) {
	hour := now.UTC().Truncate(time.Hour)

	for _, d := range st.days {
		if d == nil {
			continue
		}

		for i, h := range d.hours {
			if at := d.on.Add(time.Duration(i) * time.Hour); !at.After(hour) && hour.Sub(at) < 24*time.Hour {
				checks += int(h[0])
				answered += int(h[1])
			}
		}
	}

	return checks, answered
}
