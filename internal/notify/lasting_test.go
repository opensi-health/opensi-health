package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What a restart, a database that is away or a send that fails must not
// change in what a team hears about its own services.

type shop struct {
	mu   sync.Mutex
	down bool
}

func (s *shop) Get(context.Context, string, netguard.Ask) netguard.Answer {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.down {
		return netguard.Answer{Code: 500}
	}

	return netguard.Answer{Code: 200}
}

func (s *shop) Resolve(context.Context, string) netguard.Reason { return netguard.Answered }

// program is the runner and the dispatcher of one Free team with one service
// and an email channel, which can be stopped, or ended without a word, and
// started again on the same database.
type program struct {
	mu   sync.Mutex
	now  time.Time
	web  *shop
	repo *mstest.Repo
	rig  *rig
	run  *myservices.Runner
	// cut leaves the runner unaware that an end went, as a crash right after
	// the email does.
	cut bool
}

func (p *program) time() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.now
}

func (p *program) start() {
	o := p.rig.d.o
	o.Now = p.time
	d := NewDispatcher(p.rig.repo, p.rig.cipher, p.rig.mail, o)
	p.rig.d = d
	p.run = myservices.NewRunner(myservices.Options{
		Repo: p.repo, Checker: p.web, Now: p.time, Log: nopLogger{}, Alert: d.HandleServices,
		Limits: func(string) myservices.Limits {
			return myservices.Limits{Services: 5, Fastest: time.Minute, HistoryDays: 7}
		},
	})

	if !p.cut {
		tellsTheRunner(d, p.run)
	}
}

func (p *program) pass(d time.Duration) {
	for n := time.Duration(0); n < d; n += 10 * time.Second {
		p.mu.Lock()
		p.now = p.now.Add(10 * time.Second)
		p.mu.Unlock()
		p.run.Tick(context.Background())
		time.Sleep(3 * time.Millisecond)
	}
}

func (p *program) stop() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.run.Run(ctx)
	p.rig.d.TellEnds(context.Background())
}

func (p *program) set(down bool, after time.Duration) {
	p.web.mu.Lock()
	p.web.down = down
	p.web.mu.Unlock()
	p.pass(after)
}

// heard is the emails in order: "down" or "up".
func (p *program) heard() []string {
	p.rig.mail.mu.Lock()
	defer p.rig.mail.mu.Unlock()

	var out []string

	for _, m := range p.rig.mail.sent {
		if strings.HasPrefix(m.Subject, "Recovered: ") {
			out = append(out, "up")
		} else {
			out = append(out, "down")
		}
	}

	return out
}

func (p *program) owed() bool {
	var owed bool

	p.repo.Set(func() {
		for _, l := range p.repo.Lives {
			owed = !l.ToldSince.IsZero()
		}
	})

	return owed
}

func newProgram(t *testing.T) *program {
	t.Helper()

	p := &program{now: t0, web: &shop{}, repo: mstest.New(), rig: newRig(t)}
	p.rig.team(1, "free")
	p.rig.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	p.start()

	_, err := myservices.NewManager(p.run).Add(context.Background(), 1, "free",
		myservices.Input{Name: "shop", Address: "https://shop.example.com/", Every: time.Minute})
	if err != nil {
		t.Fatal(err)
	}

	p.pass(2 * time.Minute)

	return p
}

func TestAnOutageAfterADeployIsTold(t *testing.T) {
	p := newProgram(t)
	p.set(true, 6*time.Minute)
	p.set(false, 4*time.Minute)
	p.stop()

	if p.owed() {
		t.Error("the end went at the stop, and the row still says that it is owed")
	}

	p.start()
	p.pass(2 * time.Minute)
	p.set(true, 30*time.Minute)
	p.set(false, 4*time.Minute)
	p.rig.d.TellEnds(context.Background())

	if got := p.heard(); !slices.Equal(got, []string{"down", "up", "down", "up"}) {
		t.Errorf("heard %v", got)
	}
}

func TestAnEndThatWasMailedIsStoredAtOnce(t *testing.T) {
	p := newProgram(t)
	p.set(true, 6*time.Minute)
	p.set(false, 4*time.Minute)

	if !p.owed() {
		t.Fatal("an end that waits is not stored as owed")
	}

	p.rig.d.TellEnds(context.Background()) // stands for the ten minute timer

	if p.owed() {
		t.Error("the end has gone, and the row still says that it is owed")
	}
}

