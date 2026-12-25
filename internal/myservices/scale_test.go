package myservices_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// put stores a service without the form, as a load of them comes from the
// database.
func (g *rig) put(team uint64, address string, every time.Duration) uint64 {
	g.t.Helper()

	id, err := g.repo.CreateService(g.t.Context(), store.Service{
		TeamID: team, Name: fmt.Sprintf("n%d", len(g.repo.Rows)+1), Address: address, EveryS: uint32(every / time.Second), FailAfter: 3,
	}, -1, true, g.now)
	if err != nil {
		g.t.Fatal(err)
	}

	return id
}

// sees makes the sites answer as f says.
func (w *web) sees(f func(address string) netguard.Answer) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.answer = f
}

func (w *web) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.asked = nil
}

func (w *web) of(address string) int {
	w.mu.Lock()
	defer w.mu.Unlock()

	n := 0

	for _, a := range w.asked {
		if a == address {
			n++
		}
	}

	return n
}

// stop ends the process the way a deploy does; crash does not let it write.
func (g *rig) stop() {
	ctx, stop := context.WithCancel(g.t.Context())
	stop()
	g.r.Run(ctx)
}

var fine = netguard.Answer{Code: 200, Took: 100 * time.Millisecond}

// SC1: ten thousand services are spread evenly over their interval, and a
// restart does not bunch them.
func TestSC1ChecksAreSpreadEvenly(t *testing.T) {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	var bins [30]int

	for i := range 10_000 {
		s := myservices.Slot(fmt.Sprintf("https://s%d.com/", i), 5*time.Minute, at)
		if d := s.Sub(at); d <= 0 || d > 5*time.Minute {
			t.Fatalf("place %v is not within the interval", d)
		}

		if again := myservices.Slot(fmt.Sprintf("https://s%d.com/", i), 5*time.Minute, s); !again.Equal(s.Add(5 * time.Minute)) {
			t.Fatalf("after %v comes %v", s, again)
		}

		bins[int(s.Sub(at).Seconds()-0.0001)/10]++
	}

	for i, n := range bins {
		if n < 250 || n > 420 { // 333 on average
			t.Errorf("%d checks in ten seconds number %d", n, i)
		}
	}

	g := newRig(t)
	for i := range 600 {
		g.repo.Plans[uint64(i)] = "pro"
		g.put(uint64(i), fmt.Sprintf("https://s%d.com/", i), 5*time.Minute)
	}

	g.tick()
	g.tick()
	g.pass(10 * time.Minute)
	g.stop()

	// Down for an hour: all are overdue.
	g.now = g.now.Add(time.Hour)
	g.web.reset()
	g.start()

	most := 0

	for range 30 {
		n := g.web.count()
		g.pass(10 * time.Second)
		most = max(most, g.web.count()-n)
	}

	if n := g.web.count(); n < 570 || n > 600 || most > 45 {
		t.Errorf("after a restart: %d checks in five minutes, %d of them in the same ten seconds", n, most)
	}
}

