// Package vitals says how the server itself is doing, for the operators'
// page: its processor and memory against the limits of its container, and how
// long its pages take. It reads a few small files once a minute and keeps
// numbers in memory; it writes nothing and asks nobody.
package vitals

import (
	"context"
	"sync"
	"time"
)

const (
	// kept is how many minutes are remembered: a day.
	kept = 24 * 60
	// recent is how many of the newest minutes a figure is the mean of. A
	// busy minute alone says nothing.
	recent = 10
	// enough is how many minutes there must be before anything is marked.
	enough = 5
	// cpuHigh and memHigh are the shares of a limit that are marked.
	cpuHigh = 0.85
	memHigh = 0.90
	// rest is how many quiet minutes in a row end a busy spell.
	rest = 3
)

// reading is what the container says at one moment. used is processor time
// since some start, in seconds; only its growth means anything.
type reading struct {
	used      float64
	cpuKnown  bool
	cores     float64 // the limit; 0 for none
	mem, room uint64  // bytes in use and the limit; 0 for unknown or none
}

// minute is one sample: the processor's use since the one before, in cores.
type minute struct {
	at    time.Time
	cores float64
}

// Server collects the figures.
type Server struct {
	started time.Time
	read    func() reading
	pages   pages

	mu   sync.Mutex
	last reading
	at   time.Time
	// taken are the newest kept minutes, oldest first.
	taken []minute
}

// New starts collecting. started is when the program started.
func New(started time.Time) *Server {
	return &Server{started: started, read: container}
}

// Run takes a sample now and then every minute until ctx is done.
func (s *Server) Run(ctx context.Context, now func() time.Time) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()

	for {
		s.Sample(now())

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sample reads the container once. The processor's use is its growth since the
// sample before, over the time that really passed: a minute that came late is
// not a busy one.
func (s *Server) Sample(now time.Time) {
	r := s.read()

	s.mu.Lock()
	defer s.mu.Unlock()

	if passed := now.Sub(s.at).Seconds(); !s.at.IsZero() && passed > 0 && r.cpuKnown && s.last.cpuKnown && r.used >= s.last.used {
		s.taken = append(s.taken, minute{now, (r.used - s.last.used) / passed})
		if len(s.taken) > kept {
			s.taken = append(s.taken[:0], s.taken[len(s.taken)-kept:]...)
		}
	}

	s.last, s.at = r, now
}

// View is what the page shows.
type View struct {
	Started   time.Time
	Processor Processor
	Memory    Memory
	Pages     Pages
}

// Processor is the mean of the last few minutes.
type Processor struct {
	Known bool
	Cores float64 // in use
	Limit float64 // 0: no limit found
	Share float64 // of the limit
	// Minutes is how many minutes the figure is the mean of.
	Minutes int
	// High is set when the share stays near the limit; Since is then the
	// first minute of it that we saw.
	High  bool
	Since time.Time
}

// Memory is the newest sample's.
type Memory struct {
	Known       bool
	Used, Limit uint64 // bytes; Limit 0: none found
	Share       float64
	High        bool
}

// View sums up the samples.
func (s *Server) View(now time.Time) View {
	if s == nil {
		return View{}
	}

	v := View{Started: s.started, Pages: s.pages.view(now)}

	s.mu.Lock()
	defer s.mu.Unlock()

	if n := len(s.taken); n > 0 {
		last := s.taken[max(0, n-recent):]

		sum := 0.0
		for _, m := range last {
			sum += m.cores
		}

		p := Processor{Known: true, Cores: sum / float64(len(last)), Limit: s.last.cores, Minutes: len(last)}
		if p.Limit > 0 {
			p.Share = p.Cores / p.Limit
			p.High = len(last) >= enough && p.Share >= cpuHigh
		}

		if p.High {
			p.Since = busySince(s.taken, p.Limit*cpuHigh)
		}

		v.Processor = p
	}

	if m := s.last; m.mem > 0 {
		v.Memory = Memory{Known: true, Used: m.mem, Limit: m.room}
		if m.room > 0 {
			v.Memory.Share = float64(m.mem) / float64(m.room)
			v.Memory.High = v.Memory.Share >= memHigh
		}
	}

	return v
}

// busySince is the first minute of the busy spell the samples end in. A short
// dip does not end one.
func busySince(taken []minute, busy float64) time.Time {
	since, quiet := taken[len(taken)-1].at, 0

	for i := len(taken) - 1; i >= 0 && quiet < rest; i-- {
		if taken[i].cores < busy {
			quiet++

			continue
		}

		quiet, since = 0, taken[i].at
	}

	return since
}
