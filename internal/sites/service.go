// Package sites tracks the websites anyone may submit. A submitted site gets
// a page of its own if it is a Super Intelligence product or something such
// products run on. It is not a service of the catalog: our check of it says
// that a website responds, never that a product works, and nothing here
// touches a status, a figure or an incident of the catalog.
//
// Only the host of a site is kept. Who submitted it is not.
package sites

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Repo is the storage the service needs. *store.Store implements it.
type Repo interface {
	LoadSites(ctx context.Context) ([]store.Site, error)
	CreateSite(ctx context.Context, v store.Site) (uint32, error)
	SaveSite(ctx context.Context, v store.Site) error
	DeleteSite(ctx context.Context, id uint32) error
	SiteDaysSince(ctx context.Context, from time.Time) ([]store.SiteDay, error)
	SiteDaysOf(ctx context.Context, id uint32, from time.Time) ([]store.SiteDay, error)
	SaveSiteDays(ctx context.Context, days []store.SiteDay) error
	OpenSiteOutages(ctx context.Context, since time.Time) ([]store.SiteOutage, error)
	SiteOutagesOf(ctx context.Context, id uint32, from time.Time) ([]store.SiteOutage, error)
	SitesWithOutage(ctx context.Context) (map[uint32]bool, error)
	BeginSiteOutage(ctx context.Context, id uint32, at time.Time, reason string) (uint64, error)
	WorsenSiteOutage(ctx context.Context, outage uint64, reason string) error
	EndSiteOutage(ctx context.Context, outage uint64, at time.Time) error
	SiteReviews(ctx context.Context) ([]store.SiteReview, error)
	AskSiteReview(ctx context.Context, host, why, said string, now time.Time) error
	SettleSiteReview(ctx context.Context, host, why, verdict string, now time.Time) error
	LapseSiteReview(ctx context.Context, host, why, said string, now time.Time) (bool, error)
	ForgetSiteReviews(ctx context.Context, host string, whys ...string) error
	ForgetSiteClaim(ctx context.Context, host, keep string) error
	SiteFits(ctx context.Context) ([]string, error)
	AddSiteFit(ctx context.Context, domain string, now time.Time) error
	RemoveSiteFit(ctx context.Context, domain string) error
	SiteNos(ctx context.Context) (map[string]string, error)
	AddSiteNo(ctx context.Context, host, how string, now time.Time) error
	RemoveSiteNo(ctx context.Context, host string) error
}

var _ Repo = (*store.Store)(nil)

// Options build a Service.
type Options struct {
	Repo    Repo
	Catalog func() *catalog.Catalog
	Asker   Asker
	// TXT looks up the TXT records of a name, for owners.
	TXT func(ctx context.Context, name string) ([]string, error)
	// Max is how many sites are kept; 0 is MaxSites.
	Max int
	// Own are the hosts of this site: they cannot be tracked.
	Own []string
	// Secret is SESSION_SECRET. Without it nobody can prove to own a site.
	Secret string
	// Trusted reports whether a failed check can be the site's fault, and
	// not our own connection's.
	Trusted func(now time.Time) bool
	// Alert is told when a time of trouble begins and ends. It must not block.
	Alert func(Event)
	Now   func() time.Time
	// Errorf logs. No host is ever passed to it.
	Errorf func(format string, args ...any)
}

// Service holds every site in memory and checks them.
type Service struct {
	o     Options
	queue chan job
	tally tally

	mu     sync.Mutex
	ready  bool
	loaded time.Time // when it became ready
	reread int       // how often the review list has been read again
	sites  map[string]*site
	// results are the answers to submissions, for resultFor.
	results map[string]Result
	nos     map[string]string // host -> owner | robots
	fits    map[string]bool   // found to fit by a review
	listed  map[string]bool   // catalog/fits.yaml
	looks   looks
	reviews map[reviewKey]*store.SiteReview
	broken  map[uint32]bool // sites with an outage on record
	tries   Trial
	pages   map[string]cachedPage
	retried map[string]time.Time // held names whose filter was asked again
	looked  map[string]int       // reported pages looked at again, after how many reports
	unended []store.SiteOutage   // ends the database has not taken yet

	down map[string]time.Time // when who added a page took it down

	waiting map[sum]int // what each visitor has in the queue, or being looked at

	proofs chan struct{} // a place for each owner's proof being read
	// proving counts the proofs being read for each visitor.
	provingMu sync.Mutex
	proving   map[sum]int
	proof     *proof.Checker
}