// SC2: one call does for everybody who watches an address, and each judges
// the answer by what it expects.
func TestSC2OneCallForAllWhoWatchAnAddress(t *testing.T) {
	const address = "https://api.example.com/health"

	g := newRig(t)

	for team := uint64(1); team <= 50; team++ {
		g.put(team, address, 5*time.Minute)
	}

	g.repo.Plans[60] = "pro"
	quick := g.put(60, address, time.Minute)
	picky := g.put(61, address, 5*time.Minute)
	g.repo.Set(func() { g.repo.Rows[picky].ExpectText = "all good" })

	g.web.sees(func(string) netguard.Answer {
		return netguard.Answer{Code: 200, Took: time.Millisecond, Body: []byte("not quite")}
	})
	g.tick()

	if n := g.web.count(); n != 1 {
		t.Fatalf("%d calls for the first check of 52 services at one address", n)
	}

	g.pass(3 * time.Minute)
	g.web.reset()
	g.pass(time.Hour)

	if n := g.web.count(); n < 60 || n > 61 {
		t.Errorf("%d calls in an hour, want the 60 of the one who asks every minute", n)
	}

	if got := g.view(61, "free", picky); got.Shown() != "down" || got.Live.Reason != "text_missing" {
		t.Errorf("the one who expects a text: %s, %s", got.Shown(), got.Live.Reason)
	}

	if len(g.alerts) != 1 || g.alerts[0].TeamID != 61 {
		t.Errorf("alerts %+v, want one, to the team that expects a text", g.alerts)
	}

	for team := uint64(1); team <= 50; team++ {
		v, err := g.m.List(t.Context(), team, "free")
		if c := myservices.Last24(v[0].Live.Hours, g.now); err != nil || v[0].Shown() != "answering" || c.Checks < 12 || c.Checks > 14 {
			t.Fatalf("team %d: %s, %+v, want a check every five minutes", team, v[0].Shown(), c)
		}
	}

	if l := g.m.Load(); l != 1 {
		t.Errorf("52 services at one address ask for %v calls a minute, want 1", l)
	}

	// The quick one leaves: the others keep their own pace.
	if _, err := g.m.Pause(t.Context(), 60, []uint64{quick}); err != nil {
		t.Fatal(err)
	}

	g.web.reset()
	g.pass(time.Hour)

	if n := g.web.count(); n != 12 {
		t.Errorf("%d calls in an hour without the quick one, want 12", n)
	}
}

// SC3: an outage that begins, or ends, while we are stopped is told of.
func TestSC3AStopHidesNoOutage(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", 5*time.Minute)
	g.tick()
	g.pass(6 * time.Minute)
	g.stop()

	g.web.set(down)
	g.now = g.now.Add(20 * time.Minute)
	g.start()
	g.pass(8 * time.Minute) // up to five for its turn, two more for the count

	if len(g.alerts) != 1 || g.alerts[0].Event != myservices.Failing {
		t.Fatalf("it failed while we were stopped: %+v", g.alerts)
	}

	g.stop()
	g.web.set(fine)
	g.now = g.now.Add(20 * time.Minute)
	g.start()
	g.pass(8 * time.Minute)

	if len(g.alerts) != 2 || g.alerts[1].Event != myservices.Recovered || g.view(1, "pro", id).Shown() != "answering" {
		t.Errorf("it came back while we were stopped: %+v", g.alerts)
	}
}

// SC3: a crash loses counts of an hour at most, and neither a streak nor an
// alert.
func TestSC3ACrashLosesNoStreakAndNoAlert(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.tick()
	g.pass(3 * time.Hour)

	before := myservices.Last24(g.view(1, "pro", id).Live.Hours, g.now)

	g.web.set(down)
	g.until() // the first failure is written

	g.start() // no stop: it crashed
	g.pass(3 * time.Minute)

	v := g.view(1, "pro", id)
	if len(g.alerts) != 1 || v.Shown() != "down" {
		t.Fatalf("after a crash in the middle of a streak: %d alerts, %s", len(g.alerts), v.Shown())
	}

	if c := myservices.Last24(v.Live.Hours, g.now); c.Checks < before.Checks {
		t.Errorf("%d checks of %d are left", c.Checks, before.Checks)
	}

	if d := v.Live.Today; d == nil || d.Checks < before.Checks || d.Answered < before.Answered {
		t.Errorf("the day in progress is %+v after %+v", d, before)
	}

	// The alert was stored as due, and we crashed before it went.
	g = newRig(t)
	id = g.add(1, "pro", "chat", time.Minute)
	g.tick()
	g.o.Alert = nil
	g.start()
	g.web.set(down)
	g.pass(3 * time.Minute)

	// As the row is when the state is written and the alert has not gone:
	// see the next test.
	g.repo.Set(func() {
		l := g.repo.Lives[id]
		l.ToldSince = time.Time{}
		g.repo.Lives[id] = l
	})

	g.o.Alert = g.hear
	g.start()
	g.pass(3 * time.Minute)

	since := g.view(1, "pro", id).Live.Since
	if len(g.alerts) != 1 || g.alerts[0].Event != myservices.Failing || !g.alerts[0].Since.Equal(since) {
		t.Errorf("the alert that had not gone: %+v, want one since %v", g.alerts, since)
	}

	g.pass(time.Hour)

	if len(g.alerts) != 1 {
		t.Errorf("told %d times", len(g.alerts))
	}
}

