package sites

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"net/netip"
	"sync"
	"time"
)

// What one visitor, and the whole site, may start.
const (
	VisitorDay   = 5  // sites a visitor starts in a day
	SignedInDay  = 10 // the same, signed in
	VisitorHour  = 20 // asks, new starts and reports in an hour
	VisitorQueue = 3  // submissions that wait or are looked at, at one time
	// NetworkShare is how many times these limits an IPv6 network of 48 bits
	// has for all its visitors together.
	NetworkShare = 3

	SiteDay      = 100 // sites started in a day
	SiteVisitors = 75  // of these, before the rest is kept for signed-in people
	// SiteOwners are the last places of the day, kept for owners who have shown
	// that a site is theirs. They have as many on top of SiteHour.
	SiteOwners = 10
	SiteHour   = 25

	// HeldDays is how long a held name waits for its owner, or for the filter.
	HeldDays = 7
	// UnsureDays is how long a website waits for a person to say whether it
	// fits.
	UnsureDays = 30
	// lapsedFor is how long whoever sent it can read that it lapsed.
	lapsedFor = 90 * 24 * time.Hour

	// MaxOpen is how many names may wait for a person or the filter. What
	// comes on top is not taken in.
	MaxOpen = 300
	// MaxUnsure is how many of them may be websites whose home page didn't
	// settle whether they fit.
	MaxUnsure = 100
	// maxProofs is how many owners' proofs are read at one time.
	maxProofs = 4

	// MaxSites is how many sites are kept, unless Options.Max says otherwise.
	MaxSites = 1000
	// MaxBusy is how many are checked every BusyEvery.
	MaxBusy = 200
	// MaxOfficial is how many are read from their own status page.
	MaxOfficial = 100

	// DomainHosts and SuffixHosts are the most sites of one registered domain
	// and under one shared ending, counting those people use.
	DomainHosts = 3
	SuffixHosts = 200
)

// Visitor is who submits. Addr is held only as a sum that cannot be turned
// back, for a day at most.
type Visitor struct {
	Addr     string
	SignedIn bool
}

type sum [sha256.Size]byte

// tally counts events per visitor in memory. The key is mixed with a random
// value that is replaced every day, so a count cannot be tied to an address
// afterwards, nor one day to the next.
type tally struct {
	mu     sync.Mutex
	salt   [32]byte
	day    string
	days   map[sum]int
	hour   string
	hourly map[sum]int
	said   map[sum]bool // what visitors reported today
}

// key is the sum of one text. The lock is held.
func (t *tally) key(text string, now time.Time) sum {
	now = now.UTC()

	if d := now.Format("2006-01-02"); d != t.day {
		_, _ = rand.Read(t.salt[:])
		t.day, t.days, t.hourly, t.said = d, map[sum]int{}, map[sum]int{}, map[sum]bool{}
	}

	if h := now.Format("2006-01-02 15"); h != t.hour {
		t.hour, t.hourly = h, map[sum]int{}
	}

	m := hmac.New(sha256.New, t.salt[:])
	_, _ = m.Write([]byte(text))

	var s sum

	copy(s[:], m.Sum(nil))

	return s
}

// VisitorAddr is an address as one visitor: an IPv6 network of 64 bits is one
// household or one server.
func VisitorAddr(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}

	if ip = ip.Unmap(); ip.Is4() {
		return ip.String()
	}

	p, err := ip.WithZone("").Prefix(64)
	if err != nil {
		return addr
	}

	return p.String()
}

// networkAddr is the IPv6 network of 48 bits a visitor is in, or "" for IPv4.
func networkAddr(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil || ip.Unmap().Is4() {
		return ""
	}

	p, err := ip.WithZone("").Prefix(48)
	if err != nil {
		return ""
	}

	return p.String()
}

// place is what a visitor is counted by, and how many times the limit of one
// visitor it has.
type place struct {
	sum   sum
	share int
}

// of are the places of a visitor: their own, then that of the network around
// them. The lock is held.
func (t *tally) of(addr string, now time.Time) []place {
	out := []place{{t.key(VisitorAddr(addr), now), 1}}

	if n := networkAddr(addr); n != "" {
		out = append(out, place{t.key(n, now), NetworkShare})
	}

	return out
}

// places are those a visitor is counted by.
func (t *tally) places(addr string, now time.Time) []place {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.of(addr, now)
}

// try counts one ask of this hour and reports whether it is within the limit.
// One past a visitor's own limit takes nothing from the network around them.
func (t *tally) try(addr string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	for _, p := range t.of(addr, now) {
		if t.hourly[p.sum]++; t.hourly[p.sum] > VisitorHour*p.share {
			return false
		}
	}

	return true
}

// first reports whether a visitor says something for the first time today.
func (t *tally) first(addr, what string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	k := t.key(VisitorAddr(addr)+"|"+what, now)
	if t.said[k] {
		return false
	}

	t.said[k] = true

	return true
}

// room reports whether a visitor may start one more site today.
func (t *tally) room(v Visitor, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.has(v, now)
}

// has is room. The lock is held.
func (t *tally) has(v Visitor, now time.Time) bool {
	limit := VisitorDay
	if v.SignedIn {
		limit = SignedInDay
	}

	for _, p := range t.of(v.Addr, now) {
		if t.days[p.sum] >= limit*p.share {
			return false
		}
	}

	return true
}

// take takes one of a visitor's places of the day, if there is one left.
func (t *tally) take(v Visitor, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.has(v, now) {
		return false
	}

	t.count(v, now)

	return true
}

// started counts one site started.
func (t *tally) started(v Visitor, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.count(v, now)
}

// count is started. The lock is held.
func (t *tally) count(v Visitor, now time.Time) {
	for _, p := range t.of(v.Addr, now) {
		t.days[p.sum]++
	}
}
