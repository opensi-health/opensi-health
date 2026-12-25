package sched

import (
	"context"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

func TestLateChecksAreCountedForAnHour(t *testing.T) {
	noon := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	now := noon
	s := New(Options{Now: func() time.Time { return now }})

	for range 90 {
		s.started(now.Add(-time.Second))
	}

	now = now.Add(20 * time.Minute)

	for range 9 {
		s.started(now)
	}

	s.started(now.Add(-45 * time.Second))

	if p := s.Punctual(now); p != (Punctual{Checks: 100, Late: 1, Worst: 45 * time.Second, Often: true}) {
		t.Errorf("one of the last ten was late: %+v", p)
	}

	if p := s.Punctual(now.Add(15 * time.Minute)); p.Often || p.Late != 1 {
		t.Errorf("it is over: %+v", p)
	}

	if p := s.Punctual(noon.Add(61 * time.Minute)); p.Checks != 10 {
		t.Errorf("an hour on: %+v", p)
	}

	if p := s.Punctual(noon.Add(5 * time.Hour)); p != (Punctual{}) {
		t.Errorf("long after: %+v", p)
	}
}

// A tick that the server ran late makes its checks late, though none of them
// waited.
func TestALateTickMakesLateChecks(t *testing.T) {
	minute := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	for name, c := range map[string]struct {
		into time.Duration
		late bool
	}{"in time": {0, false}, "a second in": {time.Second, false}, "almost a minute in": {59 * time.Second, true}} {
		now := minute.Add(c.into)
		s := New(Options{
			Config: config.Static(bundle(t, costYAML)), Probers: map[string]probe.Prober{"official": quick{}},
			Getenv: func(string) string { return "k" }, Now: func() time.Time { return now },
			Sleep: func(context.Context, time.Duration) {}, Jitter: func() time.Duration { return 0 }, Sink: func(probe.Result) {},
		})

		n := s.Dispatch(context.Background())
		s.Wait()

		if p := s.Punctual(now); n == 0 || p.Checks != n || (p.Late > 0) != c.late {
			t.Errorf("%s: %d started, %+v", name, n, p)
		}
	}
}

type quick struct{}

func (quick) Kind() string { return "official" }

func (quick) Probe(context.Context, *catalog.Monitor) probe.Result {
	return probe.Result{Class: probe.OK}
}
