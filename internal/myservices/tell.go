package myservices

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// When a big host fails, a team can have twenty services that fail with it.
// The first few alerts go out as they come; the ones after them wait a moment
// and go out as one.
//
// Until an alert has gone, the service's row says that it has not: a stop or
// a crash in between sends it late, or in the worst case twice, where the
// record of deliveries stops the second. It never swallows it.
const (
	// aloneFirst is how many alerts a team gets on their own within
	// aloneWithin.
	aloneFirst  = 3
	aloneWithin = 5 * time.Minute
	// togetherAfter is how long the first of the others waits for more.
	togetherAfter = 2 * time.Minute

	// sendersAtOnce is how many teams are told at the same time, and
	// sendPatience how long telling one may take. One that takes longer than
	// sendSlow, because its receiver does not answer, makes room for others,
	// up to tellersAtOnce.
	sendersAtOnce = 32
	tellersAtOnce = 256
	sendSlow      = 15 * time.Second
	sendPatience  = 5 * time.Minute
	// lastWords is how long a stop waits for the alerts on their way.
	lastWords = 15 * time.Second
	// EndsWait is how long an end that was taken is stored as owed where
	// nothing says that it has gone (EndTold): as long as it may be tried.
	EndsWait = 24 * time.Hour
	// staleAfter is when an alert that cannot be sent is given up.
	staleAfter = 24 * time.Hour
)

// Untold is the error of Options.Alert when only some of the alerts were not
// taken: those come again, and the others do not.
type Untold struct {
	Alerts []Alert
	Err    error
}

func (u *Untold) Error() string { return u.Err.Error() }

// Unwrap returns the cause.
func (u *Untold) Unwrap() error { return u.Err }

// telling is what one team was told lately and is still to be told.
type telling struct {
	sent []time.Time
	held []Alert
	from time.Time // when the first of held came
	// again are the alerts that were not taken. They wait apart, so that they
	// delay nothing that is new, since failed.
	again  []Alert
	failed time.Time
	out    [][]Alert // on their way, in order
	busy   bool      // somebody is sending them
}

// pass sends alerts, or holds them for the team's next message.
func (r *Runner) pass(ctx context.Context, alerts []Alert) {
	if len(alerts) == 0 {
		return
	}

	now := r.o.Now()

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, a := range alerts {
		t := r.told[a.TeamID]
		if t == nil {
			t = &telling{}
			r.told[a.TeamID] = t
		}

		t.forget(now)

		if len(t.held) == 0 && len(t.sent) < aloneFirst {
			t.sent = append(t.sent, now)
			t.out = append(t.out, []Alert{a})
			r.dispatch(ctx, a.TeamID, t)

			continue
		}

		t.hold(now, a)
	}
}

func (t *telling) hold(now time.Time, a ...Alert) {
	if len(t.held) == 0 {
		t.from = now
	}

	t.held = append(t.held, a...)
}

func (t *telling) forget(now time.Time) {
	for len(t.sent) > 0 && now.Sub(t.sent[0]) >= aloneWithin {
		t.sent = t.sent[1:]
	}
}

// tell sends what has been held long enough, and with all, everything.
func (r *Runner) tell(ctx context.Context, all bool) {
	now := r.o.Now()

	r.mu.Lock()
	defer r.mu.Unlock()

	for team, t := range r.told {
		if t.forget(now); len(t.held) > 0 && (all || now.Sub(t.from) >= togetherAfter) {
			t.out = append(t.out, t.held)
			t.held, t.sent = nil, append(t.sent, now)
			r.dispatch(ctx, team, t)
		}

		if len(t.again) > 0 && (all || now.Sub(t.failed) >= togetherAfter) {
			t.out = append(t.out, t.again)
			t.again = nil
			r.dispatch(ctx, team, t)
		}

		if len(t.held) == 0 && len(t.again) == 0 && len(t.sent) == 0 && !t.busy {
			delete(r.told, team)
		}
	}
}

