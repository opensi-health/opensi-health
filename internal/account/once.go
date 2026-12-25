package account

import (
	"sync"
	"time"
)

// onceFor is how long a form that was carried out is remembered, and onceMost
// bounds how many are.
const (
	onceFor  = 24 * time.Hour
	onceMost = 10_000
)

type onceKey struct {
	user  uint64
	token string
}

// onceForms remembers, in this process, the one-time tokens of the forms that
// were carried out, so that the same form sent again does nothing.
type onceForms struct {
	mu   sync.Mutex
	done map[onceKey]time.Time
}

// take claims a form's token and reports whether it was still free. A form
// with no token is always carried out.
func (o *onceForms) take(user uint64, token string, now time.Time) bool {
	if token == "" {
		return true
	}

	// Only what the page wrote is kept, never a long string a client made up.
	token = cut(token, 64)

	o.mu.Lock()
	defer o.mu.Unlock()

	if at, ok := o.done[onceKey{user, token}]; ok && now.Sub(at) < onceFor {
		return false
	}

	if o.done == nil || len(o.done) >= onceMost {
		o.done = map[onceKey]time.Time{}
	}

	o.done[onceKey{user, token}] = now

	return true
}

// give frees a token whose form did nothing.
func (o *onceForms) give(user uint64, token string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	delete(o.done, onceKey{user, cut(token, 64)})
}
