package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

func win(n, ok, bad int, p95 time.Duration) Window {
	w := Window{N: n, OK: ok, BadResp: bad, P95: p95, HasTTFT: p95 > 0}
	if ok > 1 {
		w.Second = p95
	}

	if n > 0 {
		w.Success = float64(ok) / float64(n)
	}

	return w
}

func TestRule(t *testing.T) {
	base := 400 * time.Millisecond

	tests := []struct {
		name string
		in   RuleInput
		want status.Status
	}{
		{"no results", RuleInput{Window: win(0, 0, 0, 0)}, status.NoData},
		{"all good", RuleInput{Window: win(100, 100, 0, base), Baseline: base}, status.Operational},
		{"exactly 98% is operational", RuleInput{Window: win(100, 98, 0, base), Baseline: base}, status.Operational},
		{"just under 98% is degraded", RuleInput{Window: win(100, 97, 0, base), Baseline: base}, status.Degraded},
		{"exactly 90% is degraded", RuleInput{Window: win(100, 90, 0, base), Baseline: base}, status.Degraded},
		{"just under 90% is partial", RuleInput{Window: win(100, 89, 0, base), Baseline: base}, status.Partial},
		{"exactly 50% is partial", RuleInput{Window: win(100, 50, 0, base), Baseline: base}, status.Partial},
		{"under 50% once is partial", RuleInput{Window: win(100, 49, 0, base), Streak: 1}, status.Partial},
		{"under 50% twice is partial", RuleInput{Window: win(100, 10, 0, base), Streak: 2}, status.Partial},
		{"under 50% three times is major", RuleInput{Window: win(100, 10, 0, base), Streak: 3}, status.Major},
		{"p95 at 2x baseline is operational", RuleInput{Window: win(100, 100, 0, 2*base), Baseline: base}, status.Operational},
		{"p95 above 2x baseline is degraded", RuleInput{Window: win(100, 100, 0, 2*base+time.Millisecond), Baseline: base}, status.Degraded},
		{"no baseline, latency not judged", RuleInput{Window: win(100, 100, 0, 50*base)}, status.Operational},
		{"bad responses at 2% are fine", RuleInput{Window: win(100, 98, 2, base), Baseline: base}, status.Operational},
		{"bad responses above 2% degrade", RuleInput{Window: Window{N: 1000, OK: 985, BadResp: 21, Success: 0.985}}, status.Degraded},
		{"liveness only: slow is still operational", RuleInput{Window: win(5, 5, 0, 0), LivenessOnly: true}, status.Operational},
		{"liveness only: 80% is never degraded", RuleInput{Window: win(5, 4, 0, 0), LivenessOnly: true}, status.Operational},
		{"liveness only: failing once is not yet an outage", RuleInput{Window: win(5, 0, 0, 0), Streak: 1, LivenessOnly: true}, status.Operational},
		{"liveness only: failing three windows is major", RuleInput{Window: win(5, 0, 0, 0), Streak: 3, LivenessOnly: true}, status.Major},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Rule(tc.in); got != tc.want {
				t.Fatalf("Rule = %s, want %s", got.Label(), tc.want.Label())
			}
		})
	}
}

func TestCombine(t *testing.T) {
	O, D, P, M, N := status.Operational, status.Degraded, status.Partial, status.Major, status.NoData

	tests := []struct {
		name     string
		primary  []status.Status
		liveness status.Status
		want     status.Status
	}{
		{"nothing measured", nil, N, N},
		{"only liveness", nil, O, O},
		{"all operational", []status.Status{O, O}, O, O},
		{"one degraded", []status.Status{O, D}, O, D},
		{"one partial", []status.Status{O, P}, O, P},
		{"only some models failing is partial", []status.Status{O, M}, O, P},
		{"every model failing is major", []status.Status{M, M}, O, M},
		{"no-data models are ignored", []status.Status{N, M}, O, M},
		{"API unreachable lifts operational to partial", []status.Status{O, O}, M, P},
		{"liveness major alone", nil, M, M},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Combine(tc.primary, tc.liveness); got != tc.want {
				t.Fatalf("Combine = %s, want %s", got.Label(), tc.want.Label())
			}
		})
	}
}

