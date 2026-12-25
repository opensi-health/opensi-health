package myservices_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/netguard/guardtest"
	"github.com/opensi-health/opensi-health/internal/store"
)

func limits(plan string) myservices.Limits {
	if plan == "pro" {
		return myservices.Limits{Services: 20, Models: true, Fastest: time.Minute, HistoryDays: 90}
	}

	return myservices.Limits{Services: 3, Fastest: 5 * time.Minute, HistoryDays: 7}
}

// web is a set of websites that answer what a test says.
type web struct {
	mu     sync.Mutex
	answer func(address string) netguard.Answer
	asked  []string
	block  chan struct{}
}

func (w *web) Get(_ context.Context, address string, _ netguard.Ask) netguard.Answer {
	w.mu.Lock()
	w.asked = append(w.asked, address)
	f, block := w.answer, w.block
	w.mu.Unlock()

	if block != nil {
		<-block
	}

	if f == nil {
		return netguard.Answer{Code: 200, Took: 100 * time.Millisecond}
	}

	return f(address)
}

func (w *web) Resolve(_ context.Context, address string) netguard.Reason {
	if strings.Contains(address, "nowhere") {
		return netguard.NoName
	}

	return netguard.Answered
}

func (w *web) set(a netguard.Answer) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.answer = func(string) netguard.Answer { return a }
}

func (w *web) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()

	return len(w.asked)
}

// logs keeps every line.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) Infof(f string, a ...any) { l.Errorf(f, a...) }

func (l *logs) Errorf(f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.lines = append(l.lines, fmt.Sprintf(f, a...))
}

type rig struct {
	t        *testing.T
	clock    sync.Mutex // for a test that moves the time while calls are out
	now      time.Time
	repo     *mstest.Repo
	web      *web
	log      *logs
	alerts   []myservices.Alert
	messages [][]myservices.Alert // as they came
	o        myservices.Options
	r        *myservices.Runner
	m        *myservices.Manager
}

func newRig(t *testing.T) *rig {
	t.Helper()

	g := &rig{t: t, now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), repo: mstest.New(), web: &web{}, log: &logs{}}
	g.o = myservices.Options{
		Repo: g.repo, Checker: g.web, Limits: limits, Now: g.time, Log: g.log, Own: []string{"opensi.health"}, Secret: "s",
		Alert: g.hear,
	}
	g.start()

	return g
}

func (g *rig) time() time.Time {
	g.clock.Lock()
	defer g.clock.Unlock()

	return g.now
}

func (g *rig) later(d time.Duration) {
	g.clock.Lock()
	defer g.clock.Unlock()

	g.now = g.now.Add(d)
}

// hear is the team being told.
func (g *rig) hear(_ context.Context, a []myservices.Alert) error {
	g.clock.Lock()
	defer g.clock.Unlock()

	g.alerts, g.messages = append(g.alerts, a...), append(g.messages, slices.Clone(a))

	return nil
}

// start is a new process on the same database.
func (g *rig) start() {
	g.r = myservices.NewRunner(g.o)
	g.m = myservices.NewManager(g.r)
}

func (g *rig) tick() {
	g.r.Tick(g.t.Context())
	g.r.Wait()
}

// pass lets time go by, one round every ten seconds.
func (g *rig) pass(d time.Duration) {
	for end := g.now.Add(d); g.now.Before(end); {
		g.later(10 * time.Second)
		g.tick()
	}
}

// until lets time go by until the service has been asked once more. A check
// comes at the address's own place in the interval, which is up to an
// interval away.
func (g *rig) until() {
	g.t.Helper()

	for n, end := g.web.count(), g.now.Add(2*time.Hour); g.web.count() == n; {
		if g.pass(10 * time.Second); g.now.After(end) {
			g.t.Fatal("no check in two hours")
		}
	}
}

