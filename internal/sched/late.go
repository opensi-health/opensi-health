package sched

import "time"

// lateAfter is how long after its second a check may start and still be on
// time. Each waits for its second, for one of the workers and for the
// processor.
const lateAfter = 10 * time.Second

// lateSpan is how many minutes are remembered.
const lateSpan = 60

// tally is what one minute's checks did.
type tally struct {
	minute       int64
	checks, late int
	worst        time.Duration
}

// Punctual says how the checks of the last hour kept their time. A server
// with too little to run on shows here first.
type Punctual struct {
	Checks, Late int
	Worst        time.Duration // the longest any of them started after its second
	// Often is set when more than one in twenty of the last ten minutes'
	// checks started late.
	Often bool
}

// started notes a check that starts now and was due at due.
func (s *Scheduler) started(due time.Time) {
	now := s.o.Now()
	late := now.Sub(due)
	m := now.Unix() / 60

	s.mu.Lock()
	defer s.mu.Unlock()

	t := &s.kept[m%lateSpan]
	if t.minute != m {
		*t = tally{minute: m}
	}

	t.checks++
	t.worst = max(t.worst, late)

	if late > lateAfter {
		t.late++
	}
}

// Punctual sums up the last hour.
func (s *Scheduler) Punctual(now time.Time) Punctual {
	const lately = 10

	var (
		p            Punctual
		checks, late int
		m            = now.Unix() / 60
	)

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, t := range s.kept {
		if t.minute <= m-lateSpan || t.minute > m {
			continue
		}

		p.Checks, p.Late, p.Worst = p.Checks+t.checks, p.Late+t.late, max(p.Worst, t.worst)

		if t.minute > m-lately {
			checks, late = checks+t.checks, late+t.late
		}
	}

	p.Often = late*20 > checks

	return p
}
