package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// gapsOf loads one reading of the cloud's page every two minutes over the last
// 25 hours, but for those that skip leaves out, and returns the gaps that a
// newly started site sees.
func gapsOf(t *testing.T, load func(f *sinceFixture, at time.Time)) []incident.Period {
	t.Helper()

	f := newSince(t)
	f.now = sinceStart.Add(48 * time.Hour)

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})

	for at := f.now.Add(-25 * time.Hour); at.Before(f.now); at = at.Add(2 * time.Minute) {
		load(f, at)
	}

	return f.eng.Build(f.now).Service("cloud").Gaps
}

func good(f *sinceFixture, at time.Time) {
	f.load("cloud", catalog.ModeOfficial, Grain1m, Bucket{At: at, N: 1, OK: 1})
}

func TestGapsAreTheTimeWithoutAReading(t *testing.T) {
	if got := gapsOf(t, good); len(got) != 0 {
		t.Errorf("a day read every two minutes has the gaps %v", got)
	}

	now := sinceStart.Add(48 * time.Hour)
	down, up := now.Add(-10*time.Hour), now.Add(-10*time.Hour+76*time.Minute)

	for name, load := range map[string]func(*sinceFixture, time.Time){
		"this site was down": func(f *sinceFixture, at time.Time) {
			if at.Before(down) || !at.Before(up) {
				good(f, at)
			}
		},
		// A failed fetch is timed. It is no reading of the page.
		"the page could not be read": func(f *sinceFixture, at time.Time) {
			if at.Before(down) || !at.Before(up) {
				good(f, at)

				return
			}

			f.load("cloud", catalog.ModeOfficial, Grain1m, Bucket{At: at, N: 1, T50: 10000, T95: 10000, T99: 10000})
		},
	} {
		got := gapsOf(t, load)
		if len(got) != 1 || !got[0].From.Equal(down.Add(-2*time.Minute)) || !got[0].To.Equal(up) {
			t.Errorf("%s: gaps %v, want one from %v to %v", name, got, down.Add(-2*time.Minute), up)
		}
	}

	// A page that was read and reported a problem was read: its rollup has no
	// good call and no latency.
	if got := gapsOf(t, func(f *sinceFixture, at time.Time) {
		f.load("cloud", catalog.ModeOfficial, Grain1m, Bucket{At: at, N: 1})
	}); len(got) != 0 {
		t.Errorf("a page that reports a problem all day leaves the gaps %v", got)
	}

	// Two missed readings are no gap.
	if got := gapsOf(t, func(f *sinceFixture, at time.Time) {
		if at.Before(down) || !at.Before(down.Add(5*time.Minute)) {
			good(f, at)
		}
	}); len(got) != 0 {
		t.Errorf("five minutes without a reading are the gaps %v", got)
	}
}

func TestTheTimeBeforeTheFirstReadingIsNoGap(t *testing.T) {
	f := newSince(t)
	st := operational()

	for range 5 {
		if got := f.read(st).Service("cloud").Gaps; len(got) != 0 {
			t.Fatalf("a service first read just now has the gaps %v", got)
		}
	}

	// Another check of ours fills a gap in the page's readings.
	at := sinceStart
	for ; at.Before(sinceStart.Add(time.Hour)); at = at.Add(5 * time.Minute) {
		f.result("acme", catalog.ModeInference, at, probe.OK, nil)
	}

	if got := f.eng.Build(at).Service("acme").Gaps; len(got) != 0 {
		t.Errorf("a service whose page we never read, and that we call, has the gaps %v", got)
	}
}

// A snapshot is built every ten seconds, and the gaps of each service are
// worked out from its last day. That day is read where it is: copying it was
// half of all the memory the site asked for.
func TestASnapshotDoesNotCopyADay(t *testing.T) {
	f := newSince(t)
	f.now = sinceStart.Add(48 * time.Hour)

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})

	for at := f.now.Add(-24 * time.Hour); at.Before(f.now); at = at.Add(2 * time.Minute) {
		good(f, at)
	}

	c := f.eng.o.Config.Get().Catalog
	s := c.Service("cloud")
	f.eng.Build(f.now)

	if n := testing.AllocsPerRun(20, func() { f.eng.gaps(c, s, f.now) }); n > 5 {
		t.Errorf("the gaps of one service take %v allocations", n)
	}
}
