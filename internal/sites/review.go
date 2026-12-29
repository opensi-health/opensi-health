package sites

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Entry is a line of the review list.
type Entry struct {
	store.SiteReview
	Tracked bool
	State   State
	Fit     string
	Terms   string
	Until   time.Time // when it lapses, for one that settles by itself
}

// NewSite is a site started lately, for a person to look at.
type NewSite struct {
	Host, Fit, Terms, Name string
	Uses                   []string
	State                  State
	Created                time.Time
	Reviewed               bool
	Official               bool
}

// Overview is what /admin/sites shows.
type Overview struct {
	Open  []Entry // what waits for a person
	Self  []Entry // what settles by itself, the one that ends first at the top
	New   []NewSite
	Trial Trial

	Sites, Busy, Official, Stopped int
	StartedToday                   int
	PerMinute                      float64 // checks a minute at the present pace
	Used, Max                      int     // percent of Max, and Max
}

// Overview reads the review list, the reports first, then what most people
// asked about.
func (s *Service) Overview() Overview {
	now := s.now()
	today := now.Truncate(24 * time.Hour)

	s.mu.Lock()
	defer s.mu.Unlock()

	o := Overview{Sites: len(s.sites), Used: len(s.sites) * 100 / s.o.Max, Max: s.o.Max, Trial: s.tries.copy()}

	for _, v := range s.reviews {
		if !v.ClosedAt.IsZero() {
			continue
		}

		e := Entry{SiteReview: *v}
		if st := s.sites[v.Host]; st != nil {
			e.Tracked, e.State, e.Fit, e.Terms = true, st.shown(), st.Fit, st.Terms
		}

		if s.forPerson(v) {
			o.Open = append(o.Open, e)
		} else {
			if v.Why == store.ReviewHeld {
				e.Until = s.lapses(v)
			}

			o.Self = append(o.Self, e)
		}
	}

	order := map[string]int{store.ReviewReport: 0, store.ReviewHeld: 1, store.ReviewFit: 2}

	sort.Slice(o.Open, func(i, j int) bool {
		a, b := o.Open[i], o.Open[j]

		switch {
		case order[a.Why] != order[b.Why]:
			return order[a.Why] < order[b.Why]
		case (a.Said == harmful) != (b.Said == harmful):
			return a.Said == harmful
		case a.N != b.N:
			return a.N > b.N
		case !a.CreatedAt.Equal(b.CreatedAt):
			return a.CreatedAt.Before(b.CreatedAt)
		}

		return a.Host < b.Host
	})

	sort.Slice(o.Self, func(i, j int) bool {
		if a, b := o.Self[i], o.Self[j]; !a.Until.Equal(b.Until) {
			return a.Until.Before(b.Until)
		}

		return o.Self[i].Host < o.Self[j].Host
	})

	for _, st := range s.sites {
		if !st.StoppedAt.IsZero() {
			o.Stopped++
		} else {
			o.PerMinute += float64(time.Minute) / float64(s.every(st))
		}

		if st.busy {
			o.Busy++
		}

		if st.Source == store.SiteOfficial {
			o.Official++
		}

		if !st.CreatedAt.Before(today) {
			o.StartedToday++
		}

		if st.ReviewedAt.IsZero() || !st.CreatedAt.Before(today) {
			o.New = append(o.New, NewSite{Host: st.Host, Fit: st.Fit, Terms: st.Terms, Name: st.Name, Uses: slices.Clone(st.Uses), State: st.shown(),
				Created: st.CreatedAt, Reviewed: !st.ReviewedAt.IsZero(), Official: st.Source == store.SiteOfficial})
		}
	}

	// A name that nobody has looked at comes first, however old its page is.
	unseen := func(v NewSite) bool { return !v.Reviewed && v.Name != "" }

	sort.Slice(o.New, func(i, j int) bool {
		if a, b := unseen(o.New[i]), unseen(o.New[j]); a != b {
			return a
		}

		if !o.New[i].Created.Equal(o.New[j].Created) {
			return o.New[i].Created.After(o.New[j].Created)
		}

		return o.New[i].Host < o.New[j].Host
	})

	o.New = o.New[:min(len(o.New), 200)]

	return o
}

// Keep says yes to a host: a name held or asked about gets its page, and a
// page keeps it. name, when given, is what the page is called.
func (s *Service) Keep(ctx context.Context, raw, name string) bool {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return false
	}

	host = netguard.Key(host)
	now := s.now()

	s.mu.Lock()
	st := s.sites[host]
	open := s.openFor(host)
	s.mu.Unlock()

	if st == nil && len(open) == 0 {
		return false
	}

	for _, why := range open {
		s.settle(ctx, host, why, "yes")
	}

	if st != nil {
		s.mu.Lock()
		st.ReviewedAt = now

		if name = squeeze(name); name != "" && utf8.ValidString(name) {
			if r := []rune(name); len(r) > 80 {
				name = string(r[:80])
			}

			st.Name = name
		}

		delete(s.pages, host)
		s.mu.Unlock()
		s.save(ctx, st)

		return true
	}

	// The page is gone and only a report of it was left: there is nothing to
	// start.
	if slices.Equal(open, []string{store.ReviewReport}) {
		return true
	}

	if err := s.o.Repo.AddSiteFit(ctx, host, now); err != nil {
		s.o.Errorf("sites: a domain that fits could not be saved: %v", err)

		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.fits[host] = true

	select {
	case s.queue <- job{host: host, system: true, reviewed: true}:
		s.results[host] = Result{Outcome: Checking, Host: host, At: now}
	default: // the next visitor who submits it starts it
	}

	return true
}

