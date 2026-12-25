package engine

import (
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

const sharedPage = `
- slug: maker
  name: Maker
  category: llm-api
  official: { format: statuspage, url: "https://status.maker.example/api/v2/summary.json", components: ["API"] }
- slug: tool
  name: Tool
  category: coding
  official: { format: statuspage, url: "https://status.maker.example/api/v2/summary.json#component=Tool", owner: Maker }
`

func sharedFixture(t *testing.T) *fixture {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(testCost)}, "catalog/c.yaml": {Data: []byte(sharedPage)},
	}, Kinds: map[string]bool{"official": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	f := &fixture{t: t, b: b, now: time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC), fired: map[string]int{}}
	f.eng = New(Options{
		Config: config.Static(b), Region: "bom", Getenv: func(string) string { return "" },
		Heartbeat:  func() time.Time { return f.now },
		OnIncident: func(ev incident.Event) { f.events = append(f.events, ev) },
	})

	return f
}

// I120 and I123 in docs/INVARIANTS.md: the incidents of two services that are
// one incident of their vendor carry one record, and putting it on them is
// no event: it opens, closes and alerts nothing and changes no status.
func TestI120OneRecordIsPutOnEveryServicesIncident(t *testing.T) {
	f := sharedFixture(t)
	started := f.now.Add(2 * time.Minute)

	for range 6 {
		for _, slug := range []string{"maker", "tool"} {
			f.official(slug, probe.OfficialPartial, started)
		}

		f.minute()
	}

	s := f.eng.Snapshot()
	if len(s.Incidents) != 2 || !s.Incidents[0].Open() || !s.Incidents[1].Open() {
		t.Fatalf("%d incidents, want two open ones", len(s.Incidents))
	}

	events, was := len(f.events), s.Service("maker").Status

	book := &vendor.Book{}
	rec := vendor.Incident{
		Page: "status.maker.example", VendorID: "x1", URL: "https://status.maker.example/incidents/x1", Title: "Elevated errors",
		Parts: []string{"API", "Tool"}, PostedAt: started, Updates: []vendor.Update{{At: started, State: "investigating", Text: "We are looking."}},
		FirstReadAt: f.now, ReadAt: f.now,
	}
	book.Put([]vendor.Incident{rec})

	if n := f.eng.ApplyVendor(book, f.now, nil); n != 2 {
		t.Fatalf("the record is put on %d incidents, want 2", n)
	}

	if n := f.eng.ApplyVendor(book, f.now, nil); n != 0 {
		t.Errorf("the same record again changed %d incidents", n)
	}

	// It is on the live copies too: the next minutes and the end keep it.
	for range 12 {
		for _, slug := range []string{"maker", "tool"} {
			f.official(slug, probe.OfficialOperational, time.Time{})
		}

		f.minute()
	}

	s = f.eng.Snapshot()

	for _, inc := range s.Incidents {
		if inc.Open() || inc.Detail.Vendor == nil || inc.Detail.Vendor.Key != "status.maker.example/x1" {
			t.Errorf("%s: open %v, record %+v", inc.Service, inc.Open(), inc.Detail.Vendor)
		}
	}

	closed := len(f.events)

	// The vendor closes it and says when people were affected.
	rec.ResolvedAt, rec.ImpactStart, rec.ImpactEnd = started.Add(9*time.Minute), started.Add(-20*time.Minute), started.Add(-2*time.Minute)
	rec.ReadAt = f.now
	book.Put([]vendor.Incident{rec})
	f.eng.ApplyVendor(book, f.now, nil)

	s = f.eng.Build(f.now.Add(time.Minute))

	for _, inc := range s.Incidents {
		if inc.ShownDuration(f.now) != 18*time.Minute || inc.AsPosted() {
			t.Errorf("%s: shown as %v, as posted %v; want the 18 minutes the vendor states", inc.Service, inc.ShownDuration(f.now), inc.AsPosted())
		}
	}

	if len(f.events) != closed || closed < events {
		t.Errorf("putting the record on made %d events", len(f.events)-closed)
	}

	if was == s.Service("maker").Status {
		t.Errorf("the status stayed %v after the page went quiet", was)
	}
}

