package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// asShown is the times an incident's page gives.
func asShown(i *Incident, now time.Time) (from, to time.Time, lasted time.Duration) {
	from, _ = i.Began()

	return from, i.Ended(), i.ShownDuration(now)
}

// I122 in docs/INVARIANTS.md: every time of an incident has one source. The
// vendor's list adds only what the reading of its status did not give, and
// what is shown is what is counted.
func TestI122EveryTimeHasOneSource(t *testing.T) {
	now := at(600)
	full := Vendor{Key: "p/1", Posted: at(0), First: at(0), Resolved: at(60), ImpactStart: at(-20), ImpactEnd: at(-1)}
	noWindow := Vendor{Key: "p/1", Posted: at(0), First: at(0), Resolved: at(60)}

	page := func(change func(*Incident)) *Incident {
		i := &Incident{ServiceName: "Acme", Severity: status.Partial, StartedAt: at(2), ResolvedAt: at(63),
			Detail: Detail{Source: SourceOfficial, OfficialTitle: "API errors", VendorStarted: at(0), MinSuccess: 1, DurationSource: DurationRead}}
		if change != nil {
			change(i)
		}

		return i
	}

	for name, c := range map[string]struct {
		i          *Incident
		v          Vendor
		from, to   time.Time
		lasted     time.Duration
		endIsOurs  bool
		fromList   bool
		startPost  bool
		durationIs string
	}{
		"the window its list states":                    {page(nil), full, at(-20), at(-1), 19 * time.Minute, false, true, false, ""},
		"the end of its list, where the page gave none": {page(nil), noWindow, at(0), at(60), time.Hour, false, true, true, asPostedLabel},
		// I106: the end that was read is checked against the updates.
		"the end that was read stays": {page(func(i *Incident) {
			i.ResolvedAt, i.Detail.OfficialResolvedAt, i.Detail.DurationSource = at(50), at(50), DurationPosted
		}), noWindow, at(0), at(50), 50 * time.Minute, false, false, true, asPostedLabel},
		"the window that was read stays": {page(func(i *Incident) {
			i.Detail.OfficialResolvedAt, i.Detail.DurationSource = at(50), DurationImpact
			i.Detail.ImpactStart, i.Detail.ImpactEnd = at(1), at(31)
		}), full, at(1), at(31), 30 * time.Minute, false, false, false, ""},
		// The record is open still, or its updates say it was not over: no
		// end is taken from it.
		"a record with no end": {page(nil), Vendor{Key: "p/1", Posted: at(0), First: at(0)}, at(0), at(63), 63 * time.Minute, true, false, true, ""},
		// I101: a start the provider dated back.
		"dated back": {page(func(i *Incident) { i.Detail.VendorStarted = at(-90) }), Vendor{Key: "p/1", Posted: at(-90), First: at(0), Resolved: at(60)},
			at(-90), at(60), 150 * time.Minute, false, true, false, asPostedLabel},
		// I106: no start is later than the first post.
		"a start after the first post": {page(func(i *Incident) { i.Detail.VendorStarted = at(1) }), noWindow, at(0), at(60), time.Hour, false, true, true, asPostedLabel},
		"no start was read":            {page(func(i *Incident) { i.Detail.VendorStarted = time.Time{} }), noWindow, at(0), at(60), time.Hour, false, true, true, asPostedLabel},
		// A part of the page showed it to us before the vendor posted.
		"we read it first":                      {page(func(i *Incident) { i.StartedAt, i.Detail.VendorStarted = at(-5), at(0) }), noWindow, at(-5), at(60), 65 * time.Minute, false, true, false, ""},
		"a window that begins after we read it": {page(func(i *Incident) { i.StartedAt = at(-30) }), full, at(-30), at(60), 90 * time.Minute, false, true, false, ""},
		// I103 and I106: the time it was closed is not counted.
		"opened again": {page(func(i *Incident) {
			i.Detail.Periods, i.Detail.ReopenedAt = []Period{{at(0), at(20)}}, at(50)
		}), full, at(0), at(63), 33 * time.Minute, true, false, false, ""},
		"opened again by its list alone": {page(nil), func() Vendor { v := full; v.Reopened = true; return v }(), at(0), at(63), 63 * time.Minute, true, false, false, ""},
		// I47: a long-running event keeps the provider's start.
		"long-running": {page(func(i *Incident) { i.Detail.LongRunning = true }), full, at(0), at(63), 63 * time.Minute, true, false, false, ""},
	} {
		before := *c.i
		c.i.SetVendor(c.v, now)

		from, to, lasted := asShown(c.i, now)
		if !from.Equal(c.from) || !to.Equal(c.to) || lasted != c.lasted {
			t.Errorf("%s: %v to %v, %v; want %v to %v, %v", name, from, to, lasted, c.from, c.to, c.lasted)
		}

		if c.i.EndIsOurs() != c.endIsOurs || c.i.TimesListed() != c.fromList || c.i.StartPosted() != c.startPost || c.i.DurationLabel() != c.durationIs {
			t.Errorf("%s: end is ours %v, from the list %v, posted %v, label %q", name, c.i.EndIsOurs(), c.i.TimesListed(), c.i.StartPosted(), c.i.DurationLabel())
		}

		// What is counted is what is shown.
		if d := c.i.Duration(now); d != lasted {
			t.Errorf("%s: shown as %v and counted as %v", name, lasted, d)
		}

		if says := strings.Contains(c.i.Summary, "The end is our own reading."); c.i.Summary != "" && says != c.endIsOurs {
			t.Errorf("%s: %s", name, c.i.Summary)
		}

		if !c.i.StartedAt.Equal(before.StartedAt) || !c.i.ResolvedAt.Equal(before.ResolvedAt) || len(c.i.Detail.Timeline) != len(before.Detail.Timeline) {
			t.Errorf("%s: our own readings changed", name)
		}
	}

	// I46: one already open when we started watching counts from our reading.
	i := page(func(i *Incident) { i.Detail.AlreadyOpen = true })
	i.SetVendor(full, now)

	if from, to, _ := asShown(i, now); !from.Equal(at(0)) || !to.Equal(at(63)) || i.Duration(now) != 61*time.Minute {
		t.Errorf("already open: %v to %v, counts %v", from, to, i.Duration(now))
	}

	// A time ahead of our clock is not taken.
	i = page(nil)
	i.SetVendor(Vendor{Key: "p/1", Resolved: at(700)}, now)

	if !i.Ended().Equal(at(63)) {
		t.Errorf("an end that has not come yet was taken: %v", i.Ended())
	}
}

