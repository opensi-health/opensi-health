package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// readEvery loads one reading of the cloud's page every two minutes in
// [from, to).
func readEvery(f *sinceFixture, from, to time.Time) {
	for at := from; at.Before(to); at = at.Add(2 * time.Minute) {
		good(f, at)
	}
}

// minutesOf are the same readings as stored rows.
func minutesOf(id uint32, from, to time.Time) []Reading {
	var out []Reading

	for at := from; at.Before(to); at = at.Add(2 * time.Minute) {
		out = append(out, Reading{Monitor: id, Bucket: Bucket{At: at, N: 1, OK: 1}})
	}

	return out
}

func spans(t *testing.T, got []incident.Period, want ...time.Time) {
	t.Helper()

	if len(got) != len(want)/2 {
		t.Fatalf("gaps %v, want %d", got, len(want)/2)
	}

	for i, p := range got {
		if !p.From.Equal(want[2*i]) || !p.To.Equal(want[2*i+1]) {
			t.Errorf("gap %d is %v to %v, want %v to %v", i, p.From, p.To, want[2*i], want[2*i+1])
		}
	}
}

// cloudID is the key of the cloud's page monitor.
func cloudID(f *sinceFixture) (service, monitor uint32) {
	s := f.eng.o.Config.Get().Catalog.Service("cloud")

	return s.ID, s.Monitors[0].ID
}

// A gap that spans midnight stays in the record after it has left the last
// day.
func TestTheRecordKeepsAGapThatSpansMidnight(t *testing.T) {
	f := newSince(t)
	midnight := sinceStart.Truncate(24 * time.Hour).Add(48 * time.Hour)
	down, up := midnight.Add(-30*time.Minute), midnight.Add(90*time.Minute)
	svc, _ := cloudID(f)

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})
	f.load("cloud", catalog.ModeOfficial, Grain1d, Bucket{At: midnight.Add(-24 * time.Hour), N: 30, OK: 30})
	f.load("cloud", catalog.ModeOfficial, Grain1d, Bucket{At: midnight, N: 30, OK: 30})
	readEvery(f, midnight.Add(-20*time.Hour), down)
	f.eng.LoadUnread(Unread{Since: midnight.Add(-20 * time.Hour)}, nil, time.Time{}, down)

	now := up.Add(time.Hour)
	readEvery(f, up, now)

	snap := f.eng.Build(now)
	want := []time.Time{down.Add(-2 * time.Minute), up}
	spans(t, snap.Unread, want...)
	spans(t, snap.Service("cloud").Unread, want...)

	// Three days on, the last day holds no trace of it, and the record does.
	later := now.Add(72 * time.Hour)
	readEvery(f, later.Add(-25*time.Hour), later)

	snap = f.eng.Build(later)
	cloud := snap.Service("cloud")

	if len(cloud.Gaps) != 0 {
		t.Errorf("the last day has the gaps %v", cloud.Gaps)
	}

	if len(cloud.Unread) == 0 || !cloud.Unread[0].From.Equal(want[0]) || !cloud.Unread[0].To.Equal(want[1]) {
		t.Errorf("the record lost the gap: %v", cloud.Unread)
	}

	_, changes := f.eng.DrainUnread()
	ids := map[uint32]bool{}

	for _, ch := range changes {
		ids[ch.Service] = true
	}

	if !ids[svc] || !ids[AllServices] {
		t.Errorf("the changes to write are of %v", ids)
	}

	if _, again := f.eng.DrainUnread(); len(again) != 0 {
		t.Errorf("drained twice: %v", again)
	}

	f.eng.RestoreUnread(changes)

	if _, again := f.eng.DrainUnread(); len(again) != len(changes) {
		t.Errorf("after a failed write %d changes, want %d", len(again), len(changes))
	}
}

// A restart keeps what was stored, and adds the time the site was down.
func TestTheRecordSurvivesARestart(t *testing.T) {
	f := newSince(t)
	now := sinceStart.Truncate(24 * time.Hour).Add(10 * 24 * time.Hour)
	svc, _ := cloudID(f)

	old := incident.Period{From: now.Add(-5 * 24 * time.Hour), To: now.Add(-5*24*time.Hour + 3*time.Hour)}
	down, up := now.Add(-3*time.Hour), now.Add(-time.Hour)

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})
	readEvery(f, now.Add(-24*time.Hour), down)
	readEvery(f, up, now)

	f.eng.LoadUnread(Unread{Since: now.Add(-20 * 24 * time.Hour), Gaps: map[uint32][]incident.Period{
		svc: {old}, AllServices: {old},
	}}, nil, time.Time{}, now)

	snap := f.eng.Build(now)
	spans(t, snap.Unread, old.From, old.To, down.Add(-2*time.Minute), up)
	spans(t, snap.Service("cloud").Unread, old.From, old.To, down.Add(-2*time.Minute), up)
}

