package notify

import (
	"context"
	"slices"
	"sync"
	"time"
)

// guestSend is a claimed delivery to a guest.
type guestSend struct {
	job job
	id  uint64
}

// runGuests sends to guests: one try each, then, once everybody has had
// theirs, one more for those whose failure a second try can fix. A channel
// that failed lately goes after the others.
func (d *Dispatcher) runGuests(ctx context.Context, jobs []job, msg Message, subjectID uint64, event string, key func(job) string) {
	now := d.o.Now()
	late := map[uint64]int{}

	for _, j := range jobs {
		if d.failing.recent(j.channel.ID, now) {
			late[j.channel.ID] = 1
		}
	}

	slices.SortStableFunc(jobs, func(a, b job) int { return late[a.channel.ID] - late[b.channel.ID] })

	var (
		mu    sync.Mutex
		again []guestSend
	)

	inTurn(jobs, func(j job) {
		id, fresh := d.claim(ctx, j, subjectID, event, key(j))
		if !fresh {
			return
		}

		s := guestSend{j, id}

		err := d.sendGuest(ctx, s, msg)
		if err != nil && retryable(err) {
			mu.Lock()
			again = append(again, s)
			mu.Unlock()

			return
		}

		d.settle(ctx, s, event, err)
	})

	if len(again) == 0 {
		return
	}

	select {
	case <-ctx.Done():
	case <-time.After(d.o.Backoff):
	}

	inTurn(again, func(s guestSend) { d.settle(ctx, s, event, d.sendGuest(ctx, s, msg)) })
}

// inTurn runs do for every item, a few at a time, started in their order.
func inTurn[T any](items []T, do func(T)) {
	var wg sync.WaitGroup

	free := make(chan struct{}, workers)

	for _, item := range items {
		free <- struct{}{}

		wg.Go(func() {
			defer func() { <-free }()

			do(item)
		})
	}

	wg.Wait()
}

func (d *Dispatcher) sendGuest(ctx context.Context, s guestSend, msg Message) error {
	ctx, cancel := context.WithTimeout(ctx, d.guestTimeout)
	defer cancel()

	return d.send(ctx, s.job.channel, msg)
}

func (d *Dispatcher) settle(ctx context.Context, s guestSend, event string, err error) {
	rec, cancel := recording(ctx)
	defer cancel()

	d.failing.note(s.job.channel.ID, err != nil, d.o.Now())
	d.finish(rec, s.job, s.id, event, err)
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

// turns puts the calls about one incident in the order they took their turn.
// An incident with no call under way takes no memory.
type turns struct {
	mu   sync.Mutex
	last map[uint64]chan struct{}
}

type turn struct {
	all           *turns
	incident      uint64
	before, after chan struct{}
}

func (t *turns) take(incident uint64) *turn {
	t.mu.Lock()
	defer t.mu.Unlock()

	mine := &turn{all: t, incident: incident, before: t.last[incident], after: make(chan struct{})}

	if t.last == nil {
		t.last = map[uint64]chan struct{}{}
	}

	t.last[incident] = mine.after

	return mine
}

// wait returns when every turn taken before this one is done.
func (t *turn) wait() {
	if t != nil && t.before != nil {
		<-t.before
	}
}

// done passes the turn on, once those before it are done. It does not wait
// for them.
func (t *turn) done() {
	pass := func() {
		t.all.mu.Lock()
		defer t.all.mu.Unlock()

		close(t.after)

		if t.all.last[t.incident] == t.after {
			delete(t.all.last, t.incident)
		}
	}

	if t.before == nil {
		pass()

		return
	}

	select {
	case <-t.before:
		pass()
	default:
		go func() {
			<-t.before
			pass()
		}()
	}
}