type reviewKey struct{ host, why string }

// site is one site in memory.
type site struct {
	store.Site
	h       health
	outage  uint64    // the outage that goes on, or 0
	began   time.Time // when it began
	last    time.Time // the last check
	due     time.Time
	busy    bool // checked every BusyEvery
	running bool
	dirty   bool   // the row has something to save
	owed    bool   // a time of trouble began and is not in the database yet
	why     string // the reason of the last check that failed

	saving sync.Mutex // one save at a time

	days [2]*day // yesterday and today
}

// How long an answer to a submission is kept, and how deep the queue is.
const (
	resultFor  = 10 * time.Minute
	queueDepth = 20
	submitters = 2
)

// quoted is a value in the text of an error.
var quoted = regexp.MustCompile(`'[^']*'`)

// New builds the service. Nothing is checked before Load and Run.
func New(o Options) *Service {
	if o.Max <= 0 {
		o.Max = MaxSites
	}

	if o.Now == nil {
		o.Now = time.Now
	}

	if o.Trusted == nil {
		o.Trusted = func(time.Time) bool { return true }
	}

	if o.Alert == nil {
		o.Alert = func(Event) {}
	}

	if o.Errorf == nil {
		o.Errorf = func(string, ...any) {}
	}

	// The database quotes the value it refused, which can be a host.
	log := o.Errorf
	o.Errorf = func(format string, args ...any) {
		log("%s", quoted.ReplaceAllString(fmt.Sprintf(format, args...), "'…'"))
	}

	s := &Service{
		o: o, queue: make(chan job, queueDepth), sites: map[string]*site{}, results: map[string]Result{}, nos: map[string]string{},
		fits: map[string]bool{}, listed: map[string]bool{}, reviews: map[reviewKey]*store.SiteReview{},
		broken: map[uint32]bool{}, pages: map[string]cachedPage{}, retried: map[string]time.Time{}, looked: map[string]int{},
		down: map[string]time.Time{}, waiting: map[sum]int{},
		proofs: make(chan struct{}, maxProofs),
	}

	s.proof = newProof(s)

	return s
}

func (s *Service) now() time.Time { return s.o.Now().UTC() }

// Load reads everything kept, at the start.
func (s *Service) Load(ctx context.Context) error {
	now := s.now()

	rows, err := s.o.Repo.LoadSites(ctx)
	if err != nil {
		return err
	}

	days, err := s.o.Repo.SiteDaysSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		return err
	}

	outages, err := s.o.Repo.OpenSiteOutages(ctx, now.Add(-tellAgain))
	if err != nil {
		return err
	}

	reviews, err := s.o.Repo.SiteReviews(ctx)
	if err != nil {
		return err
	}

	fits, err := s.o.Repo.SiteFits(ctx)
	if err != nil {
		return err
	}

	nos, err := s.o.Repo.SiteNos(ctx)
	if err != nil {
		return err
	}

	broken, err := s.o.Repo.SitesWithOutage(ctx)
	if err != nil {
		return err
	}

	s.mu.Lock()

	byID := map[uint32]*site{}

	for _, r := range rows {
		st := &site{Site: r, h: health{State: State(r.State), Since: r.StateSince, worst: State(r.State)}}
		// Spread over the usual interval, so that a restart does not ask
		// every site at once.
		st.due = now.Add(spread(r.Host, HourEvery))
		s.sites[r.Host], byID[r.ID] = st, st
	}

	for _, d := range days {
		if st := byID[d.SiteID]; st != nil {
			st.take(d, now)
		}
	}

	untold := s.resume(byID, outages, now)

	for i := range reviews {
		s.reviews[reviewKey{reviews[i].Host, reviews[i].Why}] = &reviews[i]
	}

	for _, d := range fits {
		s.fits[d] = true
	}

	s.nos, s.broken = nos, broken
	s.rank(now)

	for _, st := range s.sites {
		st.due = now.Add(spread(st.Host, s.every(st)))
	}

	s.mu.Unlock()

	if err := s.Reload(ctx); err != nil {
		return err
	}

	s.mu.Lock()
	s.ready, s.loaded = true, now
	s.mu.Unlock()

	for _, ev := range untold {
		s.o.Alert(ev)
	}

	return nil
}

