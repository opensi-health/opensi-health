package myservices

import "time"

// Wait returns when no check is running and no alert is on its way.
func (r *Runner) Wait() {
	r.running.Wait()
	r.sending.Wait()
}

// Slot is the place of an address in the interval.
var Slot = slot

// Stall is what a round that comes late does.
func (r *Runner) Stall(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.stalled = now
}

// Hours packs and unpacks a day's hours, given as {hour, checks, answered,
// noReading}.
func Hours(list [][4]int, now time.Time) (packed string, back [][4]int) {
	var h hourly
	for _, x := range list {
		h = append(h, hour{int32(x[0]), uint16(x[1]), uint16(x[2]), uint16(x[3])})
	}

	packed = h.encode(now)

	for _, x := range parseHours(packed) {
		back = append(back, [4]int{int(x.n), int(x.checks), int(x.answered), int(x.noReading)})
	}

	return packed, back
}

// Patience sets how long a round waits for the database, until the function
// it returns is called.
func Patience(d time.Duration) func() {
	was := dbPatience
	dbPatience = d

	return func() { dbPatience = was }
}
