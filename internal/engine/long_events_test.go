package engine

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Two long-running events on one page are two incidents, the one that began
// first ahead.
func TestI47TwoLongRunningEventsAreTwoIncidents(t *testing.T) {
	f := newSince(t)
	earlier := bahrainBegan.AddDate(0, 0, -1)

	st := onlyLong()
	st.Listed, st.LongStarted, st.LongRegions = true, earlier, "UAE and Bahrain"
	st.LongNotices = probe.PackNotices([]probe.Notice{
		{ID: "u", Title: "Amazon EC2 in UAE: Region Availability", Region: "UAE", Started: earlier, State: probe.OfficialDegraded, Impact: probe.ImpactHigher},
		{ID: "b", Title: bahrainTitle, Region: "Bahrain", Started: bahrainBegan, State: probe.OfficialDegraded, Impact: probe.ImpactHigher},
	})

	var s *Snapshot
	for range 4 {
		s = f.read(st)
	}

	v := s.Service("cloud")
	if len(v.LongEvents) != 2 || v.LongEvents[0].Detail.LongRegions != "UAE" || v.LongEvents[1].Detail.OfficialTitle != bahrainTitle ||
		v.LongRunning != v.LongEvents[0] || v.Open != nil || v.Status.Bad() {
		t.Fatalf("status %v, open %v, events %+v", v.Status, v.Open, v.LongEvents)
	}

	if !v.LongEvents[0].Detail.VendorStarted.Equal(earlier) || !v.LongEvents[1].Detail.VendorStarted.Equal(bahrainBegan) {
		t.Errorf("starts %s, %s", v.LongEvents[0].Detail.VendorStarted, v.LongEvents[1].Detail.VendorStarted)
	}
}