func (g *rig) add(team uint64, plan, name string, every time.Duration) uint64 {
	g.t.Helper()

	g.repo.Plans[team] = plan

	id, err := g.m.Add(g.t.Context(), team, plan, myservices.Input{Name: name, Address: "https://" + name + ".example.com/health", Every: every})
	if err != nil {
		g.t.Fatalf("adding %s: %v", name, err)
	}

	return id
}

func (g *rig) view(team uint64, plan string, id uint64) myservices.View {
	g.t.Helper()

	v, err := g.m.Get(g.t.Context(), team, plan, id)
	if err != nil {
		g.t.Fatal(err)
	}

	return v
}

var down = netguard.Answer{Reason: netguard.TooSlow}

func TestAFailureTakesThreeChecksAMinuteApartAndTwoAnswersEndIt(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "free", "chat", 5*time.Minute)

	g.tick()

	if got := g.view(1, "free", id).Shown(); got != "answering" {
		t.Fatalf("after the first answer: %s", got)
	}

	g.web.set(down)
	g.until()

	first := g.now

	if got := g.view(1, "free", id).Shown(); got != "answering" || len(g.alerts) != 0 {
		t.Fatalf("one failure: %s, %d alerts", got, len(g.alerts))
	}

	g.pass(time.Minute)

	if len(g.alerts) != 0 {
		t.Fatal("two failures alert")
	}

	g.pass(time.Minute)

	if len(g.alerts) != 1 {
		t.Fatalf("three failures: %d alerts", len(g.alerts))
	}

	a := g.alerts[0]
	if a.Event != myservices.Failing || !a.Since.Equal(first) || a.Count != 3 || a.Name != "chat" || a.Why != "It didn't answer within 10 seconds." {
		t.Errorf("alert %+v, want a failure since %v", a, first)
	}

	v := g.view(1, "free", id)
	if v.Shown() != "down" || !v.Live.Since.Equal(first) {
		t.Errorf("state %s since %v", v.Shown(), v.Live.Since)
	}

	// While it fails it is asked at its own interval and says nothing more.
	before := g.web.count()
	g.pass(time.Hour)

	if n := g.web.count() - before; n != 12 || len(g.alerts) != 1 {
		t.Errorf("%d checks and %d alerts in an hour of failing, want 12 and 1", n, len(g.alerts))
	}

	g.web.set(netguard.Answer{Code: 200, Took: 90 * time.Millisecond})
	g.until()

	back := g.now

	if g.view(1, "free", id).Shown() != "down" || len(g.alerts) != 1 {
		t.Error("one answer ended it")
	}

	g.pass(time.Minute)

	if len(g.alerts) != 2 || g.alerts[1].Event != myservices.Recovered || !g.alerts[1].Since.Equal(first) || !g.alerts[1].At.Equal(back) {
		t.Fatalf("alerts %+v, want the end at the first answer, %v", g.alerts, back)
	}

	if o := g.repo.Outages; len(o) != 1 || !o[0].StartedAt.Equal(first) || !o[0].EndedAt.Equal(back) || o[0].Cut || o[0].Reason != "too_slow" {
		t.Errorf("stored failures %+v", o)
	}
}

func TestFailAfterIsTheTeamsOwn(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "pro"
	g.web.set(down)

	for _, n := range []int{2, 5} {
		if _, err := g.m.Add(t.Context(), 1, "pro", myservices.Input{Name: fmt.Sprint(n), Address: "https://a.example.com", Every: time.Minute, FailAfter: n}); err != nil {
			t.Fatal(err)
		}
	}

	g.tick()
	g.pass(time.Minute)

	if len(g.alerts) != 1 || g.alerts[0].Name != "2" {
		t.Fatalf("after two failures: %+v", g.alerts)
	}

	g.pass(3 * time.Minute)

	if len(g.alerts) != 2 || g.alerts[1].Name != "5" || g.alerts[1].Count != 5 {
		t.Fatalf("after five failures: %+v", g.alerts)
	}

	for _, n := range []int{1, 6} {
		if _, err := g.m.Add(t.Context(), 1, "pro", myservices.Input{Name: "x", Address: "https://a.example.com", FailAfter: n}); err == nil {
			t.Errorf("%d failures was accepted", n)
		}
	}
}