// The incident of a service whose part of the page the vendor does not list
// is not tied to a record that names other parts only.
func TestARecordOfAnotherPartIsNotTheServices(t *testing.T) {
	f := sharedFixture(t)
	started := f.now.Add(2 * time.Minute)

	for range 6 {
		f.official("maker", probe.OfficialPartial, started)
		f.official("tool", probe.OfficialOperational, time.Time{})
		f.minute()
	}

	book := &vendor.Book{}
	book.Put([]vendor.Incident{{Page: "status.maker.example", VendorID: "x2", Title: "Elevated errors", Parts: []string{"Tool"},
		PostedAt: started, FirstReadAt: f.now, ReadAt: f.now}})

	if n := f.eng.ApplyVendor(book, f.now, nil); n != 0 {
		t.Errorf("a record of another part was put on %d incidents", n)
	}
}

// listedPage ingests a reading of the maker's page that lists incidents.
func (f *fixture) listedPage(state string, notices []probe.Notice, ended ...probe.Ended) {
	m := f.monitor("maker", catalog.ModeOfficial, "")
	st := probe.OfficialState{State: state, Listed: true, Notices: probe.PackNotices(notices), Ended: probe.PackEnded(ended)}

	if len(notices) > 0 {
		st.IncidentTitle, st.IncidentStarted = notices[0].Title, notices[0].Started
	}

	f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &st})
}

// I120 in docs/INVARIANTS.md: an incident takes the record of the id the page
// gives it, not one with the same title and start, and lets go of one that
// was found before the id was known. What is saved is the incident as it is.
func TestI120TheIDOfThePageFindsTheRecord(t *testing.T) {
	f := sharedFixture(t)
	started := f.now.Add(2 * time.Minute)
	two := []probe.Notice{
		{ID: "a", Title: "Elevated errors", State: probe.OfficialPartial, Started: started},
		{ID: "b", Title: "Elevated errors", State: probe.OfficialDegraded, Started: started},
	}

	for range 6 {
		f.listedPage(probe.OfficialPartial, two)
		f.minute()
	}

	rec := func(id string) vendor.Incident {
		return vendor.Incident{Page: "status.maker.example", VendorID: id, Title: "Elevated errors", Parts: []string{"API"},
			PostedAt: started, Updates: []vendor.Update{{At: started, State: "investigating", Text: "Looking."}}, FirstReadAt: f.now, ReadAt: f.now}
	}

	book := &vendor.Book{}
	book.Put([]vendor.Incident{rec("b"), rec("c")})

	saved := map[string]string{}
	save := func(i incident.Incident) {
		if saved[i.Detail.VendorID] = ""; i.Detail.Vendor != nil {
			saved[i.Detail.VendorID] = i.Detail.Vendor.Key
		}
	}

	if n := f.eng.ApplyVendor(book, f.now, save); n != 1 || saved["b"] != "status.maker.example/b" {
		t.Fatalf("%d incidents changed: %v; want b's alone", n, saved)
	}

	book.Put([]vendor.Incident{rec("a")})

	if n := f.eng.ApplyVendor(book, f.now, save); n != 1 || saved["a"] != "status.maker.example/a" {
		t.Errorf("%d incidents changed: %v", n, saved)
	}

	for _, inc := range f.eng.Build(f.now).Incidents {
		if inc.Detail.Vendor == nil || inc.Detail.Vendor.Key != "status.maker.example/"+inc.Detail.VendorID {
			t.Errorf("%s has the record %+v", inc.Detail.VendorID, inc.Detail.Vendor)
		}
	}
}