func TestFuse(t *testing.T) {
	O, D, M, N := status.Operational, status.Degraded, status.Major, status.NoData

	tests := []struct {
		name               string
		measured, official status.Status
		want               status.Status
		source             string
	}{
		{"we measure a problem the vendor does not report", D, O, D, SourceMeasured},
		{"the vendor reports a problem we do not measure", O, M, M, SourceOfficial},
		{"both report one: the worse of the two", D, M, M, SourceOfficial},
		{"both report one, ours is worse", M, D, M, SourceMeasured},
		{"they agree there is a problem", D, D, D, SourceMeasured},
		{"they agree there is none", O, O, O, SourceMeasured},
		{"only we have a reading", D, N, D, SourceMeasured},
		{"official drives it only when nothing is measured", N, M, M, SourceOfficial},
		{"neither", N, N, N, SourceNone},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, src := Fuse(tc.measured, tc.official)
			if got != tc.want || src != tc.source {
				t.Fatalf("Fuse = %s/%s, want %s/%s", got.Label(), src, tc.want.Label(), tc.source)
			}
		})
	}
}

func TestComputeLeavesOutOurOwnFailures(t *testing.T) {
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	rs := []probe.Result{
		{At: t0.Add(-10 * time.Minute), Class: probe.ServerError}, // before the window
		{At: t0, Class: probe.OK, TTFT: 100 * time.Millisecond},
		{At: t0.Add(time.Second), Class: probe.OK, TTFT: 300 * time.Millisecond},
		{At: t0.Add(2 * time.Second), Class: probe.RateLimited},
		{At: t0.Add(3 * time.Second), Class: probe.AuthError},
		{At: t0.Add(4 * time.Second), Class: probe.BadResponse},
	}

	w := Compute(rs, t0.Add(-5*time.Minute))
	if w.N != 3 || w.OK != 2 || w.BadResp != 1 || w.Ours != 2 {
		t.Fatalf("window = %+v", w)
	}

	if w.P95 != 300*time.Millisecond || w.P50 != 100*time.Millisecond {
		t.Fatalf("percentiles = %v / %v", w.P50, w.P95)
	}

	if !w.Latest.Equal(t0.Add(4 * time.Second)) {
		t.Fatalf("latest = %v", w.Latest)
	}
}

func TestOfficialStatus(t *testing.T) {
	for state, want := range map[string]status.Status{
		probe.OfficialOperational: status.Operational, probe.OfficialDegraded: status.Degraded,
		probe.OfficialMaintenance: status.Operational, probe.OfficialPartial: status.Partial,
		probe.OfficialMajor: status.Major, probe.OfficialUnknown: status.NoData, "": status.NoData,
	} {
		if got := OfficialStatus(state); got != want {
			t.Errorf("OfficialStatus(%q) = %s, want %s", state, got.Label(), want.Label())
		}
	}
}

