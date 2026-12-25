package netguard

import (
	"sync"
	"time"
)

// Uplink judges our own connection from the reads of the catalog's official
// status pages. While many of those fail at once the trouble is ours, so no
// checked website changes state and no alert goes. Only the catalog's own
// reads are counted: nothing a visitor adds can trigger it.
type Uplink struct {
	mu    sync.Mutex
	reads []uplinkRead
	seen  int
}

type uplinkRead struct {
	at time.Time
	ok bool
}

const (
	uplinkWindow = 3 * time.Minute
	// uplinkLately is the end of the window that is judged by itself too: when
	// our connection has just gone, the reads from before it did must not
	// speak for it.
	uplinkLately = time.Minute
	// uplinkFirst is how many reads must have run since the start before our
	// connection is trusted.
	uplinkFirst = 20
	// uplinkBad is the share of failed reads, in percent, that means us.
	uplinkBad = 30
	// uplinkMax bounds the memory, whatever the catalog's size.
	uplinkMax = 4096
)

// Observe records one read of a catalog page.
func (u *Uplink) Observe(at time.Time, ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.seen < uplinkFirst {
		u.seen++
	}

	u.trim(at)

	if len(u.reads) >= uplinkMax {
		u.reads = u.reads[1:]
	}

	u.reads = append(u.reads, uplinkRead{at: at, ok: ok})
}

func (u *Uplink) trim(now time.Time) {
	n := 0
	for n < len(u.reads) && now.Sub(u.reads[n].at) > uplinkWindow {
		n++
	}

	u.reads = append(u.reads[:0], u.reads[n:]...)
}

// Trusted reports whether a failed check can be the website's. With no read
// in the window there is nothing to go on, so it is not.
func (u *Uplink) Trusted(now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.trim(now)

	if u.seen < uplinkFirst || len(u.reads) == 0 {
		return false
	}

	bad, late, lateBad := 0, 0, 0

	for _, r := range u.reads {
		lately := now.Sub(r.at) <= uplinkLately
		if lately {
			late++
		}

		if !r.ok {
			bad++

			if lately {
				lateBad++
			}
		}
	}

	return bad*100 < uplinkBad*len(u.reads) && (late == 0 || lateBad*100 < uplinkBad*late)
}
