package vendor

import (
	"testing"
	"time"
)

// I122 in docs/INVARIANTS.md: a sentence that could mean another time than
// the one written gives none.
func TestI122AWindowThatCouldBeAnotherTimeIsNotRead(t *testing.T) {
	// 16 December 2026 is a Wednesday.
	const posted, resolved = "2026-12-16 15:20", "2026-12-16 16:00"

	for _, text := range []string{
		// The day is told from another one.
		"Between 14:00 and 15:00 UTC yesterday, requests failed.",
		"Earlier today, between 14:00 and 15:00 UTC, requests failed.",
		"Last night requests failed between 14:00 and 15:00 UTC.",
		"Requests failed this morning between 14:00 and 15:00 UTC.",
		"Requests failed between 14:00 and 15:00 UTC the previous day.",
		"Requests failed two days ago between 14:00 and 15:00 UTC.",
		"Requests failed last Wednesday between 14:00 and 15:00 UTC.",
		"Requests failed between 2:00 and 3:00 UTC in the afternoon.",
		// It is named, and is not the day found.
		"On Monday, between 14:00 and 15:00 UTC, requests failed.",
		"On Mon, requests failed between 14:00 and 15:00 UTC.",
		"Requests failed between 14:00 and 15:00 UTC on Tuesday.",
		"On Tuesday, December 16, between 14:00 and 15:00 UTC, requests failed.",
		"On December 14 we saw that requests failed between 14:00 and 15:00 UTC.",
		"On the 14th, requests failed between 14:00 and 15:00 UTC.",
		"On December 16 and 17, between 14:00 and 15:00 UTC, requests failed.",
		"On 12/14, requests failed between 14:00 and 15:00 UTC.",
		"Requests failed between 14:00 and 15:00 UTC on 14.12.2026.",
		"Requests failed daily between 14:00 and 15:00 UTC.",
		"Requests failed on Wednesdays between 14:00 and 15:00 UTC.",
		"This was an outage of yesterday. Requests failed between 14:00 and 15:00 UTC.",
		"Report of December 15. Requests failed between 14:00 and 15:00 UTC.",
		// The zone is another one, or may be.
		"Requests failed between 14:00 and 15:00 UTC-8.",
		"Requests failed between 14:00 and 15:00 GMT+1.",
		"Requests failed between 14:00 and 15:00 UTC +2.",
		"Requests failed between 14:00 and 15:00 UTC\u22128.",
		"Requests failed between 14:00 and 15:00 UTC-08:00.",
		"Requests failed between 14:00 UTC+1 and 15:00 UTC+1.",
		"Requests failed between 14:00 UTC and 15:00 CET.",
		"Requests failed between 14:00 UTC and 15:00 local time.",
		"Requests failed between 6:10 and 7:10 PT.",                       // morning or evening
		"Requests failed from 06:10 PT / 14:10 UTC to 07:10 / 15:20 UTC.", // no zone on one side
		"Requests failed from 06:10 PT / 15:10 UTC to 07:10 PT / 15:15 UTC.",
		"Requests failed from 06:10 to 07:10 PT (13:10 to 14:10 UTC).",
		// It did not happen.
		"No users were affected between 14:00 and 15:00 UTC.",
		"Users were not affected between 14:00 and 15:00 UTC.",
		"We never saw an outage between 14:00 and 15:00 UTC.",
		"None of the errors were seen between 14:00 and 15:00 UTC.",
		"The service ran without errors between 14:00 and 15:00 UTC.",
		"Requests didn\u2019t fail between 14:00 and 15:00 UTC.",
		"We could not find any errors between 14:00 and 15:00 UTC.",
		"Requests were unaffected by the outage between 14:00 and 15:00 UTC.",
		"We are checking whether requests failed between 14:00 and 15:00 UTC.",
		// It is not the window, or not all of it.
		"Requests failed roughly between 14:00 and 15:00 UTC.",
		"Requests failed between 14:00 and 15:00 UTC (approximately).",
		"Requests failed sometime between 14:00 and 15:00 UTC.",
		"Requests started to fail, and errors began between 14:00 and 14:10 UTC.",
		"Errors peaked between 14:00 and 15:00 UTC.",
		"Requests failed between 14:00 and 14:20 UTC and 14:40 and 15:00 UTC.",
		"Requests failed between 14:00 and 14:20 UTC, and slowly until 15:10 UTC.",
		"Requests failed from 14:00 to 14:20 UTC to 15:00.",
		"Chat failed between 14:00 and 14:20 UTC. Images failed between around 14:30 and 14:50 UTC.",
		"The errors were resolved between 14:00 and 15:00 UTC.",
		"Error rates declined between 14:00 and 15:00 UTC.",
		"Between 14:00 and 15:00 UTC, error rates slowly fell.",
		"Between 14:00 and 15:00 UTC we rolled out a change that caused errors.",
	} {
		if got, ok := Impact(text, ts(t, posted), ts(t, resolved)); ok {
			t.Errorf("%q: read as %v to %v", text, got.Start, got.End)
		}
	}
}