// SC3: until its alert is sent, a failure is stored as one the team was not
// told of.
func TestSC3AnAlertIsStoredAsToldOnlyOnceItIs(t *testing.T) {
	g := newRig(t)

	var stored time.Time

	id := g.add(1, "pro", "chat", time.Minute)
	g.o.Alert = func(context.Context, []myservices.Alert) error {
		g.repo.Set(func() { stored = g.repo.Lives[id].ToldSince })

		return nil
	}
	g.start()
	g.tick()
	g.web.set(down)
	stored = g.now
	g.pass(4 * time.Minute)

	if !stored.IsZero() {
		t.Error("when the alert left, it was already stored as sent")
	}

	g.pass(time.Minute)

	if g.repo.Lives[id].ToldSince.IsZero() || g.repo.Lives[id].State != uint8(myservices.NotAnswering) {
		t.Errorf("afterwards: %+v", g.repo.Lives[id])
	}
}

// SC4: while our own connection is the trouble, no site is blamed and none is
// asked more often than usual; what a site does answer still counts.
func TestSC4OurOwnTroubleMakesNoStorm(t *testing.T) {
	g := newRig(t)
	trusted := true
	g.o.Trusted = func(time.Time) bool { return trusted }
	g.start()

	for i := range 100 {
		g.repo.Plans[uint64(i)] = "pro"
		g.put(uint64(i), fmt.Sprintf("https://s%d.com/", i), 5*time.Minute)
	}

	g.pass(10 * time.Minute)

	trusted = false

	g.web.sees(func(a string) netguard.Answer {
		if a == "https://s7.com/" {
			return netguard.Answer{Code: 500, Took: time.Millisecond}
		}

		return down
	})
	g.web.reset()
	g.pass(time.Hour)

	if n := g.web.count(); n > 1230 {
		t.Errorf("%d calls in an hour, want the usual 1,200 and a few", n)
	}

	if len(g.alerts) != 1 || g.alerts[0].TeamID != 7 || g.alerts[0].Reason != string(myservices.ErrorStatus) {
		t.Errorf("alerts %+v, want only the site that answered with an error", g.alerts)
	}

	// Held up ourselves is the same: a site may have answered in time.
	g = newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.tick()
	g.web.set(down)

	for range 60 {
		g.r.Stall(g.now)
		g.pass(10 * time.Second)
	}

	if v := g.view(1, "pro", id); v.Shown() != "answering" || len(g.alerts) != 0 {
		t.Errorf("while this process was held up: %s, %d alerts", v.Shown(), len(g.alerts))
	}
}

// SC5: sites that never answer hold up nobody else.
func TestSC5SlowSitesHoldUpNobody(t *testing.T) {
	g := newRig(t)

	for i := range 400 {
		g.repo.Plans[uint64(i)] = "pro"
		g.put(uint64(i), fmt.Sprintf("https://slow%d.com/", i), time.Minute)
	}

	g.web.set(netguard.Answer{Reason: netguard.TooSlow, Took: 10 * time.Second})

	for range 6 { // everybody's first check
		g.pass(10 * time.Second)
	}

	for i := range 100 {
		g.repo.Plans[uint64(1000+i)] = "pro"
		g.put(uint64(1000+i), fmt.Sprintf("https://good%d.com/", i), time.Minute)
	}

	// From now on the slow ones do not come back at all.
	hang := make(chan struct{})

	g.web.sees(func(a string) netguard.Answer {
		if strings.Contains(a, "slow") {
			<-hang
		}

		return fine
	})
	g.web.reset()

	for range 8 {
		g.later(10 * time.Second)
		g.r.Tick(t.Context())
		settle(g)
	}

	slow, good := 0, map[string]bool{}

	for _, a := range slices.Clone(g.web.asked) {
		if strings.Contains(a, "slow") {
			slow++
		} else {
			good[a] = true
		}
	}

	if len(good) != 100 || slow != myservices.AtOnce/2 {
		t.Errorf("%d of 100 good sites were asked beside %d that hang, want all beside %d", len(good), slow, myservices.AtOnce/2)
	}

	close(hang)
	g.r.Wait()
}

