package busy

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"
)

//go:noinline
func burn(until time.Time) (x float64) {
	for time.Now().Before(until) {
		for i := range 1000 {
			x += math.Sqrt(float64(i))
		}
	}

	return x
}

func TestALookNamesTheFunctionThatTakesTheTime(t *testing.T) {
	go burn(time.Now().Add(1500 * time.Millisecond))

	lines, err := Look(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}

	for _, l := range lines {
		if strings.HasPrefix(l.Name, "busy.burn") {
			if l.Share < 0.5 {
				t.Errorf("burn has %.0f%% of the time, want most of it", 100*l.Share)
			}

			return
		}
	}

	t.Errorf("no line names burn: %v", lines)
}

func TestOnlyAUseThatStaysHighIsBusy(t *testing.T) {
	at := time.Date(2026, 12, 25, 13, 40, 0, 0, time.UTC)

	// share is the use in each half minute, of a processor.
	run := func(share func(i int) float64) (busy bool) {
		s := &spell{limit: 0.15, from: at.Add(settle)}
		used := time.Duration(0)

		for i := range 80 {
			used += time.Duration(share(i/2) * float64(every))

			if _, b := s.add(at.Add(time.Duration(i)*every), used); b {
				busy = true
			}
		}

		return busy
	}

	for name, c := range map[string]struct {
		share func(i int) float64
		want  bool
	}{
		"a quiet site":                 {func(int) float64 { return 0.04 }, false},
		"a busy start":                 {func(i int) float64 { return map[bool]float64{true: 0.15, false: 0.03}[i < 8] }, false},
		"half a minute at the limit":   {func(i int) float64 { return map[bool]float64{true: 0.15, false: 0.03}[i == 20] }, false},
		"a job that fills each minute": {func(i int) float64 { return map[bool]float64{true: 0.15, false: 0.08}[i%2 == 0] }, true},
	} {
		if got := run(c.share); got != c.want {
			t.Errorf("%s: busy = %v, want %v", name, got, c.want)
		}
	}
}

func TestTheLimitIsTheContainers(t *testing.T) {
	for in, want := range map[string]float64{
		"15000 100000\n": 0.15, "max 100000\n": 2, "-1\n 100000\n": 2, "": 2, " ": 2, "800000 100000": 2,
	} {
		if got := limitOf(in, 2); got != want {
			t.Errorf("limitOf(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestTheContainersPlaceInBothKindsOfTree(t *testing.T) {
	if v2, v1 := groups("12:memory:/docker/a\n4:cpu,cpuacct:/docker/b\n3:cpuset:/docker/c\n0::/system/d\n"); v2 != "/system/d" || v1 != "/docker/b" {
		t.Errorf("groups = %q, %q", v2, v1)
	}

	if v2, v1 := groups("0::/\n"); v2 != "/" || v1 != "/" {
		t.Errorf("groups = %q, %q", v2, v1)
	}

	if v2, v1 := groups(""); v2 != "/" || v1 != "/" {
		t.Errorf("without the file: %q, %q", v2, v1)
	}

	if l := Limit(); l <= 0 {
		t.Errorf("limit = %v", l)
	}
}

func TestAStackCountsOurFunctionsOnceAndOthersWhereTheyBegan(t *testing.T) {
	lines := top([]stack{
		{names: []string{"regexp.(*Regexp).doOnePass", module + "internal/cause.TakesBack", module + "internal/cause.TakesBack", module + "internal/engine.(*Engine).Step", "main.tick"}, n: 6},
		{names: []string{"runtime.scanobject", "runtime.gcDrain", "runtime.gcBgMarkWorker.func2", "runtime.gcBgMarkWorker"}, n: 3},
		{names: []string{"crypto/tls.(*Conn).Handshake", "net/http.(*persistConn).addTLS.func2"}, n: 1},
	}, 10)

	want := []Line{{"cause.TakesBack", 0.6}, {"engine.(*Engine).Step", 0.6}, {"main.tick", 0.6}, {collector, 0.3}, {"net/http.(*persistConn).addTLS.func2", 0.1}}
	if len(lines) != len(want) {
		t.Fatalf("lines = %v", lines)
	}

	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %v, want %v", i, lines[i], want[i])
		}
	}
}

func TestABrokenProfileIsAnErrorAndNoPanic(t *testing.T) {
	if _, err := read([]byte("no profile")); err == nil {
		t.Error("bytes that are no profile must be an error")
	}

	for _, b := range [][]byte{{0x12}, {0x12, 0xff, 0x01}, {0x0d, 1, 2, 3, 4}, {0x80}, {0x08, 0x80}} {
		if err := fields(b, func(uint64, uint64, []byte) error { return nil }); err == nil {
			t.Errorf("fields(%v) must be an error", b)
		}
	}
}

func TestNoReportBeforeTheFirstLook(t *testing.T) {
	var none *Watch
	if !none.Last().At.IsZero() || !(&Watch{}).Last().At.IsZero() {
		t.Error("a watch that has not looked has no report")
	}

	r := Report{Cores: 0.13, Limit: 0.15, Lines: []Line{{"engine.(*Engine).Step", 0.41}}}
	if got := r.String(); got != "busy: 13% of a processor of the 15% it may use, in engine.(*Engine).Step 41%" {
		t.Errorf("%q", got)
	}
}