func TestWhatCountsAsAnAnswer(t *testing.T) {
	page := func(code int, body string) netguard.Answer { return netguard.Answer{Code: code, Body: []byte(body)} }

	for _, tc := range []struct {
		name         string
		status, text string
		a            netguard.Answer
		want         string
		why          string
	}{
		{"any 2xx", "", "", page(204, ""), "answering", ""},
		{"any 3xx", "", "", page(302, ""), "answering", ""},
		{"an error", "", "", page(500, ""), "down", "It answered with an error (500)."},
		{"not there", "", "", page(404, ""), "down", "It answered with an error (404)."},
		{"turned away", "", "", page(403, ""), "unread", "It refused our checker (403), so we can't tell whether it works."},
		{"too many requests", "", "", page(429, ""), "unread", "It refused our checker (429), so we can't tell whether it works."},
		{"the status asked for", "401", "", page(401, ""), "answering", ""},
		{"another status", "200", "", page(204, ""), "down", "It answered with 204, not the status you expect."},
		{"the text", "", "ready", page(200, "all ready"), "answering", ""},
		{"no text", "", "ready", page(200, "starting"), "down", "It answered, but the text you expect was not in the first 256 KB."},
		{"text in a redirect", "", "ready", page(301, "ready"), "down", "It answered with 301, not the status you expect."},
		{"a challenge page", "200", "", netguard.Answer{Code: 503, Challenged: true}, "unread", "It refused our checker (503), so we can't tell whether it works."},
	} {
		g := newRig(t)
		g.repo.Plans[1] = "pro"
		g.web.set(tc.a)

		id, err := g.m.Add(t.Context(), 1, "pro", myservices.Input{Name: "a", Address: "https://a.example.com", Every: time.Minute, Status: tc.status, Text: tc.text})
		if err != nil {
			t.Fatal(tc.name, err)
		}

		g.tick()
		g.pass(2 * time.Minute)

		v := g.view(1, "pro", id)

		why := ""
		if v.Live.Reason != "" {
			why = myservices.Why(v.Live.Reason, v.Live.Code)
		}

		if v.Shown() != tc.want || why != tc.why {
			t.Errorf("%s: %s, %q; want %s, %q", tc.name, v.Shown(), why, tc.want, tc.why)
		}

		if tc.want == "unread" && len(g.alerts) != 0 {
			t.Errorf("%s: alerted on no reading", tc.name)
		}
	}
}

func TestBeingTurnedAwayWhileFailingEndsOnlyOurWatching(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.web.set(down)
	g.tick()
	g.pass(2 * time.Minute)
	g.web.set(netguard.Answer{Code: 403})
	g.pass(3 * time.Minute)

	if v := g.view(1, "pro", id); v.Shown() != "unread" || len(g.alerts) != 1 {
		t.Fatalf("%s, %d alerts", v.Shown(), len(g.alerts))
	}

	if o := g.repo.Outages; len(o) != 1 || !o[0].Cut {
		t.Errorf("the failure is stored as ended by an answer: %+v", o)
	}

	// The team was told it fails, so it is told when it answers.
	g.web.set(netguard.Answer{Code: 200})
	g.pass(2 * time.Minute)

	if len(g.alerts) != 2 || g.alerts[1].Event != myservices.Recovered {
		t.Errorf("alerts %+v", g.alerts)
	}
}

func TestOurOwnTroubleIsNotHeldAgainstAService(t *testing.T) {
	g := newRig(t)
	trusted := true
	g.o.Trusted = func(time.Time) bool { return trusted }
	g.start()

	id := g.add(1, "pro", "chat", time.Minute)
	g.tick()

	trusted = false

	g.web.set(down)
	g.pass(time.Hour)

	v := g.view(1, "pro", id)
	if v.Shown() != "answering" || len(g.alerts) != 0 || myservices.Last24(v.Live.Hours, g.now).Checks != 1 {
		t.Errorf("an hour of our own trouble: %s, %d alerts, %+v", v.Shown(), len(g.alerts), myservices.Last24(v.Live.Hours, g.now))
	}

	trusted = true

	g.pass(3 * time.Minute)

	if len(g.alerts) != 1 {
		t.Errorf("once our connection is back: %d alerts", len(g.alerts))
	}
}

