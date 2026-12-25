// Package busy says what keeps this program busy. It watches the program's
// own processor time and, when that stays high, looks for a minute at what is
// running. Without it a busy server says only that it is busy: the logs hold
// nothing, and a restart takes the cause away.
package busy

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	every = 15 * time.Second
	// window is how long the use has to be high. A job that runs once a
	// minute fills part of each minute, so it covers two.
	window = 2 * time.Minute
	// high is the share of the processor time this program may use, above
	// which it is busy. In a quiet minute the site uses about a quarter of
	// the smallest instance.
	high = 0.5
	// look is how long is watched: one full minute, for the same reason.
	look = time.Minute
	// settle is left alone after a start, which is busy by itself.
	settle = 5 * time.Minute
	// rest is the time between two looks.
	rest = 30 * time.Minute

	keepLines = 12
)

// Line is one function and its share of the time, with all that it called.
type Line struct {
	Name  string
	Share float64
}

// Report is what one look found.
type Report struct {
	At    time.Time
	Cores float64 // used, of one processor
	Limit float64 // what this program may use
	Lines []Line  // the most first; one inside another counts in both
}

// String is the report in one line, for the log.
func (r Report) String() string {
	parts := make([]string, 0, len(r.Lines))
	for _, l := range r.Lines {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", l.Name, 100*l.Share))
	}

	return fmt.Sprintf("busy: %.0f%% of a processor of the %.0f%% it may use, in %s", 100*r.Cores, 100*r.Limit, strings.Join(parts, ", "))
}

// Watch looks for busy times.
type Watch struct {
	// Logf gets each report.
	Logf func(string, ...any)

	mu   sync.Mutex
	last Report
}

// Last is the newest report; its At is zero when there was none.
func (w *Watch) Last() Report {
	if w == nil {
		return Report{}
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	return w.last
}

// Run watches until ctx is done.
func (w *Watch) Run(ctx context.Context) {
	limit := Limit()
	s := &spell{limit: limit, from: time.Now().Add(settle)}

	t := time.NewTicker(every)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		cores, busy := s.add(time.Now(), used())
		if !busy {
			continue
		}

		lines, err := Look(ctx, look)
		if err != nil {
			w.Logf("busy: %.0f%% of a processor, and it could not be seen in what: %v", 100*cores, err)
		} else {
			r := Report{At: time.Now().UTC(), Cores: cores, Limit: limit, Lines: lines}

			w.mu.Lock()
			w.last = r
			w.mu.Unlock()

			w.Logf("%s", r)
		}

		s.from = time.Now().Add(rest)
	}
}

type reading struct {
	at   time.Time
	used time.Duration
}

// spell tells whether the use has been high for the whole window.
type spell struct {
	limit float64
	from  time.Time // no spell begins before
	reads []reading
}

func (s *spell) add(at time.Time, used time.Duration) (cores float64, busy bool) {
	if at.Before(s.from) {
		s.reads = s.reads[:0]

		return 0, false
	}

	s.reads = append(s.reads, reading{at, used})

	first := s.reads[0]
	if at.Sub(first.at) < window {
		return 0, false
	}

	s.reads = append(s.reads[:0], s.reads[1:]...)
	cores = float64(used-first.used) / float64(at.Sub(first.at))

	return cores, cores >= high*s.limit
}

// used is the processor time of this program since its start.
func used() time.Duration {
	var u syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil {
		return 0
	}

	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// Limit is how many processors this program may use: the limit of its
// container, or all that the machine has.
func Limit() float64 {
	all := float64(runtime.NumCPU())
	own, _ := os.ReadFile("/proc/self/cgroup")

	read := func(path ...string) string {
		b, _ := os.ReadFile(filepath.Join(append([]string{"/sys/fs/cgroup"}, path...)...))

		return string(b)
	}

	// A container usually sees its own group as the root of all.
	v2, v1 := groups(string(own))
	for _, at := range []string{v2, "/"} {
		if s := read(at, "cpu.max"); s != "" {
			return limitOf(s, all)
		}
	}

	for _, at := range []string{v1, "/"} {
		if q := read("cpu", at, "cpu.cfs_quota_us"); q != "" {
			return limitOf(q+" "+read("cpu", at, "cpu.cfs_period_us"), all)
		}
	}

	return all
}

// groups reads /proc/self/cgroup: where this program stands in the one tree
// of version 2 ("0::/path"), and in the processor's own tree of version 1
// ("4:cpu,cpuacct:/path").
func groups(own string) (v2, v1 string) {
	v2, v1 = "/", "/"

	for line := range strings.Lines(own) {
		f := strings.SplitN(strings.TrimSpace(line), ":", 3)

		switch {
		case len(f) != 3:
		case f[1] == "":
			v2 = f[2]
		case slices.Contains(strings.Split(f[1], ","), "cpu"):
			v1 = f[2]
		}
	}

	return v2, v1
}

// limitOf reads "15000 100000", the time allowed in each period; "max" or
// anything else is no limit.
func limitOf(s string, all float64) float64 {
	f := strings.Fields(s)
	if len(f) != 2 {
		return all
	}

	quota, err1 := strconv.ParseFloat(f[0], 64)
	period, err2 := strconv.ParseFloat(f[1], 64)

	if err1 != nil || err2 != nil || quota <= 0 || period <= 0 {
		return all
	}

	return min(quota/period, all)
}

// Look watches for d and says in which functions the time went.
func Look(ctx context.Context, d time.Duration) ([]Line, error) {
	var b bytes.Buffer
	if err := pprof.StartCPUProfile(&b); err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
	case <-time.After(d):
	}

	pprof.StopCPUProfile()

	stacks, err := read(b.Bytes())
	if err != nil {
		return nil, err
	}

	return top(stacks, keepLines), nil
}