// Also where the process ended between the email and the row, the next outage
// is told, and the end is not mailed again.
func TestAnOutageAfterACrashThatFollowedAnEndIsTold(t *testing.T) {
	p := newProgram(t)
	p.cut = true
	p.start()
	p.pass(time.Minute)
	p.set(true, 6*time.Minute)
	p.set(false, 4*time.Minute)
	p.rig.d.TellEnds(context.Background())
	p.start()
	p.pass(2 * time.Minute)
	p.set(true, 30*time.Minute)

	if got := p.heard(); !slices.Equal(got, []string{"down", "up", "down"}) {
		t.Fatalf("heard %v", got)
	}

	p.set(false, 4*time.Minute)
	p.rig.d.TellEnds(context.Background())

	if got := p.heard(); !slices.Equal(got, []string{"down", "up", "down", "up"}) {
		t.Errorf("heard %v", got)
	}
}

func TestOneEndForAServiceThatCameAndWentAcrossARestart(t *testing.T) {
	for _, cut := range []bool{false, true} {
		p := newProgram(t)
		p.cut = cut
		p.start()
		p.pass(time.Minute)

		for range 2 {
			p.set(true, 5*time.Minute)
			p.set(false, 4*time.Minute)
		}

		if cut {
			p.rig.d.TellEnds(context.Background())
		} else {
			p.stop()
		}

		p.start()
		p.pass(3 * time.Minute)
		p.rig.d.TellEnds(context.Background())

		if got := p.heard(); !slices.Equal(got, []string{"down", "up"}) {
			t.Errorf("cut %v: heard %v", cut, got)
		}
	}
}

// In a rolling deploy the old process may send an end that the new one still
// holds.
func TestAnEndAnotherProcessSentHoldsNothingBack(t *testing.T) {
	r := newRig(t)
	r.team(1, "free")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	ctx := context.Background()
	other := NewDispatcher(r.repo, r.cipher, r.mail, r.d.o)

	r.d.HandleService(ctx, serviceAlert(myservices.Failing, 5, t0))
	r.d.HandleService(ctx, serviceAlert(myservices.Recovered, 5, t0))
	other.HandleService(ctx, serviceAlert(myservices.Recovered, 5, t0))
	other.TellEnds(ctx)
	r.d.HandleService(ctx, serviceAlert(myservices.Failing, 5, t0.Add(time.Hour)))

	if r.mail.count() != 3 {
		t.Errorf("%d emails, want the outage, its end and the next outage", r.mail.count())
	}
}

// awayRepo has a database that can be taken away.
type awayRepo struct {
	*fakeRepo

	away *struct {
		sync.Mutex
		channels, claim bool
	}
}

func newAway(r *rig) awayRepo {
	a := awayRepo{fakeRepo: r.repo, away: new(struct {
		sync.Mutex
		channels, claim bool
	})}
	r.d.repo = a

	return a
}

func (a awayRepo) set(channels, claim bool) {
	a.away.Lock()
	defer a.away.Unlock()

	a.away.channels, a.away.claim = channels, claim
}

func (a awayRepo) EnabledChannels(ctx context.Context, id uint64) ([]store.AlertChannel, error) {
	a.away.Lock()
	defer a.away.Unlock()

	if a.away.channels {
		return nil, errors.New("the database is away")
	}

	return a.fakeRepo.EnabledChannels(ctx, id)
}

func (a awayRepo) InsertDelivery(ctx context.Context, d store.Delivery, now time.Time) (uint64, bool, error) {
	a.away.Lock()
	defer a.away.Unlock()

	if a.away.claim {
		return 0, false, errors.New("the database is away")
	}

	return a.fakeRepo.InsertDelivery(ctx, d, now)
}

func TestAnEndIsTriedAgainAfterTheDatabaseWasAway(t *testing.T) {
	for _, claim := range []bool{false, true} {
		r := newRig(t)
		a := newAway(r)
		r.team(1, "free")
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
		r.d.o.JoinWithin = 20 * time.Millisecond

		ctx := context.Background()
		_ = r.d.HandleServices(ctx, []myservices.Alert{serviceAlert(myservices.Failing, 5, t0)})
		_ = r.d.HandleServices(ctx, []myservices.Alert{serviceAlert(myservices.Recovered, 5, t0)})

		a.set(!claim, claim)
		time.Sleep(80 * time.Millisecond)
		a.set(false, false)

		for range 200 {
			if r.mail.count() == 2 {
				break
			}

			time.Sleep(5 * time.Millisecond)
		}

		if r.mail.count() != 2 {
			t.Errorf("claim %v: %d emails, want the outage and its end", claim, r.mail.count())
		}
	}
}