// Rows as the version before this one stored them: the first run with the
// vendors' records opens, closes and alerts nothing, changes no text whose
// times stay, and leaves what we read as it was. A record goes to one
// incident of a service where no id tells which.
func TestI120AnUpgradeOpensClosesAndAlertsNothing(t *testing.T) {
	f := sharedFixture(t)
	svc := f.b.Catalog.Service("maker")
	day := f.now.Add(-48 * time.Hour)
	at := func(m int) time.Time { return day.Add(time.Duration(m) * time.Minute) }

	mk := func(id uint64, vendorID, title string, from, to time.Time, d incident.Detail) incident.Incident {
		d.Source, d.OfficialTitle, d.VendorID, d.MinSuccess = incident.SourceOfficial, title, vendorID, 1
		d.Timeline = []incident.Entry{{At: from, Text: "As it was read.", Tone: incident.ToneBad}}
		i := incident.Incident{ID: id, ServiceID: svc.ID, Service: svc.Slug, ServiceName: svc.Name, Severity: status.Partial, StartedAt: from, ResolvedAt: to, OfficialStartedAt: from, Detail: d, Summary: "Stored text."}

		if to.IsZero() {
			i.Current = i.Severity
		}

		return i
	}

	open := f.now.Add(-30 * time.Minute)
	stored := []incident.Incident{
		mk(1, "live", "Slow answers", open, time.Time{}, incident.Detail{VendorStarted: open.Add(-time.Minute)}),
		mk(2, "x1", "API errors", at(2), at(62), incident.Detail{VendorStarted: at(0), OfficialResolvedAt: at(62), DurationSource: incident.DurationPosted}),
		mk(3, "", "Login fails", at(202), at(210), incident.Detail{VendorStarted: at(200), DurationSource: incident.DurationPosted}),
		mk(4, "", "Login fails", at(215), at(262), incident.Detail{VendorStarted: at(200), DurationSource: incident.DurationPosted}),
		mk(5, "z9", "Not in the list", at(302), at(320), incident.Detail{VendorStarted: at(300), OfficialResolvedAt: at(320), DurationSource: incident.DurationPosted}),
	}

	if n := len(f.eng.LoadIncidents(stored)); n != 0 {
		t.Fatalf("loading changed %d stored incidents", n)
	}

	post := func(from, to time.Time) (time.Time, time.Time, []vendor.Update) {
		ups := []vendor.Update{{At: from, State: "investigating", Text: "Looking."}}
		if !to.IsZero() {
			ups = append(ups, vendor.Update{At: to, State: "resolved", Text: "Over."})
		}

		return from, to, ups
	}

	rec := func(id, title string, from, to time.Time) vendor.Incident {
		i := vendor.Incident{Page: "status.maker.example", VendorID: id, Title: title, Parts: []string{"API"}, FirstReadAt: f.now, ReadAt: f.now}
		i.PostedAt, i.ResolvedAt, i.Updates = post(from, to)

		return i
	}

	book := &vendor.Book{}
	book.Put([]vendor.Incident{
		rec("live", "Slow answers", open.Add(-time.Minute), time.Time{}), rec("x1", "API errors", at(0), at(62)),
		rec("y1", "Login fails", at(200), at(262)),
	})

	byID := map[uint64]incident.Incident{}
	save := func(i incident.Incident) { byID[i.ID] = i }

	f.listedPage(probe.OfficialPartial, []probe.Notice{{ID: "live", Title: "Slow answers", State: probe.OfficialPartial, Started: open.Add(-time.Minute)}})
	f.eng.ApplyVendor(book, f.now, save)

	for range 15 {
		f.listedPage(probe.OfficialPartial, []probe.Notice{{ID: "live", Title: "Slow answers", State: probe.OfficialPartial, Started: open.Add(-time.Minute)}})
		f.minute()
		f.eng.ApplyVendor(book, f.now, save)
	}

	for _, ev := range f.events {
		if !ev.Silent() || ev.Kind == incident.Opened || ev.Kind == incident.Resolved {
			t.Errorf("the upgrade made the event %s of %d", ev.Kind, ev.Incident.ID)
		}
	}

	s := f.eng.Build(f.now)
	if len(s.Incidents) != len(stored) {
		t.Fatalf("%d incidents, want %d", len(s.Incidents), len(stored))
	}

	for _, was := range stored {
		now := s.Incident(was.ID)
		if now.Open() != was.Open() || !now.StartedAt.Equal(was.StartedAt) || !now.ResolvedAt.Equal(was.ResolvedAt) || now.Severity != was.Severity {
			t.Errorf("%d changed: %+v", was.ID, now)
		}
	}

	for id, key := range map[uint64]string{1: "live", 2: "x1", 3: "y1"} {
		if v := byID[id].Detail.Vendor; v == nil || v.Key != "status.maker.example/"+key {
			t.Errorf("%d was saved with the record %+v, want %s", id, v, key)
		}
	}

	if len(byID) != 3 {
		t.Errorf("%d incidents were saved, want 3", len(byID))
	}

	if got := byID[2].Summary; got != "Stored text." {
		t.Errorf("a text whose times stay became %q", got)
	}
}

