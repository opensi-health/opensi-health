package engine

import (
	"sort"
	"sync"
	"time"
)

// Interest counts how often each provider's page is opened and searched for.
// It holds one number of each per service per day and nothing else: no IP
// address, no cookie, no user agent. The home page ranks its board by it.
type Interest struct {
	mu      sync.Mutex
	days    map[int64]map[uint32]InterestCount // day start (unix) → service → count
	pending map[int64]map[uint32]InterestCount // counted since the last drain
}

// InterestCount is the opens and the searches of one service.
type InterestCount struct {
	Opens, Searches uint32
}

// InterestDays is the week the ranking counts: today and the six days before.
const InterestDays = 7

// InterestRow is what was counted for one service on one day since the last
// drain. It is an addition to the row of service_interest, not its new value.
type InterestRow struct {
	Day     time.Time
	Service uint32
	InterestCount
}

// NewInterest returns an empty counter.
func NewInterest() *Interest {
	return &Interest{days: map[int64]map[uint32]InterestCount{}, pending: map[int64]map[uint32]InterestCount{}}
}

// Open counts one open of a service's page at time t. A nil counter counts
// nothing.
func (i *Interest) Open(service uint32, t time.Time) {
	i.add(service, t, InterestCount{Opens: 1}, true)
}

// Search counts one search that led to a service at time t.
func (i *Interest) Search(service uint32, t time.Time) {
	i.add(service, t, InterestCount{Searches: 1}, true)
}

// Load adds a stored row without marking it to be written. It adds, because
// boot reads the table after the first requests may have been counted.
func (i *Interest) Load(service uint32, day time.Time, n InterestCount) {
	i.add(service, day, n, false)
}

func dayOf(t time.Time) int64 { return t.UTC().Truncate(24 * time.Hour).Unix() }

func bump(m map[int64]map[uint32]InterestCount, day int64, service uint32, n InterestCount) {
	if m[day] == nil {
		m[day] = map[uint32]InterestCount{}
	}

	c := m[day][service]
	c.Opens += n.Opens
	c.Searches += n.Searches
	m[day][service] = c
}

func (i *Interest) add(service uint32, t time.Time, n InterestCount, write bool) {
	if i == nil {
		return
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	bump(i.days, dayOf(t), service, n)

	if write {
		bump(i.pending, dayOf(t), service, n)
	}
}

// Drain returns what was counted since the last call, oldest day first, and
// forgets the days that left the week.
func (i *Interest) Drain(now time.Time) []InterestRow {
	i.mu.Lock()
	defer i.mu.Unlock()

	var out []InterestRow

	for day, m := range i.pending {
		for svc, n := range m {
			out = append(out, InterestRow{Day: time.Unix(day, 0).UTC(), Service: svc, InterestCount: n})
		}
	}

	i.pending = map[int64]map[uint32]InterestCount{}

	// A fixed order: the rows of one flush are one statement.
	sort.Slice(out, func(a, b int) bool {
		if !out[a].Day.Equal(out[b].Day) {
			return out[a].Day.Before(out[b].Day)
		}

		return out[a].Service < out[b].Service
	})

	first := weekStart(now)
	for day := range i.days {
		if day < first {
			delete(i.days, day)
		}
	}

	return out
}

// Restore takes back rows that could not be written, so that the next drain
// hands them over again. Memory still counts them: only the write is owed.
func (i *Interest) Restore(rows []InterestRow) {
	i.mu.Lock()
	defer i.mu.Unlock()

	for _, r := range rows {
		bump(i.pending, dayOf(r.Day), r.Service, r.InterestCount)
	}
}

// Pending is how many rows wait to be written.
func (i *Interest) Pending() int {
	i.mu.Lock()
	defer i.mu.Unlock()

	n := 0
	for _, m := range i.pending {
		n += len(m)
	}

	return n
}

// weekStart is the first day of the week that ends at now.
func weekStart(now time.Time) int64 {
	return dayOf(now) - (InterestDays-1)*24*60*60
}

// Week is what was counted for a service in the week that ends at now.
func (i *Interest) Week(service uint32, now time.Time) InterestCount {
	var out InterestCount

	if i == nil {
		return out
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	last := dayOf(now)

	for day := weekStart(now); day <= last; day += 24 * 60 * 60 {
		n := i.days[day][service]
		out.Opens += n.Opens
		out.Searches += n.Searches
	}

	return out
}
