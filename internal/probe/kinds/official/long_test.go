package official

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// awsOld is an event that began age before now.
func awsOld(age time.Duration, region, status string) string {
	return awsEventJSON(int((time.Hour - age).Seconds()), region, status, status)
}

const day = 24 * time.Hour

func readAWS(t *testing.T, events ...string) probe.OfficialState {
	t.Helper()

	st, err := parse("awshealth", awsList(events...), "", now)
	if err != nil {
		t.Fatal(err)
	}

	return st
}

func TestAWSSetsLongRunningRegionalEventsApart(t *testing.T) {
	st := readAWS(t, awsOld(290*day, "UAE", "3"), awsOld(291*day, "Bahrain", "3"))

	if st.State != probe.OfficialOperational || st.IncidentTitle != "" || !st.IncidentStarted.IsZero() || st.Description != "No other open events" {
		t.Errorf("only long events leave AWS operational: %+v", st)
	}

	if st.LongTitle != "Amazon EC2 in UAE: Increased Error Rates (and 1 more event)" || st.LongRegions != "Bahrain and UAE" ||
		st.LongState != probe.OfficialDegraded || !st.LongStarted.Equal(now.Add(-290*day)) {
		t.Errorf("the long events: %+v", st)
	}
}

func TestAWSNewRegionBesideALongOne(t *testing.T) {
	st := readAWS(t, awsOld(290*day, "Bahrain", "3"), awsOld(time.Hour, "N. Virginia", "3"))

	if st.State != probe.OfficialDegraded || st.IncidentTitle != "Amazon EC2 in N. Virginia: Increased Error Rates" ||
		!st.IncidentStarted.Equal(now.Add(-time.Hour)) || st.LongTitle != "Amazon EC2 in Bahrain: Increased Error Rates" {
		t.Errorf("%+v", st)
	}
}

func TestAWSGlobalEventsAreNeverSetApart(t *testing.T) {
	st := readAWS(t, awsOld(30*day, "Global", "3"))

	if st.State != probe.OfficialPartial || st.LongTitle != "" {
		t.Errorf("%+v", st)
	}
}

func TestAWSExactlyFourteenDaysIsNotLongRunning(t *testing.T) {
	if LongRunningAfter != 14*day {
		t.Fatalf("LongRunningAfter = %v, want 14 days", LongRunningAfter)
	}

	if st := readAWS(t, awsOld(LongRunningAfter, "Bahrain", "3")); st.State != probe.OfficialDegraded || st.LongTitle != "" {
		t.Errorf("exactly 14 days: %+v", st)
	}

	if st := readAWS(t, awsOld(LongRunningAfter+time.Second, "Bahrain", "3")); st.State != probe.OfficialOperational || st.LongTitle == "" {
		t.Errorf("a second more: %+v", st)
	}
}

func TestAWSTenLongDisruptedRegionsAreNotSetApart(t *testing.T) {
	var ten []string
	for i := range awsMajorRegions {
		ten = append(ten, awsOld(30*day, fmt.Sprintf("Region %d", i), "3"))
	}

	if st := readAWS(t, ten...); st.State != probe.OfficialMajor || st.LongTitle != "" {
		t.Errorf("ten regions: %+v", st)
	}

	if st := readAWS(t, ten[:9]...); st.State != probe.OfficialOperational || st.LongRegions != "Region 0, Region 1 and 7 more regions" {
		t.Errorf("nine regions: %+v", st)
	}
}

func TestGCloudSetsLongRunningRegionalIncidentsApart(t *testing.T) {
	old := func(in string) string {
		return strings.Replace(in, `"begin":"2026-12-22T01:00:00+00:00"`,
			`"begin":"`+now.Add(-30*day).Format(time.RFC3339)+`"`, 1)
	}
	read := func(events ...string) probe.OfficialState {
		st, err := parse("gcloud", []byte("["+strings.Join(events, ",")+"]"), "", now)
		if err != nil {
			t.Fatal(err)
		}

		return st
	}

	st := read(old(gcloudIncident("SERVICE_DISRUPTION", 2, []string{iowa}, nil)))
	if st.State != probe.OfficialOperational || st.IncidentTitle != "" || st.LongRegions != iowa ||
		st.Description != "No other open incidents" || st.LongState != probe.OfficialDegraded || !strings.Contains(st.LongTitle, "in Iowa") || !st.LongStarted.Equal(now.Add(-30*day)) {
		t.Errorf("a long regional incident: %+v", st)
	}

	for name, in := range map[string]string{
		"global":        old(gcloudIncident("SERVICE_DISRUPTION", 2, []string{"Global"}, nil)),
		"multi-region":  old(gcloudIncident("SERVICE_DISRUPTION", 2, []string{"Multi-region: us"}, nil)),
		"five products": old(gcloudIncident("SERVICE_DISRUPTION", 5, []string{iowa}, nil)),
		"no location":   old(gcloudIncident("SERVICE_DISRUPTION", 2, nil, []string{iowa})),
		"recent":        gcloudIncident("SERVICE_DISRUPTION", 2, []string{iowa}, nil),
	} {
		if st := read(in); st.State == probe.OfficialOperational || st.LongTitle != "" {
			t.Errorf("%s is not set apart: %+v", name, st)
		}
	}
}

func TestLongRegionsInWords(t *testing.T) {
	places := map[string]time.Time{}
	for i, want := range []string{"A", "A and B", "A, B and 1 more region", "A, B and 2 more regions"} {
		seenAt(places, string(rune('A'+i)), now.Add(time.Duration(i)*time.Hour))

		if got := longRegions(places); got != want {
			t.Errorf("%d places: %q, want %q", i+1, got, want)
		}
	}
}

func TestMayBeLongRunning(t *testing.T) {
	old := now.Add(-30 * day)
	for _, c := range []struct {
		format string
		at     time.Time
		want   bool
	}{{"awshealth", old, true}, {"gcloud", old, true}, {"statuspage", old, false}, {"awshealth", now, false}, {"awshealth", time.Time{}, false}} {
		if got := MayBeLongRunning(c.format, c.at, now); got != c.want {
			t.Errorf("%s %v = %v", c.format, c.at, got)
		}
	}
}