// settle waits until the number of calls stands still.
func settle(g *rig) {
	for n := -1; n != g.web.count(); time.Sleep(15 * time.Millisecond) {
		n = g.web.count()
	}
}

// SC6: when there is not room for all, every team gets a turn before any gets
// a second.
func TestSC6NoTeamStarvesAnother(t *testing.T) {
	g := newRig(t)
	g.o.Limits = func(string) myservices.Limits { return myservices.Limits{Services: -1, Fastest: time.Minute} }
	g.start()

	for i := range 1000 {
		g.put(1, fmt.Sprintf("https://big%d.com/", i), time.Minute)
	}

	for team := uint64(2); team <= 101; team++ {
		g.put(team, fmt.Sprintf("https://small%d.com/", team), time.Minute)
	}

	g.web.block = make(chan struct{})
	g.r.Tick(t.Context())
	settle(g)

	big, small := 0, 0

	for _, a := range slices.Clone(g.web.asked) {
		if strings.Contains(a, "big") {
			big++
		} else {
			small++
		}
	}

	if small != 100 || big != myservices.TeamAtOnce {
		t.Errorf("%d of the 100 small teams were asked, and %d of the big one's; want all, and %d", small, big, myservices.TeamAtOnce)
	}

	close(g.web.block)
	g.r.Wait()
}

// SC7: a big host that fails is a few messages to a team, not one for each
// service, and leaves out none.
func TestSC7ABigHostThatFailsIsNoFlood(t *testing.T) {
	g := newRig(t)

	g.repo.Plans[1], g.repo.Plans[2] = "pro", "pro"
	for i := range 20 {
		g.put(1, fmt.Sprintf("https://p%d.bighost.com/", i), 5*time.Minute)
	}

	other := g.put(2, "https://elsewhere.net/", 5*time.Minute)
	g.repo.Set(func() {
		g.repo.Domains = append(g.repo.Domains, store.TeamDomain{TeamID: 1, Domain: "bighost.com", ProvedAt: g.now})
	})
	g.pass(6 * time.Minute)

	g.web.set(down)
	g.pass(15 * time.Minute)

	seen := map[uint64]int{}

	for _, m := range g.messages {
		for _, a := range m {
			seen[a.ServiceID]++

			if a.TeamID != m[0].TeamID {
				t.Error("one message names services of two teams")
			}
		}
	}

	if len(seen) != 21 || seen[other] != 1 {
		t.Errorf("%d of 21 services were told of", len(seen))
	}

	for id, n := range seen {
		if n != 1 {
			t.Errorf("service %d was told of %d times", id, n)
		}
	}

	mine := 0

	for _, m := range g.messages {
		if m[0].TeamID == 1 {
			mine++
		}
	}

	if mine > 7 {
		t.Errorf("%d messages to one team about 20 services", mine)
	}

	// What is held is not lost by a stop.
	g.alerts = nil
	g.web.set(fine)
	g.pass(5*time.Minute + 30*time.Second)
	g.stop()

	back := len(g.alerts)

	up := 0
	for _, team := range []uint64{1, 2} {
		list, err := g.m.List(t.Context(), team, "pro")
		if err != nil {
			t.Fatal(err)
		}

		for _, v := range list {
			if v.Shown() == "answering" {
				up++
			}
		}
	}

	if up == 0 || back != up {
		t.Errorf("%d services are back, and %d were told of", up, back)
	}
}

