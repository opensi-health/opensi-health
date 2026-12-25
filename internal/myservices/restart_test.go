package myservices_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
)

// What a stop, a crash, a second process or a hanging database must not
// change. start alone is a crash: nothing was written on the way out.

// six gives a team six services, checked every minute and answering.
func six(t *testing.T) (*rig, []uint64) {
	t.Helper()

	g := newRig(t)
	g.repo.Plans[1] = "pro"

	var ids []uint64
	for i := range 6 {
		ids = append(ids, g.put(1, fmt.Sprintf("https://s%d.com/", i), time.Minute))
	}

	g.pass(5 * time.Minute)

	return g, ids
}

// told counts the alerts of each kind.
func (g *rig) told() map[myservices.Event]int {
	n := map[myservices.Event]int{}
	for _, a := range g.alerts {
		n[a.Event]++
	}

	return n
}

// SC3: whatever the moment of a crash, a failure and its end are each told
// of once by the time both are over, or, where the failure was over before
// its alert could go, its end is.
func TestSC3NoMomentOfACrashSwallowsAnAlert(t *testing.T) {
	for _, down1 := range []time.Duration{150 * time.Second, 3 * time.Minute, 200 * time.Second, 5 * time.Minute, 7 * time.Minute} {
		for _, up := range []time.Duration{0, 10 * time.Second, 70 * time.Second, 130 * time.Second, 4 * time.Minute} {
			g, ids := six(t)

			// A receiver that knows what it has already, as ours does.
			heard := map[string]bool{}
			g.o.Alert = func(_ context.Context, a []myservices.Alert) error {
				g.clock.Lock()
				defer g.clock.Unlock()

				for _, x := range a {
					if k := fmt.Sprint(x.ServiceID, x.Event, x.Since.UnixMilli()); !heard[k] {
						heard[k], g.alerts = true, append(g.alerts, x)
					}
				}

				return nil
			}
			g.start()
			g.pass(time.Minute)

			g.web.set(down)
			g.pass(down1)

			if up > 0 {
				g.web.set(fine)
				g.pass(up)
			}

			g.start()
			g.web.set(fine)
			g.pass(20 * time.Minute)

			ended := map[uint64]int{}
			for _, a := range g.alerts {
				if a.Event == myservices.Recovered {
					ended[a.ServiceID]++
				}
			}

			for _, id := range ids {
				outages := 0
				for _, o := range g.repo.Outages {
					if o.ServiceID == id {
						outages++
					}

					if o.EndedAt.IsZero() {
						t.Errorf("down %v, up %v: an outage is still open", down1, up)
					}
				}

				if ended[id] != outages {
					t.Errorf("down %v, up %v: service %d had %d outages, and the end of %d was told", down1, up, id, outages, ended[id])
				}
			}
		}
	}
}

// SC3: an alert that nobody has taken when the process ends is sent by the
// next one.
func TestSC3AnAlertOnItsWayAtAStopIsNotLost(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)

	taken := make(chan struct{})
	g.o.Alert = func(ctx context.Context, _ []myservices.Alert) error {
		<-taken

		return errors.New("the process ended")
	}
	g.start()
	g.r.Tick(t.Context())
	g.web.set(down)

	for g.repo.Lives[id].State != uint8(myservices.NotAnswering) {
		g.later(10 * time.Second)
		g.r.Tick(t.Context())
		settle(g)
		g.repo.Set(func() {})
	}

	old := g.r
	g.o.Alert = g.hear
	g.start()
	g.pass(5 * time.Minute)

	if n := g.told(); n[myservices.Failing] != 1 {
		t.Errorf("told %v", n)
	}

	close(taken)
	old.Wait()
}

// SC3: alerts that are refused come again, and a team that cannot be told
// holds up no other.
func TestSC3AnAlertThatIsRefusedComesAgain(t *testing.T) {
	g, _ := six(t)

	var bad atomic.Bool
	bad.Store(true)

	g.o.Alert = func(ctx context.Context, a []myservices.Alert) error {
		if bad.Load() {
			return errors.New("the database is away")
		}

		return g.hear(ctx, a)
	}
	g.start()
	g.web.set(down)
	g.pass(15 * time.Minute)
	bad.Store(false)
	g.pass(5 * time.Minute)

	if n := g.told(); n[myservices.Failing] != 6 {
		t.Errorf("told %v, want six failures", n)
	}
}

// SC3: we give a service up only once its team knows.
func TestSC3AServiceGivenUpIsStoredOnceItsTeamKnows(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.pass(2 * time.Minute)
	g.web.set(down)
	g.pass(5 * time.Minute)

	g.o.Alert = func(context.Context, []myservices.Alert) error { return errors.New("no") }
	g.start()
	g.now = g.now.Add(myservices.GiveUpAfter)
	g.pass(20 * time.Minute)

	if !g.repo.Rows[id].PausedAt.IsZero() {
		t.Fatal("paused, and its team was not told")
	}

	g.o.Alert = g.hear
	g.start()
	g.pass(20 * time.Minute)

	if n := g.told(); n[myservices.GaveUp] != 1 || g.repo.Rows[id].PausedWhy != myservices.PausedFailing {
		t.Errorf("told %v, paused %q", n, g.repo.Rows[id].PausedWhy)
	}
}