// I102: while the page lists it, an incident is open, whatever its parts
// show and whatever the vendor's list says of its end. Its own end then
// stands. I103: opened again, it takes nothing of the first close.
func TestI122ARecordEndsNothing(t *testing.T) {
	m := NewManager()
	a := note("a", "API errors", probe.OfficialPartial, at(-3))

	opened := only(t, run(m, 0, 2, read(status.Partial, a)), Opened)
	if len(opened) != 1 {
		t.Fatalf("%d opened", len(opened))
	}

	id := opened[0].ID
	closed := Vendor{Key: "p/a", Posted: at(-3), First: at(-3), Resolved: at(4), ImpactStart: at(-10), ImpactEnd: at(-2)}

	live, ok := m.SetVendor(id, closed, at(5))
	if !ok || !live.Open() || !live.Ended().IsZero() || live.ShownDuration(at(5)) != 15*time.Minute {
		t.Fatalf("held %v, open %v, lasted %v", ok, live.Open(), live.ShownDuration(at(5)))
	}

	green := read(status.Operational, a)
	for _, e := range run(m, 6, 25, green) {
		if e.Kind == Resolved || !e.Incident.Open() {
			t.Fatalf("a green part ended it: %+v", e)
		}
	}

	// The page drops it and gives its end.
	over := read(status.Operational)
	over.Ended = []EndedNotice{{Ended: probe.Ended{ID: "a", Title: "API errors", Started: at(-3), End: at(26)}}}

	ended := only(t, run(m, 27, 40, over), Resolved)
	if len(ended) != 1 || !ended[0].ResolvedAt.Equal(at(26)) || ended[0].Detail.Vendor == nil {
		t.Fatalf("%d ended: %+v", len(ended), ended)
	}

	again := run(m, 50, 53, read(status.Partial, a))
	if len(again) == 0 {
		t.Fatal("it was not opened again")
	}

	inc := again[len(again)-1].Incident
	if inc.ID != id || !inc.Open() || len(inc.Detail.Periods) != 1 || inc.TimesListed() {
		t.Errorf("opened again as %d (open %v) with %d earlier periods, times from the list %v", inc.ID, inc.Open(), len(inc.Detail.Periods), inc.TimesListed())
	}

	if from := inc.Detail.Periods[0].From; !from.Equal(at(-3)) {
		t.Errorf("the first period starts at %v, which its page did not say", from)
	}
}

