package web

import (
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/sched"
)

const (
	// ingestSkew is how far ahead of our clock a result may be stamped: the
	// same allowance a request's own timestamp gets.
	ingestSkew = sched.SignatureWindow
	// ingestMaxAge is how old a result may be. A probe instance that could not
	// reach us sends what it buffered once it can; nothing the engine keeps is
	// older than this.
	ingestMaxAge = engine.FailureSpan
	// ingestSeenMax caps the signatures remembered. A probe instance sends one
	// request every ten seconds, so this is far more than any real fleet
	// produces inside one signature window.
	ingestSeenMax = 4096
)

// replayGuard remembers the signatures of the ingest requests already taken,
// for as long as each would still verify. A signed request is otherwise good
// for the whole signature window, to anyone who saw it.
type replayGuard struct {
	mu   sync.Mutex
	seen map[string]time.Time // signature -> when it stops verifying
}

// take records a signature that verifies until the given time. It reports
// false for one that was already taken, and full when there is no room to
// remember another.
func (g *replayGuard) take(sig string, until, now time.Time) (ok, full bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.seen == nil {
		g.seen = map[string]time.Time{}
	}

	for k, t := range g.seen {
		if now.After(t) {
			delete(g.seen, k)
		}
	}

	if _, dup := g.seen[sig]; dup {
		return false, false
	}

	if len(g.seen) >= ingestSeenMax {
		return false, true
	}

	g.seen[sig] = until

	return true, false
}

func (g *replayGuard) len() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	return len(g.seen)
}