// tellAgain is how long after a time of trouble began or ended a start tells
// it once more, for an alert that a stop cut off. One that went out before is
// known by its outage and does not go twice.
const tellAgain = 15 * time.Minute

// resume joins what was stored of the times of trouble to the sites. A stop
// can come between the two writes of a change, so the outages are what counts:
// one that is open means trouble, and trouble without one is looked at anew.
// It returns what may not have been told. The lock is held.
func (s *Service) resume(byID map[uint32]*site, outages []store.SiteOutage, now time.Time) []Event {
	var untold []Event

	sort.Slice(outages, func(i, j int) bool { return outages[i].StartedAt.Before(outages[j].StartedAt) })

	for _, o := range outages {
		st := byID[o.SiteID]
		if st == nil {
			continue
		}

		state, official := NotAnswering, st.Source == store.SiteOfficial
		if of := StateOf(o.Reason); of.Bad() {
			state = of
		}

		ours := official == (state != NotAnswering)

		ev := Event{SiteID: st.ID, OutageID: o.ID, Host: st.Host, Official: official, Worst: state, Reason: o.Reason, Since: o.StartedAt}

		if !o.EndedAt.IsZero() {
			if ours && st.StoppedAt.IsZero() && !st.h.State.Bad() {
				ev.Kind, ev.State, ev.At = SiteUp, st.h.State, o.EndedAt
				if st.h.State != Answering && st.h.State != PageOperational && st.h.State != PageMaintenance {
					ev.Kind = SiteUnclear
				}

				untold = append(untold, ev)
			}

			continue
		}

		// One left open by an earlier fault ends where the next one begins,
		// and one of a check that is no longer made ends now.
		if st.outage != 0 {
			s.unended = append(s.unended, store.SiteOutage{ID: st.outage, EndedAt: o.StartedAt})
			st.outage = 0
		}

		if !ours || !st.StoppedAt.IsZero() {
			s.unended = append(s.unended, store.SiteOutage{ID: o.ID, EndedAt: now})

			continue
		}

		st.outage, st.began, st.h.worst, st.why = o.ID, o.StartedAt, state, o.Reason

		if !st.h.State.Bad() {
			st.h.State, st.h.Since = state, o.StartedAt
			st.State, st.StateSince, st.dirty = uint8(state), o.StartedAt, true
		}

		if o.StartedAt.After(now.Add(-tellAgain)) && o.StartedAt.Sub(st.CreatedAt) > time.Second {
			ev.Kind, ev.State, ev.At = SiteDown, st.h.State, now
			untold = append(untold, ev)
		}
	}

	for _, st := range byID {
		if st.h.State.Bad() && st.outage == 0 && st.StoppedAt.IsZero() {
			st.h = health{State: Unknown, Since: now}
			st.State, st.StateSince, st.dirty = uint8(Unknown), now, true
		}
	}

	return untold
}

// Reload takes in a changed catalog: its lists, and the sites that are part
// of a service now. The page of such a site leads to the service's.
func (s *Service) Reload(ctx context.Context) error {
	c := s.o.Catalog()
	l := newLooks(c)
	listed := map[string]bool{}

	for _, d := range c.Fits.Domains {
		listed[d] = true
	}

	var moved []*site

	s.mu.Lock()
	s.looks, s.listed = l, listed

	for host, st := range s.sites {
		if c.ServiceAt(host) != nil {
			moved = append(moved, st)
		}
	}
	s.mu.Unlock()

	for _, st := range moved {
		if err := s.o.Repo.DeleteSite(ctx, st.ID); err != nil {
			return err
		}

		s.mu.Lock()
		s.drop(st.Host)
		s.mu.Unlock()
	}

	return nil
}

// drop takes a site out of memory. The lock is held.
func (s *Service) drop(host string) {
	delete(s.sites, host)
	delete(s.results, host)
	delete(s.pages, host)

	// It may have been sent in under a name that leads to it.
	for h, r := range s.results {
		if r.Site == host {
			delete(s.results, h)
		}
	}
}

