package myservices_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// An alert that is refused after a while comes again after the end that
// waited behind it.
func TestSC3AFailureIsNotToldAfterItsEnd(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.pass(2 * time.Minute)

	gate, first := make(chan struct{}), true
	g.o.Alert = func(ctx context.Context, a []myservices.Alert) error {
		g.clock.Lock()
		f := first
		first = false
		g.clock.Unlock()
		if f {
			<-gate // sendPatience: the receivers hang, and then it is refused
			return errors.New("context deadline exceeded")
		}
		return g.hear(ctx, a)
	}
	g.start()
	step := func(until func() bool) {
		for !until() {
			g.later(10 * time.Second)
			g.r.Tick(t.Context())
			settle(g)
		}
	}
	state := func() (s uint8) { g.repo.Set(func() { s = g.repo.Lives[id].State }); return }
	g.r.Tick(t.Context())
	settle(g)
	g.web.set(down)
	step(func() bool { return state() == uint8(myservices.NotAnswering) })
	g.web.set(fine)
	step(func() bool { return state() == uint8(myservices.Answering) })
	close(gate)
	g.pass(5 * time.Minute)

	if n := len(g.alerts); n == 0 || g.alerts[n-1].Event != myservices.Recovered {
		t.Error("the service answers, and the last word its team got is that it does not")
	}
}

// A job said that it failed; the process crashed before the alert went.
func TestSC3APingThatFailedIsToldAfterACrash(t *testing.T) {
	g := newRig(t)
	id := g.ping(1, "pro", "nightly", 24*time.Hour)
	g.m.Ping(id, false)
	g.pass(time.Minute)

	hold := make(chan struct{})
	defer close(hold)
	g.o.Alert = func(context.Context, []myservices.Alert) error { <-hold; return errors.New("x") }
	g.start()
	g.r.Tick(t.Context())
	g.later(24*time.Hour - time.Minute)
	g.m.Ping(id, true)
	g.r.Tick(t.Context())
	g.later(10 * time.Second)
	g.r.Tick(t.Context())

	g.o.Alert = g.hear
	g.start()
	begin := g.now
	for len(g.alerts) == 0 && g.now.Sub(begin) < 72*time.Hour {
		g.pass(10 * time.Minute)
	}
	if late := g.now.Sub(begin); late > time.Hour {
		t.Errorf("told %v after the start", late)
	}
}

// SC3 and S6: time in which nobody looked is no failure. A plan leaves a service out in the middle of a streak, and takes it in a
// month later.
func TestAnOutageDoesNotStartWhileNobodyLooked(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "pro"
	for i := range 3 {
		g.put(1, fmt.Sprintf("https://s%d.com/", i), 5*time.Minute)
	}
	id := g.put(1, "https://last.com/", 5*time.Minute)
	g.pass(6 * time.Minute)
	g.web.set(down)
	for g.repo.Lives[id].Fails == 0 {
		g.pass(10 * time.Second)
	}
	g.repo.Set(func() { g.repo.Plans[1] = "free" })
	g.pass(2 * time.Minute)
	g.web.set(fine)
	g.pass(time.Hour)
	g.now = g.now.Add(20 * 24 * time.Hour)
	g.web.set(down)
	g.repo.Set(func() { g.repo.Plans[1] = "pro" })
	back := g.now
	g.pass(10 * time.Minute)
	for _, o := range g.repo.Outages {
		if o.ServiceID == id && o.StartedAt.Before(back) {
			t.Errorf("an outage since %v, %v before anybody looked again", o.StartedAt, back.Sub(o.StartedAt))
		}
	}
}

func TestAFailureIsNotGivenUpForTimeNobodyLooked(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "pro"
	for i := range 3 {
		g.put(1, fmt.Sprintf("https://s%d.com/", i), 5*time.Minute)
	}
	id := g.put(1, "https://last.com/", 5*time.Minute)
	g.pass(6 * time.Minute)
	g.web.set(down)
	g.pass(20 * time.Minute)
	g.repo.Set(func() { g.repo.Plans[1] = "free" })
	g.pass(2 * time.Minute)
	g.web.set(fine)
	g.pass(time.Hour)
	g.now = g.now.Add(31 * 24 * time.Hour)
	g.web.set(down)
	g.alerts = nil
	g.repo.Set(func() { g.repo.Plans[1] = "pro" })
	g.pass(30 * time.Minute)
	if g.repo.Rows[id].PausedWhy != "" {
		t.Errorf("paused (%s) after a check or two; alerts %+v", g.repo.Rows[id].PausedWhy, g.alerts)
	}
}

