package myservices_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// moody are sites that take a moment, now and then ten seconds, and fail now
// and then.
type moody struct {
	mu  sync.Mutex
	rnd *rand.Rand
	at  map[string][]time.Time
}

func (w *moody) Get(ctx context.Context, address string, _ netguard.Ask) netguard.Answer {
	w.mu.Lock()
	w.at[address] = append(w.at[address], time.Now())

	took := time.Duration(w.rnd.IntN(300)) * time.Millisecond
	if w.rnd.IntN(5) == 0 {
		took = time.Duration(w.rnd.IntN(10000)) * time.Millisecond
	}

	// Bad for ten minutes of every thirty, each site at a time of its own.
	bad := (time.Now().Add(myservices.Slot(address, 30*time.Minute, time.Unix(0, 0)).Sub(time.Unix(0, 0))).Minute())%30 < 10
	mood := w.rnd.IntN(20)
	w.mu.Unlock()

	select {
	case <-ctx.Done():
		return netguard.Answer{Reason: netguard.Stopped}
	case <-time.After(took):
	}

	switch {
	case bad || mood == 0:
		return netguard.Answer{Reason: netguard.TooSlow, Took: took}
	case mood == 1:
		return netguard.Answer{Code: 403, Took: took}
	}

	return netguard.Answer{Code: 200, Took: took}
}

func (*moody) Resolve(context.Context, string) netguard.Reason { return netguard.Answered }

// Whatever teams, plans, owners, the database and deploys do, and in whatever
// order: afterwards each service that should run is checked in its time, none
// that should not is, and each failure's end is told.
func TestAnyOrderOfChangesLeavesTheRunnerRight(t *testing.T) {
	for seed := range uint64(30) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { churn(t, seed) })
		})
	}
}

