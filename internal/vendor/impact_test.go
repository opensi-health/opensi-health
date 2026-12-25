package vendor

import (
	"testing"
	"time"
)

func TestI122TheTimesPeopleWereAffectedAreReadOnlyWherePlain(t *testing.T) {
	for _, c := range []struct {
		text, posted, resolved string
		from, to               string
	}{
		// Forms vendors use.
		{"Impact occurred from 4:18pm to 5:57pm PT on December 8 (00:18 to 01:57 UTC on December 9).", "2026-12-09 01:17", "2026-12-09 02:12", "2026-12-09 00:18", "2026-12-09 01:57"},
		{"Impact occurred from 23:16 PT on December 6 / 07:16 UTC on December 7 to 00:09 PT / 08:09 UTC on December 7.", "2026-12-07 07:30", "2026-12-07 08:21", "2026-12-07 07:16", "2026-12-07 08:09"},
		{"Impact occurred from December 10 4:26pm PT / December 11 00:26 UTC to December 10 4:48pm PT / December 11 00:48 UTC.", "2026-12-11 00:49", "2026-12-11 01:17", "2026-12-11 00:26", "2026-12-11 00:48"},
		{"On December 17, between 6:02 PM and 7:01 PM PST, some users experienced errors.", "2026-12-18 03:17", "2026-12-18 03:28", "2026-12-18 02:02", "2026-12-18 03:01"},
		{"Requests were affected between 19:11 and 21:27 UTC.", "2026-11-24 20:08", "2026-11-24 21:44", "2026-11-24 19:11", "2026-11-24 21:27"},
		{"Between 21:45 UTC and 22:11UTC on November 2, 2026, customers may have experienced errors.", "2026-11-02 22:27", "2026-11-02 22:27", "2026-11-02 21:45", "2026-11-02 22:11"},
		{"Between 6:00 PDT and 13:22 PDT on 11 September 2026, users saw elevated errors.", "2026-09-11 20:45", "2026-09-11 20:45", "2026-09-11 13:00", "2026-09-11 20:22"},
		// Across midnight, with no day.
		{"Requests failed between 23:50 and 00:20 UTC.", "2026-12-10 00:05", "2026-12-10 00:40", "2026-12-09 23:50", "2026-12-10 00:20"},
		{"Requests failed from 23:50 to 00:20 UTC on December 10.", "2026-12-10 00:05", "2026-12-10 00:40", "2026-12-09 23:50", "2026-12-10 00:20"},
		// Across the new year, with no year.
		{"Requests failed from 23:50 UTC on December 31 to 00:20 UTC on January 1.", "2027-01-01 00:05", "2027-01-01 00:40", "2026-12-31 23:50", "2027-01-01 00:20"},
		// Pacific time in summer is seven hours behind.
		{"Impact occurred from 07:08 PT to 07:27 PT.", "2026-07-18 14:27", "2026-07-18 14:59", "2026-07-18 14:08", "2026-07-18 14:27"},

		// Not plain.
		{"From around 04:00 UTC to 06:18 UTC customers saw errors.", "2026-12-14 05:51", "2026-12-14 06:59", "", ""},
		{"Between approximately 11:50 and 17:11 UTC sign-ins failed.", "2026-09-23 17:11", "2026-09-23 17:38", "", ""},
		{"Requests failed between 14:21 and 15:44.", "2026-12-15 15:07", "2026-12-15 15:57", "", ""},      // no zone
		{"Requests failed between 14:21 and 15:44 PST.", "2026-07-15 22:07", "2026-07-15 23:57", "", ""},  // no such time in July
		{"Requests failed between 11:50 and 1:10 PM PT.", "2026-12-15 21:07", "2026-12-15 21:57", "", ""}, // morning or night
		{"Chat failed between 10:00 and 10:20 UTC. Images failed between 10:40 and 10:50 UTC.", "2026-12-15 10:07", "2026-12-15 10:57", "", ""},
		{"We will perform maintenance between 14:00 and 15:00 UTC, and requests may fail.", "2026-12-15 14:07", "2026-12-15 15:57", "", ""},
		{"We deployed between 14:21 and 15:44 UTC.", "2026-12-15 15:07", "2026-12-15 15:57", "", ""}, // says nothing of an effect
		// Cannot be true: it ends after the vendor closed it, or begins well after the vendor posted.
		{"Requests failed between 14:21 and 17:44 UTC.", "2026-12-15 15:07", "2026-12-15 15:57", "", ""},
		{"Requests failed between 15:30 and 15:44 UTC.", "2026-12-15 15:07", "2026-12-15 15:57", "", ""},
		{"Requests failed from 31 November 14:21 UTC to 31 November 15:44 UTC.", "2026-12-01 15:07", "2026-12-01 15:57", "", ""},
		{"Requests failed between 25:21 and 26:44 UTC.", "2026-12-15 15:07", "2026-12-15 15:57", "", ""},
	} {
		got, ok := Impact(c.text, ts(t, c.posted), ts(t, c.resolved))
		if ok != (c.from != "") || !got.Start.Equal(ts(t, c.from)) || !got.End.Equal(ts(t, c.to)) {
			t.Errorf("%q: %v to %v (%v), want %q to %q", c.text, got.Start, got.End, ok, c.from, c.to)
		}
	}
}

func TestI122AStartAloneIsReadOnlyWherePlain(t *testing.T) {
	posted, resolved := "2026-12-15 15:07", "2026-12-15 15:57"

	for text, want := range map[string]string{
		"Since 14:21 UTC, many requests to Google Gemini models are failing with 502 or 429 errors.": "2026-12-15 14:21",
		"Starting at 15 December 2026 14:20 UTC, connections may fail.":                              "2026-12-15 14:20",
		"Since approximately 11:50 UTC, sign-ins are failing.":                                       "",
		"Error rates have been back to normal since 15:46 UTC.":                                      "",
		"This has been failing since 14:21.":                                                         "",
		"Since our last update at 14:21 UTC, errors continue.":                                       "",
	} {
		got, ok := ImpactSince(text, ts(t, posted), ts(t, resolved))
		if ok != (want != "") || !got.Start.Equal(ts(t, want)) || !got.End.IsZero() {
			t.Errorf("%q: %v (%v), want %q", text, got.Start, ok, want)
		}
	}
}

// Only what the vendor wrote as it closed an incident says from when to when:
// an earlier update may name a window it was still looking into.
func TestI122AWindowIsReadFromTheClosingWords(t *testing.T) {
	i := Incident{Updates: []Update{
		{At: ts(t, "2026-12-15 15:07"), State: "investigating", Text: "Requests failed between 14:21 and 14:30 UTC."},
		{At: ts(t, "2026-12-15 15:57"), State: "resolved", Text: "This incident has been resolved."},
	}}
	i.settle(time.Time{}, time.Time{})
	i.readImpact()

	if !i.ImpactStart.IsZero() {
		t.Errorf("read %v to %v from an update posted while it was open", i.ImpactStart, i.ImpactEnd)
	}

	// A write-up posted after the close is part of the closing words, and does
	// not move the time it was closed.
	i.Updates = append(i.Updates, Update{At: ts(t, "2026-12-17 10:00"), State: "postmortem", Text: "Requests failed between 14:21 and 15:44 UTC."})
	i.settle(time.Time{}, time.Time{})
	i.readImpact()

	if !i.ResolvedAt.Equal(ts(t, "2026-12-15 15:57")) || !i.ImpactEnd.Equal(ts(t, "2026-12-15 15:44")) {
		t.Errorf("resolved %v, impact to %v", i.ResolvedAt, i.ImpactEnd)
	}
}
