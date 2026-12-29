package notify

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

var errDead = errors.New("the process is gone")

// life is how many more writes and sends a process has in it.
type life struct {
	left      atomic.Int64
	unclaimed atomic.Bool // it ended before it had claimed something
}

func (l *life) step() bool { return l.left.Add(-1) >= 0 }
func (l *life) over() bool { return l.left.Load() < 0 }

type mortalRepo struct {
	*fakeRepo
	l *life
}

func (r mortalRepo) InsertDelivery(ctx context.Context, d store.Delivery, now time.Time) (uint64, bool, error) {
	if !r.l.step() {
		r.l.unclaimed.Store(true)

		return 0, false, errDead
	}

	return r.fakeRepo.InsertDelivery(ctx, d, now)
}

// FinishDelivery goes with the send before it: what becomes of a send that was
// not marked is tried apart, below.
func (r mortalRepo) FinishDelivery(ctx context.Context, id uint64, status, text string, now time.Time) error {
	// A send that the process did not live to make is not marked.
	if status != store.DeliverySent && r.l.over() {
		return errDead
	}

	return r.fakeRepo.FinishDelivery(ctx, id, status, text, now)
}

func (r mortalRepo) FreeSuperseded(ctx context.Context, key string, stale time.Time) (bool, error) {
	if !r.l.step() {
		return false, errDead
	}

	return r.fakeRepo.FreeSuperseded(ctx, key, stale)
}

func (r mortalRepo) RetakeDelivery(ctx context.Context, key string, stale, now time.Time) (uint64, bool, error) {
	if !r.l.step() {
		return 0, false, errDead
	}

	return r.fakeRepo.RetakeDelivery(ctx, key, stale, now)
}

func (r mortalRepo) Retake(ctx context.Context, id uint64, key, newKey, event, subject string, stale, now time.Time) (bool, error) {
	if !r.l.step() {
		return false, errDead
	}

	return r.fakeRepo.Retake(ctx, id, key, newKey, event, subject, stale, now)
}

type mortalMail struct {
	to *fakeMailer
	l  *life
}

func (m mortalMail) Send(ctx context.Context, msg account.Message) error {
	if !m.l.step() {
		return errDead
	}

	return m.to.Send(ctx, msg)
}

// A process that has ended can still have a goroutine that asks the time while
// the test moves it on.
var clocks sync.RWMutex

func setClock(clock *time.Time, t time.Time) {
	clocks.Lock()
	defer clocks.Unlock()

	*clock = t
}

func readClock(clock *time.Time) time.Time {
	clocks.RLock()
	defer clocks.RUnlock()

	return *clock
}

// run is one run of the program: it can end after any write or send.
type run struct {
	*server
	l     *life
	clock *time.Time
	row   *incident.Incident // as last stored
}

func newRun(t *testing.T, r *rig, clock *time.Time, row *incident.Incident, lives int64) *run {
	t.Helper()

	l := &life{}
	l.left.Store(lives)

	d := NewDispatcher(mortalRepo{r.repo, l}, r.cipher, mortalMail{r.mail, l}, Options{
		BaseURL: "https://health.example/", Now: func() time.Time { return readClock(clock) }, HTTP: &http.Client{Timeout: time.Second},
		Backoff: time.Millisecond,
		// The day's cap is not what is tried here.
		EmailCap: -1,
	})
	s := &server{t: t, r: r, m: incident.NewManager(), d: d}

	if row.ID != 0 {
		s.inc = stored(t, *row)
		if s.inc.Open() {
			s.m.Restore([]incident.Incident{s.inc})
		}
	}

	n := &run{server: s, l: l, clock: clock, row: row}
	// The incident is stored as soon as all of a change is claimed. A process
	// that ends between the two is an exception of I166, and not tried here.
	d.o.Keep = func(context.Context, uint64) error {
		if !l.unclaimed.Load() {
			*row = stored(t, n.inc)
		}

		return nil
	}

	return n
}

