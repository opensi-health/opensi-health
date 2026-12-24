package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

var histAt = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

func timed(at time.Time) Bucket {
	return Bucket{At: at, N: 6, OK: 5, P50: 100, P95: 200, T50: 300, T95: 400, T99: 500}
}

func one(t *testing.T, h *History, grain string, at time.Time, span time.Duration) Bucket {
	t.Helper()

	bs := h.Span(1, grain, at, at.Add(span))
	if len(bs) != 1 {
		t.Fatalf("%s: %d buckets, want 1", grain, len(bs))
	}

	return bs[0]
}

// What goes in comes out, whether or not there are speed figures, and whether
// the monitor has few of them or many.
func TestABucketComesBackAsItWentIn(t *testing.T) {
	h := NewHistory()
	bare := Bucket{At: histAt.Add(time.Minute), N: 3, OK: 2}

	h.Load(1, Grain1m, timed(histAt))
	h.Load(1, Grain1m, bare)

	for _, want := range []Bucket{timed(histAt), bare} {
		if got := one(t, h, Grain1m, want.At, time.Minute); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}

	if s := h.m[1].minute; s.speed != nil || len(s.few) != 1 {
		t.Errorf("one timed bucket is held as %d in an array and %d apart", len(s.speed), len(s.few))
	}

	n := MinuteSlots / 4
	for i := range n {
		h.Load(1, Grain1m, timed(histAt.Add(time.Duration(i)*time.Minute)))
	}

	for i := range n {
		at := histAt.Add(time.Duration(i) * time.Minute)
		if got := one(t, h, Grain1m, at, time.Minute); got != timed(at) {
			t.Fatalf("minute %d: %+v", i, got)
		}
	}

	if s := h.m[1].minute; s.speed == nil || s.few != nil {
		t.Errorf("a monitor timed in %d slots has no array", n)
	}
}

// A slot is used again after a day. What it held must not show through.
func TestASlotUsedAgainKeepsNoOldSpeed(t *testing.T) {
	for name, filled := range map[string]int{"few figures": 1, "many figures": MinuteSlots / 4} {
		h := NewHistory()

		for i := range filled {
			h.Load(1, Grain1m, timed(histAt.Add(time.Duration(i)*time.Minute)))
		}

		later := Bucket{At: histAt.Add(MinuteSlots * time.Minute), N: 1, OK: 1}
		h.Load(1, Grain1m, later)

		if got := one(t, h, Grain1m, later.At, time.Minute); got != later {
			t.Errorf("%s: %+v, want %+v", name, got, later)
		}

		if old := h.Span(1, Grain1m, histAt, histAt.Add(time.Minute)); len(old) != 0 {
			t.Errorf("%s: the old minute is still there: %+v", name, old)
		}
	}
}

func TestAMonitorWithoutSpeedFiguresHoldsNoneAndReadsTheSame(t *testing.T) {
	h := NewHistory()

	for i := range 180 {
		h.AddMinute(1, Bucket{At: histAt.Add(time.Duration(i) * time.Minute), N: 1, OK: 1})
	}

	mh := h.m[1]
	for _, s := range []*series{mh.minute, mh.hour, mh.day} {
		if s.speed != nil || s.few != nil {
			t.Errorf("%s: speed figures are held for a monitor that has none", s.grain)
		}
	}

	from, to := h.Earliest(1, func(Bucket) bool { return true })
	if !from.Equal(histAt) || !to.Equal(histAt.Add(time.Minute)) {
		t.Errorf("earliest = %s to %s", from, to)
	}

	var n uint32

	h.Each(Grain1h, func(_ uint32, b Bucket) { n += b.N })

	if n != 180 {
		t.Errorf("the hours hold %d checks, want 180", n)
	}

	// An hour row that lagged behind its minutes is rebuilt from them.
	h.Load(1, Grain1h, Bucket{At: histAt.Add(2 * time.Hour), N: 1, OK: 1})
	h.Reconcile(histAt.Add(3 * time.Hour))

	if got := one(t, h, Grain1h, histAt.Add(2*time.Hour), time.Hour); got.N != 60 || got.OK != 60 {
		t.Errorf("after reconciling: %+v", got)
	}

	if got := one(t, h, Grain1d, histAt.Truncate(24*time.Hour), 24*time.Hour); got.N != 180 || got.OK != 180 {
		t.Errorf("the day after reconciling: %+v", got)
	}
}

// Only a failed fetch of a status page is timed, and that time is what tells
// it from a read. The history has to keep it, in the hour and the day too.
func TestAFailedFetchOfAStatusPageStaysTellableFromARead(t *testing.T) {
	h := NewHistory()
	m := &catalog.Monitor{ID: 1, Mode: catalog.ModeOfficial}

	h.AddMinute(1, Bucket{At: histAt, N: 1, T50: 900, T95: 900, T99: 900})

	for grain, span := range map[string]time.Duration{Grain1m: time.Minute, Grain1h: time.Hour, Grain1d: 24 * time.Hour} {
		if b := one(t, h, grain, histAt.Truncate(span), span); bucketReads(m, b) {
			t.Errorf("%s: a failed fetch reads as a reading: %+v", grain, b)
		}
	}

	if from, _ := h.Earliest(1, func(b Bucket) bool { return bucketReads(m, b) }); !from.IsZero() {
		t.Errorf("watched since %s on a failed fetch alone", from)
	}
}