func TestThePlanIsAskedAtRunTime(t *testing.T) {
	g := newRig(t)

	var ids []uint64
	for i := range 6 {
		ids = append(ids, g.add(1, "pro", fmt.Sprintf("s%d", i), time.Minute))
	}

	// Two older checks of model calls, which Free does not run and which
	// must not use up its places.
	g.repo.Set(func() { g.repo.Plans[1], g.repo.Others[1] = "free", 2 })
	g.pass(time.Minute)

	before := g.web.count()
	g.pass(30 * time.Minute)

	if n := g.web.count() - before; n != 3*6 {
		t.Errorf("%d checks in half an hour on Free, want 3 services every 5 minutes", n)
	}

	for i, id := range ids {
		want := "answering"
		if i >= 3 {
			want = "plan"
		}

		if v := g.view(1, "free", id); v.Shown() != want || v.Live.Every != 5*time.Minute {
			t.Errorf("service %d: %s every %v", i, v.Shown(), v.Live.Every)
		}
	}

	// Pro again: all of them, at the speed they were saved with.
	g.repo.Set(func() { g.repo.Plans[1] = "pro" })
	g.pass(2 * time.Minute)

	before = g.web.count()
	g.pass(10 * time.Minute)

	if n := g.web.count() - before; n != 60 {
		t.Errorf("%d checks in ten minutes on Pro, want 60", n)
	}
}

func TestLimitsWhenAdding(t *testing.T) {
	g := newRig(t)
	for i := range 3 {
		g.add(1, "free", fmt.Sprintf("s%d", i), 5*time.Minute)
	}

	_, err := g.m.Add(t.Context(), 1, "free", myservices.Input{Name: "x", Address: "https://x.example.com"})
	if code(err) != http.StatusForbidden || err.Error() != "Your plan includes 3 services. Remove one to add another." {
		t.Errorf("a fourth service on Free: %v", err)
	}

	if _, err := g.m.Add(t.Context(), 2, "free", myservices.Input{Name: "x", Address: "https://x.example.com", Every: time.Minute}); code(err) != http.StatusForbidden {
		t.Errorf("every minute on Free: %v", err)
	}
}

func code(err error) int {
	var e httpx.Error
	if errors.As(err, &e) {
		return e.Code
	}

	return 0
}