// read is a reading at a minute, and the flush after it.
func (n *run) read(minute int, o incident.Observation) {
	setClock(n.clock, t0.Add(time.Duration(minute)*time.Minute))
	n.see(minute, o)

	if !n.l.over() && n.inc.ID != 0 {
		*n.row = stored(n.t, n.inc)
	}
}

func (n *run) resume() {
	err := n.d.Resume(context.Background(), func(id uint64) (incident.Incident, bool) { return n.inc, id == n.inc.ID })
	if err != nil && !errors.Is(err, errDead) {
		n.t.Fatal(err)
	}
}

// lastOfEach is the last subject each address got, and how many times one got
// the same twice in a row.
func lastOfEach(r *rig) (map[string]string, int) {
	last, twice := map[string]string{}, 0

	for _, m := range r.mail.sent {
		if last[m.To] == m.Subject {
			twice++
		}

		last[m.To] = m.Subject
	}

	return last, twice
}

// I166: whenever a process ends, the runs after it leave nobody untold: each
// address that follows the incident ends with a level no milder than its (a held
// easing leaves the worse one), and then with its end.
func TestI166NobodyIsLeftUntoldByAProcessThatEnds(t *testing.T) {
	const teams = 6

	levels := []status.Status{status.Degraded, status.Partial, status.Major}

	for seed := range 250 {
		rnd := rand.New(rand.NewPCG(uint64(seed), 11))
		r := newRig(t)

		for i := range teams {
			r.team(uint64(i+1), "pro", 7)
			r.channel(t, uint64(i+1), account.ChannelEmail, "f"+strconv.Itoa(i)+"@example.com", "")
		}

		var (
			clock = t0
			row   incident.Incident
			now   = status.Partial
			kills = 0
			log   []string
			ended bool
		)

		reading := func() incident.Observation {
			if ended {
				return gone()
			}

			return listed(now, "")
		}

		n := newRun(t, r, &clock, &row, int64(rnd.IntN(60)))
		minute := 0

		// after restarts a process that has ended, and lets the new one do
		// its minute's work.
		after := func() {
			if !n.l.over() {
				return
			}

			kills++

			lives := int64(1 << 30)
			if kills < 3 && rnd.IntN(2) == 0 {
				lives = int64(rnd.IntN(30))
			}

			minute++ // a restart takes a while
			setClock(&clock, t0.Add(time.Duration(minute)*time.Minute))
			n = newRun(t, r, &clock, &row, lives)
			minute += 2
			n.read(minute, reading())
			minute += 2
			n.read(minute, reading())
			n.resume()
		}

		n.read(-1, listed(now, ""))
		n.read(0, listed(now, ""))
		after()

		for range 5 {
			minute += 40 + rnd.IntN(60)
			now = levels[rnd.IntN(3)]
			n.read(minute, listed(now, ""))
			log = append(log, strconv.Itoa(minute)+":"+now.Slug()+" kills "+strconv.Itoa(kills))
			after()
		}

		// Whatever is left is sent within a few minutes.
		for range 4 {
			minute += 2
			n.read(minute, listed(now, ""))
			n.resume()
			after()
		}

		last, twice := lastOfEach(r)
		for i := range teams {
			to := "f" + strconv.Itoa(i) + "@example.com"
			if got := last[to]; got == "" || levelHeard(got) < now {
				t.Fatalf("seed %d: %s ends with %q while it is %s: %v\n%s", seed, to, got, now, log, r.subjects())
			}
		}

		if twice > teams*kills {
			t.Fatalf("seed %d: %d doubles with %d ends", seed, twice, kills)
		}

		// And the end of the incident reaches all of them.
		ended = true

		for range 14 {
			minute++
			n.read(minute, gone())
			after()
		}

		for range 40 {
			minute += 2
			n.read(minute, gone())
			n.resume()
			after()
		}

		last, _ = lastOfEach(r)
		for to, got := range last {
			if !strings.HasPrefix(got, "Resolved") {
				t.Fatalf("seed %d: %s ends with %q after the end: %v\n%s", seed, to, got, log, r.subjects())
			}
		}
	}
}