// Two incidents of a service under one id of the vendor's: the record's times
// are of the two together or of one of them, so neither takes them.
func TestI122ARecordsTimesGoToNoneOfTwoIncidentsWithItsID(t *testing.T) {
	f := sharedFixture(t)
	at := f.now.Add(-time.Hour)

	one := incident.Incident{ID: 1, ServiceID: f.b.Catalog.Resolve("maker").ID, StartedAt: at, ResolvedAt: at.Add(10 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, VendorID: "x1", OfficialTitle: "Elevated errors"}}
	two := one
	two.ID, two.StartedAt, two.ResolvedAt = 2, at.Add(20*time.Minute), at.Add(30*time.Minute)

	book := &vendor.Book{}
	book.Put([]vendor.Incident{{
		Page: "status.maker.example", VendorID: "x1", URL: "https://status.maker.example/incidents/x1", Title: "Elevated errors",
		PostedAt: at, ResolvedAt: at.Add(30 * time.Minute), ImpactStart: at.Add(-time.Minute), ImpactEnd: at.Add(9 * time.Minute),
		ImpactFrom: vendor.FromPage, FirstReadAt: f.now, ReadAt: f.now,
	}})

	first := one
	f.eng.incidents = []*incident.Incident{&first}
	f.eng.ApplyVendor(book, f.now, nil)

	if v := f.eng.incidents[0].Detail.Vendor; v == nil || v.ImpactStart.IsZero() {
		t.Fatalf("one incident of that id took no times: %+v", v)
	}

	second := two
	f.eng.incidents = append(f.eng.incidents, &second)
	f.eng.ApplyVendor(book, f.now, nil)

	for _, i := range f.eng.incidents {
		v := i.Detail.Vendor
		if v == nil || v.Key == "" || !v.Posted.IsZero() || !v.First.IsZero() || !v.Resolved.IsZero() || !v.ImpactStart.IsZero() || !v.ImpactEnd.IsZero() {
			t.Errorf("incident %d: %+v, want the record's link and no times", i.ID, v)
		}
	}
}

// I122 in docs/INVARIANTS.md: an incident stored with no id is counted as
// named by the record it fits.
func TestI122AnIncidentWithNoIDCountsAsNamedByItsRecord(t *testing.T) {
	f := sharedFixture(t)
	at := f.now.Add(-time.Hour)

	one := incident.Incident{ID: 1, ServiceID: f.b.Catalog.Resolve("maker").ID, StartedAt: at, ResolvedAt: at.Add(10 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, VendorID: "x1", OfficialTitle: "Elevated errors"}}
	two := one
	two.ID, two.StartedAt, two.ResolvedAt, two.Detail.VendorID = 2, at.Add(20*time.Minute), at.Add(30*time.Minute), ""

	book := &vendor.Book{}
	book.Put([]vendor.Incident{{
		Page: "status.maker.example", VendorID: "x1", URL: "https://status.maker.example/incidents/x1", Title: "Elevated errors",
		PostedAt: at, ResolvedAt: at.Add(30 * time.Minute), ImpactStart: at.Add(-time.Minute), ImpactEnd: at.Add(9 * time.Minute),
		ImpactFrom: vendor.FromPage, FirstReadAt: f.now, ReadAt: f.now,
	}})

	f.eng.incidents = []*incident.Incident{&one, &two}
	f.eng.ApplyVendor(book, f.now, nil)

	for _, i := range f.eng.incidents {
		if v := i.Detail.Vendor; v != nil && !v.ImpactStart.IsZero() {
			t.Errorf("incident %d took times of a record two incidents fit: %+v", i.ID, v)
		}
	}
}

