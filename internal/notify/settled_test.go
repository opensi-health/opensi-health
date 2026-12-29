package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
	"github.com/opensi-health/opensi-health/internal/netguard"
)

// Whatever goes wrong on the way, when it has settled the last thing each
// channel said about a service is how the service is, and no channel said the
// same thing twice.

// chat is a Slack that can be away, and keeps what it took.
type chat struct {
	*httptest.Server

	mu   sync.Mutex
	away bool
	took []string
}

func newChat(t *testing.T) *chat {
	t.Helper()

	c := &chat{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)

		var body struct{ Text string }
		_ = json.Unmarshal(raw, &body)

		c.mu.Lock()
		defer c.mu.Unlock()

		if c.away {
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		c.took = append(c.took, body.Text)
	}))
	t.Cleanup(c.Close)

	return c
}

func (c *chat) set(away bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.away = away
}

func (c *chat) messages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.took)
}

// sites answers for each address by its host.
type sites struct {
	mu   sync.Mutex
	down map[string]bool
}

func (s *sites) Get(_ context.Context, address string, _ netguard.Ask) netguard.Answer {
	s.mu.Lock()
	defer s.mu.Unlock()

	for host, down := range s.down {
		if down && strings.Contains(address, "//"+host+".") {
			return netguard.Answer{Code: 500}
		}
	}

	return netguard.Answer{Code: 200}
}

func (s *sites) Resolve(context.Context, string) netguard.Reason { return netguard.Answered }

func (s *sites) set(down bool, names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, n := range names {
		s.down[n] = down
	}
}

// town is a team with email and Slack, its services, and the program that
// watches them.
type town struct {
	mu      sync.Mutex
	now     time.Time
	web     *sites
	repo    *mstest.Repo
	rig     *rig
	slack   *chat
	run     *myservices.Runner
	manager *myservices.Manager
}

func (x *town) time() time.Time {
	x.mu.Lock()
	defer x.mu.Unlock()

	return x.now
}

// mortal is how one process reaches others: one that crashed sends nothing.
type mortal struct {
	m    *fakeMailer
	dead atomic.Bool
}

func (g *mortal) Send(ctx context.Context, msg account.Message) error {
	if g.dead.Load() {
		return &account.Refused{Status: 503}
	}

	return g.m.Send(ctx, msg)
}

func (g *mortal) RoundTrip(req *http.Request) (*http.Response, error) {
	if g.dead.Load() {
		return nil, errors.New("this process has crashed")
	}

	return http.DefaultTransport.RoundTrip(req)
}

// start starts the program, again where it ran before. A timer of the old one
// finds nothing to send: that process is gone.
func (x *town) start() {
	old := x.rig.d
	old.ends.mu.Lock()
	clear(old.ends.by)
	clear(old.ends.sending)
	old.ends.mu.Unlock()

	if g, ok := old.mail.(*mortal); ok {
		g.dead.Store(true)
	}

	o := old.o
	o.Now, o.JoinWithin = x.time, 150*time.Millisecond
	life := &mortal{m: x.rig.mail}
	o.HTTP = &http.Client{Timeout: 2 * time.Second, Transport: life}
	d := NewDispatcher(x.rig.repo, x.rig.cipher, life, o)
	x.rig.d = d
	x.run = myservices.NewRunner(myservices.Options{
		Repo: x.repo, Checker: x.web, Now: x.time, Log: nopLogger{}, Alert: d.HandleServices,
		Limits: func(string) myservices.Limits {
			return myservices.Limits{Services: 5, Fastest: time.Minute, HistoryDays: 7}
		},
	})
	tellsTheRunner(d, x.run)
	x.manager = myservices.NewManager(x.run)
}

func (x *town) stop() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	x.run.Run(ctx)
	x.rig.d.TellEnds(context.Background())
}

func (x *town) passBy(d, step time.Duration) {
	for n := time.Duration(0); n < d; n += step {
		x.mu.Lock()
		x.now = x.now.Add(step)
		x.mu.Unlock()
		x.run.Tick(context.Background())
		time.Sleep(3 * time.Millisecond)
	}
}

func (x *town) pass(d time.Duration) { x.passBy(d, 10*time.Second) }