// I166: a process told to stop claims what it can no longer send, and the next
// one sends it, to teams and guests, once, and in words about the incident as
// it is by then.
func TestI166WhatAStoppingProcessHoldsBackIsSentByTheNext(t *testing.T) {
	for name, c := range map[string]struct {
		later []incident.Observation // read by the next process before it resumes
		want  string
	}{
		"still so":  {nil, "OpenAI: now a major outage"},
		"eased":     {[]incident.Observation{listed(status.Degraded, "")}, "OpenAI: now degraded"},
		"as before": {[]incident.Observation{listed(status.Partial, "")}, "OpenAI: Partial outage"},
	} {
		r := newGuestRig(t)
		r.team(1, "pro", 7)
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
		r.connect(t, account.GuestInput{URL: hookN(1)})

		var (
			clock = t0
			row   incident.Incident
		)

		n := newRun(t, r.rig, &clock, &row, 1<<30)
		n.d.o.HTTP = &http.Client{Transport: r.out}
		n.read(-1, listed(status.Partial, ""))
		n.read(0, listed(status.Partial, ""))

		n.d.cutoff.Store(1)
		n.read(3, listed(status.Major, ""))
		n.d.Stop(context.Background())

		posted := len(r.out.all())
		if r.mail.count() != 1 {
			t.Fatalf("%s: %d emails from a process that stops", name, r.mail.count())
		}

		setClock(&clock, t0.Add(4*time.Minute))
		n = newRun(t, r.rig, &clock, &row, 1<<30)
		n.d.o.HTTP = &http.Client{Transport: r.out}

		minute := 5
		for _, o := range c.later {
			n.read(minute, o)
		}

		n.resume() // too soon: the run before may still be sending
		if len(c.later) == 0 && (r.mail.count() != 1 || len(r.out.all()) != posted) {
			t.Fatalf("%s: sent at once", name)
		}

		setClock(&clock, t0.Add(6*time.Minute))
		n.resume()
		n.resume()

		last, twice := lastOfEach(r.rig)
		if last["ada@example.com"] != c.want || twice != 0 {
			t.Errorf("%s: %s", name, r.subjects())
		}

		if name == "still so" && len(r.out.all()) != posted+1 {
			t.Errorf("%s: the guest was sent %d times", name, len(r.out.all())-posted)
		}
	}
}

// I166: of an incident that is over, only a channel that heard of it is told
// anything, and what was claimed too long ago is not sent at all.
func TestI166AnEndOrAnOldClaimIsNotNews(t *testing.T) {
	for name, c := range map[string]struct {
		openSent bool
		late     time.Duration
		want     []string
	}{
		"heard of it":  {true, 5 * time.Minute, []string{"OpenAI: Partial outage", "Resolved: OpenAI"}},
		"never told":   {false, 5 * time.Minute, nil},
		"too long ago": {true, ResumeWithin + time.Hour, []string{"OpenAI: Partial outage"}},
		"an hour over": {true, endNews + time.Minute, []string{"OpenAI: Partial outage"}},
	} {
		r := oneAddress(t)

		var (
			clock = t0
			row   incident.Incident
		)

		n := newRun(t, r, &clock, &row, 1<<30)
		if !c.openSent {
			n.d.cutoff.Store(1)
		}

		n.read(-1, listed(status.Partial, ""))
		n.read(0, listed(status.Partial, ""))
		n.d.cutoff.Store(1)

		for minute := 1; minute < 16; minute++ {
			n.read(minute, gone())
		}

		over := n.inc
		n = newRun(t, r, &clock, &row, 1<<30)
		n.inc = over
		setClock(&clock, t0.Add(16*time.Minute+c.late))
		n.d.started = clock.Add(-2 * time.Minute)
		n.resume()

		var got []string
		for _, m := range r.mail.sent {
			subject, _, _ := strings.Cut(m.Subject, ", after")
			got = append(got, subject)
		}

		if over.Open() || !slices.Equal(got, c.want) {
			t.Errorf("%s: open %v, sent %v, want %v", name, over.Open(), got, c.want)
		}
	}
}

