package incident

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// I122 in docs/INVARIANTS.md: the start, the end and the duration the pages
// give are the ones the vendor states for the people affected, else its
// posting times, which are called so. Our own readings stay as they were.
func TestI122AnIncidentTakesTheTimesOfTheVendorsRecord(t *testing.T) {
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h*60+m) * time.Minute) }
	now := at(20, 0)

	read := func(v Vendor) *Incident {
		i := &Incident{ServiceName: "Anthropic", Severity: status.Partial, StartedAt: at(15, 29), ResolvedAt: at(15, 59),
			Detail: Detail{Source: SourceOfficial, DurationSource: DurationPosted}}
		i.SetVendor(v, now)

		return i
	}

	posted := Vendor{Key: "p/1", Posted: at(15, 27), First: at(15, 27), Resolved: at(15, 58)}
	stated := posted
	stated.ImpactStart, stated.ImpactEnd = at(15, 8), at(15, 27)
	start := posted
	start.ImpactStart = at(15, 8)

	for _, c := range []struct {
		name             string
		v                Vendor
		from, to         time.Time
		lasted           time.Duration
		asPosted, isPost bool
	}{
		{"stated", stated, at(15, 8), at(15, 27), 19 * time.Minute, false, false},
		{"posted", posted, at(15, 27), at(15, 58), 31 * time.Minute, true, true},
		{"start stated", start, at(15, 8), at(15, 58), 50 * time.Minute, true, false},
		{"nothing said", Vendor{Key: "p/1"}, at(15, 29), at(15, 59), 30 * time.Minute, false, false},
	} {
		i := read(c.v)

		began, known := i.Began()
		if !known || !began.Equal(c.from) || !i.Ended().Equal(c.to) || i.ShownDuration(now) != c.lasted || i.AsPosted() != c.asPosted || i.StartPosted() != c.isPost {
			t.Errorf("%s: %v to %v, %v, as posted %v, start posted %v", c.name, began, i.Ended(), i.ShownDuration(now), i.AsPosted(), i.StartPosted())
		}

		if p := i.CountedSpans(now); len(p) != 1 || !p[0].From.Equal(c.from) || !p[0].To.Equal(c.to) {
			t.Errorf("%s: counts %v", c.name, p)
		}

		if !i.StartedAt.Equal(at(15, 29)) || !i.ResolvedAt.Equal(at(15, 59)) {
			t.Errorf("%s: our own readings changed", c.name)
		}
	}

	// One we measured ourselves keeps our times.
	measured := &Incident{Severity: status.Partial, StartedAt: at(15, 5), ResolvedAt: at(15, 31)}
	measured.SetVendor(stated, now)

	if began, _ := measured.Began(); !began.Equal(at(15, 5)) || !measured.Ended().Equal(at(15, 31)) || measured.ShownDuration(now) != 26*time.Minute {
		t.Errorf("a measured incident took the vendor's times: %v to %v", began, measured.Ended())
	}

	// An open one has no end, whatever the record says.
	open := &Incident{Severity: status.Partial, StartedAt: at(15, 29), Detail: Detail{Source: SourceOfficial}}
	open.SetVendor(start, now)

	if !open.Ended().IsZero() || open.ShownDuration(now) != now.Sub(at(15, 8)) {
		t.Errorf("open: ended %v, lasted %v", open.Ended(), open.ShownDuration(now))
	}

	// The same record again changes nothing, so nothing is saved again.
	if open.SetVendor(start, now) {
		t.Error("the same record counted as a change")
	}
}