// What is held for a service is not sent once it was removed.
func TestARemovedServiceIsNotTalkedAbout(t *testing.T) {
	g, ids := six(t)
	g.web.set(down)

	for len(g.alerts) < 3 {
		g.pass(time.Second)
	}

	g.pass(50 * time.Second)

	n := len(g.alerts)
	if _, err := g.m.Remove(t.Context(), 1, ids); err != nil {
		t.Fatal(err)
	}

	if g.pass(5 * time.Minute); len(g.alerts) != n {
		t.Errorf("%d alerts about services that were removed", len(g.alerts)-n)
	}
}

// SC3: a day that ends while we are stopped is kept, but for its last hour
// after a crash.
func TestSC3AStopAtMidnightKeepsTheDay(t *testing.T) {
	for _, crash := range []bool{false, true} {
		g := newRig(t)
		g.repo.Plans[1] = "pro"
		id := g.put(1, "https://s1.com/", 5*time.Minute)
		g.now = time.Date(2026, 12, 23, 0, 0, 5, 0, time.UTC)
		g.pass(24*time.Hour - 30*time.Second)

		if !crash {
			g.stop()
		}

		g.now = g.now.Add(time.Minute)
		g.start()
		g.pass(3 * time.Hour)
		g.stop()

		least := 287
		if crash {
			least -= 12
		}

		if d := g.repo.Days[id]["2026-12-23"]; d.Checks < least || d.Checks > 289 {
			t.Errorf("crash %v: the day has %d checks, want at least %d", crash, d.Checks, least)
		}
	}
}

// A clock that goes back over midnight does not start the finished day anew.
func TestAFinishedDayStaysFinished(t *testing.T) {
	g := newRig(t)
	id := g.ping(1, "free", "job", time.Hour)
	g.now = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)

	for range 22 {
		g.m.Ping(id, false)
		g.pass(time.Hour)
	}

	m := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	g.r.Ping(id, false, m)
	g.r.Ping(id, false, m.Add(-time.Millisecond))
	g.r.Ping(id, false, m.Add(time.Millisecond))
	g.now = m.Add(time.Minute)
	g.pass(time.Minute)

	if n := g.repo.Days[id]["2026-12-23"].Checks; n < 22 {
		t.Errorf("the finished day has %d checks", n)
	}
}

// What changes beside My services, or on another process, is known within a
// minute or two: a deploy has two processes for a moment.
func TestChangesOfAnotherProcessAreSeen(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.pass(2 * time.Minute)

	old := g.m
	g.stop()
	g.start()
	g.web.set(down)
	g.pass(5 * time.Minute)

	in := myservices.Input{Name: "chat", Address: "https://new.example.org/", Every: time.Minute}
	if err := old.Edit(t.Context(), 1, "pro", id, in); err != nil {
		t.Fatal(err)
	}

	g.pass(2 * time.Minute)
	g.web.reset()
	g.web.set(fine)
	g.pass(3 * time.Minute)

	if n, was := g.web.of(in.Address), g.web.of("https://chat.example.com/health"); n != 3 || was != 0 {
		t.Errorf("the new address was asked %d times, the old one %d", n, was)
	}

	if v := g.view(1, "pro", id); v.Shown() != "answering" || g.repo.Outages[0].EndedAt.IsZero() {
		t.Errorf("%s, outages %+v", v.Shown(), g.repo.Outages)
	}
}

func TestRoomMadeByACheckOfAModelIsUsed(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1], g.repo.Others[1] = "pro", 20
	g.put(1, "https://s1.com/", time.Minute)
	g.pass(5 * time.Minute)

	if g.web.count() != 0 {
		t.Fatal("checked beyond the plan")
	}

	g.repo.Set(func() { g.repo.Others[1] = 5 })

	if g.pass(3 * time.Minute); g.web.count() == 0 {
		t.Error("within the plan, and not checked")
	}
}

// An outage whose start could not be written is over with a pause or an edit
// all the same.
func TestAnOutageDoesNotOutliveAPause(t *testing.T) {
	for _, edit := range []bool{false, true} {
		g := newRig(t)
		id := g.add(1, "pro", "chat", time.Minute)
		g.pass(2 * time.Minute)

		bad := true
		g.repo.Set(func() {
			g.repo.Fail = func(op string) error {
				if bad && (op == "open" || op == "cut") {
					return errors.New("the database is away")
				}

				return nil
			}
		})
		g.web.set(down)

		for len(g.alerts) == 0 {
			g.pass(time.Second)
		}

		if edit {
			in := myservices.Input{Name: "chat", Address: "https://new.example.org/", Every: time.Minute}
			if err := g.m.Edit(t.Context(), 1, "pro", id, in); err != nil {
				t.Fatal(err)
			}
		}

		g.repo.Set(func() { bad = false })

		if !edit {
			if _, err := g.m.Pause(t.Context(), 1, []uint64{id}); err != nil {
				t.Fatal(err)
			}
		}

		g.web.set(fine)
		g.pass(time.Hour)

		if len(g.repo.Outages) != 1 || g.repo.Outages[0].EndedAt.IsZero() {
			t.Errorf("edit %v: outages %+v", edit, g.repo.Outages)
		}
	}
}

