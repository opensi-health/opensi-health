package engine

import (
	"sync"
	"time"
)

// Crowd counts "I'm having a problem" reports. It stores counts in 5-minute
// buckets and nothing else: no IP address, no user agent. The per-IP limit
// that keeps one visitor from inflating a count lives in the web layer, in
// memory.
type Crowd struct {
	mu      sync.Mutex
	buckets map[uint32]map[int64]uint32 // service → bucket start (unix) → count
	dirty   map[uint32]map[int64]bool
	// views holds what View last worked out for a service. A view changes
	// only with the service's counts or with the five minutes it is asked
	// for, and it is asked for once a minute for every service, so it is
	// worked out once. Every change to buckets drops it.
	views map[uint32]crowdCached
}

type crowdCached struct {
	end  int64
	view CrowdView
}

// Crowd tunables.
const (
	CrowdBucket = 5 * time.Minute
	crowdKeep   = 8 * 24 * time.Hour
	// A spike is at least SpikeMin reports in the last hour and at least
	// SpikeFactor times the average of the same hour over the last 7 days.
	SpikeMin    = 10
	SpikeFactor = 3.0
)

// NewCrowd returns an empty counter.
func NewCrowd() *Crowd {
	return &Crowd{buckets: map[uint32]map[int64]uint32{}, dirty: map[uint32]map[int64]bool{}, views: map[uint32]crowdCached{}}
}

// Add records n reports for a service at time t.
func (c *Crowd) Add(service uint32, n uint32, t time.Time) {
	if n == 0 {
		return
	}

	k := t.UTC().Truncate(CrowdBucket).Unix()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.buckets[service] == nil {
		c.buckets[service] = map[int64]uint32{}
		c.dirty[service] = map[int64]bool{}
	}

	c.buckets[service][k] += n
	c.dirty[service][k] = true
	delete(c.views, service)
}

// Remove takes back one report counted at time t. A bucket never goes below
// nothing, and the change is stored like any other.
func (c *Crowd) Remove(service uint32, t time.Time) {
	k := t.UTC().Truncate(CrowdBucket).Unix()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.buckets[service][k] == 0 {
		return
	}

	c.buckets[service][k]--
	c.dirty[service][k] = true
	delete(c.views, service)
}

// Load puts a stored bucket in place without marking it dirty.
func (c *Crowd) Load(service uint32, bucket time.Time, n uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.buckets[service] == nil {
		c.buckets[service] = map[int64]uint32{}
		c.dirty[service] = map[int64]bool{}
	}

	c.buckets[service][bucket.UTC().Truncate(CrowdBucket).Unix()] = n
	delete(c.views, service)
}

// CrowdRow is one bucket to be written to crowd_reports.
type CrowdRow struct {
	Service uint32
	Bucket  time.Time
	N       uint32
}

// Drain returns the buckets changed since the last call and forgets buckets
// older than a week.
func (c *Crowd) Drain(now time.Time) []CrowdRow {
	c.mu.Lock()
	defer c.mu.Unlock()

	var out []CrowdRow

	cutoff := now.Add(-crowdKeep).Unix()

	for svc, d := range c.dirty {
		for k := range d {
			out = append(out, CrowdRow{Service: svc, Bucket: time.Unix(k, 0).UTC(), N: c.buckets[svc][k]})
		}

		c.dirty[svc] = map[int64]bool{}

		for k := range c.buckets[svc] {
			if k < cutoff {
				delete(c.buckets[svc], k)
				delete(c.views, svc)
			}
		}
	}

	return out
}

// CrowdView is the crowd signal of one service.
type CrowdView struct {
	LastHour int
	Hourly   [24]int // reports per hour, oldest first; the last entry is the current hour so far
	Baseline float64 // average of this hour of day over the last 7 days
	Spike    bool
	Peak     int // highest hourly count in the last 24 hours
}

func (c *Crowd) sum(service uint32, from, to time.Time) int {
	var n int

	b := c.buckets[service]
	for t := from.UTC().Truncate(CrowdBucket); t.Before(to); t = t.Add(CrowdBucket) {
		n += int(b[t.Unix()])
	}

	return n
}

// View computes the crowd signal at now.
func (c *Crowd) View(service uint32, now time.Time) CrowdView {
	c.mu.Lock()
	defer c.mu.Unlock()

	var v CrowdView

	end := now.UTC().Truncate(CrowdBucket).Add(CrowdBucket)
	if have, ok := c.views[service]; ok && have.end == end.Unix() {
		return have.view
	}

	v.LastHour = c.sum(service, end.Add(-time.Hour), end)

	for i := range 24 {
		hEnd := end.Add(-time.Duration(23-i) * time.Hour)
		v.Hourly[i] = c.sum(service, hEnd.Add(-time.Hour), hEnd)

		if v.Hourly[i] > v.Peak {
			v.Peak = v.Hourly[i]
		}
	}

	var total int

	for d := 1; d <= 7; d++ {
		dayEnd := end.Add(-time.Duration(d) * 24 * time.Hour)
		total += c.sum(service, dayEnd.Add(-time.Hour), dayEnd)
	}

	v.Baseline = float64(total) / 7
	v.Spike = IsSpike(v.LastHour, v.Baseline)
	c.views[service] = crowdCached{end: end.Unix(), view: v}

	return v
}

// IsSpike is the spike rule on its own, for tests and for the seed.
func IsSpike(lastHour int, baseline float64) bool {
	return lastHour >= SpikeMin && float64(lastHour) >= SpikeFactor*baseline
}