func TestOneAlertThatWasNotTakenSaysSo(t *testing.T) {
	for _, claim := range []bool{false, true} {
		r := newRig(t)
		a := newAway(r)
		r.team(1, "pro")
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

		alert := []myservices.Alert{serviceAlert(myservices.Failing, 5, t0)}

		a.set(!claim, claim)

		if err := r.d.HandleServices(context.Background(), alert); err == nil {
			t.Errorf("claim %v: no error", claim)
		}

		a.set(false, false)

		if err := r.d.HandleServices(context.Background(), alert); err != nil || r.mail.count() != 1 {
			t.Errorf("claim %v: again: %v, %d emails", claim, err, r.mail.count())
		}
	}
}

func (r *receiver) answer(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.status = code
}

// A channel that did not get an alert gets it when it is raised again, and one
// that did never twice.
func TestAnAlertThatNoChannelGotIsSentAgain(t *testing.T) {
	for _, n := range []int{1, 3} {
		r := newRig(t)
		hook := newReceiver(t)
		r.team(1, "pro")
		r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")

		hook.answer(503)

		ctx := context.Background()
		if err := r.d.HandleServices(ctx, many(n, myservices.Failing)); err == nil {
			t.Fatalf("%d: nobody got it, and no error", n)
		}

		hook.answer(200)

		before := hook.hits()

		for range 2 {
			if err := r.d.HandleServices(ctx, many(n, myservices.Failing)); err != nil {
				t.Fatalf("%d: %v", n, err)
			}
		}

		if got := hook.hits() - before; got != n {
			t.Errorf("%d: %d calls after it came back, want %d", n, got, n)
		}
	}
}

func TestAChannelThatGotItIsNotSentItAgain(t *testing.T) {
	r := newRig(t)
	hook, slack := newReceiver(t), newReceiver(t)
	r.team(1, "pro")
	r.channel(t, 1, account.ChannelSlack, slack.URL, "")
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")
	hook.answer(503)

	ctx := context.Background()
	raise := func() error { return r.d.HandleServices(ctx, many(1, myservices.Failing)) }

	var untold *myservices.Untold
	if err := raise(); !errors.As(err, &untold) || len(untold.Alerts) != 1 {
		t.Fatalf("the webhook did not get it: %v", err)
	}

	hook.answer(200)

	for range 3 {
		if err := raise(); err != nil {
			t.Fatal(err)
		}
	}

	if slack.hits() != 1 || hook.hits() != attempts+1 {
		t.Errorf("%d Slack, %d webhook calls", slack.hits(), hook.hits())
	}
}

// A delivery left pending is a process that ended while it sent, once it is
// old enough to be nobody's.
func TestAnAbandonedDeliveryIsClaimedAgain(t *testing.T) {
	r := newRig(t)
	r.team(1, "pro")
	channel := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	ctx := context.Background()
	alert := serviceAlert(myservices.Failing, 5, t0)
	key := DedupeKey(0, channel, 5, ServiceFailing, "1791115200000")

	if _, _, err := r.repo.InsertDelivery(ctx, store.Delivery{TeamID: 1, ChannelID: channel, Event: ServiceFailing, DedupeKey: key}, t0); err != nil {
		t.Fatal(err)
	}

	if err := r.d.HandleServices(ctx, []myservices.Alert{alert}); err == nil || r.mail.count() != 0 {
		t.Fatalf("while it may be on its way: %v, %d emails", err, r.mail.count())
	}

	r.d.o.Now = func() time.Time { return t0.Add(2 * time.Minute) }

	if err := r.d.HandleServices(ctx, []myservices.Alert{alert}); err != nil || r.mail.count() != 1 {
		t.Errorf("later: %v, %d emails", err, r.mail.count())
	}
}

// triedMailer fails every send with one error and counts them.
type triedMailer struct {
	mu   sync.Mutex
	n    int
	with error
}

func (m *triedMailer) Send(context.Context, account.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.n++

	return m.with
}