// I122 in docs/INVARIANTS.md: a stored window is what the record held for the
// incident gives today, and none where no record is held.
func TestI122AStoredWindowIsReadAgainOnLoading(t *testing.T) {
	f := sharedFixture(t)
	at := f.now.Add(-2 * time.Hour)
	maker := f.b.Catalog.Resolve("maker").ID

	stored := func(id uint64, vendorID string) incident.Incident {
		return incident.Incident{ID: id, ServiceID: maker, StartedAt: at, ResolvedAt: at.Add(30 * time.Minute), Summary: "Stored.",
			Detail: incident.Detail{Source: incident.SourceOfficial, VendorID: vendorID, OfficialTitle: "Elevated errors " + vendorID,
				OfficialResolvedAt: at.Add(30 * time.Minute), DurationSource: incident.DurationImpact,
				ImpactStart: at.Add(time.Minute), ImpactEnd: at.Add(2 * time.Minute),
				Vendor: &incident.Vendor{Key: "status.maker.example/" + vendorID, ImpactStart: at.Add(time.Minute), ImpactEnd: at.Add(2 * time.Minute)}}}
	}

	record := func(vendorID, from string, start, end time.Time) vendor.Incident {
		return vendor.Incident{Page: "status.maker.example", VendorID: vendorID, Title: "Elevated errors " + vendorID,
			PostedAt: at, ResolvedAt: at.Add(30 * time.Minute), ImpactStart: start, ImpactEnd: end, ImpactFrom: from, FirstReadAt: f.now, ReadAt: f.now}
	}

	book := &vendor.Book{}
	book.Put([]vendor.Incident{
		record("read", vendor.FromText, at.Add(-time.Minute), at.Add(9*time.Minute)),
		record("unread", "", time.Time{}, time.Time{}),
	})
	f.eng.KeepRecords(book)

	changed := f.eng.LoadIncidents([]incident.Incident{stored(1, "read"), stored(2, "unread"), stored(3, "gone")})
	if len(changed) != 3 {
		t.Errorf("%d to save, want 3", len(changed))
	}

	for _, inc := range f.eng.incidents {
		from, to, ok := inc.Window()

		switch inc.ID {
		case 1:
			if !ok || !from.Equal(at.Add(-time.Minute)) || !to.Equal(at.Add(9*time.Minute)) {
				t.Errorf("record with a window: %v to %v (%v)", from, to, ok)
			}
		default:
			if ok || !inc.Detail.ImpactStart.IsZero() || !inc.Detail.Vendor.ImpactStart.IsZero() || inc.Detail.DurationSource != incident.DurationPosted {
				t.Errorf("incident %d keeps %v to %v, source %q", inc.ID, from, to, inc.Detail.DurationSource)
			}
		}
	}
}

// I122 in docs/INVARIANTS.md: before the first reading of a page's list, as on
// the first start that keeps records, a stored window stands.
func TestI122AStoredWindowStandsUntilThePageIsRead(t *testing.T) {
	f := sharedFixture(t)
	at := f.now.Add(-2 * time.Hour)
	stored := incident.Incident{ID: 1, ServiceID: f.b.Catalog.Resolve("maker").ID, StartedAt: at, ResolvedAt: at.Add(30 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, VendorID: "x1", OfficialTitle: "Elevated errors",
			OfficialResolvedAt: at.Add(30 * time.Minute), DurationSource: incident.DurationImpact,
			ImpactStart: at.Add(time.Minute), ImpactEnd: at.Add(2 * time.Minute)}}

	// One the page no longer lists when it is read.
	gone := stored
	gone.ID, gone.Detail.VendorID, gone.Detail.OfficialTitle = 2, "x2", "Timeouts"

	book := &vendor.Book{}
	f.eng.KeepRecords(book)

	if changed := f.eng.LoadIncidents([]incident.Incident{stored, gone}); len(changed) != 0 {
		t.Errorf("%d to save before the page was read", len(changed))
	}

	rows := []incident.Incident{stored}
	if n := f.eng.Rewindow(rows); len(n) != 0 {
		t.Errorf("%d rows changed before the page was read", len(n))
	}

	if d := f.eng.incidents[0].Detail; !d.ImpactStart.Equal(at.Add(time.Minute)) || d.DurationSource != incident.DurationImpact {
		t.Errorf("window from %v, source %q", d.ImpactStart, d.DurationSource)
	}

	// The records, once read, say what stands, on the pages and in a row read
	// from the database alike.
	book.Put([]vendor.Incident{{Page: "status.maker.example", VendorID: "x1", Title: "Elevated errors", PostedAt: at, ResolvedAt: at.Add(30 * time.Minute),
		ImpactFrom: vendor.FromText, FirstReadAt: f.now, ReadAt: f.now}})

	saved := 0
	if n := f.eng.ApplyVendor(book, f.now, func(incident.Incident) { saved++ }); n != 2 || saved != 2 {
		t.Errorf("%d changed and %d saved, want 2 and 2", n, saved)
	}

	rows = []incident.Incident{stored, gone}
	f.eng.Rewindow(rows)

	for _, inc := range append(rows, *f.eng.incidents[0], *f.eng.incidents[1]) {
		if d := inc.Detail; !d.ImpactStart.IsZero() || d.DurationSource != incident.DurationPosted {
			t.Errorf("incident %d after reading: window from %v, source %q", inc.ID, d.ImpactStart, d.DurationSource)
		}
	}

	if n := f.eng.ApplyVendor(book, f.now, nil); n != 0 {
		t.Errorf("%d changed again", n)
	}
}