func churn(t *testing.T, seed uint64) {
	const teams, steps, quiet = 6, 150, time.Hour

	var (
		rnd    = rand.New(rand.NewPCG(seed, 1))
		dbRnd  = rand.New(rand.NewPCG(seed, 2))
		repo   = mstest.New()
		w      = &moody{rnd: rand.New(rand.NewPCG(seed, 3)), at: map[string][]time.Time{}}
		bg     = context.Background()
		now    = func() time.Time { return time.Now().UTC() }
		broken bool

		mu    sync.Mutex
		heard = map[string]bool{}

		r     *myservices.Runner
		m     *myservices.Manager
		stop  context.CancelFunc
		ended chan struct{}
	)

	key := func(id uint64, e myservices.Event, since time.Time) string {
		return fmt.Sprint(id, e, since.UnixMilli())
	}

	repo.Fail = func(string) error {
		if broken && dbRnd.IntN(3) == 0 {
			return errors.New("the database is away")
		}

		return nil
	}

	o := myservices.Options{
		Repo: repo, Checker: w, Limits: limits, Now: now, Log: &logs{}, Secret: "s",
		TXT: func(context.Context, string) ([]string, error) { return nil, errors.New("no answer") },
		Alert: func(_ context.Context, a []myservices.Alert) error {
			mu.Lock()
			defer mu.Unlock()

			for _, x := range a {
				heard[key(x.ServiceID, x.Event, x.Since)] = true
			}

			return nil
		},
	}

	start := func() {
		var ctx context.Context

		r = myservices.NewRunner(o)
		m, ended = myservices.NewManager(r), make(chan struct{})
		ctx, stop = context.WithCancel(bg)

		go func(r *myservices.Runner, e chan struct{}) { r.Run(ctx); close(e) }(r, ended)
	}
	start()

	plans := []string{"free", "pro"}
	for i := range teams {
		repo.Set(func() { repo.Plans[uint64(i+1)] = plans[i%2] })
	}

	plan := func(team uint64) (p string) {
		repo.Set(func() { p = repo.Plans[team] })

		return p
	}
	some := func() (team, id uint64) {
		repo.Set(func() {
			var l []uint64
			for i := range uint64(2000) {
				if repo.Rows[i] != nil {
					l = append(l, i)
				}
			}

			if n := rnd.IntN(len(l) + 1); n < len(l) {
				id = l[n]
				team = repo.Rows[id].TeamID
			}
		})

		return team, id
	}
	domain := func() string { return fmt.Sprintf("d%d.com", rnd.IntN(12)) }
	input := func(team uint64) myservices.Input {
		every := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}[rnd.IntN(3)]

		return myservices.Input{
			Name: "x", Address: fmt.Sprintf("https://h%d.%s/", rnd.IntN(3), domain()), Every: max(every, limits(plan(team)).Fastest),
		}
	}

	for range steps {
		time.Sleep(time.Duration(rnd.IntN(90000)) * time.Millisecond)

		for range 1 + rnd.IntN(3) {
			any := uint64(rnd.IntN(teams) + 1)
			team, id := some()

			switch rnd.IntN(16) {
			case 0, 1, 2:
				_, _ = m.Add(bg, any, plan(any), input(any))
			case 3, 4, 5:
				_ = m.Edit(bg, team, plan(team), id, input(team))
			case 6, 7:
				_, _ = m.Pause(bg, team, []uint64{id})
			case 8, 9, 10:
				_, _ = m.Resume(bg, team, []uint64{id})
			case 11:
				_, _ = m.Remove(bg, team, []uint64{id})
			case 12:
				repo.Set(func() { repo.Plans[any] = plans[rnd.IntN(2)] })
			case 13:
				repo.Set(func() {
					if repo.Outs != nil {
						repo.Outs = nil
					} else {
						repo.Outs = []string{domain()}
					}
				})
			case 14:
				repo.Set(func() {
					if repo.Domains != nil {
						repo.Domains = nil
					} else {
						repo.Domains = []store.TeamDomain{{TeamID: any, Domain: domain(), ProvedAt: now()}}
					}
				})
			default:
				if rnd.IntN(2) == 0 {
					repo.Set(func() { broken = !broken })

					continue
				}

				stop()
				<-ended
				time.Sleep(time.Duration(rnd.IntN(600)) * time.Second)
				start()
			}
		}
	}

	repo.Set(func() { broken = false })
	time.Sleep(3 * time.Minute)

	w.mu.Lock()
	w.at = map[string][]time.Time{}
	w.mu.Unlock()

	begin := time.Now()

	time.Sleep(quiet)
	synctest.Wait()

	// What should have run, how often, and what each domain is asked for.
	want, asks, nth := map[string]time.Duration{}, map[string]float64{}, map[uint64]int{}

	repo.Set(func() {
		no := netguard.NewOptOuts(repo.Outs)

		for id := range uint64(2000) {
			s := repo.Rows[id]
			if s == nil {
				continue
			}

			nth[s.TeamID]++

			lim := limits(repo.Plans[s.TeamID])
			if !s.PausedAt.IsZero() || nth[s.TeamID] > lim.Services || no.CoversAddress(s.Address) {
				continue
			}

			if e := max(time.Duration(s.EveryS)*time.Second, lim.Fastest); want[s.Address] == 0 || e < want[s.Address] {
				want[s.Address] = e
			}
		}

		for _, o := range repo.Outages {
			if !o.Cut && o.EndedAt.After(begin) && time.Since(o.EndedAt) > 5*time.Minute && !heard[key(o.ServiceID, myservices.Recovered, o.StartedAt)] {
				t.Errorf("the end of an outage of service %d, %v to %v, was not told", o.ServiceID, o.StartedAt, o.EndedAt)
			}
		}
	})

	domainOf := func(address string) string {
		u, _ := url.Parse(address)
		d, _ := netguard.Domain(u.Hostname())

		return d
	}

	for a, e := range want {
		asks[domainOf(a)] += float64(time.Minute) / float64(e)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	for a, e := range want {
		// Second looks beside many checks can bring a domain to its cap.
		if asks[domainOf(a)] > myservices.PerDomain-2 {
			continue
		}

		last := begin
		for _, x := range append(w.at[a], time.Now()) {
			if gap := x.Sub(last); gap > e+70*time.Second {
				t.Errorf("%s, every %v, was not asked for %v", a, e, gap)
			}

			last = x
		}
	}

	for a, l := range w.at {
		if want[a] == 0 {
			t.Errorf("%s should not run, and was asked %d times", a, len(l))
		}
	}

	stop()
	<-ended
}