// SC8: when we are full we say so. Nothing is added that we would check late,
// and a check that is late is shown as late.
func TestSC8WhenWeAreFullWeSaySo(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "pro"

	first := g.put(1, "https://first.com/", time.Minute)

	for i := range myservices.AtOnce + 50 {
		g.repo.Plans[uint64(10+i)] = "pro"
		g.put(uint64(10+i), fmt.Sprintf("https://s%d.com/", i), time.Minute)
	}

	// Every call hangs, so that there is room for no more.
	g.web.block = make(chan struct{})
	g.r.Tick(t.Context())
	settle(g)

	if b := g.m.Behind(); b != 0 {
		t.Errorf("behind by %v at once", b)
	}

	g.now = g.now.Add(3 * time.Minute)
	g.r.Tick(t.Context())

	if b := g.m.Behind(); b != 3*time.Minute {
		t.Errorf("behind by %v, want 3 minutes", b)
	}

	if _, err := g.m.Add(t.Context(), 1, "pro", myservices.Input{Name: "x", Address: "https://one-more.com", Every: time.Minute}); !errors.Is(err, myservices.ErrFull) {
		t.Errorf("adding while checks run late: %v", err)
	}

	late := 0

	for i := range myservices.AtOnce + 50 {
		list, err := g.m.List(t.Context(), uint64(10+i), "pro")
		if err != nil {
			t.Fatal(err)
		}

		if list[0].Live.Late >= 3*time.Minute {
			late++
		}
	}

	if late != 51 || g.view(1, "pro", first).Live.Late != 0 {
		t.Errorf("%d services are shown as late, want the 51 that wait", late)
	}

	if !slices.ContainsFunc(g.log.lines, func(s string) bool { return strings.Contains(s, "late") }) {
		t.Error("the log does not say that checks run late")
	}

	close(g.web.block)
	g.r.Wait()
	g.web.mu.Lock()
	g.web.block = nil
	g.web.mu.Unlock()
	g.pass(2 * time.Minute)

	if b := g.m.Behind(); b != 0 {
		t.Errorf("still behind by %v once there is room", b)
	}

	if _, err := g.m.Add(t.Context(), 1, "pro", myservices.Input{Name: "x", Address: "https://one-more.com", Every: time.Minute}); err != nil {
		t.Errorf("adding again: %v", err)
	}
}

