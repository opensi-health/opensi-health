package notify

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// runGuests sends to guests. Each channel is sent one thing at a time, in the
// order the calls came, so a slow one holds up only itself. A channel that
// failed lately is started after the others. A send that surely was not taken
// is tried once more, after every channel that was free has had its first try.
func (d *Dispatcher) runGuests(ctx context.Context, jobs []job, placed func()) {
	now := d.o.Now()
	late := map[uint64]int{}

	for _, j := range jobs {
		if d.failing.recent(j.channel.ID, now) {
			late[j.channel.ID] = 1
		}
	}

	slices.SortStableFunc(jobs, func(a, b job) int { return late[a.channel.ID] - late[b.channel.ID] })

	places := make([]*turn, len(jobs))
	for i, j := range jobs {
		places[i] = d.channels.take(j.channel.ID)
	}

	// The next call about this incident can take its places now.
	placed()

	// Accounts that agents opened wait for places of their own, and nobody
	// else waits for them.
	var wg sync.WaitGroup

	for _, pool := range []struct {
		agent bool
		slots chan struct{}
	}{{false, d.guestSlots}, {true, d.agentSlots}} {
		var (
			theirs []job
			theirP []*turn
		)

		for i, j := range jobs {
			if j.match.Agent == pool.agent {
				theirs, theirP = append(theirs, j), append(theirP, places[i])
			}
		}

		wg.Go(func() { d.sendApart(ctx, theirs, theirP, pool.slots) })
	}

	wg.Wait()
}

// sendApart is runGuests for the jobs that share slots.
func (d *Dispatcher) sendApart(ctx context.Context, jobs []job, places []*turn, slots chan struct{}) {
	var (
		free      = make([]bool, len(jobs))
		first, wg sync.WaitGroup
	)

	for i := range jobs {
		if free[i] = places[i].ready(); free[i] {
			first.Add(1)
		}
	}

	queued := time.Now()

	for i, j := range jobs {
		place, atOnce := places[i], free[i]
		if atOnce {
			slots <- struct{}{}
		}

		wg.Go(func() {
			defer place.done()

			if !atOnce {
				place.wait()
				slots <- struct{}{}
			}

			// One held back by Stop stays claimed, for Resume.
			// So does one that was paused while it waited.
			if d.stopped() || d.pausedMeanwhile(ctx, j.id, queued) {
				<-slots

				if atOnce {
					first.Done()
				}

				return
			}

			msg := *j.msg
			err := d.sendGuest(ctx, j.channel, msg)

			<-slots

			if atOnce {
				first.Done()
			}

			if err != nil && notTaken(err) {
				first.Wait()

				select {
				case <-ctx.Done():
				case <-time.After(d.o.Backoff):
				}

				slots <- struct{}{}
				err = d.sendGuest(ctx, j.channel, msg)
				<-slots
			}

			j.msg = nil // a guest's text is not kept
			d.settle(ctx, j, j.id, j.event, err)
		})
	}

	wg.Wait()
}

// sendGuest is one send to a guest's channel.
func (d *Dispatcher) sendGuest(ctx context.Context, c store.AlertChannel, msg Message) error {
	ctx, cancel := context.WithTimeout(ctx, d.guestTimeout)
	defer cancel()

	return d.send(ctx, c, msg)
}

// attemptGuest is attempt for a guest's channel.
func (d *Dispatcher) attemptGuest(ctx context.Context, c store.AlertChannel, msg Message) error {
	return d.retry(ctx, notTaken, func() error { return d.sendGuest(ctx, c, msg) })
}

func (d *Dispatcher) settle(ctx context.Context, j job, id uint64, event string, err error) {
	rec, cancel := recording(ctx)
	defer cancel()

	d.failing.note(j.channel.ID, err != nil, d.o.Now())
	d.finish(rec, j, id, event, err)
}

// failures are the guests' channels whose last send failed, and when. It is
// held in memory: it only orders the sends.
type failures struct {
	mu    sync.Mutex
	at    map[uint64]time.Time
	swept time.Time
}

func (f *failures) note(channel uint64, failed bool, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if now.Sub(f.swept) >= failingFor {
		for id, at := range f.at {
			if now.Sub(at) >= failingFor {
				delete(f.at, id)
			}
		}

		f.swept = now
	}

	if !failed {
		delete(f.at, channel)

		return
	}

	if f.at == nil {
		f.at = map[uint64]time.Time{}
	}

	f.at[channel] = now
}

func (f *failures) recent(channel uint64, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	at, ok := f.at[channel]

	return ok && now.Sub(at) < failingFor
}

// turns gives out places in line, one line for each key. A key with nobody
// in line takes no memory.
type turns struct {
	mu   sync.Mutex
	last map[uint64]chan struct{}
}

type turn struct {
	all           *turns
	key           uint64
	before, after chan struct{}
	over          bool
}

func (t *turns) take(key uint64) *turn {
	t.mu.Lock()
	defer t.mu.Unlock()

	mine := &turn{all: t, key: key, before: t.last[key], after: make(chan struct{})}

	if t.last == nil {
		t.last = map[uint64]chan struct{}{}
	}

	t.last[key] = mine.after

	return mine
}

// wait returns when every place taken before this one is done.
func (t *turn) wait() {
	if t != nil && t.before != nil {
		<-t.before
	}
}

// ready reports whether wait would return at once.
func (t *turn) ready() bool {
	if t.before == nil {
		return true
	}

	select {
	case <-t.before:
		return true
	default:
		return false
	}
}

// done passes the place on, once those before it are done. It does not wait
// for them, and a second call does nothing.
func (t *turn) done() {
	if t == nil || t.over {
		return
	}

	t.over = true

	pass := func() {
		t.all.mu.Lock()
		defer t.all.mu.Unlock()

		close(t.after)

		if t.all.last[t.key] == t.after {
			delete(t.all.last, t.key)
		}
	}

	if t.ready() {
		pass()

		return
	}

	go func() {
		<-t.before
		pass()
	}()
}