func (x *town) mailFails(fails bool) {
	x.rig.mail.mu.Lock()
	defer x.rig.mail.mu.Unlock()

	x.rig.mail.fail = nil
	if fails {
		x.rig.mail.fail = &account.Refused{Status: 503}
	}
}

// settle gives everything that waits the time to go.
func (x *town) settle() {
	for range 2 {
		x.passBy(20*time.Minute, time.Minute)
		time.Sleep(80 * time.Millisecond)
		x.rig.d.TellEnds(context.Background())
	}

	x.passBy(5*time.Minute, time.Minute)
}

func newTown(t *testing.T, names ...string) *town {
	t.Helper()

	x := &town{now: t0, web: &sites{down: map[string]bool{}}, repo: mstest.New(), rig: newRig(t), slack: newChat(t)}
	x.rig.team(1, "pro")
	x.repo.Plans[1] = "pro"
	x.rig.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	x.rig.channel(t, 1, account.ChannelSlack, x.slack.URL, "")

	x.start()

	for _, n := range names {
		_, err := x.manager.Add(context.Background(), 1, "pro",
			myservices.Input{Name: n, Address: "https://" + n + ".example.com/", Every: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
	}

	x.pass(2 * time.Minute)

	return x
}

// said is what a message says of a service: "down", "up" or nothing.
func said(message, name string) string {
	switch {
	case strings.Contains(message, "Recovered: "+name+", after"), strings.Contains(message, name+": Passes again"):
		return "up"
	case strings.Contains(message, name+" is failing our checks"), strings.Contains(message, name+": Failing"):
		return "down"
	}

	return ""
}

func (x *town) emails() []string {
	x.rig.mail.mu.Lock()
	defer x.rig.mail.mu.Unlock()

	var out []string

	for _, m := range x.rig.mail.sent {
		out = append(out, m.Subject+"\n"+m.Text)
	}

	return out
}

// check asserts the invariant for the services, each of which had so many
// outages.
func (x *town) check(t *testing.T, outages int, names ...string) {
	t.Helper()

	x.web.mu.Lock()
	down := map[string]bool{}

	for _, n := range names {
		down[n] = x.web.down[n]
	}

	x.web.mu.Unlock()

	for channel, messages := range map[string][]string{"email": x.emails(), "Slack": x.slack.messages()} {
		for _, name := range names {
			var words []string

			count := map[string]int{}

			for _, m := range messages {
				if w := said(m, name); w != "" {
					words = append(words, w)
					count[w]++
				}
			}

			last := ""
			if len(words) > 0 {
				last = words[len(words)-1]
			}

			if down[name] && last != "down" || !down[name] && last == "down" {
				t.Errorf("%s, %q is down: %v, and it heard %v", channel, name, down[name], words)
			}

			if count["down"] > outages || count["up"] > outages {
				t.Errorf("%s, %q had %d outages, and it heard %v", channel, name, outages, words)
			}
		}
	}
}

func TestEveryChannelEndsUpWithHowTheServiceIs(t *testing.T) {
	type wrong struct {
		services []string
		email    string // "sent", "held" back as a continuation, or "failed"
		slack    bool   // it is away during the outage
		quick    bool   // the service is back before an alert is tried again
		restart  string // "", "stop" or "crash"
	}

	var table []wrong

	for _, services := range [][]string{{"shop"}, {"shop", "blog"}} {
		for _, email := range []string{"sent", "held", "failed"} {
			for _, slack := range []bool{false, true} {
				for _, quick := range []bool{false, true} {
					for _, restart := range []string{"", "stop", "crash"} {
						table = append(table, wrong{services, email, slack, quick, restart})
					}
				}
			}
		}
	}

	for _, c := range table {
		name := fmt.Sprintf("%d services, email %s, Slack away %v, quick %v, restart %q", len(c.services), c.email, c.slack, c.quick, c.restart)

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			x := newTown(t, c.services...)
			outages := 1

			if c.email == "held" {
				// An outage that was told and whose end still waits.
				x.web.set(true, c.services...)
				x.pass(5 * time.Minute)
				x.web.set(false, c.services...)
				x.pass(3 * time.Minute)

				outages = 2
			}

			x.mailFails(c.email == "failed")
			x.slack.set(c.slack)
			x.web.set(true, c.services...)
			x.pass(3*time.Minute + 30*time.Second)

			if c.quick {
				x.web.set(false, c.services...)
				x.pass(2 * time.Minute)
			} else {
				x.pass(3 * time.Minute)
			}

			switch c.restart {
			case "stop":
				x.stop()
				x.start()
			case "crash":
				x.start()
			}

			x.pass(time.Minute)
			x.mailFails(false)
			x.slack.set(false)
			x.settle()
			x.check(t, outages, c.services...)

			// And it goes on to be right: the other way round, then once more.
			for range 2 {
				x.web.mu.Lock()
				wasDown := x.web.down[c.services[0]]
				x.web.mu.Unlock()

				if !wasDown {
					outages++
				}

				x.web.set(!wasDown, c.services...)
				x.settle()
				x.check(t, outages, c.services...)
			}
		})
	}
}

