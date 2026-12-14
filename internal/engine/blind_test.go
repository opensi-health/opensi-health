package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

func TestOurOwnOutageIsNotBlamedOnProviders(t *testing.T) {
	t0 := time.Date(2026, 10, 4, 19, 3, 0, 0, time.UTC)

	res := func(sec int, class probe.ErrClass, took time.Duration) probe.Result {
		r := probe.Result{At: t0.Add(time.Duration(sec) * time.Second), Class: class, Total: took}
		if class == probe.OK {
			r.HTTP = 200
		}

		return r
	}

	timeout := func(sec int) probe.Result { return res(sec, probe.Timeout, 30*time.Second) }

	tests := []struct {
		name  string
		feed  map[uint32][]probe.Result // by service
		ask   probe.Result
		blind bool
	}{
		{
			name: "five unrelated services time out together, nothing gets through",
			feed: map[uint32][]probe.Result{1: {timeout(0)}, 2: {timeout(2)}, 3: {timeout(4)}, 4: {timeout(7)}, 5: {res(9, probe.Network, 2*time.Second)}},
			ask:  timeout(2), blind: true,
		},
		{
			name: "a short connection error inside the same outage",
			feed: map[uint32][]probe.Result{1: {timeout(0)}, 2: {timeout(2)}, 3: {timeout(4)}, 4: {timeout(7)}, 5: {res(9, probe.Network, 2*time.Second)}},
			ask:  res(9, probe.Network, 2*time.Second), blind: true,
		},
		{
			name: "one gateway times out on twenty models: that is the gateway",
			feed: map[uint32][]probe.Result{1: {timeout(0), timeout(1), timeout(2), timeout(3), timeout(4), timeout(5)}},
			ask:  timeout(2), blind: false,
		},
		{
			name: "three services down is below the bar",
			feed: map[uint32][]probe.Result{1: {timeout(0)}, 2: {timeout(2)}, 3: {timeout(4)}},
			ask:  timeout(2), blind: false,
		},
		{
			name: "four services time out while others answer: a real, shared problem",
			feed: map[uint32][]probe.Result{
				1: {timeout(0)}, 2: {timeout(2)}, 3: {timeout(4)}, 4: {timeout(7)},
				6: {res(10, probe.OK, time.Second)}, 7: {res(15, probe.OK, time.Second)}, 8: {res(20, probe.OK, time.Second)},
			},
			ask: timeout(2), blind: false,
		},
		{
			name: "answers from before the outage do not hide it",
			feed: map[uint32][]probe.Result{
				6: {res(-50, probe.OK, time.Second)}, 7: {res(-40, probe.OK, time.Second)}, 8: {res(-30, probe.OK, time.Second)},
				1: {timeout(0)}, 2: {timeout(2)}, 3: {timeout(4)}, 4: {timeout(7)},
			},
			ask: timeout(2), blind: true,
		},
		{
			name: "a wrong answer is never ours",
			feed: map[uint32][]probe.Result{1: {timeout(0)}, 2: {timeout(2)}, 3: {timeout(4)}, 4: {timeout(7)}},
			ask:  res(2, probe.BadResponse, time.Second), blind: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := New(Options{})

			for svc, rs := range tc.feed {
				for _, r := range rs {
					e.note(svc, r)
				}
			}

			if got := e.Blind(tc.ask); got != tc.blind {
				t.Errorf("Blind = %v, want %v", got, tc.blind)
			}
		})
	}
}

func TestForgivenFailuresLeaveTheWindow(t *testing.T) {
	t0 := time.Date(2026, 10, 4, 19, 3, 0, 0, time.UTC)
	e := New(Options{})

	for svc := uint32(1); svc <= 5; svc++ {
		r := probe.Result{MonitorID: svc * 10, At: t0.Add(time.Duration(svc) * time.Second), Class: probe.Timeout, Total: 30 * time.Second}
		e.rings[r.MonitorID] = append(e.rings[r.MonitorID], r, r)
		e.note(svc, r)
	}

	before := Compute(e.rings[10], t0.Add(-time.Minute))
	if before.N != 2 || before.OK != 0 {
		t.Fatalf("before: %+v, want two counted failures", before)
	}

	e.forgive()

	after := Compute(e.rings[10], t0.Add(-time.Minute))
	if after.N != 0 || after.Ours != 2 {
		t.Errorf("after: %+v, want both failures set aside as ours", after)
	}

	if got := Rule(RuleInput{Window: after}); got.Bad() {
		t.Errorf("status = %v after our own outage", got)
	}
}