// openFor are the kinds of open entries a host has. The lock is held.
func (s *Service) openFor(host string) []string {
	var out []string

	for _, why := range []string{store.ReviewFit, store.ReviewHeld, store.ReviewReport} {
		if v := s.reviews[reviewKey{host, why}]; v != nil && v.ClosedAt.IsZero() {
			out = append(out, why)
		}
	}

	return out
}

// Remove says no to a host: its page goes, and the next visitor who submits
// it is told so. A page reported as harmful, and a name that was held, reads
// "We don't track this site"; any other reads "doesn't fit".
func (s *Service) Remove(ctx context.Context, raw string) bool {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return false
	}

	host = netguard.Key(host)

	s.mu.Lock()
	st := s.sites[host]
	open := s.openFor(host)
	report := s.reviews[reviewKey{host, store.ReviewReport}]
	harms := report != nil && report.ClosedAt.IsZero() && report.Said == harmful
	fitted := s.fits[host]
	delete(s.fits, host)
	s.mu.Unlock()

	if st == nil && len(open) == 0 {
		return false
	}

	why := store.ReviewFit
	if harms {
		why = store.ReviewHeld
	}

	for _, w := range open {
		s.settle(ctx, host, w, "no")

		if w == store.ReviewHeld {
			why = store.ReviewHeld
		}
	}

	s.settle(ctx, host, why, "no")

	if fitted {
		if err := s.o.Repo.RemoveSiteFit(ctx, host); err != nil {
			s.o.Errorf("sites: a domain that no longer fits could not be removed: %v", err)
		}
	}

	if st != nil {
		s.remove(ctx, st)
	}

	return true
}

// Trial is a run of names through the checker, for an operator to see which
// of them can be tracked at all. Nothing of it is stored.
type Trial struct {
	Running bool
	At      time.Time
	Rows    []TrialRow
}

// TrialRow is what one name answered.
type TrialRow struct {
	Name   string
	Done   bool
	Said   string // in words
	Code   int
	Took   time.Duration
	Fits   string // the terms or the list, "" when nothing says so
	Status string // the host of a status page we can read
}

// maxTrial is how many names one run takes.
const maxTrial = 30

func (t Trial) copy() Trial {
	t.Rows = append([]TrialRow(nil), t.Rows...)

	return t
}

// Try runs names through the checker, from this server, in the background.
func (s *Service) Try(ctx context.Context, text string) bool {
	names := strings.Fields(strings.ReplaceAll(text, ",", " "))
	names = names[:min(len(names), maxTrial)]

	if len(names) == 0 {
		return false
	}

	s.mu.Lock()

	if s.tries.Running {
		s.mu.Unlock()

		return false
	}

	s.tries = Trial{Running: true, At: s.now(), Rows: make([]TrialRow, len(names))}
	for i, n := range names {
		s.tries.Rows[i].Name = cut(n)
	}
	s.mu.Unlock()

	go func() {
		var wg sync.WaitGroup

		places := make(chan struct{}, 4)

		for i, n := range names {
			places <- struct{}{}

			wg.Go(func() {
				defer func() { <-places }()

				row := s.tryOne(ctx, n)

				s.mu.Lock()
				s.tries.Rows[i] = row
				s.mu.Unlock()
			})
		}

		wg.Wait()

		s.mu.Lock()
		s.tries.Running = false
		s.mu.Unlock()
	}()

	return true
}

func (s *Service) tryOne(ctx context.Context, raw string) TrialRow {
	row := TrialRow{Name: cut(raw), Done: true}

	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		row.Said = "Not a public website"

		return row
	}

	host = netguard.Key(host)
	row.Name = host

	ctx, cancel := context.WithTimeout(ctx, submissionTimeout)
	defer cancel()

	v := s.visit(ctx, host)
	row.Code, row.Took = v.a.Code, v.a.Took

	switch {
	case v.answered:
		row.Said = "Answers"
	case v.a.Reason != netguard.Answered:
		row.Said = v.a.Reason.Text()
	case v.a.Verdict() == netguard.NoReading:
		row.Said = "Turns our checker away"
	default:
		row.Said = "Answers with an error"
	}

	s.mu.Lock()
	listed, held := s.fitting(host), s.suspect(host)
	s.mu.Unlock()

	svc := s.o.Catalog().ServiceAt(host)

	switch ok, t := judge(v.head); {
	case svc != nil:
		row.Fits = "in the catalog: " + svc.Name
	case listed:
		row.Fits = "on the list"
	case ok:
		row.Fits = strings.Join(t, ", ")
	}

	if held && svc == nil {
		row.Said += ". The name would be held"
	}

	if domain, _ := netguard.Domain(host); domain == host && s.statusOf(domain) != "" {
		if p, ok := s.statusPage(ctx, s.statusOf(domain)); ok {
			row.Status = hostOf(p.URL)
		}
	}

	return row
}