// Slack goes away, the service comes and goes: the failure that waits for
// Slack is not mailed after the end.
func TestAFailureThatWaitsForOneChannelIsNotMailedAfterItsEnd(t *testing.T) {
	x := newTown(t, "shop")
	// Both outages are one by the program's clock. The window for that is
	// ended here, so that the clock on the wall does not end it in between.
	x.rig.d.o.JoinWithin = time.Hour
	x.web.set(true, "shop")
	x.pass(5 * time.Minute)
	x.web.set(false, "shop")
	x.pass(3 * time.Minute)
	x.slack.set(true)
	x.web.set(true, "shop")
	x.pass(4 * time.Minute)
	x.web.set(false, "shop")
	x.pass(3 * time.Minute)
	x.pass(20 * time.Minute)
	x.rig.d.TellEnds(context.Background())

	for _, m := range x.emails()[1:] {
		if said(m, "shop") == "down" {
			t.Errorf("a service that answers was mailed about again: %s", m)
		}
	}

	x.slack.set(false)
	x.settle()
	x.check(t, 2, "shop")
}

func TestAFailureRaisedAgainWithItsEndSaysOnlyTheEnd(t *testing.T) {
	r := newRig(t)
	slack := newChat(t)
	r.team(1, "free")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.channel(t, 1, account.ChannelSlack, slack.URL, "")

	now := t0
	r.d.o.Now = func() time.Time { return now }

	ctx := context.Background()
	al := func(e myservices.Event, m int) myservices.Alert {
		a := serviceAlert(e, 5, t0.Add(time.Duration(m)*time.Minute))
		a.Plan, a.At = "free", a.Since.Add(3*time.Minute)

		return a
	}

	_ = r.d.HandleServices(ctx, []myservices.Alert{al(myservices.Failing, 0)})
	_ = r.d.HandleServices(ctx, []myservices.Alert{al(myservices.Recovered, 0)})
	slack.set(true)
	_ = r.d.HandleServices(ctx, []myservices.Alert{al(myservices.Failing, 5)})

	both := []myservices.Alert{al(myservices.Failing, 5), al(myservices.Recovered, 5)}
	for range 2 {
		now = now.Add(2 * time.Minute)
		_ = r.d.HandleServices(ctx, both)
	}

	slack.set(false)

	now = now.Add(10 * time.Minute)
	if err := r.d.HandleServices(ctx, both); err != nil {
		t.Fatal(err)
	}

	// The failure alone, raised late, says nothing either.
	if err := r.d.HandleServices(ctx, []myservices.Alert{al(myservices.Failing, 5)}); err != nil {
		t.Fatal(err)
	}

	for _, m := range r.mail.sent[1:] {
		if said(m.Subject, `Checkout <API>`) == "down" {
			t.Errorf("mailed %q", m.Subject)
		}
	}

	// Slack missed the second failure, and hears once that it was and is over.
	if got := slack.messages(); len(got) != 3 || !strings.Contains(got[2], "Recovered:") || !strings.Contains(got[2], "12:05") {
		t.Errorf("Slack took %q", got)
	}
}