// I166: what another server claimed after this one started, and did not send,
// this one sends once nobody can still be at work on it, and only one of two.
func TestI166AServerAlreadyRunningSendsWhatAnotherLeft(t *testing.T) {
	r := oneAddress(t)

	var (
		clock = t0.Add(-time.Hour)
		row   incident.Incident
	)

	running := newRun(t, r, &clock, &row, 1<<30)
	also := newRun(t, r, &clock, &row, 1<<30)

	clock = t0
	gone := newRun(t, r, &clock, &row, 1<<30)
	gone.d.cutoff.Store(1)
	gone.read(-1, listed(status.Partial, ""))
	gone.read(0, listed(status.Partial, ""))

	running.inc, also.inc = gone.inc, gone.inc

	clock = t0.Add(abandonedAfter - time.Minute)
	running.resume()

	if r.mail.count() != 0 {
		t.Fatalf("sent while the other may be at work: %s", r.subjects())
	}

	clock = t0.Add(abandonedAfter + time.Minute)
	running.resume()
	also.resume()
	running.resume()

	if r.mail.count() != 1 || r.mail.sent[0].Key == "" {
		t.Errorf("sent %s", r.subjects())
	}
}

// I166: an alert that went but was not marked may be what its channel believes:
// one that named a milder level than the incident has by then is put right.
func TestI166ASendThatWasNotMarkedIsPutRight(t *testing.T) {
	r := oneAddress(t)

	var (
		clock = t0
		row   incident.Incident
	)

	n := newRun(t, r, &clock, &row, 1<<30)
	n.read(-1, listed(status.Partial, ""))
	n.read(0, listed(status.Partial, ""))
	n.read(60, listed(status.Degraded, ""))

	for _, d := range r.repo.deliveries {
		if d.Event == "updated" {
			d.status = store.DeliveryPending
		}
	}

	n = newRun(t, r, &clock, &row, 1<<30)
	n.read(62, listed(status.Partial, ""))
	clock = t0.Add(64 * time.Minute)
	n.resume()

	if last, _ := lastOfEach(r); levelHeard(last["ada@example.com"]) < status.Partial {
		t.Errorf("sent %s", r.subjects())
	}
}

// hungRepo never answers the claim for one channel.
type hungRepo struct {
	*fakeRepo
	channel uint64
}

func (r hungRepo) InsertDelivery(ctx context.Context, d store.Delivery, now time.Time) (uint64, bool, error) {
	if d.ChannelID == r.channel {
		<-ctx.Done()

		return 0, false, ctx.Err()
	}

	return r.fakeRepo.InsertDelivery(ctx, d, now)
}

// I166: a claim that hangs holds the others up no longer than its own limit.
func TestI166AHangingClaimDoesNotStopTheOthers(t *testing.T) {
	r := newRig(t)

	for i := range 40 {
		r.team(uint64(i+1), "pro", 7)
		r.channel(t, uint64(i+1), account.ChannelEmail, "f"+strconv.Itoa(i)+"@example.com", "")
	}

	var hung uint64
	for _, c := range r.repo.channels {
		if c.Target == "f3@example.com" {
			hung = c.ID
		}
	}

	r.d.repo = hungRepo{r.repo, hung}

	start := time.Now()
	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))

	if took := time.Since(start); r.mail.count() != 39 || took > callLimit+3*time.Second {
		t.Errorf("%d of 39 told in %v", r.mail.count(), took)
	}
}