// dispatch has a team's messages sent, one after the other, by somebody who
// holds up no check.
func (r *Runner) dispatch(ctx context.Context, team uint64, t *telling) {
	if t.busy {
		return
	}

	t.busy = true

	r.sending.Add(1)

	go func() {
		defer r.sending.Done()

		r.tellers <- struct{}{}
		defer func() { <-r.tellers }()

		for {
			r.mu.Lock()

			if len(t.out) == 0 {
				t.busy = false
				r.mu.Unlock()

				return
			}

			a := slices.DeleteFunc(t.out[0], func(a Alert) bool { return !r.pending(a) })
			t.out = t.out[1:]
			r.mu.Unlock()

			if len(a) > 0 {
				r.senders <- struct{}{}
				free := sync.OnceFunc(func() { <-r.senders })
				slow := time.AfterFunc(sendSlow, free)

				r.send(context.WithoutCancel(ctx), team, t, a)
				slow.Stop()
				free()
			}
		}
	}()
}

func (r *Runner) send(ctx context.Context, team uint64, t *telling, alerts []Alert) {
	var err error

	if r.o.Alert != nil {
		ctx, cancel := context.WithTimeout(ctx, sendPatience)
		defer cancel()

		if err = r.o.Alert(ctx, alerts); err != nil {
			r.o.Log.Errorf("my services: telling team %d of %d changes: %v", team, len(alerts), err)
		}
	}

	now := r.o.Now()

	r.mu.Lock()

	var again, taken []Alert

	var some *Untold

	switch {
	case errors.As(err, &some):
		for _, a := range alerts {
			if slices.Contains(some.Alerts, a) {
				again = append(again, a)
			} else {
				taken = append(taken, a)
			}
		}
	case err != nil:
		again = alerts
	default:
		taken = alerts
	}

	urgent := false
	for _, a := range taken {
		urgent = r.gone(a, now) || urgent
	}

	// Asked again in a while. One that has been overtaken by then is dropped
	// as it leaves (pending).
	if again = slices.DeleteFunc(again, func(a Alert) bool { return now.Sub(a.At) >= staleAfter }); len(again) > 0 {
		if len(t.again) == 0 {
			t.failed = now
		}

		t.again = append(t.again, again...)
	}

	r.mu.Unlock()

	if urgent {
		r.write(ctx)
	}
}

// EndTold takes note that the end of the failure of a service that began at
// since has been told by email, and stores it at once, so that no later start
// tells it again. An end that is still on its way to another channel stays
// owed until that has gone too.
func (r *Runner) EndTold(ctx context.Context, id uint64, since time.Time) {
	now := r.o.Now()

	r.mu.Lock()

	e := r.entries[id]
	if e == nil || !e.owed.Equal(since) {
		r.mu.Unlock()

		return
	}

	e.mailed = since
	if e.owedTo.IsZero() {
		r.mu.Unlock()

		return
	}

	e.owed, e.owedTo, e.dirty = time.Time{}, time.Time{}, true
	r.enqueue(e, now)
	r.mu.Unlock()

	r.write(ctx)
}

// pending says whether an alert is still to be sent: not when the service was
// removed, paused or edited since, and only the newest about a service. So a
// failure is never told after its end, nor an end after the next failure.
func (r *Runner) pending(a Alert) bool {
	e := r.entries[a.ServiceID]

	switch {
	case e == nil || e.raised != (raised{a.Event, a.Since}):
		return false
	case a.Event == Failing:
		return e.untold.Equal(a.Since)
	case a.Event == Recovered:
		return e.owed.Equal(a.Since)
	}

	return e.giving
}

// gone notes that an alert was sent, and says whether that is to be stored at
// once.
func (r *Runner) gone(a Alert, now time.Time) (urgent bool) {
	if !r.pending(a) {
		return false
	}

	e := r.entries[a.ServiceID]

	switch a.Event {
	case Failing:
		e.untold = time.Time{}
	case Recovered:
		// Taken, but its email waits for the service to fail again, in memory
		// alone. The row says that it is owed until that has gone (EndTold),
		// or surely has; who heard it is not told twice.
		if !e.mailed.Equal(a.Since) {
			e.owedTo = now.Add(EndsWait)

			return false
		}

		e.owed, e.owedTo, urgent = time.Time{}, time.Time{}, true
	default:
		// Only now is it stored as paused. Before, a stop would have left a
		// service that nobody checks, and a team that does not know.
		id, team, at := e.s.ID, e.s.TeamID, e.s.PausedAt
		e.giving = false

		r.outbox = append(r.outbox, func(ctx context.Context) error {
			return r.o.Repo.PauseServices(ctx, team, []uint64{id}, PausedFailing, at)
		})
	}

	e.dirty = true
	r.enqueue(e, now)

	return urgent
}