// One channel that is away for one service repeats nothing of another's.
func TestAnAlertThatWaitsDoesNotBringItsNeighboursAgain(t *testing.T) {
	r := newRig(t)
	slack := newChat(t)
	slack.set(true)
	r.team(1, "free")
	mail := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	other := r.channel(t, 1, account.ChannelSlack, slack.URL, "")
	r.repo.picks = map[uint64][]uint64{5: {mail}, 6: {other}}

	now := t0
	r.d.o.Now = func() time.Time { return now }

	ctx := context.Background()
	al := func(e myservices.Event, id uint64, m int) myservices.Alert {
		a := serviceAlert(e, id, t0.Add(time.Duration(m)*time.Minute))
		a.Plan, a.At = "free", a.Since.Add(3*time.Minute)

		return a
	}

	_ = r.d.HandleServices(ctx, []myservices.Alert{al(myservices.Failing, 5, 0)})
	_ = r.d.HandleServices(ctx, []myservices.Alert{al(myservices.Recovered, 5, 0)})

	batch := []myservices.Alert{al(myservices.Failing, 6, 4), al(myservices.Failing, 5, 5), al(myservices.Recovered, 5, 5)}

	for range 3 {
		now = now.Add(2 * time.Minute)

		var untold *myservices.Untold
		if err := r.d.HandleServices(ctx, batch); !errors.As(err, &untold) || len(untold.Alerts) != 1 || untold.Alerts[0].ServiceID != 6 {
			t.Fatalf("only the service whose channel is away comes again: %v", err)
		}

		batch = batch[:1]
	}

	for _, m := range r.mail.sent[1:] {
		if said(m.Subject, "Checkout <API>") == "down" {
			t.Errorf("mailed %q", m.Subject)
		}
	}
}

func TestNoEndIsMailedForAServiceThatWasRemoved(t *testing.T) {
	x := newTown(t, "shop")
	x.web.set(true, "shop")
	x.pass(5 * time.Minute)
	x.mailFails(true)
	x.web.set(false, "shop")
	x.pass(3 * time.Minute)
	time.Sleep(200 * time.Millisecond)

	list, err := x.manager.List(context.Background(), 1, "pro")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := x.manager.Remove(context.Background(), 1, []uint64{list[0].ID}); err != nil {
		t.Fatal(err)
	}

	x.mailFails(false)
	x.settle()

	if got := x.emails(); len(got) != 1 {
		t.Errorf("after the removal: %v", got[1:])
	}
}

// An end that is still being tried when the program stops goes after the
// start, however long that was in coming.
func TestAnEndThatDidNotGoSurvivesALateStop(t *testing.T) {
	x := newTown(t, "shop")
	x.web.set(true, "shop")
	x.pass(5 * time.Minute)
	x.mailFails(true)
	x.web.set(false, "shop")
	x.pass(3 * time.Minute)
	x.passBy(3*time.Hour, time.Minute)
	x.stop()
	x.mailFails(false)
	x.start()
	x.settle()
	x.check(t, 1, "shop")

	if got := x.emails(); len(got) != 2 {
		t.Errorf("%d emails, want the failure and its end", len(got))
	}
}

// triedKeys is a mail service whose first answer is missing, and which then
// says it is at fault.
type triedKeys struct {
	mu    sync.Mutex
	keys  []string
	first error
}

func (m *triedKeys) Send(_ context.Context, msg account.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.keys = append(m.keys, msg.Key)
	if len(m.keys) == 1 {
		return m.first
	}

	return &account.Refused{Status: 503}
}

func TestAnEmailThatMayHaveArrivedIsNotTriedAnotherTime(t *testing.T) {
	for _, n := range []int{1, 3} {
		r := newRig(t)
		m := &triedKeys{first: context.DeadlineExceeded}
		r.d.mail = m
		r.team(1, "free")
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

		now := t0
		r.d.o.Now = func() time.Time { return now }

		for range 4 {
			if err := r.d.HandleServices(context.Background(), many(n, myservices.Failing)); err != nil {
				t.Errorf("%d: %v", n, err)
			}

			now = now.Add(2 * time.Hour)
		}

		// Both tries of the one call name the email with the same key.
		if len(m.keys) != attempts || len(m.keys[0]) != 64 || m.keys[0] != m.keys[attempts-1] {
			t.Errorf("%d: tried with the keys %q", n, m.keys)
		}

		if used := r.d.OwnMail(context.Background(), 1, account.Free).Used; used != 1 {
			t.Errorf("%d: %d of the day's emails used", n, used)
		}
	}
}
