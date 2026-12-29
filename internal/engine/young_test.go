package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// minutes makes one bucket every `every` for the `span` before now.
func youngBuckets(now time.Time, span, every time.Duration) []Bucket {
	var out []Bucket

	if span == 0 {
		return nil
	}

	for at := now.Add(-span).Truncate(time.Minute); at.Before(now); at = at.Add(every) {
		out = append(out, Bucket{At: at, N: 1, OK: 1, P50: 400, P95: 900})
	}

	return out
}

func TestSparkWindowFitsTheDataThereIs(t *testing.T) {
	now := time.Date(2026, 10, 4, 18, 37, 20, 0, time.UTC)

	tests := []struct {
		name     string
		span     time.Duration
		wantStep time.Duration
		wantEnd  time.Time
	}{
		{"no data", 0, time.Hour, time.Date(2026, 10, 4, 19, 0, 0, 0, time.UTC)},
		{"ten minutes", 10 * time.Minute, 0, time.Date(2026, 10, 4, 18, 38, 0, 0, time.UTC)},
		{"half an hour", 30 * time.Minute, 0, time.Date(2026, 10, 4, 18, 38, 0, 0, time.UTC)},
		{"three hours", 3 * time.Hour, 0, time.Date(2026, 10, 4, 18, 38, 0, 0, time.UTC)},
		{"a full day", 24 * time.Hour, time.Hour, time.Date(2026, 10, 4, 19, 0, 0, 0, time.UTC)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bs := youngBuckets(now, tc.span, 5*time.Minute)

			end, step := sparkWindow(bs, now)
			if (tc.wantStep != 0 && step != tc.wantStep) || !end.Equal(tc.wantEnd) {
				t.Errorf("sparkWindow = %v, %v; want %v, %v", end, step, tc.wantEnd, tc.wantStep)
			}

			// Slots stretched to fit: the first bucket is in the first
			// slot, so the line starts at the left edge.
			if tc.wantStep == 0 {
				first := end.Add(-24 * step)
				if bs[0].At.Before(first) || !bs[0].At.Before(first.Add(step)) {
					t.Errorf("first bucket %v is not in the first slot [%v, +%v)", bs[0].At, first, step)
				}
			}
		})
	}
}

func TestDownsampleDrawsALineFromHalfAnHourOfData(t *testing.T) {
	now := time.Date(2026, 10, 4, 18, 37, 0, 0, time.UTC)
	bs := youngBuckets(now, 30*time.Minute, 5*time.Minute)

	pts := downsample(bs, now.Add(-24*time.Hour), now, 48, time.Minute)
	if len(pts) != len(bs) {
		t.Fatalf("%d points from %d buckets; every bucket should be its own point", len(pts), len(bs))
	}

	if !pts[0].At.Equal(bs[0].At) {
		t.Errorf("first point at %v, want the first bucket %v", pts[0].At, bs[0].At)
	}

	// A full day still collapses to the 48 half-hour points it always had.
	full := downsample(youngBuckets(now, 24*time.Hour, time.Minute), now.Add(-24*time.Hour), now, 48, time.Minute)
	if len(full) != 48 {
		t.Errorf("a full day gave %d points, want 48", len(full))
	}

	if got := downsample(nil, now.Add(-24*time.Hour), now, 48, time.Minute); len(got) != 0 {
		t.Errorf("no buckets gave %d points", len(got))
	}
}

func TestAYoungDeploymentHasUptimeAndASparkline(t *testing.T) {
	now := time.Date(2026, 10, 4, 18, 37, 0, 0, time.UTC)
	e := New(Options{})

	for _, b := range youngBuckets(now, 20*time.Minute, 5*time.Minute) {
		// Enough calls in them for a figure (MinFigureCalls).
		b.N, b.OK = 30, 30
		e.o.History.AddMinute(7, b)
	}

	tr := e.history([]uint32{7}, nil, nil, now)

	if !tr.HasUptime || tr.Uptime24h != 1 {
		t.Errorf("uptime = %v (has %v), want 1 from four good minutes", tr.Uptime24h, tr.HasUptime)
	}

	if tr.SparkPoints < 2 {
		t.Errorf("sparkline has %d points, want a line", tr.SparkPoints)
	}

	if len(tr.Series[Range24h]) < 2 {
		t.Errorf("24h chart has %d points, want a line", len(tr.Series[Range24h]))
	}

	// One unfinished hour is a point, not a line: the 7-day tab stays away.
	if len(tr.Series[Range7d]) >= 2 {
		t.Errorf("7d chart has %d points from twenty minutes of data", len(tr.Series[Range7d]))
	}
}

func TestBaselineNeedsRealHistory(t *testing.T) {
	now := time.Date(2026, 10, 4, 18, 37, 0, 0, time.UTC)

	fill := func(id uint32, span, every time.Duration) *History {
		e := New(Options{})
		for _, b := range youngBuckets(now, span, every) {
			e.o.History.AddMinute(id, b)
		}

		return e.o.History
	}

	// Forty minutes, eight calls: no baseline, so no latency verdict yet.
	if b := fill(7, 40*time.Minute, 5*time.Minute).Baselines(now); len(b) != 0 {
		t.Errorf("baseline from eight calls: %v", b)
	}

	// Many calls inside two hours are still too short a view of "normal".
	if b := fill(7, 2*time.Hour, time.Minute).Baselines(now); len(b) != 0 {
		t.Errorf("baseline from two hours: %v", b)
	}

	// A day at one call every five minutes is enough.
	if b := fill(7, 24*time.Hour, 5*time.Minute).Baselines(now); b[7] != 900*time.Millisecond {
		t.Errorf("baseline after a day = %v, want 900ms", b[7])
	}
}

func TestSlowCallWithoutABaselineIsNotDegraded(t *testing.T) {
	w := Window{N: 2, OK: 2, Success: 1, HasTTFT: true, P95: 9 * time.Second, Second: 9 * time.Second}

	if got := Rule(RuleInput{Window: w}); got != status.Operational {
		t.Errorf("no baseline: %v, want operational", got)
	}

	if got := Rule(RuleInput{Window: w, Baseline: time.Second}); got != status.Degraded {
		t.Errorf("9 s against a 1 s baseline: %v, want degraded", got)
	}
}