// The process ends between writing an outage and the service's state, and the
// site answers when it is back.
func TestSC3AnOutageWithoutItsStateIsClosed(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.pass(2 * time.Minute)
	stop := false
	g.repo.Set(func() {
		g.repo.Fail = func(op string) error {
			if op == "open" {
				stop = true
				return nil
			}
			if stop && op != "read" {
				return errors.New("the process is gone")
			}
			return nil
		}
	})
	g.web.set(down)
	for !stop {
		g.pass(10 * time.Second)
	}
	g.start()
	g.repo.Set(func() { g.repo.Fail = nil })
	g.web.set(fine)
	g.pass(3 * time.Hour)
	if v := g.view(1, "pro", id); v.Shown() == "answering" && g.repo.Outages[0].EndedAt.IsZero() {
		t.Errorf("the service answers for three hours, and its outage is open: %+v", g.repo.Outages)
	}
}

// The process ends after an end was seen and before it was told, and the
// next thing it sees is another failure.
func TestSC3AnEndThatIsOwedIsToldBeforeTheNextFailure(t *testing.T) {
	g := newRig(t)
	id := g.ping(1, "pro", "job", 10*time.Minute)
	g.m.Ping(id, false)
	g.pass(time.Minute)
	g.m.Ping(id, true)
	g.pass(time.Minute) // told: failing
	first := g.alerts[0].Since

	// The last write of the old process: answering again, not told.
	g.m.Ping(id, false)
	g.pass(time.Minute)
	g.repo.Set(func() { l := g.repo.Lives[id]; l.ToldSince = first; g.repo.Lives[id] = l })

	g.alerts = nil // the old process did not get to tell it
	g.start()
	g.pass(time.Minute)
	g.m.Ping(id, true)
	g.pass(5 * time.Minute)

	for _, a := range g.alerts {
		if a.Event == myservices.Recovered && a.Since.Equal(first) {
			return
		}
	}
	t.Errorf("the end of the failure since %v was never told: %+v", first, g.alerts)
}

// dying is a process's way to the database, until it dies.
type dying struct {
	*mstest.Repo
	mu   sync.Mutex
	dead bool
}

var errDead = errors.New("the process is gone")

func (d *dying) gone() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.dead }
func (d *dying) die()       { d.mu.Lock(); defer d.mu.Unlock(); d.dead = true }

func (d *dying) SaveServiceLive(c context.Context, l map[uint64]store.ServiceLive) error {
	if d.gone() {
		return errDead
	}
	return d.Repo.SaveServiceLive(c, l)
}
func (d *dying) SaveServiceDays(c context.Context, l []store.ServiceDay) error {
	if d.gone() {
		return errDead
	}
	return d.Repo.SaveServiceDays(c, l)
}
func (d *dying) OpenServiceOutage(c context.Context, o store.ServiceOutage) error {
	if d.gone() {
		return errDead
	}
	return d.Repo.OpenServiceOutage(c, o)
}
func (d *dying) CloseServiceOutage(c context.Context, id uint64, at time.Time, cut bool) error {
	if d.gone() {
		return errDead
	}
	return d.Repo.CloseServiceOutage(c, id, at, cut)
}
func (d *dying) CutServiceOutages(c context.Context, t uint64, ids []uint64, at time.Time) error {
	if d.gone() {
		return errDead
	}
	return d.Repo.CutServiceOutages(c, t, ids, at)
}
func (d *dying) PauseServices(c context.Context, t uint64, ids []uint64, why string, at time.Time) error {
	if d.gone() {
		return errDead
	}
	return d.Repo.PauseServices(c, t, ids, why, at)
}

func TestSC3CrashesLeaveNoWrongLastWord(t *testing.T) {
	for seed := range uint64(60) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { crashes(t, seed) })
		})
	}
}

type heardOf struct {
	e     myservices.Event
	since time.Time
	when  time.Time
}