// Outcome is how a submission ended.
type Outcome uint8

// The outcomes, in the order they are looked for.
const (
	NoResult Outcome = iota
	Checking
	Started        // tracked, by our own check
	StartedPage    // tracked, by its status page
	Already        // it has a page
	AlreadyCatalog // it is part of a service of the catalog
	NotReached
	TurnsAway
	NotAddress
	DoesntFit
	Held
	Refused
	Lapsed // nobody showed in time that it is theirs
	SaidNo // a person looked and decided against it
	OwnerNo
	LimitDay
	LimitHour
	FullVisitors // the visitors' share of the day is used up
	FullHour
	FullSite   // no more sites are kept
	FullDomain // the registered domain has its share
	FullDay    // the day's places are used up; the last are for owners
	FullAsked  // no more is taken for a person to look at
)

// Result is what a visitor is told.
type Result struct {
	Outcome Outcome
	// Sent is set for the one request that put a host in the queue, and for
	// nobody who asks about it later.
	Sent bool
	Host string // what was submitted
	Site string // the host its page is under
	At   time.Time

	Took       time.Duration   // Started
	StatusHost string          // StartedPage
	Service    string          // AlreadyCatalog: slug
	Name       string          // AlreadyCatalog: name
	Since      time.Time       // Already
	Reason     netguard.Reason // NotReached
	Code       int             // NotReached, TurnsAway
	Leaves     bool            // DoesntFit: the home page only leads elsewhere
	Unread     bool            // DoesntFit: the home page's text could not be read
	Whole      bool            // DoesntFit: all of the home page was read
	Firm       bool            // DoesntFit: a person of ours looked at it
	Why        string          // Held, Lapsed: one of the ways to wait, below
	Until      time.Time       // Held: when it lapses, zero for never
}

// The ways a held name waits. One that looks like a known name waits for its
// owner. One whose owner has shown that it is theirs can still wait for a
// person of ours. waitLater is an owner's name that has to be sent again: the
// filter did not answer.
const (
	waitName   = "name"
	waitOwner  = "owner"
	waitFilter = "filter"
	waitLater  = "later"
	waitUnsure = "unsure"
)

type job struct {
	host     string
	whole    bool // read all of its home page: somebody says that it fits
	report   bool // look again at a page somebody reported
	who      Visitor
	system   bool     // asked again by ourselves: it is no visitor's
	reviewed bool     // a person found that it fits: no limit applies
	name     string   // its owner sent it: what they call it, and
	uses     []string // the services they say it uses
	places   []place  // what it takes up of its visitor's share of the queue
}

// passes reports whether a job is taken in although the name waited, or waited
// in vain.
func (j job) passes(r Result) bool {
	switch r.Outcome {
	case Held:
		return j.owner() && r.Why != waitOwner
	case Lapsed:
		return j.owner() || r.Why == waitFilter || r.Why == waitUnsure
	}

	return false
}

// owner reports whether the site's own owner sent it.
func (j job) owner() bool { return len(j.uses) > 0 }

// Submit takes what a visitor typed. It answers at once what is known, and
// otherwise puts the name in the queue and answers Checking.
func (s *Service) Submit(ctx context.Context, raw string, who Visitor) Result {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return Result{Outcome: NotAddress}
	}

	return s.submit(ctx, job{host: netguard.Key(host), who: who})
}