// SC8: a website that gets as many checks as we allow takes no more
// services, but for the address already checked and for its owner.
func TestSC8AWebsiteWithEnoughChecksTakesNoMore(t *testing.T) {
	g := newRig(t)

	add := func(team uint64, address string) error {
		g.repo.Plans[team] = "pro"
		_, err := g.m.Add(t.Context(), team, "pro", myservices.Input{Name: "x", Address: address, Every: time.Minute})

		return err
	}

	for i := range myservices.PerDomain {
		if err := add(uint64(i+1), fmt.Sprintf("https://busy.com/%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	if err := add(50, "https://busy.com/another"); !errors.Is(err, myservices.ErrBusySite) || code(err) != http.StatusServiceUnavailable {
		t.Errorf("one more address: %v", err)
	}

	if len(g.repo.Rows) != myservices.PerDomain {
		t.Errorf("%d services are stored", len(g.repo.Rows))
	}

	if err := add(51, "https://busy.com/3"); err != nil {
		t.Errorf("an address that is checked already: %v", err)
	}

	g.repo.Set(func() {
		g.repo.Domains = append(g.repo.Domains, store.TeamDomain{TeamID: 52, Domain: "busy.com", ProvedAt: g.now})
	})
	g.pass(2 * time.Minute)

	if err := add(52, "https://busy.com/mine"); err != nil {
		t.Errorf("the owner: %v", err)
	}
}

// SC9: a quiet service writes its state and its day once an hour, and nobody reads all of them
// to find out that nothing changed.
func TestSC9QuietServicesCostTheDatabaseNothing(t *testing.T) {
	g := newRig(t)

	for i := range 200 {
		g.put(uint64(i+1), fmt.Sprintf("https://s%d.com/", i), 5*time.Minute)
	}

	g.pass(20 * time.Minute)
	g.repo.Set(func() { g.repo.Read, g.repo.Wrote = 0, 0 })
	g.pass(4 * time.Hour)

	if n := g.repo.Wrote; n < 1560 || n > 1640 {
		t.Errorf("%d rows written in four hours by 200 quiet services, want about 1600", n)
	}

	if n := g.repo.Read; n != 0 {
		t.Errorf("the services were read %d times though nothing changed", n)
	}

	// Removed by somebody else, as when an account is deleted: seen within a
	// minute, and not asked again.
	g.repo.Set(func() { delete(g.repo.Rows, 5) })
	g.pass(time.Minute + 10*time.Second)
	g.web.reset()
	g.pass(10 * time.Minute)

	if n := g.web.of("https://s4.com/"); n != 0 || g.repo.Read != 1 {
		t.Errorf("a service that is gone was asked %d times, %d reads", n, g.repo.Read)
	}
}

// SC10: a service that reports to us is late once its interval and the grace
// are over, and only then.
func TestSC10Pings(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "free"

	id, err := g.m.Add(t.Context(), 1, "free", myservices.Input{Name: "nightly", Every: time.Hour, Ping: true})
	if err != nil {
		t.Fatal(err)
	}

	g.pass(5 * time.Hour)

	if v := g.view(1, "free", id); v.Shown() != "waiting" || !v.Live.Ping || len(g.alerts) != 0 {
		t.Fatalf("before the first ping: %s, %d alerts", v.Shown(), len(g.alerts))
	}

	if g.m.Ping(999, false) || !g.m.Ping(id, false) {
		t.Error("which services there are")
	}

	last := g.now
	g.tick()

	if v := g.view(1, "free", id); v.Shown() != "answering" || v.Live.Every != time.Hour {
		t.Errorf("after a ping: %s every %v", v.Shown(), v.Live.Every)
	}

	g.pass(71 * time.Minute)

	if len(g.alerts) != 0 {
		t.Fatal("late within the grace")
	}

	g.pass(2 * time.Minute)

	if len(g.alerts) != 1 || g.alerts[0].Event != myservices.Failing || !g.alerts[0].Ping || g.alerts[0].Reason != string(myservices.NoPing) || g.alerts[0].Why != "No ping came when one was due." {
		t.Fatalf("late: %+v", g.alerts)
	}

	if v := g.view(1, "free", id); v.Shown() != "down" || !v.Live.LastAt.Equal(last) {
		t.Errorf("late: %s, last ping at %v, want %v", v.Shown(), v.Live.LastAt, last)
	}

	g.pass(5 * time.Hour)

	if len(g.alerts) != 1 {
		t.Errorf("told %d times", len(g.alerts))
	}

	g.m.Ping(id, false)
	g.tick()

	if len(g.alerts) != 2 || g.alerts[1].Event != myservices.Recovered || g.view(1, "free", id).Shown() != "answering" {
		t.Fatalf("back: %+v", g.alerts)
	}

	g.m.Ping(id, true)
	g.tick()

	if len(g.alerts) != 3 || g.alerts[2].Reason != string(myservices.SaidFailed) {
		t.Errorf("a ping that says it failed: %+v", g.alerts)
	}

	if g.web.count() != 0 {
		t.Error("a call went out for a service with no address")
	}

	if l := g.m.Load(); l != 0 {
		t.Errorf("it takes %v calls a minute", l)
	}
}

// SC10: a deploy makes nobody late, and does not put off a ping that is not
// yet due either.
func TestSC10PingsAndAStop(t *testing.T) {
	g := newRig(t)

	often, err := g.m.Add(t.Context(), 1, "free", myservices.Input{Name: "often", Every: time.Minute, Ping: true})
	if err != nil {
		t.Fatal(err)
	}

	daily, err := g.m.Add(t.Context(), 1, "free", myservices.Input{Name: "daily", Every: 24 * time.Hour, Ping: true})
	if err != nil {
		t.Fatal(err)
	}

	g.m.Ping(often, false)
	g.m.Ping(daily, false)
	g.tick()
	g.stop()

	g.now = g.now.Add(5 * time.Minute)
	g.start()
	g.pass(time.Minute)

	if len(g.alerts) != 0 {
		t.Fatalf("a stop of five minutes made somebody late: %+v", g.alerts)
	}

	g.m.Ping(often, false)

	// A deploy every six hours, and the daily job no longer runs.
	for range 5 {
		for range 6 * 60 {
			g.now = g.now.Add(time.Minute)
			g.m.Ping(often, false)
			g.tick()
		}

		g.stop()
		g.start()
	}

	if len(g.alerts) != 1 || g.alerts[0].ServiceID != daily {
		t.Errorf("%+v, want the daily job told of in spite of the deploys", g.alerts)
	}
}

// SC10: a ping that was due while we were stopped may have come. Its job is
// not called late for it, but for the one after.
func TestSC10APingThatFoundNobodyThere(t *testing.T) {
	g := newRig(t)

	id, err := g.m.Add(t.Context(), 1, "free", myservices.Input{Name: "daily", Every: 24 * time.Hour, Ping: true})
	if err != nil {
		t.Fatal(err)
	}

	g.m.Ping(id, false)
	g.tick()
	g.now = g.now.Add(24*time.Hour - 30*time.Second)
	g.tick()
	g.add(1, "free", "site", 5*time.Minute) // shows when we stopped
	g.tick()
	g.stop()

	g.now = g.now.Add(time.Minute) // it came, and nobody was there
	g.start()

	pass := func(d time.Duration) {
		for end := g.now.Add(d); g.now.Before(end); {
			g.now = g.now.Add(time.Minute)
			g.tick()
		}
	}

	pass(10 * time.Hour)
	g.stop()
	g.start() // one more deploy after that
	pass(13 * time.Hour)

	if len(g.alerts) != 0 {
		t.Fatalf("called late for a ping we could not take: %+v", g.alerts)
	}

	g.stop()
	g.start()
	pass(8 * time.Hour)

	if len(g.alerts) != 1 || g.alerts[0].ServiceID != id {
		t.Errorf("%+v, want the next one missed told of", g.alerts)
	}
}

func TestPingsAreCheckedLikeAForm(t *testing.T) {
	g := newRig(t)

	for what, in := range map[string]myservices.Input{
		"an address": {Name: "x", Ping: true, Every: time.Hour, Address: "https://a.example.com"},
		"too often":  {Name: "x", Ping: true, Every: 30 * time.Second},
		"too seldom": {Name: "x", Ping: true, Every: 32 * 24 * time.Hour},
		"a status":   {Name: "x", Ping: true, Every: time.Hour, Status: "200"},
		"no name":    {Ping: true, Every: time.Hour},
	} {
		if _, err := g.m.Add(t.Context(), 1, "free", in); code(err) != http.StatusBadRequest {
			t.Errorf("%s: %v", what, err)
		}
	}

	id, err := g.m.Add(t.Context(), 1, "free", myservices.Input{Name: "x", Ping: true, Every: 90 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}

	if err := g.m.Edit(t.Context(), 1, "free", id, myservices.Input{Name: "x", Address: "https://a.example.com"}); code(err) != http.StatusBadRequest {
		t.Errorf("a ping made a website: %v", err)
	}

	if err := g.m.Edit(t.Context(), 1, "free", id, myservices.Input{Name: "y", Ping: true, Every: 2 * time.Hour}); err != nil {
		t.Errorf("another name: %v", err)
	}

	web := g.add(1, "free", "site", 5*time.Minute)
	if err := g.m.Edit(t.Context(), 1, "free", web, myservices.Input{Name: "y", Ping: true, Every: 2 * time.Hour}); code(err) != http.StatusBadRequest {
		t.Errorf("a website made a ping: %v", err)
	}
}

// The first check is made at once, and who adds a service can wait for it.
func TestTheFirstCheckCanBeWaitedFor(t *testing.T) {
	g := newRig(t)
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})

	g.o.Now = func() time.Time { return time.Now().UTC() }
	g.start()

	go func() { defer close(ended); g.r.Run(ctx) }()

	id := g.add(1, "free", "chat", 5*time.Minute)

	v, err := g.m.First(t.Context(), 1, "free", id)
	if err != nil || v.Shown() != "answering" || v.Live.MS != 100 {
		t.Errorf("the first check: %s, %d ms, %v", v.Shown(), v.Live.MS, err)
	}

	if _, err := g.m.First(t.Context(), 2, "free", id); !errors.Is(err, myservices.ErrNoSuch) {
		t.Errorf("another team's: %v", err)
	}

	// A site that hangs: what is known when the time is up.
	g.web.mu.Lock()
	g.web.block = make(chan struct{})
	g.web.mu.Unlock()

	slow := g.add(1, "free", "slow", 5*time.Minute)
	brief, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)

	defer cancel()

	if v, err := g.m.First(brief, 1, "free", slow); err != nil || v.Shown() != "waiting" {
		t.Errorf("a site that hangs: %s, %v", v.Shown(), err)
	}

	close(g.web.block)
	stop()
	<-ended
}