// crashes is an hour or two of one runner after the other, some of which end
// without a last write, and of teams that cannot be told for a while.
func crashes(t *testing.T, seed uint64) {
	var (
		rnd    = rand.New(rand.NewPCG(seed, 11))
		aRnd   = rand.New(rand.NewPCG(seed, 12))
		repo   = mstest.New()
		w      = &moody{rnd: rand.New(rand.NewPCG(seed, 13)), at: map[string][]time.Time{}}
		mu     sync.Mutex
		refuse bool
		heard  = map[uint64][]heardOf{}
		seen   = map[string]bool{}
		db     *dying
		stop   context.CancelFunc
		ended  chan struct{}
		now    = func() time.Time { return time.Now().UTC() }
		pings  []uint64
		r      *myservices.Runner
	)

	start := func() {
		mine := &dying{Repo: repo}
		db = mine
		o := myservices.Options{Repo: mine, Checker: w, Limits: limits, Now: now, Log: &logs{},
			Alert: func(_ context.Context, a []myservices.Alert) error {
				mu.Lock()
				no, wait := refuse && aRnd.IntN(2) == 0, time.Duration(aRnd.IntN(4000))*time.Millisecond
				mu.Unlock()
				time.Sleep(wait)
				if mine.gone() || no {
					return errors.New("refused")
				}
				mu.Lock()
				defer mu.Unlock()
				for _, x := range a {
					if k := fmt.Sprint(x.ServiceID, x.Event, x.Since.UnixMilli()); !seen[k] {
						seen[k] = true
						heard[x.ServiceID] = append(heard[x.ServiceID], heardOf{x.Event, x.Since, time.Now()})
					}
				}
				return nil
			}}
		r = myservices.NewRunner(o)
		var ctx context.Context
		ctx, stop = context.WithCancel(context.Background())
		ended = make(chan struct{})
		go func(r *myservices.Runner, e chan struct{}) { r.Run(ctx); close(e) }(r, ended)
	}
	for i := range uint64(4) {
		repo.Plans[i+1] = "pro"
		for k := range 6 {
			_, _ = repo.CreateService(context.Background(), store.Service{TeamID: i + 1, Name: "x", Address: fmt.Sprintf("https://t%dk%d.com/", i, k), EveryS: 60 * uint32(1+4*(k%2)), FailAfter: 3}, -1, true, now())
		}
		id, _ := repo.CreateService(context.Background(), store.Service{TeamID: i + 1, Name: "p", EveryS: 600, FailAfter: 1}, -1, true, now())
		pings = append(pings, id)
	}
	start()

	for range 60 {
		time.Sleep(time.Duration(rnd.IntN(200000)) * time.Millisecond)
		for _, id := range pings {
			if rnd.IntN(3) == 0 {
				r.Ping(id, rnd.IntN(5) == 0, now())
			}
		}
		switch rnd.IntN(8) {
		case 0:
			db.die()
			stop()
			<-ended
			start()
		case 1:
			stop()
			<-ended
			time.Sleep(time.Duration(rnd.IntN(100)) * time.Second)
			start()
		case 2:
			mu.Lock()
			refuse = !refuse
			mu.Unlock()
		}
	}
	mu.Lock()
	refuse = false
	mu.Unlock()
	time.Sleep(40 * time.Minute)
	synctest.Wait()

	repo.Set(func() {
		for id := range uint64(100) {
			if repo.Rows[id] == nil {
				continue
			}
			l := repo.Lives[id]
			open := 0
			for _, o := range repo.Outages {
				if o.ServiceID != id {
					continue
				}
				if o.EndedAt.IsZero() {
					open++
				}
			}

			if want := l.State == uint8(myservices.NotAnswering); (open == 1) != want {
				t.Errorf("service %d in state %d has %d open outages", id, l.State, open)
			}
			// The last word a team heard is what is.
			if h := heard[id]; len(h) > 0 && time.Since(l.Since) > 15*time.Minute {
				last := h[len(h)-1]
				if (last.e == myservices.Failing) != (l.State == uint8(myservices.NotAnswering)) && l.State != uint8(myservices.NoReading) {
					t.Errorf("service %d is in state %d since %v; the last it heard: %v at %v (since %v)", id, l.State, l.Since, last.e, last.when, last.since)
				}
			}
		}
	})
	stop()
	<-ended
}

// SC5: forty teams whose own webhooks never answer, and one team beside them.
func TestSC5TeamsThatHangHoldUpNoOther(t *testing.T) {
	for off := range 10 {
		t.Run(fmt.Sprint(off), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				repo, w := mstest.New(), &web{}
				g := &rig{t: t, repo: repo, web: w, now: time.Now()}
				var mu sync.Mutex
				var told time.Time
				o := myservices.Options{Repo: repo, Checker: w, Limits: limits, Now: func() time.Time { return time.Now().UTC() }, Log: &logs{},
					Alert: func(ctx context.Context, a []myservices.Alert) error {
						if a[0].TeamID <= 40 {
							// deliverServices: one webhook call after the other, twice ten seconds each.
							select {
							case <-ctx.Done():
								return ctx.Err()
							case <-time.After(time.Duration(len(a)) * 20500 * time.Millisecond):
								return nil
							}
						}
						mu.Lock()
						told = time.Now()
						mu.Unlock()
						return nil
					}}
				for team := range uint64(41) {
					repo.Plans[team+1] = "pro"
					n := 18
					if team == 40 {
						n = 1
					}
					for i := range n {
						g.put(team+1, fmt.Sprintf("https://t%dn%d.com/", team, i), time.Minute)
					}
				}
				ctx, stop := context.WithCancel(t.Context())
				ended := make(chan struct{})
				go func() { myservices.NewRunner(o).Run(ctx); close(ended) }()
				time.Sleep(3 * time.Minute)
				w.sees(func(a string) netguard.Answer {
					if a == "https://t40n0.com/" {
						return fine
					}
					return down
				})
				time.Sleep(time.Duration(off+1) * time.Minute)
				w.set(down)
				at := time.Now()
				for {
					time.Sleep(10 * time.Second)
					mu.Lock()
					x := told
					mu.Unlock()
					if !x.IsZero() || time.Since(at) > time.Hour {
						break
					}
				}
				if d := told.Sub(at); told.IsZero() || d > 4*time.Minute {
					t.Errorf("the other team was told %v after its site failed", d)
				}
				stop()
				<-ended
				time.Sleep(2 * time.Hour)
			})
		})
	}
}