func TestAMailThatDoesNotGoIsNotTriedForEver(t *testing.T) {
	for name, c := range map[string]struct {
		err   error
		tries int
	}{
		"the address is refused": {&account.Refused{Status: 422}, 1},
		"the request timed out":  {context.DeadlineExceeded, 1},
		"the service is down":    {&account.Refused{Status: 503}, mostTries},
		"too many at once":       {&account.Refused{Status: 429}, mostTries},
	} {
		r := newRig(t)
		m := &triedMailer{with: c.err}
		r.d.mail = m
		r.team(1, "free")
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

		now := t0
		r.d.o.Now = func() time.Time { return now }

		alert := []myservices.Alert{serviceAlert(myservices.Failing, 5, t0)}
		raised := 0

		// As the runner does: every two minutes until it is taken.
		for r.d.HandleServices(context.Background(), alert) != nil && raised < 1000 {
			raised++
			now = now.Add(2 * time.Minute)
		}

		for range 3 {
			now = now.Add(2 * time.Hour)
			_ = r.d.HandleServices(context.Background(), alert)
		}

		if m.n != c.tries*attempts || raised >= 1000 {
			t.Errorf("%s: %d sends in %d raises, want %d", name, m.n, raised, c.tries*attempts)
		}

		// What surely did not go takes none of the team's day.
		if used := r.d.OwnMail(context.Background(), 1, account.Free).Used; c.tries > 1 && used != 0 {
			t.Errorf("%s: %d of the day's emails used", name, used)
		}
	}
}

func TestAStatusAlertThatFailedIsNotSentAgain(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)
	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")
	hook.answer(503)

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
	hook.answer(200)
	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if hook.hits() != attempts {
		t.Errorf("%d calls", hook.hits())
	}
}

func TestOwnServicesLeaveEmailsForTheOtherAlerts(t *testing.T) {
	r := newRig(t)

	for team, plan := range map[uint64]string{1: "pro", 2: "pro", 3: "pro", 4: "free"} {
		r.team(team, plan)
		r.channel(t, team, account.ChannelEmail, "a@example.com", "")
	}

	ownAlerts(r, 1, "pro", 20)
	ownAlerts(r, 2, "pro", 20)
	ownAlerts(r, 3, "pro", 2)
	ownAlerts(r, 4, "free", 2)

	const ceiling = 40
	if r.mail.count() != ceiling {
		t.Fatalf("%d emails about own services, want %d", r.mail.count(), ceiling)
	}

	if got := r.repo.outcomes()[store.DeliveryDigest]; got != 4 {
		t.Errorf("%d wait for the daily email, want 4", got)
	}

	if m := r.d.OwnMail(context.Background(), 3, account.Pro); !m.Out || m.Used != 0 {
		t.Errorf("a team past the ceiling: %+v", m)
	}

	// What is left of the site's 70 takes a status alert and a weekly email.
	if !r.d.takeEmail(context.Background(), 0, forFree) {
		t.Error("no email left for a status alert")
	}

	if _, ok := r.d.TakeWeekly(context.Background()); !ok {
		t.Error("no email left for the weekly email")
	}
}

func TestPaidTeamsMailIsNotCountedToTheFreeTeamsAfterARestart(t *testing.T) {
	r := newRig(t)

	for team, plan := range map[uint64]string{1: "pro", 2: "pro", 3: "free"} {
		r.team(team, plan)
		r.channel(t, team, account.ChannelEmail, "a@example.com", "")
	}

	ownAlerts(r, 1, "pro", 18)
	ownAlerts(r, 2, "pro", 18)

	r.d.own = ownMail{}

	ownAlerts(r, 3, "free", 4)

	if r.mail.count() != 40 {
		t.Errorf("%d emails, want the free team's four after the paid teams' 36", r.mail.count())
	}
}

// A failure whose outage never got an end, as its service was paused or
// edited, is not counted to a later one.
func TestAnOutageWithoutAnEndIsNotCountedToALaterOne(t *testing.T) {
	r := newRig(t)
	r.team(1, "free")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	ctx := context.Background()
	at := func(e myservices.Event, since, end time.Duration) {
		a := serviceAlert(e, 5, t0.Add(since))
		a.Plan, a.At = "free", t0.Add(end)
		r.d.HandleService(ctx, a)
	}

	at(myservices.Failing, 0, 0)
	at(myservices.Recovered, 0, 3*time.Minute)
	at(myservices.Failing, 8*time.Minute, 8*time.Minute)
	at(myservices.Failing, 72*time.Hour, 72*time.Hour)
	at(myservices.Recovered, 72*time.Hour, 72*time.Hour+5*time.Minute)
	r.d.TellEnds(ctx)

	if last := r.mail.sent[r.mail.count()-1].Text; strings.Contains(last, "times in") || !strings.Contains(last, "passes our checks again, after 5") {
		t.Errorf("the last email:\n%s", last)
	}
}
