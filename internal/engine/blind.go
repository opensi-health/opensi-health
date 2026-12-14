package engine

import (
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// When our own connection drops, every monitor times out at once and it
// looks as if every provider failed together. Unrelated providers do not
// fail in the same half minute; our uplink does. So a timeout or connection
// error is forgiven when, while that call was in flight, calls to at least
// BlindServices different services failed the same way and almost nothing
// got through. A forgiven result is left out of statuses and success rates,
// like a 401: it says something about us, not about the provider.
//
// Each region has an uplink of its own, so a call is judged against the calls
// made from the same region: a worker elsewhere that is cut off is not
// excused, or accused, by what got through from here.
const (
	// BlindServices is how many different services must be unreachable at
	// the same time. One gateway carrying twenty models is one service, so a
	// gateway outage never counts as ours.
	BlindServices = 4
	// BlindShare is the least share of calls that must have failed.
	BlindShare = 0.8

	blindKeep = 15 * time.Minute
)

// connEvent is one call that says something about reachability: it got an
// answer, or it could not connect or timed out.
type connEvent struct {
	start, done time.Time
	service     uint32
	region      string
	fail        bool
}

func unreachable(c probe.ErrClass) bool { return c == probe.Timeout || c == probe.Network }

// note records a result for the reachability picture. e.mu held.
func (e *Engine) note(service uint32, r probe.Result) {
	fail := unreachable(r.Class)
	if !fail && r.HTTP == 0 {
		return // a result with no reply and no connection failure says nothing
	}

	e.conn = append(e.conn, connEvent{start: r.At, done: r.At.Add(r.Total), service: service, region: r.Region, fail: fail})

	cut := r.At.Add(-blindKeep)
	i := 0

	for i < len(e.conn) && e.conn[i].done.Before(cut) {
		i++
	}

	e.conn = e.conn[i:]
}

// blind reports whether region was cut off while a call from it was in
// flight between start and done. e.mu held.
func (e *Engine) blind(start, done time.Time, region string) bool {
	failing := map[uint32]bool{}

	var fails, answers int

	for _, ev := range e.conn {
		switch {
		case ev.region != region:
		case ev.fail && ev.start.Before(done) && ev.done.After(start):
			fails++
			failing[ev.service] = true
		case !ev.fail && !ev.done.Before(start) && !ev.done.After(done):
			answers++
		}
	}

	return len(failing) >= BlindServices && float64(fails) >= BlindShare*float64(fails+answers)
}

// Blind reports whether a result is a connection failure from a moment when
// we could not reach most of what we tried. The batch writer asks, so that
// stored success rates leave out what the live status leaves out.
func (e *Engine) Blind(r probe.Result) bool {
	if !unreachable(r.Class) {
		return false
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	return e.blind(r.At, r.At.Add(r.Total), r.Region)
}

// forgive marks the connection failures in the ring buffers that happened
// while we were cut off, or on a monitor whose key is being refused. It runs before every evaluation, so a failure is
// taken back as soon as its neighbours show what it was. e.mu held.
func (e *Engine) forgive() {
	for id, ring := range e.rings {
		for i := range ring {
			if unreachable(ring[i].Class) && (e.refusedAt(id, ring[i].At) || e.blind(ring[i].At, ring[i].At.Add(ring[i].Total), ring[i].Region)) {
				e.rings[id][i].Class = probe.Inconclusive
			}
		}
	}

	e.forgiveFailures()
}

// Seen lists the monitors that have a recent result. After a restart the
// scheduler is told, so that it does not treat every monitor as new and
// probe them all in the first minute.
func (e *Engine) Seen() []uint32 {
	e.mu.Lock()
	defer e.mu.Unlock()

	out := make([]uint32, 0, len(e.rings))

	for id, ring := range e.rings {
		if len(ring) > 0 {
			out = append(out, id)
		}
	}

	return out
}