// When the record starts, the stored minutes reach further back than the
// history in memory.
func TestTheRecordStartsFromTheStoredMinutes(t *testing.T) {
	f := newSince(t)
	now := sinceStart.Truncate(24 * time.Hour).Add(10 * 24 * time.Hour)
	_, mon := cloudID(f)

	from := now.Add(-70 * time.Hour)
	down, up := now.Add(-60*time.Hour), now.Add(-55*time.Hour)
	rows := append(minutesOf(mon, from, down), minutesOf(mon, up, now)...)

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})
	readEvery(f, now.Add(-24*time.Hour), now)
	f.eng.LoadUnread(Unread{}, rows, now.Add(-72*time.Hour), now)

	snap := f.eng.Build(now)
	spans(t, snap.Unread, down.Add(-2*time.Minute), up)
	spans(t, snap.Service("cloud").Unread, down.Add(-2*time.Minute), up)

	if !snap.UnreadSince.Equal(from) {
		t.Errorf("the record starts %v, want %v", snap.UnreadSince, from)
	}
}

// The bar of a day with a figure of ours says how long of it we read nothing.
func TestADaysTipSaysHowLongWeReadNothing(t *testing.T) {
	f := newSince(t)
	midnight := sinceStart.Truncate(24 * time.Hour).Add(72 * time.Hour)
	now := midnight.Add(60 * time.Hour)
	acme := f.eng.o.Config.Get().Catalog.Service("acme").ID

	for _, day := range []time.Time{midnight.Add(-48 * time.Hour), midnight.Add(-24 * time.Hour), midnight} {
		f.load("acme", catalog.ModeInference, Grain1d, Bucket{At: day, N: 200, OK: 200})
	}

	for at := now.Add(-25 * time.Hour); at.Before(now); at = at.Add(2 * time.Minute) {
		f.load("acme", catalog.ModeInference, Grain1m, Bucket{At: at, N: 1, OK: 1})
	}

	f.eng.LoadUnread(Unread{Since: sinceStart, Gaps: map[uint32][]incident.Period{
		acme: {{From: midnight.Add(-30 * time.Minute), To: midnight.Add(90 * time.Minute)}},
	}}, nil, time.Time{}, now)

	tips := map[time.Time]string{}
	for _, d := range f.eng.Build(now).Service("acme").Days {
		tips[d.Date] = d.Tip
	}

	for day, note := range map[time.Time]string{midnight.Add(-24 * time.Hour): "no readings for 30 min", midnight: "no readings for 1 h 30 min"} {
		if got := tips[day]; !strings.HasSuffix(got, " · "+note) {
			t.Errorf("%s: tip %q, want it to end in %q", day.Format("2 Jan"), got, note)
		}
	}

	if got := tips[midnight.Add(-48*time.Hour)]; got == "" || strings.Contains(got, "readings") {
		t.Errorf("a day we read: tip %q", got)
	}
}

// No gap, no record; and nothing is recorded before the record is loaded.
func TestNothingIsRecordedWithoutAGapOrBeforeTheRecordIsLoaded(t *testing.T) {
	f := newSince(t)
	now := sinceStart.Add(48 * time.Hour)

	f.load("cloud", catalog.ModeOfficial, Grain1h, Bucket{At: sinceStart, N: 30, OK: 30})
	readEvery(f, now.Add(-25*time.Hour), now.Add(-10*time.Hour))

	if snap := f.eng.Build(now); len(snap.Unread) != 0 || len(snap.Service("cloud").Unread) != 0 {
		t.Errorf("recorded before the record was loaded: %v", snap.Unread)
	}

	readEvery(f, now.Add(-10*time.Hour), now)
	f.eng.LoadUnread(Unread{}, nil, time.Time{}, now)

	// Where the record starts is written although there is no gap, once.
	if since, changes := f.eng.DrainUnread(); !since.Equal(now) || len(changes) != 0 {
		t.Errorf("to write: since %v, changes %v", since, changes)
	}

	snap := f.eng.Build(now.Add(time.Minute))

	if since, _ := f.eng.DrainUnread(); !since.IsZero() {
		t.Errorf("written twice: %v", since)
	}

	if len(snap.Unread) != 0 || len(snap.Service("cloud").Unread) != 0 {
		t.Errorf("no gap, but the record holds %v and %v", snap.Unread, snap.Service("cloud").Unread)
	}

	for _, d := range snap.Service("cloud").Days {
		if strings.Contains(d.Tip, "no readings") {
			t.Errorf("tip %q", d.Tip)
		}
	}
}