func TestWhatCountsAsWatched(t *testing.T) {
	g := newRig(t)
	g.web.sees(func(a string) netguard.Answer {
		switch {
		case strings.Contains(a, "down"):
			return down
		case strings.Contains(a, "refuses"):
			return netguard.Answer{Code: 403}
		}

		return fine
	})

	g.add(1, "pro", "up", 5*time.Minute)
	g.add(1, "pro", "down", 5*time.Minute)
	g.add(1, "pro", "refuses", 5*time.Minute)
	paused := g.add(1, "pro", "paused", 5*time.Minute)

	for i := range 4 { // Free includes three
		g.repo.Plans[2] = "free"
		g.put(2, fmt.Sprintf("https://s%d.com/", i), 5*time.Minute)
	}

	if _, err := g.m.Add(t.Context(), 3, "free", myservices.Input{Name: "never pinged", Ping: true, Every: time.Hour}); err != nil {
		t.Fatal(err)
	}

	g.pass(10 * time.Minute)

	if _, err := g.m.Pause(t.Context(), 1, []uint64{paused}); err != nil {
		t.Fatal(err)
	}

	if n := g.m.Watched(g.now.AddDate(0, 0, -7)); n != 5 {
		t.Errorf("%d watched, want two of the first team and three of the second", n)
	}

	if n := g.m.Watched(g.now.Add(time.Minute)); n != 0 {
		t.Errorf("%d watched since a moment that has not come", n)
	}
}

