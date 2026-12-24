package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// otherMonitor stands for another service that was read all along, so that the
// stored rows reach back further than those of the service under test.
const otherMonitor uint32 = 999

var day40 = sinceStart.Truncate(24 * time.Hour).Add(40 * 24 * time.Hour)

// noGaps fails when the record or the last day of the cloud claims any.
func noGaps(t *testing.T, s *Snapshot) {
	t.Helper()

	v := s.Service("cloud")
	if len(v.Unread) != 0 || len(v.Gaps) != 0 {
		t.Errorf("claimed: record %v, last day %v", v.Unread, v.Gaps)
	}
}

// A status page at a new address has a monitor with no history. The incidents
// we hold of the service do not show that the new monitor missed anything.
func TestAChangedPageAddressIsNoGap(t *testing.T) {
	for name, age := range map[string]time.Duration{"at the first start": 30 * time.Hour, "at a restart": 2 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			f := newSince(t)
			now, changed := day40, day40.Add(-age)
			svc, mon := cloudID(f)

			f.eng.LoadIncidents([]incident.Incident{{
				ID: 1, ServiceID: svc, Severity: 2,
				StartedAt: now.Add(-14 * 24 * time.Hour), ResolvedAt: now.Add(-14*24*time.Hour + time.Hour),
			}})
			f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: changed.Truncate(time.Hour), N: 30, OK: 30})
			readEvery(f, later(changed, now.Add(-24*time.Hour)), now)

			if age > 24*time.Hour {
				from := now.Add(-72 * time.Hour)
				rows := append(minutesOf(otherMonitor, from, now), minutesOf(mon, changed, now)...)
				f.eng.LoadUnread(Unread{}, rows, from, now)
			} else {
				f.eng.LoadUnread(Unread{Since: now.Add(-20 * 24 * time.Hour)}, nil, time.Time{}, now)
			}

			noGaps(t, f.eng.Build(now))
		})
	}
}

// A service added between one and three days before the first start: its
// minute rows say when it was first read, not the start of that hour.
func TestAGapStartsNoEarlierThanAReading(t *testing.T) {
	f := newSince(t)
	now := day40
	_, mon := cloudID(f)
	added := now.Add(-55 * time.Hour).Add(40 * time.Minute)
	from := now.Add(-72 * time.Hour)

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: added.Truncate(time.Hour), N: 10, OK: 10})
	readEvery(f, now.Add(-24*time.Hour), now)
	f.eng.LoadUnread(Unread{}, append(minutesOf(otherMonitor, from, now), minutesOf(mon, added, now)...), from, now)

	noGaps(t, f.eng.Build(now))
}

// Where history holds only the hour or the day of the first reading, nothing
// before its end is claimed.
func TestOnlyTheHourOrDayOfAFirstReadingIsKnown(t *testing.T) {
	added := day40.Add(-55 * time.Hour)

	for grain, b := range map[string]struct {
		at, end time.Time
	}{
		Grain1h: {added, added.Add(time.Hour)},
		Grain1d: {added.Truncate(24 * time.Hour), added.Truncate(24 * time.Hour).Add(24 * time.Hour)},
	} {
		f := newSince(t)
		now := day40
		from := now.Add(-72 * time.Hour)

		f.load("cloud", catalog.ModeOfficial, grain, Bucket{At: b.at, N: 10, OK: 10})
		f.eng.LoadUnread(Unread{}, minutesOf(otherMonitor, from, now), from, now)

		got := f.eng.Build(now).Service("cloud").Unread
		if len(got) == 0 || got[0].From.Before(b.end) {
			t.Errorf("%s: gaps %v, want none before %v", grain, got, b.end)
		}
	}
}

