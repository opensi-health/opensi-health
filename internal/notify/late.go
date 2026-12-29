package notify

import (
	"context"
	"slices"
	"sync"
	"time"
)

// What the delivery log could not take in time is asked of it again, after
// lateFirst and then twice as long each time, up to lateMost times as long:
// 2, 4, 8, 16 and 32 seconds.
const (
	lateFirst = 2 * time.Second
	lateMost  = 16
)

// aboutIncident names what one channel is told about one incident.
type aboutIncident struct{ channel, incident uint64 }

// unclaimed remembers, for each channel and incident, which news is still to
// be claimed for it.
type unclaimed struct {
	mu   sync.Mutex
	last uint64
	of   map[aboutIncident]uint64
}

// want notes that news of a line is still to be claimed, and names it.
func (u *unclaimed) want(line aboutIncident) uint64 {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.of == nil {
		u.of = map[aboutIncident]uint64{}
	}

	u.last++
	u.of[line] = u.last

	return u.last
}

// overtaken forgets what a line still wants: there is newer news for it.
func (u *unclaimed) overtaken(line aboutIncident) {
	u.mu.Lock()
	defer u.mu.Unlock()

	delete(u.of, line)
}

// any says whether news of a line is still to be claimed.
func (u *unclaimed) any(line aboutIncident) bool {
	u.mu.Lock()
	defer u.mu.Unlock()

	return u.of[line] != 0
}

// wanted says whether what was named is still the line's latest news, and
// done, when it is, forgets it.
func (u *unclaimed) wanted(line aboutIncident, name uint64, done bool) bool {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.of[line] != name {
		return false
	}

	if done {
		delete(u.of, line)
	}

	return true
}

// claimLate claims what the delivery log did not take, and sends it, on a
// goroutine of its own. A channel that newer news of the incident has been
// claimed for, or is to be, is left to that. A process told to stop asks once
// more and leaves the rest.
func (d *Dispatcher) claimLate(ctx context.Context, missed []job, subjectID uint64, event string) {
	names := map[uint64]uint64{}
	for _, j := range missed {
		names[j.channel.ID] = d.unclaimed.want(aboutIncident{j.channel.ID, subjectID})
	}

	ctx = context.WithoutCancel(ctx)
	d.busy.Add(1)

	go func() {
		defer d.busy.Add(-1)

		defer func() {
			for channel, name := range names {
				d.unclaimed.wanted(aboutIncident{channel, subjectID}, name, true)
			}
		}()

		for times, last := 1, false; times <= lateMost && len(missed) > 0 && !last; times *= 2 {
			last = d.pause(time.Duration(times) * d.lateFirst)

			// In line with the other calls about the service's incidents.
			turn := d.events.take(uint64(missed[0].service))
			turn.wait()

			missed = slices.DeleteFunc(missed, func(j job) bool {
				return !d.unclaimed.wanted(aboutIncident{j.channel.ID, subjectID}, names[j.channel.ID], false)
			})

			abreast(len(missed), func(i int) { d.claimNow(ctx, &missed[i], subjectID, event) })

			// What is claimed waits no more, before the next call has its turn.
			for _, j := range missed {
				if !j.missed {
					d.unclaimed.wanted(aboutIncident{j.channel.ID, subjectID}, names[j.channel.ID], true)
				}
			}

			d.sendAll(ctx, slices.Clone(missed), subjectID, turn)

			missed = slices.DeleteFunc(missed, func(j job) bool { return !j.missed })
		}

		if len(missed) > 0 {
			d.o.Logger.Errorf("notify: %d alerts about incident %d could not be claimed", len(missed), subjectID)
		}
	}()
}

// pause waits, and no longer once the process is told to stop, which it
// reports.
func (d *Dispatcher) pause(wait time.Duration) bool {
	for end := time.Now().Add(wait); time.Now().Before(end); {
		if d.cutoff.Load() != 0 {
			break
		}

		time.Sleep(min(wait, 50*time.Millisecond))
	}

	return d.cutoff.Load() != 0
}

// claimNow claims one job late.
func (d *Dispatcher) claimNow(ctx context.Context, j *job, subjectID uint64, event string) {
	claim := *j
	if guestSend(claim) {
		claim.msg = nil
	}

	j.id, j.missed = 0, false

	id, fresh, err := d.claimed(ctx, claim, subjectID, event, j.key)
	if err == nil && !fresh {
		id, fresh = d.claimAgain(ctx, claim, subjectID, event, j.key)
		j.resumed = fresh

		// An earlier try may have arrived without its answer.
		if !fresh {
			rctx, cancel := context.WithTimeout(ctx, callLimit)
			id, fresh, err = d.repo.RetakeDelivery(rctx, j.key, d.o.Now().Add(-time.Second), d.o.Now())

			cancel()

			j.resumed = fresh
		}
	}

	j.missed = err != nil

	if fresh {
		j.id = id
	}
}