// hanging is a database whose reads do not come back.
type hanging struct {
	*mstest.Repo
	on atomic.Bool
}

func (h *hanging) TeamSums(ctx context.Context) (map[uint64]uint64, error) {
	if h.on.Load() {
		<-ctx.Done()

		return nil, ctx.Err()
	}

	return h.Repo.TeamSums(ctx)
}

// A database that hangs is waited for ten seconds and then left alone for
// thirty, and the checks go on.
func TestADatabaseThatHangsDoesNotStopTheChecks(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "pro"
	g.put(1, "https://s1.com/", time.Minute)

	db := &hanging{Repo: g.repo}
	g.o.Repo = db
	g.start()
	g.pass(2 * time.Minute)

	defer myservices.Patience(20 * time.Millisecond)()

	db.on.Store(true)
	g.web.reset()
	g.pass(5 * time.Minute)

	if n := g.web.count(); n != 5 {
		t.Errorf("%d checks in five minutes, want 5", n)
	}
}

// SC8: what is resumed together must find room together.
func TestSC8ResumingManyNeedsRoomForAll(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "pro"

	var ids []uint64
	for i := range 20 {
		ids = append(ids, g.put(1, fmt.Sprintf("https://busy.com/%d", i), time.Minute))
	}

	g.repo.Set(func() {
		for _, id := range ids {
			g.repo.Rows[id].PausedAt = g.now
		}
	})
	g.pass(time.Minute)

	if _, err := g.m.Resume(t.Context(), 1, ids); !errors.Is(err, myservices.ErrBusySite) {
		t.Errorf("twenty at once: %v", err)
	}

	if n, err := g.m.Resume(t.Context(), 1, ids[:6]); n != 6 || err != nil {
		t.Errorf("six: %d, %v", n, err)
	}
}

func (g *rig) ping(team uint64, plan, name string, every time.Duration) uint64 {
	g.t.Helper()

	id, err := g.m.Add(g.t.Context(), team, plan, myservices.Input{Name: name, Every: every, Ping: true})
	if err != nil {
		g.t.Fatal(err)
	}

	return id
}

// SC10: a job that is on time all along is not called late by a crash.
func TestSC10ACrashMakesNoPingLate(t *testing.T) {
	for m := range 60 {
		g := newRig(t)
		g.repo.Plans[1] = "pro"
		id := g.ping(1, "pro", "job", 10*time.Minute)

		for i := range 15 {
			g.put(2+uint64(i), fmt.Sprintf("https://s%d.com/", i), 5*time.Minute)
		}

		for i := range 125 + m {
			if i == 95+m {
				g.start()
			}

			if i%10 == 0 {
				g.m.Ping(id, false)
			}

			g.pass(time.Minute)
		}

		if len(g.alerts) > 0 {
			t.Fatalf("a crash in minute %d: %+v", 95+m, g.alerts)
		}
	}
}

// SC10: neither does a plan that takes the job in again, or a shorter
// interval.
func TestSC10AChangeMakesNoPingLate(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "pro"

	for i := range 3 {
		g.put(1, fmt.Sprintf("https://s%d.com/", i), 5*time.Minute)
	}

	id := g.ping(1, "pro", "job", time.Hour)
	g.m.Ping(id, false)
	g.pass(2 * time.Minute)
	g.repo.Set(func() { g.repo.Plans[1] = "free" })

	for range 5 {
		g.pass(58 * time.Minute)
		g.m.Ping(id, false)
		g.pass(2 * time.Minute)
	}

	g.repo.Set(func() { g.repo.Plans[1] = "pro" })

	if g.pass(10 * time.Minute); len(g.alerts) != 0 {
		t.Errorf("after the plan came back: %+v", g.alerts)
	}

	id = g.ping(2, "free", "seldom", 24*time.Hour)
	g.m.Ping(id, false)
	g.pass(5 * time.Hour)
	g.alerts = nil

	if err := g.m.Edit(t.Context(), 2, "free", id, myservices.Input{Name: "seldom", Ping: true, Every: time.Hour}); err != nil {
		t.Fatal(err)
	}

	if g.pass(time.Hour); slicesHas(g.alerts, id) {
		t.Errorf("an hour after the interval became one: %+v", g.alerts)
	}

	if g.pass(15 * time.Minute); !slicesHas(g.alerts, id) {
		t.Error("never called late under the new interval")
	}
}

func slicesHas(a []myservices.Alert, id uint64) bool {
	for _, x := range a {
		if x.ServiceID == id {
			return true
		}
	}

	return false
}