func TestReconcileRebuildsTheCurrentHourAndDayFromMinutes(t *testing.T) {
	now := time.Date(2026, 10, 4, 18, 40, 0, 0, time.UTC)
	h := New(Options{}).o.History

	// What MySQL held: an hour and a day written when only 4 calls existed.
	stale := Bucket{At: now.Truncate(time.Hour), N: 4, OK: 3}
	h.Load(7, Grain1h, stale)
	h.Load(7, Grain1d, Bucket{At: now.Truncate(24 * time.Hour), N: 4, OK: 3})

	// The minutes say 17 calls, 16 good.
	for i := range 17 {
		ok := uint32(1)
		if i == 0 {
			ok = 0
		}

		h.Load(7, Grain1m, Bucket{At: now.Add(-time.Duration(i) * 2 * time.Minute), N: 1, OK: ok})
	}

	h.Reconcile(now)

	hour := h.Span(7, Grain1h, now.Truncate(time.Hour), now.Add(time.Hour))
	day := h.Span(7, Grain1d, now.Truncate(24*time.Hour), now.Add(24*time.Hour))

	if len(hour) != 1 || hour[0].N != 17 || hour[0].OK != 16 {
		t.Errorf("hour = %+v, want 17 calls, 16 ok", hour)
	}

	if len(day) != 1 || day[0].N != 17 || day[0].OK != 16 {
		t.Errorf("day = %+v, want 17 calls, 16 ok", day)
	}
}

// A ROLE=probe instance in another region has an uplink of its own. When it
// goes, that region's calls all time out while ours still get through: the
// answers from here must not make that region's blackout look like the
// providers failing.
func TestAnotherRegionLosingItsUplinkIsNotTheProvidersOutage(t *testing.T) {
	f := newFixture(t)

	targets := [][2]string{{"acme", "small"}, {"quiet", "q1"}, {"gate", "acme/small"}, {"beta", "b1"}}

	for round := range 2 {
		at := f.now.Add(time.Duration(round*20) * time.Second)

		for i, tg := range targets {
			m := f.monitor(tg[0], catalog.ModeInference, tg[1])
			start := at.Add(time.Duration(i) * time.Second)

			f.eng.Ingest(probe.Result{MonitorID: m.ID, At: start, Region: "fra", Class: probe.Timeout, Total: 30 * time.Second})
			f.eng.Ingest(probe.Result{MonitorID: m.ID, At: start, Region: "bom", Class: probe.OK, HTTP: 200,
				TTFT: 200 * time.Millisecond, Total: 300 * time.Millisecond})
		}
	}

	s := f.minute()

	for _, slug := range []string{"acme", "quiet", "gate"} {
		if got := s.Service(slug).Status; got != status.Operational {
			t.Errorf("%s = %s, want operational: only our fra worker was cut off", slug, got.Label())
		}

		if n := len(s.Service(slug).Failures); n != 0 {
			t.Errorf("%s lists %d failed checks from the blackout", slug, n)
		}
	}

	// The writer asks the same question, so the stored success rate agrees.
	m := f.monitor("acme", catalog.ModeInference, "small")
	if !f.eng.Blind(probe.Result{MonitorID: m.ID, At: f.now.Add(-time.Minute), Region: "fra", Class: probe.Timeout, Total: 30 * time.Second}) {
		t.Error("the fra timeout would still be counted in the rollups")
	}

	// A timeout from here in the same minute is not excused by fra's trouble:
	// from bom everything else answered.
	if f.eng.Blind(probe.Result{MonitorID: m.ID, At: f.now.Add(-time.Minute), Region: "bom", Class: probe.Timeout, Total: 30 * time.Second}) {
		t.Error("a bom timeout was excused although bom was reaching everyone")
	}
}