func TestI122AWindowSaidPlainlyIsStillRead(t *testing.T) {
	for _, c := range []struct{ text, from, to string }{
		{"On Wednesday, between 14:00 and 15:00 UTC, requests failed.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"On Wednesday, December 16, requests failed between 14:00 and 15:00 UTC.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"On the 16th, requests failed between 14:00 and 15:00 UTC.", "2026-12-16 14:00", "2026-12-16 15:00"},
		// A day in the zone it is told in.
		{"On Tuesday, between 11:00 PM and 11:30 PM PST, requests failed.", "2026-12-16 07:00", "2026-12-16 07:30"},
		{"Requests failed from 14:00 UTC - 15:00 UTC.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"Requests failed between 14:00 and 15:00 GMT+0.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"Between 14:00 and 15:00 UTC users could not sign in and saw errors.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"Approximately 5% of requests failed between 14:00 and 15:00 UTC.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"The issue that caused errors between 14:00 and 15:00 UTC is fixed.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"Resolved: requests failed between 14:00 and 15:00 UTC.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"Requests failed between 14:00 and 15:00 UTC. No data was lost.", "2026-12-16 14:00", "2026-12-16 15:00"},
		{"No sign-ins were affected between 13:00 and 14:00 UTC. Requests failed between 14:00 and 15:00 UTC.", "2026-12-16 14:00", "2026-12-16 15:00"},
		// The day is given in one of the zones alone.
		{"Requests failed from December 15 11:10pm PT / 07:10 UTC to December 15 11:40pm PT / 07:40 UTC.", "2026-12-16 07:10", "2026-12-16 07:40"},
	} {
		got, ok := Impact(c.text, ts(t, "2026-12-16 15:20"), ts(t, "2026-12-16 16:00"))
		if !ok || !got.Start.Equal(ts(t, c.from)) || !got.End.Equal(ts(t, c.to)) {
			t.Errorf("%q: %v to %v (%v), want %s to %s", c.text, got.Start, got.End, ok, c.from, c.to)
		}
	}
}

func TestI122AStartThatCouldBeAnotherTimeIsNotRead(t *testing.T) {
	for text, want := range map[string]string{
		"No errors since 13:55 UTC.":                                                 "",
		"We have not seen any errors since 14:05 UTC.":                               "",
		"Requests have been failing since 14:05 UTC yesterday.":                      "",
		"Requests have been failing since 14:05 UTC on Monday.":                      "",
		"Requests have been failing since 14:05 UTC-8.":                              "",
		"Requests have been failing since 14:05 CET / 13:05 UTC.":                    "",
		"Requests have been failing since 6:05 PT.":                                  "",
		"Error rates have been declining since 14:05 UTC.":                           "",
		"Errors have been lower since 14:05 UTC.":                                    "",
		"We have been investigating reports of errors since 14:05 UTC.":              "",
		"Monitoring started at 14:05 UTC after the outage.":                          "",
		"Starting at 14:05 UTC we will block some requests.":                         "",
		"Chat is failing since 14:05 UTC. Images are failing since about 12:00 UTC.": "",
		"Requests have been failing since 14:05 UTC, and some since 13:05 UTC.":      "",

		"Requests have been failing since 14:05 UTC.":                                "2026-12-16 14:05",
		"Requests have been failing since 14:05 UTC on Wednesday.":                   "2026-12-16 14:05",
		"Since 06:05 PT / 14:05 UTC, requests are failing and users cannot sign in.": "2026-12-16 14:05",
	} {
		got, ok := ImpactSince(text, ts(t, "2026-12-16 15:20"), time.Time{})
		if ok != (want != "") || !got.Start.Equal(ts(t, want)) {
			t.Errorf("%q: %v (%v), want %q", text, got.Start, ok, want)
		}
	}
}

// By the end of an incident that lasted for days a clock time with no day
// could be on any of them.
func TestI122ATimeWithNoDayIsNotReadAfterDays(t *testing.T) {
	read := func(text, resolved string) Incident {
		i := Incident{Updates: []Update{
			{At: ts(t, "2026-12-16 15:20"), State: "investigating", Text: "Looking."},
			{At: ts(t, resolved), State: "resolved", Text: text},
		}}
		i.settle(time.Time{}, time.Time{})
		i.readImpact()

		return i
	}

	const undated = "Requests failed between 14:00 and 15:00 UTC."

	if i := read(undated, "2026-12-18 16:00"); !i.ImpactStart.IsZero() {
		t.Errorf("read %v from a text posted two days later", i.ImpactStart)
	}

	if i := read(undated, "2026-12-16 16:00"); !i.HasImpact() {
		t.Error("a window of the same day was not read")
	}

	if i := read("Requests failed between 14:00 and 15:00 UTC on December 16.", "2026-12-18 16:00"); !i.HasImpact() {
		t.Error("a window with its day was not read")
	}
}