// I122 in docs/INVARIANTS.md: a record two incidents of a service are named by
// gives neither a stored window, and one whose text the vendor has corrected
// takes the window away without a restart.
func TestI122AStoredWindowFollowsItsRecord(t *testing.T) {
	f := sharedFixture(t)
	at := f.now.Add(-2 * time.Hour)
	maker := f.b.Catalog.Resolve("maker").ID

	stored := func(id uint64) incident.Incident {
		return incident.Incident{ID: id, ServiceID: maker, StartedAt: at, ResolvedAt: at.Add(30 * time.Minute),
			Detail: incident.Detail{Source: incident.SourceOfficial, VendorID: "x1", OfficialTitle: "Elevated errors",
				OfficialResolvedAt: at.Add(30 * time.Minute), DurationSource: incident.DurationImpact,
				ImpactStart: at.Add(time.Minute), ImpactEnd: at.Add(2 * time.Minute)}}
	}
	rec := vendor.Incident{Page: "status.maker.example", VendorID: "x1", Title: "Elevated errors", PostedAt: at, ResolvedAt: at.Add(30 * time.Minute),
		ImpactStart: at.Add(-time.Minute), ImpactEnd: at.Add(9 * time.Minute), ImpactFrom: vendor.FromPage, FirstReadAt: f.now, ReadAt: f.now}

	book := &vendor.Book{}
	book.Put([]vendor.Incident{rec})
	f.eng.KeepRecords(book)

	// Two on loading, and two rows read apart from those held.
	two := []incident.Incident{stored(1), stored(2)}
	f.eng.LoadIncidents(two)

	rows := []incident.Incident{stored(1), stored(2)}
	f.eng.Rewindow(rows)

	for _, inc := range append(rows, *f.eng.incidents[0], *f.eng.incidents[1]) {
		if _, _, ok := inc.Window(); ok || !inc.Detail.ImpactStart.IsZero() {
			t.Errorf("incident %d of two under one id: %v to %v", inc.ID, inc.Detail.ImpactStart, inc.Detail.ImpactEnd)
		}
	}

	// A row beside one held that has its id takes none either.
	f.eng.LoadIncidents([]incident.Incident{stored(1)})

	rows = []incident.Incident{stored(2)}
	f.eng.Rewindow(rows)

	if _, _, ok := rows[0].Window(); ok {
		t.Error("a row took the times of a record an incident held is named by")
	}

	// One alone takes them, and loses them when the record does.
	f.eng.LoadIncidents([]incident.Incident{stored(1)})

	if _, _, ok := f.eng.incidents[0].Window(); !ok {
		t.Fatal("no window from the record")
	}

	rec.ImpactStart, rec.ImpactEnd, rec.ImpactFrom = time.Time{}, time.Time{}, ""
	rec.ImpactFrom, rec.ReadAt = vendor.FromText, f.now.Add(time.Minute)
	book = &vendor.Book{}
	book.Put([]vendor.Incident{rec})
	f.eng.ApplyVendor(book, f.now, nil)

	if i := f.eng.incidents[0]; !i.Detail.ImpactStart.IsZero() || i.Detail.DurationSource != incident.DurationPosted {
		t.Errorf("the corrected record left %v, source %q", i.Detail.ImpactStart, i.Detail.DurationSource)
	}
}