func TestNobodysWebsiteGetsMoreThanSixChecksAMinute(t *testing.T) {
	g := newRig(t)

	// Ten teams point 20 services each at one domain, under many names.
	for team := uint64(1); team <= 10; team++ {
		g.repo.Plans[team] = "pro"

		for i := range 20 {
			_, err := g.repo.CreateService(t.Context(), store.Service{
				TeamID: team, Name: "x", Address: fmt.Sprintf("https://h%d-%d.victim.com/", team, i), EveryS: 60, FailAfter: 3,
			}, -1, true, g.now)
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	g.tick()
	g.pass(10 * time.Minute)

	if n := g.web.count(); n > 11*myservices.PerDomain || n < 10*myservices.PerDomain {
		t.Errorf("%d checks of one domain in ten minutes, want %d a minute", n, myservices.PerDomain)
	}

	// Everybody gets a turn.
	seen := map[string]bool{}
	for _, a := range g.web.asked {
		seen[a] = true
	}

	if len(seen) < 60 {
		t.Errorf("only %d of the services were asked", len(seen))
	}

	// A team that shows the domain is its own is not held to it.
	g.repo.Set(func() {
		g.repo.Domains = append(g.repo.Domains, store.TeamDomain{TeamID: 3, Domain: "victim.com", ProvedAt: g.now})
	})
	g.pass(2 * time.Minute)

	g.web.asked = nil
	g.pass(10 * time.Minute)

	owner := 0

	for _, a := range g.web.asked {
		if strings.HasPrefix(a, "https://h3-") {
			owner++
		}
	}

	if owner != 200 || len(g.web.asked)-owner > 11*myservices.PerDomain {
		t.Errorf("the owner's team got %d checks, the rest %d", owner, len(g.web.asked)-owner)
	}
}

func TestTheRunnersOwnRoom(t *testing.T) {
	g := newRig(t)

	for i := range myservices.MaxPerMinute {
		team := uint64(i/20 + 1)
		g.repo.Plans[team] = "pro"

		if _, err := g.m.Add(t.Context(), team, "pro", myservices.Input{Name: "x", Address: fmt.Sprintf("https://s%d.com", i), Every: time.Minute}); err != nil {
			t.Fatal(i, err)
		}
	}

	if _, err := g.m.Add(t.Context(), 99, "free", myservices.Input{Name: "x", Address: "https://one-more.com"}); !errors.Is(err, myservices.ErrFull) {
		t.Errorf("past the room: %v", err)
	}

	if !slices.ContainsFunc(g.log.lines, func(s string) bool { return strings.Contains(s, "over 80%") }) {
		t.Error("nothing in the log says that the room is nearly used up")
	}

	// At most so many at a time.
	g.web.block = make(chan struct{})
	g.r.Tick(t.Context())

	for range 200 {
		if g.web.count() == myservices.AtOnce {
			break
		}

		time.Sleep(5 * time.Millisecond)
	}

	g.r.Tick(t.Context())
	time.Sleep(20 * time.Millisecond)

	if n := g.web.count(); n != myservices.AtOnce {
		t.Errorf("%d checks run at once", n)
	}

	close(g.web.block)
	g.r.Wait()
}

func TestS10AnOwnersNoStopsAPrivateCheck(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "app", time.Minute)
	g.tick()

	g.repo.Set(func() { g.repo.Outs = []string{"example.com"} })
	g.pass(time.Minute)

	before := g.web.count()
	g.pass(10 * time.Minute)

	if n := g.web.count() - before; n != 0 || g.view(1, "pro", id).Shown() != "owner" {
		t.Errorf("%d checks after the owner's no, shown as %s", n, g.view(1, "pro", id).Shown())
	}

	if _, err := g.m.Add(t.Context(), 1, "pro", myservices.Input{Name: "x", Address: "https://deep.app.example.com"}); !errors.Is(err, myservices.ErrOwnerRefused) {
		t.Errorf("adding one: %v", err)
	}
}

func TestWhatTheFormRefuses(t *testing.T) {
	g := newRig(t)
	good := myservices.Input{Name: "a", Address: "https://a.example.com/x"}

	for name, f := range map[string]func(*myservices.Input){
		"no name":              func(i *myservices.Input) { i.Name = " " },
		"a long name":          func(i *myservices.Input) { i.Name = strings.Repeat("é", 81) },
		"a line break":         func(i *myservices.Input) { i.Name = "a\nb" },
		"http":                 func(i *myservices.Input) { i.Address = "http://a.example.com" },
		"a query":              func(i *myservices.Input) { i.Address = "https://a.example.com/?token=1" },
		"a password":           func(i *myservices.Input) { i.Address = "https://u:p@a.example.com/" },
		"another port":         func(i *myservices.Input) { i.Address = "https://a.example.com:8443/" },
		"an inside name":       func(i *myservices.Input) { i.Address = "https://redis.default.svc/" },
		"an IP address":        func(i *myservices.Input) { i.Address = "https://169.254.169.254/" },
		"ourselves":            func(i *myservices.Input) { i.Address = "https://opensi.health/app" },
		"no such name":         func(i *myservices.Input) { i.Address = "https://nowhere.example.com/" },
		"a status of 99":       func(i *myservices.Input) { i.Status = "99" },
		"a status in words":    func(i *myservices.Input) { i.Status = "ok" },
		"text of a redirect":   func(i *myservices.Input) { i.Status, i.Text = "301", "x" },
		"long text":            func(i *myservices.Input) { i.Text = strings.Repeat("x", 101) },
		"an interval of 2 min": func(i *myservices.Input) { i.Every = 2 * time.Minute },
	} {
		in := good
		f(&in)

		_, err := g.m.Add(t.Context(), 1, "pro", in)
		if c := code(err); c != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)

			continue
		}

		if s := err.Error(); strings.Contains(s, "example") || !strings.HasSuffix(s, ".") || s[:1] != strings.ToUpper(s[:1]) {
			t.Errorf("%s: %q", name, s)
		}
	}

	if len(g.repo.Rows) != 0 {
		t.Errorf("%d refused services were stored", len(g.repo.Rows))
	}
}