func TestSpike(t *testing.T) {
	tests := []struct {
		name     string
		lastHour int
		baseline float64
		want     bool
	}{
		{"quiet", 4, 3, false},
		{"busy but usual for this hour", 40, 30, false},
		{"three times the usual", 30, 10, true},
		{"many reports but under the floor", 9, 0, false},
		{"first reports ever, above the floor", 10, 0, true},
	}

	for _, tc := range tests {
		if got := IsSpike(tc.lastHour, tc.baseline); got != tc.want {
			t.Errorf("%s: IsSpike = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCrowdCountsAndDrains(t *testing.T) {
	c := NewCrowd()
	now := time.Date(2026, 10, 4, 12, 7, 0, 0, time.UTC)

	for range 12 {
		c.Add(1, 1, now)
	}

	c.Add(1, 2, now.Add(-30*time.Minute))
	c.Add(1, 5, now.Add(-3*time.Hour))

	v := c.View(1, now)
	if v.LastHour != 14 || !v.Spike || v.Hourly[23] != 14 || v.Peak != 14 {
		t.Fatalf("view = %+v", v)
	}

	rows := c.Drain(now)
	if len(rows) != 3 {
		t.Fatalf("drained %d rows, want 3", len(rows))
	}

	if len(c.Drain(now)) != 0 {
		t.Fatal("second drain should be empty")
	}
}

func TestPct(t *testing.T) {
	for in, want := range map[float64]string{1: "100.00%", 0.99999: "99.99%", 0.9998: "99.98%", 0.984: "98.40%", 0: "0.00%"} {
		if got := Pct(in); got != want {
			t.Errorf("Pct(%v) = %s, want %s", in, got, want)
		}
	}
}

func TestModelSlug(t *testing.T) {
	for in, want := range map[string]string{
		"anthropic/claude-x:beta": "anthropic-claude-x-beta", "gpt-4.1-mini": "gpt-4.1-mini", "Meta/Llama 3": "meta-llama-3",
	} {
		if got := ModelSlug(in); got != want {
			t.Errorf("ModelSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOneFailedCallIsNotAStatus(t *testing.T) {
	base := 400 * time.Millisecond

	tests := []struct {
		name string
		in   RuleInput
		want status.Status
	}{
		{"the only call in the window failed", RuleInput{Window: win(1, 0, 0, 0)}, status.Operational},
		{"one of two failed", RuleInput{Window: win(2, 1, 0, base), Baseline: base}, status.Operational},
		{"one of two failed, even with a long streak", RuleInput{Window: win(2, 1, 0, base), Streak: 5}, status.Operational},
		{"two of two failed", RuleInput{Window: win(2, 0, 0, 0), Streak: 1}, status.Partial},
		{"two of five failed", RuleInput{Window: win(5, 3, 0, base), Baseline: base}, status.Partial},
		{"two of two failed three windows running", RuleInput{Window: win(2, 0, 0, 0), Streak: 3}, status.Major},
		{"one wrong reply out of five", RuleInput{Window: Window{N: 5, OK: 5, BadResp: 1, Success: 1}}, status.Operational},
		{"one slow call", RuleInput{Window: win(1, 1, 0, 3*base), Baseline: base}, status.Operational},
		{"one slow call of five", RuleInput{Window: Window{N: 5, OK: 5, Success: 1, HasTTFT: true, P95: 3 * base, Second: base}, Baseline: base}, status.Operational},
		{"two slow calls", RuleInput{Window: win(2, 2, 0, 3*base), Baseline: base}, status.Degraded},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Rule(tc.in); got != tc.want {
				t.Fatalf("Rule = %s, want %s", got.Label(), tc.want.Label())
			}
		})
	}
}

func TestGatewayIsNotBlamedForOneUpstream(t *testing.T) {
	O, D, P, M := status.Operational, status.Degraded, status.Partial, status.Major

	tests := []struct {
		name string
		by   map[string][]status.Status
		live status.Status
		want status.Status
	}{
		{"every provider fine", map[string][]status.Status{"a": {O, O}, "b": {O}, "c": {O}}, O, O},
		{"one provider down behind the gateway", map[string][]status.Status{"a": {M, M}, "b": {O}, "c": {O}}, O, O},
		{"one provider partly failing", map[string][]status.Status{"a": {O, P}, "b": {O}, "c": {O}}, O, O},
		{"two of four providers failing", map[string][]status.Status{"a": {M}, "b": {P}, "c": {O}, "d": {O}}, O, P},
		{"two of five is under half", map[string][]status.Status{"a": {M}, "b": {M}, "c": {O}, "d": {O}, "e": {O}}, O, O},
		{"every provider failing", map[string][]status.Status{"a": {M}, "b": {M}, "c": {M}}, O, M},
		{"two of three slow", map[string][]status.Status{"a": {D}, "b": {D}, "c": {O}}, O, D},
		{"the gateway API itself is unreachable", map[string][]status.Status{"a": {O}, "b": {O}}, M, P},
		{"only one provider configured and it fails", map[string][]status.Status{"a": {M}}, O, O},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Gateway(tc.by, tc.live); got != tc.want {
				t.Fatalf("Gateway = %s, want %s", got.Label(), tc.want.Label())
			}
		})
	}
}

func TestWeightedP95KeepsTheSlowTail(t *testing.T) {
	// 19 quiet minutes at 300 ms and one slow one at 2000 ms: a mean would
	// say 385 ms; the 95th percentile of 20 equal-weight values is the 19th.
	var bs []Bucket
	for range 19 {
		bs = append(bs, Bucket{N: 1, OK: 1, P50: 300, P95: 300})
	}

	bs = append(bs, Bucket{N: 1, OK: 1, P50: 2000, P95: 2000})

	if got := WeightedP95(bs); got != 300*time.Millisecond {
		t.Fatalf("p95 of 19 fast + 1 slow = %v, want 300ms", got)
	}

	// Two slow minutes out of twenty put the tail inside the 95th percentile.
	bs[0] = Bucket{N: 1, OK: 1, P50: 2000, P95: 2000}

	if got := WeightedP95(bs); got != 2000*time.Millisecond {
		t.Fatalf("p95 of 18 fast + 2 slow = %v, want 2s", got)
	}

	// Weights count: one busy bucket outweighs many idle ones.
	heavy := []Bucket{{N: 100, OK: 100, P95: 900}, {N: 1, OK: 1, P95: 100}, {N: 1, OK: 1, P95: 100}}
	if got := WeightedP95(heavy); got != 900*time.Millisecond {
		t.Fatalf("weighted p95 = %v, want 900ms", got)
	}

	if got := WeightedP95(nil); got != 0 {
		t.Fatalf("no data = %v", got)
	}
}

func TestHourAndDayAreRebuiltFromMinutes(t *testing.T) {
	h := NewHistory()
	hour := time.Date(2026, 10, 4, 14, 0, 0, 0, time.UTC)

	// 20 minutes: 18 fast, 2 slow, one failed call.
	for i := range 20 {
		b := Bucket{At: hour.Add(time.Duration(i) * time.Minute), N: 1, OK: 1, P50: 300, P95: 300, T50: 400, T95: 400, T99: 400}
		if i >= 18 {
			b.P50, b.P95 = 2000, 2000
		}

		h.AddMinute(7, b)
	}

	h.AddMinute(7, Bucket{At: hour.Add(30 * time.Minute), N: 1, OK: 0, T50: 900, T95: 900, T99: 900})

	// Adding the same minute again must not double count.
	h.AddMinute(7, Bucket{At: hour.Add(30 * time.Minute), N: 1, OK: 0, T50: 900, T95: 900, T99: 900})

	hours := h.Span(7, Grain1h, hour, hour.Add(time.Hour))
	if len(hours) != 1 || hours[0].N != 21 || hours[0].OK != 20 {
		t.Fatalf("hour = %+v", hours)
	}

	if hours[0].P50 != 300 || hours[0].P95 != 2000 {
		t.Fatalf("hour p50/p95 = %d/%d, want 300/2000 (a mean would say 470)", hours[0].P50, hours[0].P95)
	}

	days := h.Span(7, Grain1d, hour.Truncate(24*time.Hour), hour.Add(24*time.Hour))
	if len(days) != 1 || days[0].N != 21 || days[0].OK != 20 || days[0].P95 != 2000 {
		t.Fatalf("day = %+v", days)
	}

	var seen int

	h.Since(Grain1h, hour, func(id uint32, b Bucket) { seen++ })

	if seen != 1 {
		t.Fatalf("Since returned %d hour buckets, want 1", seen)
	}
}

// The arithmetic behind every uptime figure: an empty window is "no data",
// never 0% or a division by zero, and a ratio stays inside 0..1.
func TestRatioAndQuantilesOnEmptyAndEdgeInput(t *testing.T) {
	at := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		bs    []Bucket
		ratio float64
		ok    bool
	}{
		{"no buckets", nil, 0, false},
		{"buckets without calls", []Bucket{{At: at}, {At: at.Add(time.Minute)}}, 0, false},
		{"all good", []Bucket{{N: 3, OK: 3}}, 1, true},
		{"all bad", []Bucket{{N: 3}}, 0, true},
		{"weighted by calls, not by bucket", []Bucket{{N: 1, OK: 1}, {N: 9, OK: 0}}, 0.1, true},
		{"counts near the top of uint32 do not wrap", []Bucket{{N: 4e9, OK: 4e9}, {N: 4e9, OK: 0}}, 0.5, true},
	}

	for _, tc := range tests {
		got, ok := Ratio(tc.bs)
		if got != tc.ratio || ok != tc.ok || got < 0 || got > 1 {
			t.Errorf("%s: Ratio = %v, %v; want %v, %v", tc.name, got, ok, tc.ratio, tc.ok)
		}
	}

	if got := WeightedP95(nil); got != 0 {
		t.Errorf("p95 of nothing = %s", got)
	}

	// Buckets with failures only carry no latency and no weight.
	if got := WeightedP95([]Bucket{{N: 5, OK: 0, P95: 900}, {N: 5, OK: 5, P95: 0}}); got != 0 {
		t.Errorf("p95 without a successful timed call = %s", got)
	}

	if got := Percentile(nil, 0.95); got != 0 {
		t.Errorf("percentile of nothing = %s", got)
	}

	one := []time.Duration{7 * time.Millisecond}
	for _, p := range []float64{0, 0.5, 0.99, 1, 1.5} {
		if got := Percentile(one, p); got != 7*time.Millisecond {
			t.Errorf("p%v of one value = %s", p*100, got)
		}
	}

	// Nearest rank: the 95th of 20 values is the 19th, of 21 the 20th.
	ds := make([]time.Duration, 0, 21)
	for i := 21; i >= 1; i-- {
		ds = append(ds, time.Duration(i)*time.Millisecond)
	}

	if got := Percentile(ds[1:], 0.95); got != 19*time.Millisecond {
		t.Errorf("p95 of 1..20 ms = %s", got)
	}

	if got := Percentile(ds, 0.95); got != 20*time.Millisecond {
		t.Errorf("p95 of 1..21 ms = %s", got)
	}

	if got := wavg(100, 0, 300, 0); got != 100 {
		t.Errorf("wavg with no weight = %d", got)
	}

	if got := wavg(100, 1, 300, 3); got != 250 {
		t.Errorf("wavg = %d, want 250", got)
	}

	if w := Compute(nil, at); w.N != 0 || w.Success != 0 || w.HasTTFT || !w.Latest.IsZero() {
		t.Errorf("window of nothing = %+v", w)
	}

	if got := Rule(RuleInput{Window: Compute(nil, at), Streak: 9}); got != status.NoData {
		t.Errorf("no results = %s, want no data whatever the streak", got.Label())
	}
}

// The history is a ring per grain. A slot is reused a day (or 30, or 90)
// later; what it held must not be read as the new time's data, and buckets
// are cut at UTC boundaries wherever the caller's clock is.
func TestHistorySlotsDoNotAliasAndAreCutInUTC(t *testing.T) {
	h := NewHistory()
	at := time.Date(2026, 10, 4, 23, 59, 0, 0, time.UTC)

	h.AddMinute(1, Bucket{At: at, N: 10, OK: 9, P50: 100, P95: 200})

	if got := h.Span(1, Grain1m, at.Add(24*time.Hour), at.Add(24*time.Hour+time.Minute)); len(got) != 0 {
		t.Errorf("the same slot a day later returned %+v", got)
	}

	if got := h.Span(2, Grain1m, at, at.Add(time.Minute)); got != nil {
		t.Errorf("a monitor with no history returned %+v", got)
	}

	// One minute later it is the next UTC day: a new hour and a new day.
	ist := time.FixedZone("IST", 5*3600+1800)
	h.AddMinute(1, Bucket{At: at.Add(time.Minute).In(ist), N: 10, OK: 1})

	days := h.Span(1, Grain1d, at.Add(-24*time.Hour), at.Add(24*time.Hour))
	if len(days) != 2 || days[0].N != 10 || days[0].OK != 9 || days[1].OK != 1 ||
		!days[0].At.Equal(time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC)) || !days[1].At.Equal(time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("days = %+v, want the 4th and the 5th in UTC", days)
	}

	hours := h.Span(1, Grain1h, at.Add(-time.Hour), at.Add(time.Hour))
	if len(hours) != 2 || hours[0].P95 != 200 || hours[1].P95 != 0 {
		t.Fatalf("hours = %+v", hours)
	}

	// Writing the same minute again replaces it: the hour does not double.
	h.AddMinute(1, Bucket{At: at, N: 10, OK: 9, P50: 100, P95: 200})

	if got := h.Span(1, Grain1h, at.Add(-time.Hour), at); len(got) != 1 || got[0].N != 10 {
		t.Errorf("hour after the same minute twice = %+v", got)
	}

	// Sum skips monitors and times without data and adds the rest.
	h.AddMinute(3, Bucket{At: at, N: 30, OK: 30, P50: 300, P95: 600})

	sum := h.Sum([]uint32{1, 2, 3}, Grain1m, at.Add(-time.Minute), at.Add(time.Minute))
	if len(sum) != 1 || sum[0].N != 40 || sum[0].OK != 39 || sum[0].P95 != (200*9+600*30)/39 {
		t.Errorf("sum = %+v", sum)
	}

	if got := h.Sum(nil, Grain1d, at, at.Add(24*time.Hour)); got != nil {
		t.Errorf("sum over no monitors = %+v", got)
	}

	var seen int

	h.Since(Grain1m, at.Add(time.Minute), func(uint32, Bucket) { seen++ })

	if seen != 1 {
		t.Errorf("Since(next minute) saw %d buckets, want the one at or after it", seen)
	}
}

