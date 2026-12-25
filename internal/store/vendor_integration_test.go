//go:build integration

package store

import (
	"reflect"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/vendor"
)

// I120 in docs/INVARIANTS.md: one incident of a vendor is one row, however
// often it is read, and the row gives back all that was put in.
func TestITI120AVendorIncidentIsOneRow(t *testing.T) {
	s, db := itStore(t)

	full := vendor.Incident{
		Page: "status.maker.example", VendorID: "AbC", Also: []string{"https://status.maker.example/tool/AbC"}, URL: "https://status.maker.example/incidents/AbC", Title: "Elevated errors “now”", Level: "major",
		Parts: []string{"API", "Tool"}, PartIDs: []string{"p1", "p2"}, PostedAt: at, ResolvedAt: at.Add(time.Hour),
		ImpactStart: at.Add(-20 * time.Minute), ImpactEnd: at.Add(-time.Minute), ImpactFrom: vendor.FromText, ImpactText: "Impact occurred from 11:40 to 11:59 UTC.",
		Updates: []vendor.Update{{At: at.Add(-5 * time.Minute), State: "investigating", Text: "We are investigating this issue."}, {At: at.Add(time.Hour), State: "resolved", Text: "This has been resolved. Impact occurred from 11:40 to 11:59 UTC.\nThank you."}},
		Origin:  vendor.OriginImport, FirstReadAt: at.Add(2 * time.Hour), ReadAt: at.Add(2 * time.Hour),
	}
	// Another one: identifiers differ in case alone, and nothing is known but
	// that it is open.
	bare := vendor.Incident{Page: full.Page, VendorID: "abc", Title: "Another", Origin: vendor.OriginRead, FirstReadAt: at, ReadAt: at}

	if err := s.SaveVendorIncidents(itCtx, []vendor.Incident{full, bare}); err != nil {
		t.Fatal(err)
	}

	again := full
	again.Title, again.ReadAt, again.FirstReadAt = "Corrected", at.Add(26*time.Hour), at.Add(26*time.Hour)

	if err := s.SaveVendorIncidents(itCtx, []vendor.Incident{again}); err != nil {
		t.Fatal(err)
	}

	if n := itText(t, db, `SELECT COUNT(*) FROM vendor_incidents`); n != "2" {
		t.Fatalf("%s rows, want 2", n)
	}

	got, err := s.VendorIncidents(itCtx, full.Page, at.Add(-time.Hour), at.Add(time.Hour))
	if err != nil || len(got) != 2 {
		t.Fatalf("%d records, %v", len(got), err)
	}

	by := map[string]vendor.Incident{}
	for _, v := range got {
		by[v.VendorID] = v
	}

	want := again
	want.FirstReadAt = full.FirstReadAt // the day it was first read is kept

	have := by["AbC"]
	if !reflect.DeepEqual(utc(have), utc(want)) {
		t.Errorf("read back\n%+v\nwant\n%+v", utc(have), utc(want))
	}

	if b := by["abc"]; !b.Open() || !b.PostedAt.IsZero() || b.Title != "Another" {
		t.Errorf("the bare record came back as %+v", b)
	}

	// Another page, and a time before: only the open one is always there.
	if got, _ := s.VendorIncidents(itCtx, "status.other.example", at.Add(-time.Hour), at.Add(time.Hour)); len(got) != 0 {
		t.Errorf("another page has %d records", len(got))
	}

	if got, _ := s.VendorIncidents(itCtx, "", at.Add(-48*time.Hour), at.Add(-24*time.Hour)); len(got) != 1 || got[0].VendorID != "abc" {
		t.Errorf("%d records of the day before, want the open one", len(got))
	}

	// One that began long before and was closed in the time is there: its page
	// may still list it.
	long := vendor.Incident{Page: "status.long.example", VendorID: "long", Title: "Long", Origin: vendor.OriginRead,
		PostedAt: at.Add(-240 * time.Hour), ResolvedAt: at, FirstReadAt: at, ReadAt: at}
	if err := s.SaveVendorIncidents(itCtx, []vendor.Incident{long}); err != nil {
		t.Fatal(err)
	}

	for from, want := range map[time.Duration]int{-time.Hour: 1, time.Hour: 0} {
		if got, err := s.VendorIncidents(itCtx, long.Page, at.Add(from), at.Add(2*time.Hour)); err != nil || len(got) != want {
			t.Errorf("from %v: %d records (%v), want %d", from, len(got), err, want)
		}
	}
}

// utc puts every time of a record in UTC, to compare two of them whole.
func utc(v vendor.Incident) vendor.Incident {
	for _, p := range []*time.Time{&v.PostedAt, &v.ResolvedAt, &v.ImpactStart, &v.ImpactEnd, &v.FirstReadAt, &v.ReadAt} {
		if !p.IsZero() {
			*p = p.UTC().Round(0)
		}
	}

	ups := append([]vendor.Update(nil), v.Updates...)
	for i := range ups {
		ups[i].At = ups[i].At.UTC().Round(0)
	}

	v.Updates = ups

	return v
}