func TestEditingStartsOverOnlyWhereTheAnswerChanges(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.web.set(down)
	g.tick()
	g.pass(2 * time.Minute)

	in := myservices.Input{Name: "renamed", Address: "https://chat.example.com/health", Every: 5 * time.Minute, FailAfter: 3}
	if err := g.m.Edit(t.Context(), 1, "pro", id, in); err != nil {
		t.Fatal(err)
	}

	if v := g.view(1, "pro", id); v.Name != "renamed" || v.Shown() != "down" || v.Live.Every != 5*time.Minute {
		t.Errorf("after a new name: %+v", v)
	}

	in.Address = "https://new.example.com/health"
	if err := g.m.Edit(t.Context(), 1, "pro", id, in); err != nil {
		t.Fatal(err)
	}

	if v := g.view(1, "pro", id); v.Shown() != "waiting" {
		t.Errorf("after a new address: %s", v.Shown())
	}

	if o := g.repo.Outages; len(o) != 1 || !o[0].Cut || o[0].EndedAt.IsZero() {
		t.Errorf("the old address's failure: %+v", o)
	}

	// Another team's service is not found, whatever is asked of it.
	if err := g.m.Edit(t.Context(), 2, "pro", id, in); !errors.Is(err, myservices.ErrNoSuch) {
		t.Errorf("another team's edit: %v", err)
	}

	for name, f := range map[string]func() (int, error){
		"pause":    func() (int, error) { return g.m.Pause(t.Context(), 2, []uint64{id}) },
		"resume":   func() (int, error) { return g.m.Resume(t.Context(), 2, []uint64{id}) },
		"channels": func() (int, error) { return g.m.SetChannels(t.Context(), 2, []uint64{id}, nil) },
		"remove":   func() (int, error) { return g.m.Remove(t.Context(), 2, []uint64{id}) },
	} {
		if _, err := f(); !errors.Is(err, myservices.ErrNoSuch) {
			t.Errorf("another team's %s: %v", name, err)
		}
	}

	if len(g.repo.Rows) != 1 {
		t.Error("another team removed it")
	}
}

func TestAnAddressStoredBeforeTheRulesKeepsRunning(t *testing.T) {
	g := newRig(t)
	g.repo.Plans[1] = "pro"

	id, _ := g.repo.CreateService(t.Context(), store.Service{TeamID: 1, Name: "old", Address: "https://old.example.com/x?probe=1", EveryS: 300, FailAfter: 3}, -1, true, g.now)
	g.tick()

	if g.web.count() != 1 {
		t.Fatal("it is not checked")
	}

	if err := g.m.Edit(t.Context(), 1, "pro", id, myservices.Input{Name: "new name", Address: "https://old.example.com/x?probe=1", Every: 5 * time.Minute}); err != nil {
		t.Errorf("another name for it: %v", err)
	}
}

