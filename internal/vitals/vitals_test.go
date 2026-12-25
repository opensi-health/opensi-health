package vitals

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var noon = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

func files(t *testing.T, m map[string]string) string {
	t.Helper()

	dir := t.TempDir()

	for name, body := range m {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

func TestTheContainerSaysItsUseAndItsLimits(t *testing.T) {
	const mib = 1 << 20

	for name, c := range map[string]struct {
		files map[string]string
		want  reading
	}{
		"version 2": {map[string]string{
			"cpu.stat": "usage_usec 90000000\nuser_usec 1\nnr_throttled 4\n", "cpu.max": "15000 100000\n",
			"memory.current": "209715200\n", "memory.max": "262144000\n", "memory.stat": "anon 5\ninactive_file 62914560\n",
		}, reading{used: 90, cpuKnown: true, cores: 0.15, mem: 140 * mib, room: 250 * mib}},
		"no limit": {map[string]string{"cpu.stat": "usage_usec 1000000\n", "cpu.max": "max 100000\n", "memory.current": "1048576\n", "memory.max": "max\n"},
			reading{used: 1, cpuKnown: true, mem: mib}},
		"version 1": {map[string]string{
			"cpuacct/cpuacct.usage": "2000000000\n", "cpu/cpu.cfs_quota_us": "50000\n", "cpu/cpu.cfs_period_us": "100000\n",
			"memory/memory.usage_in_bytes": "3145728\n", "memory/memory.limit_in_bytes": "4194304\n", "memory/memory.stat": "total_inactive_file 1048576\n",
		}, reading{used: 2, cpuKnown: true, cores: 0.5, mem: 2 * mib, room: 4 * mib}},
		"version 1, no limit": {map[string]string{
			"cpuacct/cpuacct.usage": "2000000000\n", "cpu/cpu.cfs_quota_us": "-1\n", "cpu/cpu.cfs_period_us": "100000\n",
			"memory/memory.usage_in_bytes": "3145728\n", "memory/memory.limit_in_bytes": "9223372036854771712\n",
		}, reading{used: 2, cpuKnown: true, mem: 3 * mib}},
		"nothing":  {nil, reading{}},
		"nonsense": {map[string]string{"cpu.stat": "usage_usec soon", "memory.current": "-4"}, reading{}},
	} {
		if got := readGroups(files(t, c.files)); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}

	// Outside a container the process speaks for itself, with no limit.
	if r := container(); !r.cpuKnown || r.mem == 0 {
		t.Errorf("this process: %+v", r)
	}
}

// fed is a server whose container used cores[i] in minute i, of a limit.
func fed(limit float64, cores ...float64) (*Server, time.Time) {
	s, used, at := New(noon), 0.0, noon
	s.read = func() reading {
		return reading{used: used, cpuKnown: true, cores: limit, mem: 142 << 20, room: 250 << 20}
	}

	s.Sample(at)

	for _, c := range cores {
		at = at.Add(time.Minute)
		used += c * 60
		s.Sample(at)
	}

	return s, at
}

func many(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}

	return out
}

func TestTheProcessorIsMarkedOnlyWhenItStaysHigh(t *testing.T) {
	quiet := many(30, 0.03)

	for name, c := range map[string]struct {
		cores []float64
		limit float64
		high  bool
		since int // the minute it began
	}{
		"quiet":               {quiet, 0.15, false, 0},
		"one busy minute":     {append(quiet[:20:20], 0.15), 0.15, false, 0},
		"four busy minutes":   {many(4, 0.15), 0.15, false, 0},
		"busy from minute 21": {append(quiet[:20:20], many(40, 0.149)...), 0.15, true, 21},
		"a dip of a minute":   {append(append(quiet[:20:20], many(20, 0.15)...), append([]float64{0.05}, many(20, 0.15)...)...), 0.15, true, 21},
		"over for a while":    {append(many(30, 0.15), many(12, 0.02)...), 0.15, false, 0},
		"no limit":            {many(30, 3), 0, false, 0},
	} {
		s, now := fed(c.limit, c.cores...)

		p := s.View(now).Processor
		if !p.Known || p.High != c.high {
			t.Errorf("%s: %+v, want high %v", name, p, c.high)
		}

		if want := noon.Add(time.Duration(c.since) * time.Minute); c.high && !p.Since.Equal(want) {
			t.Errorf("%s: since %s, want %s", name, p.Since, want)
		}
	}

	// A sample that came late is spread over the time that passed.
	s, now := fed(0.15, 0.03)
	was := s.last.used
	s.read = func() reading { return reading{used: was + 18, cpuKnown: true, cores: 0.15} }
	s.Sample(now.Add(10 * time.Minute))

	if got := s.taken[1].cores; got < 0.0299 || got > 0.0301 {
		t.Errorf("a late sample counts %v cores, want 0.03", got)
	}

	// A counter that started over makes no sample.
	s.read = func() reading { return reading{used: 1, cpuKnown: true, cores: 0.15} }
	s.Sample(now.Add(11 * time.Minute))

	if len(s.taken) != 2 {
		t.Errorf("%d samples, want 2", len(s.taken))
	}

	// A day is kept and no more.
	s, now = fed(1, many(kept+50, 0.5)...)
	if len(s.taken) != kept || s.View(now).Processor.Share != 0.5 {
		t.Errorf("%d samples kept", len(s.taken))
	}
}

func TestMemoryIsMarkedNearItsLimit(t *testing.T) {
	s, now := fed(0.15, 0.03)

	m := s.View(now).Memory
	if !m.Known || m.High || m.Share < 0.56 || m.Share > 0.57 {
		t.Errorf("%+v", m)
	}

	s.read = func() reading { return reading{mem: 230 << 20, room: 250 << 20} }
	s.Sample(now)

	if m = s.View(now).Memory; !m.High {
		t.Errorf("%+v", m)
	}

	var none *Server
	if v := none.View(now); v.Processor.Known || v.Memory.Known {
		t.Errorf("no server: %+v", v)
	}
}

func TestPagesAreTimedAndNothingElse(t *testing.T) {
	s := New(noon)
	kind := ""
	h := s.Middleware(func() time.Time { return noon })(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", kind)
		_, _ = w.Write([]byte("x"))
	}))

	for _, c := range []struct{ method, kind string }{
		{"GET", "text/html; charset=utf-8"}, {"GET", "application/json"}, {"GET", "image/svg+xml"}, {"GET", ""}, {"POST", "text/html"}, {"HEAD", "text/html"},
	} {
		kind = c.kind
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(c.method, "/", nil))
	}

	if p := s.View(noon).Pages; p.Read != 1 || p.Half != 5*time.Millisecond || p.Slow {
		t.Errorf("%+v, want one quick page", p)
	}

	// Ninety-four quick, six slow: half within 30 ms, nineteen of twenty not.
	s = New(noon)
	for range 94 {
		s.pages.add(25*time.Millisecond, noon)
	}

	for range 6 {
		s.pages.add(2900*time.Millisecond, noon.Add(20*time.Minute))
	}

	now := noon.Add(30 * time.Minute)
	if p := s.View(now).Pages; p.Read != 100 || p.Half != 30*time.Millisecond || p.Most != 3*time.Second || !p.Slow || p.Over {
		t.Errorf("%+v", p)
	}

	// An hour later the quick ones are gone, then all of them.
	if p := s.View(noon.Add(61 * time.Minute)).Pages; p.Read != 6 || p.Slow {
		t.Errorf("%+v, want the six, too few to mark", p)
	}

	if p := s.View(noon.Add(3 * time.Hour)).Pages; p.Read != 0 {
		t.Errorf("%+v, want none", p)
	}

	s.pages.add(time.Minute, noon)

	if p := s.View(noon).Pages; !p.Over && p.Most > 3*time.Second {
		t.Errorf("%+v", p)
	}
}