func (s *Service) submit(ctx context.Context, j job) Result {
	now := s.now()

	if r, ok := s.known(j.host, now); ok && !j.passes(r) {
		return r
	}

	s.mu.Lock()

	if !s.ready {
		s.mu.Unlock()

		return Result{Outcome: FullHour, Host: j.host}
	}

	// An answer about another visitor, or about a full hour, is not one about
	// the site: it is looked at again.
	if r, ok := s.recent(j.host, now); ok && !r.Outcome.later() {
		s.mu.Unlock()

		return r
	}

	s.mu.Unlock()

	if !j.system && !s.tally.try(j.who.Addr, now) {
		return Result{Outcome: LimitHour, Host: j.host}
	}

	// An owner's word on the name is weighed once its website has been read.
	s.mu.Lock()
	looks := !j.reviewed && !j.owner() && s.suspect(j.host)
	full := s.full(j, now)
	s.mu.Unlock()

	if !j.system {
		switch {
		case !s.tally.room(j.who, now):
			return Result{Outcome: LimitDay, Host: j.host}
		case full != NoResult:
			return Result{Outcome: full, Host: j.host}
		}
	}

	if looks {
		return s.hold(ctx, j, j.host, waitName, now)
	}

	r := Result{Outcome: Checking, Host: j.host, At: now}

	if !j.system {
		j.places = s.tally.places(j.who.Addr, now)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Somebody may have sent it in a moment ago.
	if r, ok := s.recent(j.host, now); ok && r.Outcome == Checking {
		return r
	}

	for _, p := range j.places {
		if s.waiting[p.sum] >= VisitorQueue*p.share {
			return Result{Outcome: LimitHour, Host: j.host}
		}
	}

	select {
	case s.queue <- j:
		s.results[j.host] = r
		r.Sent = true

		for _, p := range j.places {
			s.waiting[p.sum]++
		}
	default:
		r.Outcome = FullHour
	}

	return r
}

// leave gives a job's share of the queue back.
func (s *Service) leave(j job) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, p := range j.places {
		if s.waiting[p.sum]--; s.waiting[p.sum] <= 0 {
			delete(s.waiting, p.sum)
		}
	}
}

// Look is what /track/{host} shows: the answer to a submission of the last
// minutes, or what is known without asking the site. NoResult is neither.
func (s *Service) Look(raw string) Result {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return Result{Outcome: NotAddress}
	}

	host = netguard.Key(host)
	now := s.now()

	s.mu.Lock()
	r, ok := s.recent(host, now)
	s.mu.Unlock()

	if ok {
		return r
	}

	if r, ok = s.known(host, now); ok {
		return r
	}

	return Result{Host: host}
}

// recent is a kept answer. The lock is held.
func (s *Service) recent(host string, now time.Time) (Result, bool) {
	r, ok := s.results[host]
	if !ok {
		return Result{}, false
	}

	// A submission that never came back is not waited for for ever.
	if age := now.Sub(r.At); age > resultFor || r.Outcome == Checking && age > 4*submissionTimeout {
		delete(s.results, host)

		return Result{}, false
	}

	return r, true
}