func TestPauseAndResume(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.web.set(down)
	g.tick()
	g.pass(2 * time.Minute)

	if n, err := g.m.Pause(t.Context(), 1, []uint64{id, 999}); n != 1 || err != nil {
		t.Fatal(n, err)
	}

	before := g.web.count()
	g.pass(5 * time.Minute)

	if g.web.count() != before || g.view(1, "pro", id).Shown() != "paused" {
		t.Error("a paused service is checked")
	}

	if o := g.repo.Outages[0]; !o.Cut {
		t.Errorf("pausing reads as an answer: %+v", o)
	}

	if n, err := g.m.Resume(t.Context(), 1, []uint64{id}); n != 1 || err != nil {
		t.Fatal(n, err)
	}

	if g.view(1, "pro", id).Shown() != "waiting" {
		t.Error("it resumes with the old state")
	}

	g.tick()

	if g.web.count() != before+1 {
		t.Error("it is not checked at once")
	}
}

func TestThirtyDaysOfFailingPausesIt(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Hour)
	g.web.set(down)
	g.tick()
	g.pass(3 * time.Minute)

	for range 31 * 24 {
		g.now = g.now.Add(time.Hour)
		g.tick()
	}

	v := g.view(1, "pro", id)
	if v.Shown() != "paused" || v.PausedWhy != myservices.PausedFailing {
		t.Errorf("%s, %q", v.Shown(), v.PausedWhy)
	}

	if len(g.alerts) != 2 || g.alerts[1].Event != myservices.GaveUp {
		t.Errorf("alerts %+v", g.alerts)
	}
}

func TestARestartLosesNothing(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", time.Minute)
	g.tick()
	g.pass(10 * time.Minute)
	g.web.set(down)
	g.pass(2 * time.Minute) // two failures of three

	ctx, stop := context.WithCancel(t.Context())
	stop()
	g.r.Run(ctx) // writes what is not written, and ends

	before := g.view(1, "pro", id)
	g.start()
	// What is overdue after a restart is spread over a minute.
	g.pass(time.Minute)

	v := g.view(1, "pro", id)
	if len(g.alerts) != 1 || v.Shown() != "down" {
		t.Errorf("the third failure after a restart: %d alerts, %s", len(g.alerts), v.Shown())
	}

	c, was := myservices.Last24(v.Live.Hours, g.now), myservices.Last24(before.Live.Hours, g.now)
	if c.Checks != was.Checks+1 || c.Answered != 11 {
		t.Errorf("counts %+v after %+v", c, was)
	}

	days, outages, err := g.m.History(t.Context(), "pro", v)
	if err != nil || len(days) != 1 || days[0].Checks != c.Checks || days[0].Answered != 11 || days[0].MedianMS != 100 || len(outages) != 1 {
		t.Errorf("history %+v %+v %v", days, outages, err)
	}
}

func TestAWriteThatFailsIsMadeAgainInOrder(t *testing.T) {
	g := newRig(t)
	g.add(1, "pro", "chat", time.Minute)
	g.tick()

	broken := true

	g.repo.Set(func() {
		g.repo.Fail = func(op string) error {
			if broken && op != "read" {
				return errors.New("no database")
			}

			return nil
		}
	})

	g.web.set(down)
	g.pass(3 * time.Minute)
	g.web.set(netguard.Answer{Code: 200})
	g.pass(3 * time.Minute)

	if len(g.repo.Outages) != 0 || len(g.alerts) != 2 {
		t.Fatalf("while broken: %+v, %d alerts", g.repo.Outages, len(g.alerts))
	}

	broken = false

	g.pass(6 * time.Minute)

	if o := g.repo.Outages; len(o) != 1 || o[0].EndedAt.IsZero() || o[0].Cut {
		t.Errorf("after: %+v", o)
	}
}

