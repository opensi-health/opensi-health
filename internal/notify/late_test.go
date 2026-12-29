package notify

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// stalledRepo takes no claim while it is stalled. With lost, the claim is
// written all the same and only the answer is missing.
type stalledRepo struct {
	*fakeRepo
	mu            *sync.Mutex
	stalled, lost *bool
}

func (r stalledRepo) InsertDelivery(ctx context.Context, d store.Delivery, now time.Time) (uint64, bool, error) {
	r.mu.Lock()
	stalled, lost := *r.stalled, *r.lost
	r.mu.Unlock()

	if !stalled {
		return r.fakeRepo.InsertDelivery(ctx, d, now)
	}

	if lost {
		_, _, _ = r.fakeRepo.InsertDelivery(ctx, d, now.Add(-time.Minute))
	}

	return 0, false, errors.New("the database does not answer")
}

func stalledRig(t *testing.T, lost bool) (r *rig, resume func()) {
	t.Helper()

	r = newRig(t)

	for i := range 20 {
		r.team(uint64(i+1), "pro", 7)
		r.channel(t, uint64(i+1), account.ChannelEmail, "f"+strconv.Itoa(i)+"@example.com", "")
	}

	mu, stalled := &sync.Mutex{}, true
	r.d.repo = stalledRepo{r.repo, mu, &stalled, &lost}
	r.d.lateFirst = 20 * time.Millisecond

	return r, func() {
		mu.Lock()
		defer mu.Unlock()

		stalled = false
	}
}

// settled waits for the late claims to be over.
func settled(t *testing.T, d *Dispatcher) {
	t.Helper()

	for end := time.Now().Add(10 * time.Second); d.busy.Load() > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still at work")
		}
	}
}

// I166: what the delivery log did not take in time is claimed later and sent,
// once, also where the claim was written and only its answer was lost; the
// caller is not kept waiting for it.
func TestI166AClaimNotAnsweredIsMadeLater(t *testing.T) {
	for _, lost := range []bool{false, true} {
		r, resume := stalledRig(t, lost)

		r.d.QueueIncident(event(incident.Opened, status.Partial))(context.Background())

		if r.mail.count() != 0 {
			t.Fatalf("lost %v: %d sent while nothing could be claimed", lost, r.mail.count())
		}

		time.Sleep(50 * time.Millisecond)
		resume()
		settled(t, r.d)

		last, twice := lastOfEach(r)
		if r.mail.count() != 20 || len(last) != 20 || twice != 0 {
			t.Errorf("lost %v: %d sent to %d", lost, r.mail.count(), len(last))
		}
	}
}

// I166: newer news of the incident takes the place of what is still to be
// claimed, so that nobody hears the older after it.
func TestI166NewerNewsOvertakesALateClaim(t *testing.T) {
	r, resume := stalledRig(t, false)
	r.d.lateFirst = 200 * time.Millisecond

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))
	resume()
	r.d.HandleIncident(context.Background(), event(incident.Updated, status.Major))
	settled(t, r.d)

	last, _ := lastOfEach(r)
	if r.mail.count() != 20 || last["f3@example.com"] != "OpenAI: now a major outage" {
		t.Errorf("sent %d: %s", r.mail.count(), r.subjects())
	}
}

// I166: a process told to stop while it waits to claim asks once more, and ends.
func TestI166AStopDoesNotWaitForLateClaims(t *testing.T) {
	for _, back := range []bool{false, true} {
		r, resume := stalledRig(t, false)
		r.d.lateFirst = time.Hour

		r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))

		if back {
			resume()
		}

		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		r.d.Stop(ctx)
		cancel()

		want := map[bool]int{false: 0, true: 20}[back]
		if took := time.Since(start); took > 2*time.Second || r.mail.count() != want {
			t.Errorf("back %v: stopped after %v with %d sent, want %d", back, took, r.mail.count(), want)
		}
	}
}

