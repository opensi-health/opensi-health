package official

import (
	"fmt"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Two long-running events are two events: each keeps its own title and its own
// start. AWS dates an event in seconds since 1970, which is UTC.
func TestAWSEachLongRunningEventKeepsItsOwnTitleAndStart(t *testing.T) {
	uae := time.Date(2026, 3, 1, 12, 51, 0, 0, time.UTC)
	bahrain := time.Date(2026, 3, 2, 14, 30, 0, 0, time.UTC)
	read := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	event := func(region, summary string, at time.Time) string {
		return fmtEvent(region, summary, at.Unix())
	}

	st, err := parse("awshealth", awsList(
		event("Bahrain", "Increased Error Rates", bahrain), event("UAE", "Region Availability", uae)), "", read)
	if err != nil {
		t.Fatal(err)
	}

	got := probe.UnpackNotices(st.LongNotices)
	if len(got) != 2 {
		t.Fatalf("long events: %+v", st)
	}

	want := map[string]struct {
		title string
		at    time.Time
	}{
		"UAE":     {"Amazon EC2 in UAE: Region Availability", uae},
		"Bahrain": {"Amazon EC2 in Bahrain: Increased Error Rates", bahrain},
	}

	for _, n := range got {
		if w := want[n.Region]; n.Title != w.title || !n.Started.Equal(w.at) {
			t.Errorf("%s is %q from %s", n.Region, n.Title, n.Started)
		}
	}

	// The one title and start of them all is the oldest event's own, with no
	// count that would make it speak for the other.
	if st.LongTitle != want["UAE"].title || !st.LongStarted.Equal(uae) {
		t.Errorf("the long events are %q from %s", st.LongTitle, st.LongStarted)
	}
}

func TestGCloudEachLongRunningIncidentKeepsItsOwnTitleAndStart(t *testing.T) {
	old := func(id, place, begin string) string {
		return `{"id":"` + id + `","begin":"` + begin + `","external_desc":"Disk errors ` + id + `","status_impact":"SERVICE_DISRUPTION",` +
			`"affected_products":[{"title":"Compute"}],"currently_affected_locations":[{"title":"` + place + `"}]}`
	}
	read := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

	st, err := parse("gcloud", []byte("["+old("a", "Iowa", "2026-03-02T00:00:00Z")+","+old("b", "Paris", "2026-03-01T00:00:00Z")+"]"), "", read)
	if err != nil {
		t.Fatal(err)
	}

	got := probe.UnpackNotices(st.LongNotices)
	if len(got) != 2 || got[0].ID != "b" || got[0].Region != "Paris" || got[1].Region != "Iowa" ||
		st.LongTitle != got[0].Title || !st.LongStarted.Equal(got[0].Started) {
		t.Errorf("long incidents: %+v of %+v", got, st)
	}
}

// A feed's zone names are offsets, not UTC.
func TestAFeedsZoneNameIsRead(t *testing.T) {
	for raw, want := range map[string]time.Time{
		"Sun, 01 Mar 2026 20:00:00 PST": time.Date(2026, 3, 2, 4, 0, 0, 0, time.UTC),
		"Mon, 2 Mar 2026 04:00:00 PDT":  time.Date(2026, 3, 2, 11, 0, 0, 0, time.UTC),
		"Sun, 01 Mar 2026 20:00:00 GMT": time.Date(2026, 3, 1, 20, 0, 0, 0, time.UTC),
		"Sun, 01 Mar 2026 20:00:00 UTC": time.Date(2026, 3, 1, 20, 0, 0, 0, time.UTC),
	} {
		if got := (feedItem{PubDate: raw}).when(); !got.Equal(want) {
			t.Errorf("%s reads %s, want %s", raw, got, want)
		}
	}
}

// fmtEvent is one disrupted EC2 event of /public/currentevents.
func fmtEvent(region, summary string, date int64) string {
	return fmt.Sprintf(`{"date":"%d","region_name":%q,"status":"3","service_name":"Amazon EC2","summary":%q,"event_log":[]}`,
		date, region, summary)
}