func TestTheDaysOfAPlan(t *testing.T) {
	g := newRig(t)
	id := g.add(1, "pro", "chat", 15*time.Minute)

	for range 10 * 24 * 4 {
		g.now = g.now.Add(15 * time.Minute)
		g.tick()
	}

	v := g.view(1, "pro", id)

	for plan, want := range map[string]int{"free": 7, "pro": 11} {
		days, _, err := g.m.History(t.Context(), plan, v)
		if err != nil || len(days) != want {
			t.Errorf("%s: %d days, want %d (%v)", plan, len(days), want, err)

			continue
		}

		for _, d := range days[1 : len(days)-1] {
			if d.Checks != 96 || d.Answered != 96 {
				t.Errorf("%s: %+v, want 96 checks", plan, d)
			}
		}
	}

	if c := myservices.Last24(v.Live.Hours, g.now); c.Checks < 92 || c.Checks > 96 {
		t.Errorf("last 24 hours: %+v", c)
	}
}

func TestProvingADomain(t *testing.T) {
	g := newRig(t)
	records := map[string][]string{}

	var broken error

	g.o.TXT = func(_ context.Context, name string) ([]string, error) {
		if broken != nil {
			return nil, broken
		}

		if v, ok := records[name]; ok {
			return v, nil
		}

		return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	}
	g.start()

	id := g.add(1, "pro", "deep.app", time.Minute)

	p, ok := g.m.ProofFor(1, "https://deep.app.example.com/health")
	if !ok || p.Domain != "example.com" || p.Record != "_opensi.example.com" || !strings.HasPrefix(p.Value, "opensi-verify=") {
		t.Fatalf("proof %+v", p)
	}

	if other, _ := g.m.ProofFor(2, "https://example.com"); other.Value == p.Value {
		t.Error("a record left in place proves the domain for another team")
	}

	if err := g.m.Prove(t.Context(), 1, "pro", id); !errors.Is(err, myservices.ErrNotProved) {
		t.Errorf("with no record: %v", err)
	}

	records[p.Record] = []string{"something else", p.Value}

	if err := g.m.Prove(t.Context(), 1, "pro", id); err != nil || !g.view(1, "pro", id).Live.Proved {
		t.Fatalf("with the record: %v", err)
	}

	// A week later it is read again. Unreadable is not gone; gone is gone.
	broken = errors.New("server failure")
	g.now = g.now.Add(8 * 24 * time.Hour)
	g.tick()

	if len(g.repo.Domains) != 1 {
		t.Error("a lookup that failed took the proof away")
	}

	broken = nil

	delete(records, p.Record)
	g.now = g.now.Add(time.Hour)
	g.tick()
	g.pass(time.Minute)

	if len(g.repo.Domains) != 0 || g.view(1, "pro", id).Live.Proved {
		t.Error("the record is gone and the proof stays")
	}
}

// S11: whatever happens to a service, no line of the log names it.
func TestS11NoLogLineNamesAService(t *testing.T) {
	const mark = "marked-private-host"

	g := newRig(t)
	n := guardtest.New(t)
	n.Site(mark+".example.com", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })

	g.o.Checker = n.Client()
	g.start()
	g.repo.Plans[1] = "pro"

	id, err := g.m.Add(t.Context(), 1, "pro", myservices.Input{Name: mark, Address: "https://" + mark + ".example.com/" + mark, Text: mark, Every: time.Minute})
	if err != nil {
		t.Fatal(err)
	}

	g.repo.Set(func() {
		g.repo.Fail = func(op string) error {
			if op != "read" {
				return errors.New("no database")
			}

			return nil
		}
	})
	g.tick()
	g.pass(6 * time.Minute)

	n.Name(mark + ".example.com")
	g.pass(3 * time.Minute)

	if v := g.view(1, "pro", id); v.Shown() != "down" || len(g.log.lines) == 0 {
		t.Fatalf("%s, %d lines", v.Shown(), len(g.log.lines))
	}

	for _, l := range g.log.lines {
		if strings.Contains(l, "marked") {
			t.Errorf("log: %s", l)
		}
	}

	if strings.Contains(g.alerts[0].Why, "marked") {
		t.Errorf("reason: %s", g.alerts[0].Why)
	}
}