func TestTheHoursAreKeptShort(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 30, 0, 0, time.UTC)
	last := int(now.Unix() / 3600)

	var quiet, busy [][4]int

	for i := range 24 {
		quiet = append(quiet, [4]int{last - 23 + i, 12, 12, 0})
		busy = append(busy, [4]int{last - 23 + i, 60 - i, 50 - i, i % 3})
	}

	quiet[23] = [4]int{last, 5, 5, 0}

	for name, x := range map[string]struct {
		list [][4]int
		most int
	}{"quiet": {quiet, 40}, "busy": {busy, 480}, "a gap": {[][4]int{quiet[0], quiet[2], quiet[3]}, 40}, "none": {nil, 0}} {
		packed, back := myservices.Hours(x.list, now)
		if !slices.Equal(back, x.list) || len(packed) > x.most {
			t.Errorf("%s: %q gives %v", name, packed, back)
		}
	}

	// As the first version wrote them, and what nobody wrote.
	if c := myservices.Last24(fmt.Sprintf("%d:12:11:1 %d:3:3:0 x:1:1:1 5 %d:1:1:1*99 %d:70000:1:1", last-1, last, last, last), now); c != (myservices.Counts{Checks: 15, Answered: 14, NoReading: 1}) {
		t.Errorf("read %+v", c)
	}
}

// A service that has failed for a day is asked every quarter of an hour, and
// its page says so.
func TestALongFailureIsAskedLess(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.tick()
	g.web.set(down)
	g.pass(25 * time.Hour)
	g.web.reset()
	g.pass(time.Hour)

	if n := g.web.count(); n != 4 {
		t.Errorf("%d checks in an hour after a day of failing, want 4", n)
	}

	if v := g.view(1, "pro", id); v.Live.Every != 15*time.Minute {
		t.Errorf("shown as every %v", v.Live.Every)
	}

	g.web.set(fine)
	g.pass(17 * time.Minute)

	if v := g.view(1, "pro", id); v.Shown() != "answering" || v.Live.Every != time.Minute {
		t.Errorf("back: %s every %v", v.Shown(), v.Live.Every)
	}
}