// I166: neither the minute's job nor "Send again" sends what this process is
// already sending.
func TestI166WhatIsBeingSentIsNotSentTwice(t *testing.T) {
	// Dead addresses hold up a queue for longer than a claim counts as taken.
	far := newHeld()
	r := newRig(t)

	var (
		mu    sync.Mutex
		ahead time.Duration
	)

	later := func(by time.Duration) {
		mu.Lock()
		defer mu.Unlock()

		ahead = by
	}
	r.d.o.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()

		return t0.Add(ahead)
	}
	r.d.o.HTTP = &http.Client{Transport: far}

	for i := range 20 {
		r.team(uint64(i+10), "pro", 7)
		r.channel(t, uint64(i+10), account.ChannelWebhook, "https://live.example/"+strconv.Itoa(i), "0123456789abcdef")
	}

	far.holding(func(string, string) bool { return true })

	ev := event(incident.Opened, status.Partial)
	incidentOf := func(uint64) (incident.Incident, bool) { return ev.Incident, true }

	var wg sync.WaitGroup

	wg.Go(func() { r.d.HandleIncident(context.Background(), ev) })
	time.Sleep(100 * time.Millisecond)
	later(11 * time.Minute)
	wg.Go(func() {
		if err := r.d.Resume(context.Background(), incidentOf); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(100 * time.Millisecond)
	close(far.release)
	wg.Wait()

	if n := len(far.heard()); n != 20 {
		t.Errorf("%d messages for 20 channels", n)
	}

	// And an alert that failed, sent again while the job runs.
	r = newRig(t)
	r.team(1, "pro", 7)
	ch := r.channel(t, 1, account.ChannelWebhook, "https://live.example/1", "0123456789abcdef")
	r.d.o.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
	})}
	r.d.HandleIncident(context.Background(), ev)

	far = newHeld()
	far.holding(func(string, string) bool { return true })

	again := NewDispatcher(r.repo, r.cipher, r.mail, r.d.o)
	again.o.HTTP = &http.Client{Transport: far}
	again.o.Now = func() time.Time { return t0.Add(20 * time.Minute) }
	again.started = t0.Add(5 * time.Minute)
	id := r.repo.lastOf(ch).id

	wg.Go(func() {
		if _, err := again.Retry(context.Background(), 1, id); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(100 * time.Millisecond)
	wg.Go(func() {
		if err := again.Resume(context.Background(), incidentOf); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(100 * time.Millisecond)
	close(far.release)
	wg.Wait()

	if n := len(far.heard()); n != 1 {
		t.Errorf("sent again beside the minute's job: %d messages", n)
	}
}

// stoppingMail is a mail service during whose first send the job is canceled.
type stoppingMail struct {
	*fakeMailer
	stop context.CancelFunc
}

func (m stoppingMail) Send(ctx context.Context, msg account.Message) error {
	m.stop()

	if err := ctx.Err(); err != nil {
		return err
	}

	return m.fakeMailer.Send(ctx, msg)
}

// A process told to stop finishes the daily email it is sending and starts no
// other; the rest keep their alerts for the next.
func TestAStopFinishesTheDigestInFlight(t *testing.T) {
	r := newRig(t)

	for i := range 3 {
		r.team(uint64(i+1), "free", 7)
		r.channel(t, uint64(i+1), account.ChannelEmail, "f"+strconv.Itoa(i)+"@example.com", "")
	}

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))

	if r.mail.count() != 0 {
		t.Fatalf("free teams were mailed at once: %s", r.subjects())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r.d.mail = stoppingMail{r.mail, cancel}

	if n, err := r.d.SendDigests(ctx); n != 1 || err != nil || r.mail.count() != 1 {
		t.Fatalf("sent %d, %d arrived, %v", n, r.mail.count(), err)
	}

	r.d.mail = r.mail

	if n, err := r.d.SendDigests(context.Background()); n != 2 || err != nil {
		t.Errorf("the next run sent %d, %v", n, err)
	}
}

// I166: an alert or a place that is paused while news is still to be claimed
// for it gets nothing.
func TestI166APauseHoldsBackALateClaim(t *testing.T) {
	r, resume := stalledRig(t, false)

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))

	for team := range uint64(10) {
		var err error
		if team%2 == 0 {
			err = r.repo.PauseAlertRules(context.Background(), team+1, ruleIDs(r, team+1), true, -1)
		} else {
			err = r.repo.PauseAlertChannel(context.Background(), team+1, channelID(r, team+1), true)
		}

		if err != nil {
			t.Fatal(err)
		}
	}

	resume()
	settled(t, r.d)

	if last, twice := lastOfEach(r); r.mail.count() != 10 || last["f0@example.com"] != "" || last["f1@example.com"] != "" || twice != 0 {
		t.Errorf("sent %d: %s", r.mail.count(), r.subjects())
	}
}

// I166: what a paused alert or place left unsent is not sent afterwards, by the
// minute's job or once it is started again.
func TestI166WhatAPauseHeldBackIsNotResumed(t *testing.T) {
	for name, pause := range map[string]func(*rig, bool) error{
		"alert": func(r *rig, on bool) error {
			return r.repo.PauseAlertRules(context.Background(), 1, ruleIDs(r, 1), on, -1)
		},
		"place": func(r *rig, on bool) error {
			return r.repo.PauseAlertChannel(context.Background(), 1, channelID(r, 1), on)
		},
	} {
		for _, again := range []bool{false, true} {
			r := oneAddress(t)

			var (
				clock = t0
				row   incident.Incident
			)

			gone := newRun(t, r, &clock, &row, 1<<30)
			gone.d.cutoff.Store(1)
			gone.read(-1, listed(status.Partial, ""))
			gone.read(0, listed(status.Partial, ""))

			next := newRun(t, r, &clock, &row, 1<<30)
			next.inc = gone.inc
			setClock(&clock, t0.Add(abandonedAfter+time.Minute))

			if err := pause(r, true); err != nil {
				t.Fatal(err)
			}

			if again {
				if err := pause(r, false); err != nil {
					t.Fatal(err)
				}
			}

			next.resume()

			if r.mail.count() != 0 {
				t.Errorf("%s, started again %v: sent %s", name, again, r.subjects())
			}
		}
	}
}

func ruleIDs(r *rig, team uint64) (ids []uint64) {
	r.repo.mu.Lock()
	defer r.repo.mu.Unlock()

	for _, x := range r.repo.rules {
		if x.TeamID == team {
			ids = append(ids, x.ID)
		}
	}

	return ids
}

func channelID(r *rig, team uint64) uint64 {
	r.repo.mu.Lock()
	defer r.repo.mu.Unlock()

	for _, c := range r.repo.channels {
		if c.TeamID == team {
			return c.ID
		}
	}

	return 0
}