// A gap in a service that is read every half hour or hour keeps its length
// once it is at the far edge of the last day.
func TestAGapOfARarelyReadServiceDoesNotShrink(t *testing.T) {
	for every, length := range map[time.Duration]time.Duration{
		2 * time.Minute: 4 * time.Hour, 30 * time.Minute: 2 * time.Hour, time.Hour: 4 * time.Hour,
	} {
		f := newSince(t)
		f.eng.o.Every = func(*catalog.Monitor) time.Duration { return every }
		down, up := day40, day40.Add(length)

		f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})

		var got time.Duration

		for now := down.Add(-24 * time.Hour); now.Before(down.Add(40 * time.Hour)); now = now.Add(time.Minute) {
			if now.Sub(down)%every == 0 && (!now.After(down) || !now.Before(up)) {
				good(f, now)
			}

			switch at := down.Add(-time.Hour); {
			case now.Before(at):
				continue
			case now.Equal(at):
				f.eng.LoadUnread(Unread{Since: down.Add(-48 * time.Hour)}, nil, time.Time{}, now)
			}

			d := incident.CoveredAll(f.eng.Build(now).Service("cloud").Unread)
			if d < got {
				t.Fatalf("every %s: the gap shrank from %s to %s at %v", every, got, d, now)
			}

			got = d
		}

		if got != length {
			t.Errorf("every %s: gap of %s, want %s", every, got, length)
		}
	}
}

// A service with no status page, read only by calls, keeps the middle of a
// silence of days.
func TestALongSilenceOfACalledServiceIsOneGap(t *testing.T) {
	f := newSince(t)
	f.eng.o.Simulated = func(*catalog.Monitor) bool { return false }

	s := f.eng.o.Config.Get().Catalog.Service("routed")
	m := viaMonitors(f.eng.o.Config.Get().Catalog, "routed")[0]
	down, up := day40, day40.Add(70*time.Hour)

	f.eng.History().Load(m.ID, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})

	var snap *Snapshot

	for now := down.Add(-2 * time.Hour); now.Before(up.Add(time.Hour)); now = now.Add(time.Minute) {
		if !now.After(down) || !now.Before(up) {
			f.eng.History().Load(m.ID, Grain1m, Bucket{At: now, N: 1, OK: 1})
		}

		if now.Equal(down.Add(-time.Hour)) {
			f.eng.LoadUnread(Unread{Since: down.Add(-48 * time.Hour)}, nil, time.Time{}, now)
		}

		snap = f.eng.Build(now)
	}

	var got []incident.Period
	if v := snap.Service("routed"); v != nil {
		got = v.Unread
	} else {
		got = f.eng.unread[s.ID]
	}

	if d := incident.Covered(got, down, up); len(got) == 0 || d != up.Sub(down) {
		t.Errorf("gaps %v cover %s of %s", got, d, up.Sub(down))
	}
}

// A restart after two days records the whole stop.
func TestAStopOfTwoDaysIsRecordedWhole(t *testing.T) {
	f := newSince(t)
	now := day40
	_, mon := cloudID(f)
	last := now.Add(-48 * time.Hour)

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})
	f.eng.LoadUnread(Unread{Since: sinceStart}, minutesOf(mon, last, last.Add(time.Minute)), last, now)

	s := f.eng.Build(now)
	spans(t, s.Unread, last, now)
	spans(t, s.Service("cloud").Unread, last, now)
}

// The record is read and written while it is computed.
func TestTheRecordIsSafeToReadWhileItIsWritten(t *testing.T) {
	f := newSince(t)
	now := day40

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})
	readEvery(f, now.Add(-24*time.Hour), now.Add(-time.Hour))
	f.eng.LoadUnread(Unread{Since: sinceStart}, nil, time.Time{}, now)

	done := make(chan struct{})

	go func() {
		defer close(done)

		for range 200 {
			_, changes := f.eng.DrainUnread()
			for _, c := range changes {
				incident.CoveredAll(c.Gaps)
			}

			f.eng.RestoreUnread(changes)

			if s := f.eng.Snapshot(); s != nil {
				incident.CoveredAll(s.Unread)
			}
		}
	}()

	for i := range 100 {
		f.eng.Build(now.Add(time.Duration(i) * time.Minute))
	}

	<-done
}
