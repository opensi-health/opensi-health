package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/store"
)

// An alert about a team's own service that a channel did not get is raised
// again by the runner. Then a delivery that failed, or that a process left
// pending, is claimed again. A channel that got it is never sent it again, and
// one that cannot be reached is given up after a few tries.

const (
	// staleClaim is how long a delivery stays pending before it is taken to
	// be abandoned.
	staleClaim = time.Minute
	// The second try comes when the runner asks; before each later one the
	// pause doubles, from firstPause to mostPause.
	firstPause = 2 * time.Minute
	mostPause  = time.Hour
	mostTries  = 8
)

// errUntold says that a channel did not get an alert, and another try may.
var errUntold = errors.New("notify: a channel did not get the alert yet")

// fate is what became of an alert on one channel.
type fate uint8

const (
	ours fate = iota // claimed: this call sends it
	had              // the channel has it, or keeps it for the daily email
	owed             // not yet, and worth another try
	lost             // it failed, and is not tried again
)

func serviceKey(channelID uint64, a myservices.Alert, event string) string {
	return DedupeKey(0, channelID, a.ServiceID, event, fmt.Sprint(a.Since.UTC().UnixMilli()))
}

// claimOwn claims the delivery of an alert about a team's own service. The
// fate is ours when this call is to send it. An error says that the delivery
// log could not be asked.
func (d *Dispatcher) claimOwn(ctx context.Context, j job, subjectID uint64, event, key string) (uint64, fate, error) {
	id, fresh, err := d.claimed(ctx, j, subjectID, event, key)

	switch {
	case err != nil:
		return 0, owed, err
	case fresh:
		return id, ours, nil
	}

	now := d.o.Now()
	if f, wait := d.tries.waits(key, now); wait {
		return 0, f, nil
	}

	id, taken, err := d.repo.ReclaimDelivery(ctx, key, now.Add(-staleClaim), now)

	status := ""
	if err == nil && !taken {
		status, err = d.repo.DeliveryStatus(ctx, key)
	}

	switch {
	case err != nil:
		d.o.Logger.Errorf("notify: claiming delivery again: %v", err)

		return 0, owed, err
	case taken:
		return id, ours, nil
	case status == store.DeliveryPending:
		return 0, owed, nil // somebody is sending it, or ended while doing so
	}

	return 0, had, nil
}

// ended records how a claimed delivery ended, and says what that leaves to do.
func (d *Dispatcher) ended(rec context.Context, j job, id uint64, event, key string, sendErr error) fate {
	recorded := d.finish(rec, j, id, event, sendErr)

	switch {
	case sendErr == nil:
		// Unrecorded, the row looks abandoned: this process knows better.
		if recorded != nil {
			d.tries.settle(key, had, d.o.Now())
		} else {
			d.arrived(rec, id, key)
		}

		return had
	case !later(sendErr):
		d.tries.settle(key, lost, d.o.Now())

		return lost
	}

	return d.tries.failed(key, d.o.Now())
}

// arrived forgets what was kept of a delivery for another try. A process that
// has since restarted may have kept it, so it is asked for every time.
func (d *Dispatcher) arrived(rec context.Context, id uint64, key string) {
	d.tries.drop(key)

	if err := d.repo.DropMessage(rec, id); err != nil {
		d.o.Logger.Errorf("notify: forgetting the text of delivery %d: %v", id, err)
	}
}

// later reports whether a failed send is worth another try at another time:
// the receiver surely does not have the message, and may take it then.
func later(err error) bool {
	var (
		m mailError
		d doubtful
	)

	switch {
	case errors.As(err, &d):
		return false
	case errors.As(err, &m):
		return m.later
	}

	return notTaken(err)
}

// unanswered reports whether a failed send may have reached its receiver: the
// request got no answer.
func unanswered(err error) bool {
	var m mailError
	if errors.As(err, &m) {
		return m.unanswered
	}

	return !notTaken(err) && retryable(err)
}

// doubtful is a failure after a try that got no answer: whatever the last one
// says, the message may be there.
type doubtful struct{ error }

func (d doubtful) Unwrap() error { return d.error }

// attemptOwn is attempt for an alert about a team's own service.
func (d *Dispatcher) attemptOwn(ctx context.Context, c store.AlertChannel, msg Message) error {
	doubt := false

	err := d.twice(ctx, func() error {
		err := d.send(ctx, c, msg)
		doubt = doubt || err != nil && unanswered(err)

		return err
	})
	if err != nil && doubt {
		return doubtful{err}
	}

	return err
}

// mailError is a send the mail service did not take, in the words the
// delivery log keeps.
// conflict: it has another email under that key.
type mailError struct{ later, unanswered, conflict bool }

func (mailError) Error() string { return "our mail service did not take the message" }

// newMailError reads the mail service's own error. An answer other than "too
// many" or "our fault" refuses the message for good, and a request that got no
// answer may have been taken.
func newMailError(err error) mailError {
	var (
		refused *account.Refused
		network net.Error
	)

	switch {
	case errors.As(err, &refused):
		return mailError{later: refused.Status == 429 || refused.Status >= 500, conflict: refused.Status == 409}
	case unsent(err):
		return mailError{later: true}
	case errors.As(err, &network) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return mailError{unanswered: true}
	}

	return mailError{later: true}
}

// tries is what this process knows of deliveries that did not go, by their
// dedupe key. A restart starts it over.
type tries struct {
	mu     sync.Mutex
	by     map[string]try
	pruned time.Time
}

type try struct {
	n        int
	next, at time.Time
	done     fate // had or lost: it is not sent again
}

// waits reports whether a delivery is not to be claimed now, and what it is
// then.
func (t *tries) waits(key string, now time.Time) (fate, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch x := t.by[key]; {
	case x.done != ours:
		return x.done, true
	case now.Before(x.next):
		return owed, true
	}

	return ours, false
}

// failed counts one more try that did not go.
func (t *tries) failed(key string, now time.Time) fate {
	t.mu.Lock()
	defer t.mu.Unlock()

	x := t.by[key]
	x.n++

	if x.n >= mostTries {
		x.done = lost
	} else if x.n > 1 {
		x.next = now.Add(min(firstPause<<(x.n-2), mostPause))
	}

	t.put(key, x, now)

	if x.done == lost {
		return lost
	}

	return owed
}

// settle has a delivery not sent again.
func (t *tries) settle(key string, f fate, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.put(key, try{done: f}, now)
}

// hold has a delivery wait while a person sends it again.
func (t *tries) hold(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()

	x := t.by[key]
	if until := now.Add(firstPause); until.After(x.next) {
		x.next = until
	}

	t.put(key, x, now)
}

// gaveUp reports whether a delivery failed for good.
func (t *tries) gaveUp(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.by[key].done == lost
}

// drop forgets a delivery that went.
func (t *tries) drop(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	delete(t.by, key)
}

// put stores one, and once an hour drops those no alert is raised for any
// more.
func (t *tries) put(key string, x try, now time.Time) {
	if t.by == nil {
		t.by = map[string]try{}
	}

	if now.Sub(t.pruned) >= time.Hour {
		t.pruned = now

		for k, old := range t.by {
			if now.Sub(old.at) > 2*endStale {
				delete(t.by, k)
			}
		}
	}

	x.at = now
	t.by[key] = x
}