func TestCrowdLoadRestoresWithoutMarkingDirtyAndOldBucketsAreForgotten(t *testing.T) {
	c := NewCrowd()
	now := time.Date(2026, 10, 4, 12, 2, 0, 0, time.UTC)

	c.Load(1, now.Add(-10*time.Minute), 4)
	c.Load(1, now.Add(-9*24*time.Hour), 99)
	c.Add(1, 0, now) // nothing reported: nothing recorded

	if rows := c.Drain(now); len(rows) != 0 {
		t.Fatalf("restored buckets were written back: %+v", rows)
	}

	if v := c.View(1, now); v.LastHour != 4 || v.Peak != 4 || v.Hourly[23] != 4 || v.Spike {
		t.Errorf("view = %+v", v)
	}

	// A report into a restored bucket adds to it and is written as the total.
	c.Add(1, 2, now.Add(-10*time.Minute))

	rows := c.Drain(now)
	if len(rows) != 1 || rows[0].N != 6 || !rows[0].Bucket.Equal(time.Date(2026, 10, 4, 11, 50, 0, 0, time.UTC)) {
		t.Fatalf("drained %+v, want the 11:50 bucket at 6", rows)
	}

	// The nine-day-old bucket was dropped by that drain.
	c.mu.Lock()
	kept := len(c.buckets[1])
	c.mu.Unlock()

	if kept != 1 {
		t.Errorf("%d buckets kept, want 1: counts older than eight days are forgotten", kept)
	}

	// Exactly at the boundary: ten reports, three times the baseline.
	for _, tc := range []struct {
		last int
		base float64
		want bool
	}{{9, 0, false}, {10, 0, true}, {10, 3.34, false}, {30, 10, true}, {29, 10, false}} {
		if got := IsSpike(tc.last, tc.base); got != tc.want {
			t.Errorf("IsSpike(%d, %v) = %v", tc.last, tc.base, got)
		}
	}
}

