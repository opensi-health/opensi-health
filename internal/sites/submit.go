package sites

import (
	"context"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// work judges one submission and keeps its answer.
func (s *Service) work(ctx context.Context, j job) Result {
	defer s.leave(j)

	ctx, cancel := context.WithTimeout(ctx, submissionTimeout)
	defer cancel()

	if j.report {
		s.lookAgain(ctx, j.host)

		return Result{}
	}

	r := s.judge(ctx, j)
	r.Host, r.At = j.host, s.now()
	r.Sent = false // whoever asks later did not send it

	if r.Site == "" {
		r.Site = j.host
	}

	// A name that waited only for the filter has its answer now.
	s.mu.Lock()
	held := s.reviews[reviewKey{j.host, store.ReviewHeld}]
	waited := r.Outcome != Held && !r.Outcome.later() && heldStill(held) && held.Said == waitFilter
	asked := s.reviews[reviewKey{j.host, store.ReviewFit}]
	answered := r.Outcome != Held && !r.Outcome.later() && asked != nil && asked.Said == waitUnsure && asked.Verdict == store.VerdictLapsed
	s.mu.Unlock()

	if waited {
		s.forget(ctx, j.host)
	}

	// Nor does one that nobody got to stand, once it has a new answer.
	if answered {
		s.forget(ctx, j.host, store.ReviewFit)
	}

	s.mu.Lock()
	s.results[j.host] = r

	for h, old := range s.results {
		if r.At.Sub(old.At) > resultFor {
			delete(s.results, h)
		}
	}
	s.mu.Unlock()

	return r
}

// heldStill reports whether a name waits, or waited in vain.
func heldStill(v *store.SiteReview) bool {
	return v != nil && (v.ClosedAt.IsZero() || v.Verdict == store.VerdictLapsed)
}

// later reports an answer that says nothing of the site: there is no place for
// it now.
func (o Outcome) later() bool {
	return o == LimitDay || o == FullVisitors || o == FullHour || o == FullSite || o == FullDay || o == FullAsked
}

// seen is what a submission found at the site, before it is judged.
type seen struct {
	host string // the page's name
	ask  string // the host to ask from now on
	a    netguard.Answer
	head head
	// answered: the site gave an answer that counts. leaves: that answer
	// only leads on, to where we do not follow.
	answered, leaves bool
}

// visit opens the home page as a visitor would, following redirects inside
// the same registered domain.
func (s *Service) visit(ctx context.Context, host string) seen {
	ask := netguard.Ask{Body: netguard.MaxBody, Follow: netguard.MaxFollow}
	asked := host

	a := s.o.Asker.Get(ctx, "https://"+asked+"/", ask)

	// Some sites answer only under "www.", which was taken off the name.
	domain, _ := netguard.Domain(host)
	if www := netguard.WWW(host); www != "" && domain == host && (a.Reason == netguard.NoName || a.Reason == netguard.NoConnection) {
		if b := s.o.Asker.Get(ctx, "https://"+www+"/", ask); b.Reason == netguard.Answered {
			asked, a = www, b
		}
	}

	v := seen{host: host, ask: asked, a: a}

	// The answer came, in a form we did not ask for: the site responds, and
	// there is no text to judge it by.
	if a.Reason == netguard.Compressed {
		v.answered = true

		return v
	}

	if a.Verdict() != netguard.OK {
		return v
	}

	v.answered = true

	// A redirect that leaves the domain, or that never ends, is the answer of
	// the host submitted.
	if a.Code >= 300 {
		v.leaves = true

		return v
	}

	v.host, v.ask = netguard.Key(a.Host), a.Host
	v.head = readHead(a.Body, a.Type)

	return v
}

// judge decides about one submission. It is the only place a site is started.
func (s *Service) judge(ctx context.Context, j job) Result {
	if r, stop := s.gate(ctx, j, j.host); stop {
		return r
	}

	v := s.visit(ctx, j.host)

	// The home page may live under another name of the same domain: that name
	// passes the same gate.
	if v.host != j.host {
		if r, ok := s.known(v.host, s.now()); ok && !j.passes(r) {
			return r
		}

		if r, stop := s.gate(ctx, j, v.host); stop {
			return r
		}
	}

	owner := j.proved(v.host)

	s.mu.Lock()
	listed := s.fitting(v.host) || s.fitting(j.host)
	crowded := !j.reviewed && !j.who.SignedIn && !owner && s.crowded(v.host, s.now())
	s.mu.Unlock()

	// The name looks like a known one, and its owner has shown that it is theirs.
	if owner && v.answered {
		s.mu.Lock()
		looks := !j.reviewed && s.suspect(v.host)
		s.mu.Unlock()

		if looks && s.takenFor(v) {
			return s.hold(ctx, j, v.host, waitOwner, s.now())
		}
	}

	fit, matched, unsure := "", []string(nil), false

	switch {
	case j.reviewed:
		fit = FitReview
	case listed:
		fit = FitList
	case v.answered && !v.leaves:
		ok, t := judge(v.head)
		if !ok && j.whole {
			ok, unsure, t = judgeWhole(v.a.Body, v.a.Type)
		}

		if ok {
			fit, matched = FitTerms, t
		}
	}

	if fit == "" && v.answered && owner {
		fit = FitOwner
	}

	// The status page of a company speaks for its own site only, never for
	// one product under it.
	domain, _ := netguard.Domain(v.host)
	official := fit != "" && v.host == domain && !crowded && s.statusOf(domain) != ""

	if !v.answered {
		// A site that turns our checker away may still have a status page we
		// can read, where the lists say that it fits.
		if v.a.Verdict() == netguard.NoReading && v.a.Reason == netguard.Answered {
			if official {
				if p, ok := s.statusPage(ctx, s.statusOf(domain)); ok {
					return s.start(ctx, j, v, fit, matched, &p)
				}
			}

			return Result{Outcome: TurnsAway, Code: v.a.Code}
		}

		return Result{Outcome: NotReached, Reason: v.a.Reason, Code: v.a.Code}
	}

	if fit == "" && unsure {
		return s.askPerson(ctx, j, v.host, s.now())
	}

	if fit == "" {
		return Result{Outcome: DoesntFit, Site: v.host, Leaves: v.leaves, Unread: v.a.Reason != netguard.Answered, Whole: j.whole}
	}

	if crowded {
		return Result{Outcome: FullDomain}
	}

	if official {
		if p, ok := s.statusPage(ctx, s.statusOf(domain)); ok {
			return s.start(ctx, j, v, fit, matched, &p)
		}
	}

	return s.start(ctx, j, v, fit, matched, nil)
}

// statusOf is where the status page of a domain is looked for, or "" where
// that name is somebody else's, or its owner said no.
func (s *Service) statusOf(domain string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if at := "status." + domain; netguard.WWW(domain) != "" && s.said(at) == "" {
		return at
	}

	return ""
}

// officials is how many sites are read from their own status page. The lock is
// held.
func (s *Service) officials() int {
	n := 0

	for _, st := range s.sites {
		if st.Source == store.SiteOfficial {
			n++
		}
	}

	return n
}

// proved reports whether a site's own owner sent it in under this very name.
func (j job) proved(host string) bool { return j.owner() && j.host == host }

// gate holds the checks that come before a site is asked anything but its
// robots.txt: the look of its name, the safety filter and its owner's wish.
func (s *Service) gate(ctx context.Context, j job, host string) (Result, bool) {
	now := s.now()

	s.mu.Lock()
	suspect := !j.reviewed && s.suspect(host)
	said := s.said(host)
	s.mu.Unlock()

	// It may have been said while the name waited.
	if said == store.OptOutOwner {
		return Result{Outcome: OwnerNo}, true
	}

	if suspect && !j.proved(host) {
		return s.hold(ctx, j, host, waitName, now), true
	}

	switch s.filter(ctx, host) {
	case filterHarmful:
		return Result{Outcome: Refused}, true
	case filterSilent:
		// The proof is not kept, so its owner sends it again.
		if suspect {
			return Result{Outcome: Held, Site: host, Why: waitLater}, true
		}

		// A name asked about again by ourselves is on the list already.
		if j.system && !j.reviewed {
			r := Result{Outcome: Held, Why: waitFilter}

			s.mu.Lock()
			if v := s.reviews[reviewKey{host, store.ReviewHeld}]; v != nil {
				r.Until = s.lapses(v)
			}
			s.mu.Unlock()

			return r, true
		}

		return s.hold(ctx, j, host, waitFilter, now), true
	}

	refused, read := s.refusedByRobots(ctx, host)

	switch {
	case refused:
		s.no(ctx, host, store.OptOutRobots)

		return Result{Outcome: OwnerNo}, true
	case said == store.OptOutRobots && !read:
		// It said no before, and today nothing says otherwise.
		return Result{Outcome: OwnerNo}, true
	case said == store.OptOutRobots:
		s.yesAgain(ctx, host)

		s.mu.Lock()
		said = s.said(host)
		s.mu.Unlock()

		// A name above it still says no.
		if said != "" {
			return Result{Outcome: OwnerNo}, true
		}
	}

	return Result{}, false
}

// start makes the row and puts the site among those checked.
func (s *Service) start(ctx context.Context, j job, v seen, fit string, matched []string, p *page) Result {
	now := s.now()

	s.mu.Lock()
	full, officials := s.full(j, now), s.officials()
	s.mu.Unlock()

	switch {
	case full != NoResult:
		return Result{Outcome: full}
	case !j.system && !s.tally.room(j.who, now):
		return Result{Outcome: LimitDay}
	}

	// Past its share of status pages, a site is tracked by our own check,
	// where that check gets an answer.
	if p != nil && officials >= MaxOfficial && v.answered {
		p = nil
	}

	row := store.Site{
		Host: v.host, CheckHost: v.ask, Source: store.SiteOwn, Fit: fit, Terms: cutBytes(strings.Join(matched, ", "), 160),
		State: uint8(Answering), StateSince: now, CreatedAt: now, OpenedOn: now.Truncate(24 * time.Hour),
		// Its robots.txt has just been read: again in a day at most.
		SweptOn: now.Add(-spread(v.host, 24*time.Hour)).Truncate(24 * time.Hour),
	}

	// The proof was for the name sent in, and speaks for no other.
	if j.proved(v.host) {
		row.OwnerAt, row.Uses, row.Name = now, j.uses, j.name
	}

	r := Result{Outcome: Started, Site: v.host, Took: v.a.Took}

	if p != nil {
		row.Source, row.StatusURL, row.Format, row.State = store.SiteOfficial, p.URL, p.Format, uint8(p.State)
		r = Result{Outcome: StartedPage, Site: v.host, StatusHost: hostOf(p.URL)}
	}

	id, err := s.o.Repo.CreateSite(ctx, row)
	if err != nil {
		// Two visitors at once: the first one made it.
		s.catchUp(ctx)

		if got, ok := s.known(v.host, now); ok {
			return got
		}

		s.o.Errorf("sites: a new site could not be saved: %v", err)

		return Result{Outcome: FullHour}
	}

	row.ID = id
	st := &site{Site: row, h: health{State: State(row.State), Since: now, worst: State(row.State)}, last: now}

	if p == nil {
		st.count(DidAnswer, v.a.Took, now)
	}

	s.mu.Lock()

	// The owner may have said no since the name was looked at.
	if s.said(v.host) != "" {
		s.mu.Unlock()
		s.remove(ctx, st)

		return Result{Outcome: OwnerNo}
	}

	s.sites[v.host] = st
	s.rank(now)
	st.due = now.Add(s.every(st))
	delete(s.pages, v.host)

	wasHeld := heldStill(s.reviews[reviewKey{v.host, store.ReviewHeld}])
	s.mu.Unlock()

	if !j.system {
		s.tally.started(j.who, now)
	}

	if wasHeld {
		s.forget(ctx, v.host)
	}

	// A status page that reports a problem the moment we first read it.
	if st.h.State.Bad() {
		s.begin(ctx, st, now, st.h.State.Slug(), false)
	}

	return r
}

// no records an owner's no and takes down every page it covers. saved is
// false when it holds only until the next start.
func (s *Service) no(ctx context.Context, host, how string) (saved bool) {
	err := s.o.Repo.AddSiteNo(ctx, host, how, s.now())
	if err != nil {
		s.o.Errorf("sites: an owner's no could not be saved: %v", err)
	}

	s.mu.Lock()

	if s.nos[host] != store.OptOutOwner {
		s.nos[host] = how
	}

	var gone []*site

	for h, st := range s.sites {
		if h == host || strings.HasSuffix(h, "."+host) {
			gone = append(gone, st)
		}
	}
	s.mu.Unlock()

	for _, st := range gone {
		s.remove(ctx, st)
	}

	return err == nil
}

// yesAgain takes a no back.
func (s *Service) yesAgain(ctx context.Context, host string) {
	if err := s.o.Repo.RemoveSiteNo(ctx, host); err != nil {
		s.o.Errorf("sites: an owner's no could not be taken back: %v", err)

		return
	}

	s.mu.Lock()
	delete(s.nos, host)
	delete(s.results, host)
	s.mu.Unlock()
}

// remove deletes a site with everything kept about it.
func (s *Service) remove(ctx context.Context, st *site) {
	if err := s.o.Repo.DeleteSite(ctx, st.ID); err != nil {
		s.o.Errorf("sites: a site could not be removed: %v", err)

		return
	}

	s.mu.Lock()
	// The host may have a new page by now.
	if s.sites[st.Host] == st {
		s.drop(st.Host)
	}

	delete(s.broken, st.ID)
	s.mu.Unlock()
}

// forget drops entries of a host from the review list. A report is dropped
// only where it is named.
func (s *Service) forget(ctx context.Context, host string, whys ...string) {
	if len(whys) == 0 {
		whys = []string{store.ReviewFit, store.ReviewHeld}
	}

	if err := s.o.Repo.ForgetSiteReviews(ctx, host, whys...); err != nil {
		s.o.Errorf("sites: the review list could not be written: %v", err)

		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, why := range whys {
		delete(s.reviews, reviewKey{host, why})
	}
}

// forgetClaim drops somebody's word that a website fits, which is being read
// again. An entry that asks a person stays, also one that was made meanwhile.
func (s *Service) forgetClaim(ctx context.Context, host string) {
	if err := s.o.Repo.ForgetSiteClaim(ctx, host, waitUnsure); err != nil {
		s.o.Errorf("sites: the review list could not be written: %v", err)

		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	k := reviewKey{host, store.ReviewFit}
	if v := s.reviews[k]; v != nil && v.Said != waitUnsure {
		delete(s.reviews, k)
	}
}

// cutBytes cuts a text to what a column holds, between letters.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return strings.ToValidUTF8(s[:n], "")
}

// hostOf is the host of an address we built ourselves.
func hostOf(address string) string {
	host, _, _ := strings.Cut(strings.TrimPrefix(address, "https://"), "/")

	return host
}