// The texts of a stored incident are written again only where a time in them
// is another one now, and a record can be taken off again.
func TestI122AStoredTextStaysWhereNoTimeChanges(t *testing.T) {
	i := &Incident{ServiceName: "Acme", Severity: status.Partial, StartedAt: at(2), ResolvedAt: at(60), Summary: "As it was stored.",
		Detail: Detail{Source: SourceOfficial, OfficialTitle: "API errors", VendorStarted: at(0), OfficialResolvedAt: at(60), DurationSource: DurationPosted, MinSuccess: 1}}

	if !i.SetVendor(Vendor{Key: "p/1", Posted: at(0), First: at(0), Resolved: at(60)}, at(90)) || i.Summary != "As it was stored." {
		t.Errorf("summary %q", i.Summary)
	}

	stated := Vendor{Key: "p/1", Posted: at(0), First: at(0), Resolved: at(60), ImpactStart: at(-9), ImpactEnd: at(30)}
	if !i.SetVendor(stated, at(90)) || !strings.Contains(i.Summary, "The incident lasted 39 min.") {
		t.Errorf("summary %q", i.Summary)
	}

	if !i.SetVendor(Vendor{}, at(90)) || i.Detail.Vendor != nil || i.SetVendor(Vendor{}, at(90)) {
		t.Errorf("the record stayed: %+v", i.Detail.Vendor)
	}

	// The words of one we measured never change by it.
	own := &Incident{ServiceName: "Acme", Severity: status.Major, StartedAt: at(2), ResolvedAt: at(60), Summary: "Ours."}
	if !own.SetVendor(stated, at(90)) || own.Summary != "Ours." || own.TimesListed() || own.StartRead() || own.EndIsOurs() {
		t.Errorf("a measured one: %q", own.Summary)
	}
}

// A window that was read with the status is held to the same rules as one
// the list states: the start, the end, the length and the time counted come
// from one decision.
func TestI122AWindowThatCannotBeTheIncidentsIsNotShownInPart(t *testing.T) {
	now := at(600)

	for name, change := range map[string]func(*Incident){
		"begins after we read it": func(i *Incident) {},
		"already open": func(i *Incident) {
			i.Detail.AlreadyOpen = true
			i.Detail.ImpactStart = at(-10)
		},
		"long-running": func(i *Incident) {
			i.Detail.LongRunning = true
			i.Detail.ImpactStart = at(-10)
		},
	} {
		i := &Incident{ServiceName: "Acme", Severity: status.Partial, StartedAt: at(2), ResolvedAt: at(63),
			Detail: Detail{Source: SourceOfficial, VendorStarted: at(0), OfficialResolvedAt: at(63), DurationSource: DurationImpact,
				ImpactStart: at(10), ImpactEnd: at(40), MinSuccess: 1}}
		change(i)

		from, to, lasted := asShown(i, now)
		if !from.Equal(at(0)) || !to.Equal(at(63)) || lasted != 63*time.Minute {
			t.Errorf("%s: %v to %v, %v", name, from, to, lasted)
		}

		want := 63 * time.Minute
		if i.Detail.AlreadyOpen {
			want = 61 * time.Minute // from our first reading
		}

		if d := i.Duration(now); d != want {
			t.Errorf("%s: counted %v, want %v", name, d, want)
		}
	}
}