func TestCheckNameSaysWhatWasCalled(t *testing.T) {
	tests := []struct {
		m    catalog.Monitor
		want string
	}{
		{catalog.Monitor{Mode: catalog.ModeInference, Name: "Claude Big", Target: "claude-big-1"}, "Claude Big"},
		{catalog.Monitor{Mode: catalog.ModeInference, Target: "claude-big-1"}, "claude-big-1"},
		{catalog.Monitor{Mode: catalog.ModeLiveness, Target: "whatever"}, "API endpoint check"},
		{catalog.Monitor{Mode: catalog.ModeHTTP, Target: "https://app.test/login?x=1"}, "app.test/login"},
		{catalog.Monitor{Mode: catalog.ModeHTTP, Target: "not a url"}, "not a url"},
	}

	for _, tc := range tests {
		if got := checkName(&tc.m); got != tc.want {
			t.Errorf("checkName(%+v) = %q, want %q", tc.m, got, tc.want)
		}
	}
}

// Scheduled maintenance on a provider's page is planned work, not a problem:
// the service is operational, the view says maintenance is running, and no
// incident opens.
func TestScheduledMaintenanceIsNotAProblem(t *testing.T) {
	f := newFixture(t)
	f.official("acme", probe.OfficialMaintenance, f.now.Add(-time.Hour))

	v := f.eng.Build(f.now).Service("acme")
	if v.Status != status.Operational || v.Official != status.Operational || !v.Maintenance {
		t.Fatalf("status %s, official %s, maintenance %v; want operational with maintenance noted", v.Status.Label(), v.Official.Label(), v.Maintenance)
	}

	if v.Open != nil {
		t.Fatalf("maintenance opened an incident: %+v", v.Open)
	}

	f.official("acme", probe.OfficialDegraded, f.now.Add(-time.Hour))

	if v := f.eng.Build(f.now).Service("acme"); v.Status != status.Degraded || v.Maintenance {
		t.Fatalf("a degraded page: status %s, maintenance %v", v.Status.Label(), v.Maintenance)
	}
}