// known answers for a host without asking it anything.
func (s *Service) known(host string, now time.Time) (Result, bool) {
	r := Result{Host: host, Site: host, At: now}

	if svc := s.o.Catalog().ServiceAt(host); svc != nil {
		r.Outcome, r.Service, r.Name = AlreadyCatalog, svc.Slug, svc.Name

		return r, true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.said(host) == store.OptOutOwner {
		r.Outcome = OwnerNo

		return r, true
	}

	if st := s.sites[host]; st != nil {
		r.Outcome, r.Since = Already, st.CreatedAt

		return r, true
	}

	// A person's word on this very name comes first. A yes to a name above it
	// settles only what is still open.
	if s.fits[host] {
		return Result{}, false
	}

	above := under(s.fits, host)

	if v := s.reviews[reviewKey{host, store.ReviewHeld}]; v != nil {
		switch {
		case v.ClosedAt.IsZero() && !above:
			r.Outcome, r.Why, r.Until = Held, v.Said, s.lapses(v)

			return r, true
		case v.Verdict == store.VerdictLapsed && !above:
			r.Outcome, r.Why = Lapsed, v.Said

			return r, true
		case v.Verdict == "no":
			r.Outcome = SaidNo

			return r, true
		}
	}

	if v := s.reviews[reviewKey{host, store.ReviewFit}]; v != nil {
		switch {
		case v.ClosedAt.IsZero() && !above && v.Said == waitUnsure:
			r.Outcome, r.Why = Held, v.Said

			return r, true
		case v.Verdict == store.VerdictLapsed && !above:
			r.Outcome, r.Why = Lapsed, v.Said

			return r, true
		case v.ClosedAt.IsZero() && !above:
			// It is read again within minutes: tidy.
			r.Outcome = Checking

			return r, true
		case v.Verdict == "no":
			r.Outcome, r.Firm = DoesntFit, true

			return r, true
		}
	}

	return Result{}, false
}

// said is who said no for a host or a name above it: "owner", "robots" or "".
// The lock is held.
func (s *Service) said(host string) string {
	how := ""

	for name := host; name != ""; {
		for _, n := range []string{name, "www." + name} {
			no := s.nos[n]

			// "www." speaks for a name only where the two are one site.
			if no == "" || n != name && netguard.Key(n) != name {
				continue
			}

			if no == store.OptOutOwner {
				return store.OptOutOwner
			}

			how = store.OptOutRobots
		}

		_, rest, ok := strings.Cut(name, ".")
		if !ok {
			break
		}

		name = rest
	}

	return how
}

// fitting reports whether a host, or a name above it, is on one of the lists.
// The lock is held.
func (s *Service) fitting(host string) bool { return under(s.listed, host) || under(s.fits, host) }

// suspect reports whether a person has to look at a name first. A yes to a
// name above it does not cover what others may be given under it, and nor does
// a listed domain: of a name under one, the part in front is looked at. The
// lock is held.
func (s *Service) suspect(host string) bool {
	if s.listed[host] || s.fits[host] {
		return false
	}

	for name := host; ; {
		_, rest, ok := strings.Cut(name, ".")
		if !ok {
			return s.looks.like(host)
		}

		if name = rest; s.listed[name] {
			return s.looks.likeUnder(strings.TrimSuffix(host, "."+name))
		}
	}
}

// under reports whether a set holds a host or a name above it.
func under(set map[string]bool, host string) bool {
	for host != "" {
		if set[host] {
			return true
		}

		_, rest, ok := strings.Cut(host, ".")
		if !ok {
			return false
		}

		host = rest
	}

	return false
}

// full reports why no site can be started now, or NoResult. It counts from
// the sites themselves, so a restart resets nothing. The lock is held.
func (s *Service) full(j job, now time.Time) Outcome {
	if j.reviewed {
		return NoResult
	}

	if len(s.sites) >= s.o.Max {
		return FullSite
	}

	today, hour := now.Truncate(24*time.Hour), now.Add(-time.Hour)
	inDay, inHour := 0, 0

	for _, st := range s.sites {
		if !st.CreatedAt.Before(today) {
			inDay++
		}

		if st.CreatedAt.After(hour) {
			inHour++
		}
	}

	// The last places are for owners, however many came before them.
	mostDay, mostHour := SiteDay-SiteOwners, SiteHour
	if j.owner() {
		mostDay, mostHour = SiteDay, SiteHour+SiteOwners
	}

	switch {
	case inDay >= mostDay:
		return FullDay
	case !j.who.SignedIn && !j.owner() && inDay >= SiteVisitors:
		return FullVisitors
	case inHour >= mostHour:
		return FullHour
	}

	return NoResult
}

// crowded reports whether a registered domain, or a shared ending, has its
// share of sites already. Only those people use are counted. The registered
// domain's own site is never kept out by others under it. The lock is held.
func (s *Service) crowded(host string, now time.Time) bool {
	domain, shared := netguard.Domain(host)
	if host == domain && shared == "" {
		return false
	}

	inDomain, inShared := 0, 0

	for h, st := range s.sites {
		if !s.used(st, now) {
			continue
		}

		d, sh := netguard.Domain(h)
		if d == domain {
			inDomain++
		}

		if shared != "" && sh == shared {
			inShared++
		}
	}

	return host != domain && inDomain >= DomainHosts || shared != "" && inShared >= SuffixHosts
}

// owned reports whether an owner has shown that the site is theirs.
func (st *site) owned() bool { return !st.OwnerAt.IsZero() }

// used reports whether a site is its owner's, or was opened in the last 7
// days. The lock is held.
func (s *Service) used(st *site, now time.Time) bool {
	return st.owned() || now.Sub(st.OpenedOn) < 8*24*time.Hour && !st.OpenedOn.IsZero()
}

// hold puts a name on the review list.
func (s *Service) hold(ctx context.Context, j job, host, said string, now time.Time) Result {
	if s.packed(host, store.ReviewHeld) {
		return Result{Outcome: FullSite, Host: host, Site: host, At: now}
	}

	if !j.system && !s.tally.take(j.who, now) {
		return Result{Outcome: LimitDay, Host: host}
	}

	k := reviewKey{host, store.ReviewHeld}

	s.mu.Lock()
	v := s.reviews[k]
	first := v == nil || !v.ClosedAt.IsZero()
	was := ""
	if !first {
		was = v.Said
	}
	s.mu.Unlock()

	switch {
	// It waits for a person from now on.
	case said == waitOwner && !first && was != waitOwner:
		s.forget(ctx, host, store.ReviewHeld)
	// That stays so.
	case was == waitOwner:
		said = waitOwner
	}

	s.review(ctx, host, store.ReviewHeld, said, now)

	r := Result{Outcome: Held, Host: host, Site: host, At: now, Why: said, Sent: first && !j.system}

	s.mu.Lock()
	defer s.mu.Unlock()

	if v := s.reviews[k]; v != nil {
		r.Until = s.lapses(v)
	}

	return r
}

// askPerson puts before a person a website whose home page didn't settle
// whether it fits.
func (s *Service) askPerson(ctx context.Context, j job, host string, now time.Time) Result {
	switch {
	case s.packed(host, store.ReviewFit):
		return Result{Outcome: FullSite, Host: host, Site: host, At: now}
	case s.askedEnough(host):
		return Result{Outcome: FullAsked, Host: host, Site: host, At: now}
	}

	if !j.system && !s.tally.take(j.who, now) {
		return Result{Outcome: LimitDay, Host: host}
	}

	s.review(ctx, host, store.ReviewFit, waitUnsure, now)

	return Result{Outcome: Held, Host: host, Site: host, At: now, Why: waitUnsure}
}

// askedEnough reports whether a person has as many websites of this kind to
// look at as we take, in all or of this one's domain.
func (s *Service) askedEnough(host string) bool {
	domain, _ := netguard.Domain(host)

	s.mu.Lock()
	defer s.mu.Unlock()

	all, ofDomain := 0, 0

	for k, v := range s.reviews {
		if k.why != store.ReviewFit || v.Said != waitUnsure || !v.ClosedAt.IsZero() {
			continue
		}

		if k.host == host {
			return false // it is on the list already
		}

		all++

		if d, _ := netguard.Domain(k.host); d == domain {
			ofDomain++
		}
	}

	return all >= MaxUnsure || ofDomain >= DomainHosts
}

// lapses is when a held name gets a no by itself, or zero for one that waits
// for a person.
func (s *Service) lapses(v *store.SiteReview) time.Time {
	// Nobody can show that a website is theirs without a secret to check by.
	if v.Said == waitOwner || v.Said == waitName && !s.CanProve() {
		return time.Time{}
	}

	if v.Said == waitUnsure {
		return v.CreatedAt.Add(UnsureDays * 24 * time.Hour)
	}

	from := v.CreatedAt
	if v.HeldFrom.After(from) {
		from = v.HeldFrom
	}

	return from.Add(HeldDays * 24 * time.Hour)
}

// packed reports whether the review list takes no more names. One that is on
// it already is only counted.
func (s *Service) packed(host, why string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if v := s.reviews[reviewKey{host, why}]; v != nil && v.ClosedAt.IsZero() {
		return false
	}

	n := 0

	for k, v := range s.reviews {
		if k.why != store.ReviewReport && v.ClosedAt.IsZero() {
			n++
		}
	}

	return n >= MaxOpen
}

// review adds to the review list, in the database and in memory.
func (s *Service) review(ctx context.Context, host, why, said string, now time.Time) {
	// The gravest word about a page stays until somebody has looked.
	s.mu.Lock()
	if v := s.reviews[reviewKey{host, why}]; v != nil && v.ClosedAt.IsZero() && (v.Said == harmful || said == offTopic) {
		said = v.Said
	}
	s.mu.Unlock()

	if err := s.o.Repo.AskSiteReview(ctx, host, why, said, now); err != nil {
		s.o.Errorf("sites: the review list could not be written: %v", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	k := reviewKey{host, why}

	v := s.reviews[k]
	if v == nil || !v.ClosedAt.IsZero() {
		n := 0
		if v != nil {
			n = v.N
		}

		v = &store.SiteReview{Host: host, Why: why, CreatedAt: now, N: n}
		s.reviews[k] = v
	}

	v.N++
	v.Said = said

	delete(s.results, host)
}

// What somebody says of a page.
const (
	harmful  = "harmful"
	offTopic = "off_topic"
	wrong    = "wrong"
)

// What a person may say when they ask us to look again, and report.
var (
	againWords  = []string{"is", "runs"}
	reportWords = []string{harmful, offTopic, "name", wrong}
)

// Again is a visitor who says that a site fits, although its title and
// description don't. We then read all of its home page, and that settles it.
func (s *Service) Again(ctx context.Context, raw, said string, who Visitor) Result {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil || !slices.Contains(againWords, said) {
		return Result{Outcome: NotAddress}
	}

	host = netguard.Key(host)

	// Only a site we found not to fit can be asked about, and once.
	if got := s.Look(host); got.Outcome != DoesntFit || got.Firm || got.Whole {
		return got
	}

	s.mu.Lock()
	was, ok := s.results[host]
	delete(s.results, host)
	s.mu.Unlock()

	r := s.submit(ctx, job{host: host, who: who, whole: true})

	// It was not taken in: what we found before still stands.
	if ok && (r.Outcome.later() || r.Outcome == LimitHour) {
		s.mu.Lock()
		if _, newer := s.results[host]; !newer {
			s.results[host] = was
		}
		s.mu.Unlock()
	}

	return r
}

// Report is a visitor who says that something is wrong with a page. It only
// orders our review list: no page is taken down by reports. A page has one
// entry, however many report it, and what one visitor says twice in a day
// counts once.
func (s *Service) Report(ctx context.Context, raw, said string, who Visitor) (ok, limited bool) {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil || !slices.Contains(reportWords, said) {
		return false, false
	}

	host = netguard.Key(host)

	s.mu.Lock()
	_, tracked := s.sites[host]
	v := s.reviews[reviewKey{host, store.ReviewReport}]
	open := v != nil && v.ClosedAt.IsZero()
	s.mu.Unlock()

	if !tracked {
		return false, false
	}

	now := s.now()
	if !s.tally.try(who.Addr, now) {
		return false, true
	}

	if first := s.tally.first(who.Addr, host+"|"+said, now); !first && open {
		return true, false
	}

	s.review(ctx, host, store.ReviewReport, said, now)

	// The page may say what was so an hour ago.
	if said == wrong {
		s.mu.Lock()
		if st := s.sites[host]; st != nil && st.StoppedAt.IsZero() {
			st.due = now
		}
		s.mu.Unlock()
	}

	return true, false
}

// StartAgain resumes the checks of a site that stopped.
func (s *Service) StartAgain(raw string, who Visitor) (ok, limited bool) {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return false, false
	}

	host = netguard.Key(host)
	now := s.now()

	if !s.tally.try(who.Addr, now) {
		return false, true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	st := s.sites[host]
	if st == nil || st.StoppedAt.IsZero() {
		return st != nil, false
	}

	st.StoppedAt, st.OpenedOn = time.Time{}, now.Truncate(24*time.Hour)
	st.h = health{State: Unknown, Since: now}
	st.State, st.StateSince = uint8(Unknown), now
	st.due, st.dirty = now, true
	delete(s.pages, host)

	return true, false
}

// Opened records that a site's page is open in a browser. It is called by the
// page's own refresh.
func (s *Service) Opened(host string) {
	today := s.now().Truncate(24 * time.Hour)

	s.mu.Lock()
	defer s.mu.Unlock()

	if st := s.sites[host]; st != nil && st.StoppedAt.IsZero() && st.OpenedOn.Before(today) {
		st.OpenedOn, st.dirty = today, true
	}
}

// Find is the stored name of a site that has a page.
func (s *Service) Find(raw string) (host string, ok bool) {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return "", false
	}

	host = netguard.Key(host)

	s.mu.Lock()
	defer s.mu.Unlock()

	return host, s.sites[host] != nil
}

// DraftCookie carries the host a visitor picked to the page that needs it,
// so that it is never in an address. Its
// value is a host in the stored form and nothing else.
const DraftCookie = "opensi_draft"

// Draft reads the value of the cookie: a host in the stored form, or "".
func Draft(value string) string {
	host, err := netguard.Host(value)
	if err != nil || host != value {
		return ""
	}

	return host
}
