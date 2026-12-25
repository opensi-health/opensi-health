package vendor

import (
	"testing"
	"time"
)

// I122 in docs/INVARIANTS.md: a window is read only from a sentence of a
// known shape with nothing around it that could make it another time.
func TestI122AWindowNeedsAKnownShapeAndNothingAgainstIt(t *testing.T) {
	const posted, resolved = "2026-12-16 15:20", "2026-12-16 17:00"

	for _, text := range []string{
		"Chat failed between 14:00 and 14:20 UTC. Images failed between 14:40 and 15:50 UTC.",
		"A fix was rolled out between 16:00 and 16:30 UTC and the incident is resolved.",
		"The errors were resolved between 16:00 and 16:30",
		"The errors were resolved between 16:00 and 16:30 UTC.",
		"We will perform maintenance from 16:00 to 16:30 UTC",
		"We deployed between 14:00 and 14:05 UTC, and errors lasted until 16:20",
		"We deployed between 14:00 and 14:05 UTC, and errors lasted until 16:20 UTC.",
		"Between 14:00 and 15:00 UTC our upstream provider had an outage. Our users were affected until 16:30 UTC.",
		"Between 14:00 and 15:00 UTC our upstream provider had an outage.",
		"This is related to the earlier outage between 12:00 and 13:00 UTC.",
		"A previous incident caused errors from 09:00 to 10:00 UTC. We are now seeing the same.",
		"Requests failed between 14:00 and 15:00 UTC. Correction: the impact ended at 15:40 UTC.",
		"Users in EU experienced errors between 14:00 and 15:00 UTC. US users continued to see errors until 16:30 UTC.",
		"Between 14:00 and 14:05 UTC, a faulty deploy went out, which caused elevated errors.",
		"Usage data from 10:00 to 12:00 UTC is missing.",
		"Tokens issued between 08:00 and 09:00 UTC were rejected.",
		"The maximum impact was between 14:00 and 15:00 UTC.",
		"The majority of errors occurred between 14:00 and 15:00 UTC.",
		"Requests failed between 14:00 and 15:00 UTC, and latency stayed high.",
		"Requests failed between 14:00 and 15:00 UTC and continued to fail until later.",
		"Unlike the outage from 09:00 to 10:00 UTC, sign-ins failed.",
		"Requests failed between 14:00 and 15:00 UTC while we shipped a release.",
		"Logs from 14:00 to 15:00 UTC are unavailable.",
		"Users who signed up between 14:00 and 15:00 UTC saw errors.",
		"API keys created between 14:00 and 15:00 UTC failed.",
		"Records written from 14:00 to 15:00 UTC are unavailable.",
		"Between 14:00 and 15:00 UTC we saw a vendor outage that caused errors.",
		"Between 14:00 and 15:00 UTC, our engineers looked at the errors.",
		"Requests failed between 14:00 and 15:00 UTC. Some requests are still failing.",
		// Words that are not of the few a sentence may be made of.
		"Between 14:00 and 15:00 UTC, the API was unavailable.",
		"From 14:00 to 15:00 UTC, Chat was unavailable.",
		"From 14:00 to 15:00 UTC, the image service returned errors.",
		"Requests were unable to complete between 14:00 and 15:00 UTC.",
		"We have identified an issue which affected our models from 14:00 to 15:00 UTC, resulting in elevated errors.",
	} {
		if got, ok := Impact(text, ts(t, posted), ts(t, resolved)); ok {
			t.Errorf("%q: read as %v to %v", text, got.Start, got.End)
		}
	}

	for _, text := range []string{
		"Between 14:00 and 15:00 UTC, some users experienced errors.",
		"Most requests failed between 14:00 and 15:00 UTC.",
		"Between 14:00 and 15:00 UTC, customers saw elevated latency.",
		"Impact occurred from 14:00 to 15:00 UTC.",
		"Impact lasted from 14:00 to 15:00 UTC.",
		"The add-in began disappearing at 14:00 UTC, and this stopped at 15:00 UTC.",
	} {
		got, ok := Impact(text, ts(t, posted), ts(t, resolved))
		if !ok || !got.Start.Equal(ts(t, "2026-12-16 14:00")) || !got.End.Equal(ts(t, "2026-12-16 15:00")) {
			t.Errorf("%q: %v to %v (%v), want 14:00 to 15:00", text, got.Start, got.End, ok)
		}
	}
}

// Nothing posted after the text that states a window may speak against it.
func TestI122ALaterUpdateCanTakeAWindowAway(t *testing.T) {
	up := func(at, state, text string) Update {
		return Update{At: ts(t, "2026-12-16 "+at), State: state, Text: text}
	}

	for name, c := range map[string]struct {
		updates []Update
		window  bool
	}{
		"a postmortem corrects the end": {[]Update{
			up("15:10", "resolved", "Users were affected between 15:00 and 16:00 UTC."),
			up("18:00", "postmortem", "Correction: users were affected until 16:45 UTC, not 16:00"),
		}, false},
		"still failing after the end": {[]Update{
			up("15:20", "investigating", "We are investigating."),
			up("16:20", "monitoring", "Requests are still failing"),
			up("17:00", "resolved", "Requests failed between 15:00 and 15:10 UTC."),
		}, false},
		"still investigating, nothing fails": {[]Update{
			up("15:20", "investigating", "We are investigating errors."),
			up("16:20", "monitoring", "Errors are no longer seen. We are continuing to monitor."),
			up("17:00", "resolved", "Requests failed between 15:00 and 15:10 UTC."),
		}, false}, // "Errors are no longer seen" is no sentence that may stand beside one
		"a postmortem with no time": {[]Update{
			up("17:00", "resolved", "Requests failed between 15:00 and 15:10 UTC."),
			up("18:00", "postmortem", "A full queue caused this."),
		}, false},
		"words that may stand beside it": {[]Update{
			up("15:05", "investigating", "We are investigating errors."),
			up("17:00", "resolved", "Requests failed between 15:00 and 15:10 UTC. We apologize for the inconvenience."),
		}, true},
	} {
		i := Incident{Updates: c.updates}
		i.settle(time.Time{}, time.Time{})
		i.readImpact()

		if i.HasImpact() != c.window {
			t.Errorf("%s: %v to %v, want a window: %v", name, i.ImpactStart, i.ImpactEnd, c.window)
		}
	}
}

// A later reading that speaks against a window it had takes it away.
func TestI122AMergedRecordDropsAWindowSpokenAgainst(t *testing.T) {
	read := func(extra ...Update) Incident {
		i := Incident{Updates: append([]Update{
			{At: ts(t, "2026-12-16 15:10"), State: "resolved", Text: "Users were affected between 14:00 and 15:00 UTC."},
		}, extra...)}
		i.settle(time.Time{}, time.Time{})
		i.readImpact()

		return i
	}

	old := read()
	now := read(Update{At: ts(t, "2026-12-16 18:00"), State: "postmortem", Text: "Correction: the impact ended at 15:40 UTC."})

	if got := Merge(old, now); !old.HasImpact() || got.HasImpact() {
		t.Errorf("had %v, kept %v to %v", old.HasImpact(), got.ImpactStart, got.ImpactEnd)
	}
}

// A feed's stamp is read in the zone it names; with a zone not known here,
// the time of the first post is not known.
func TestI121AFeedStampIsReadInItsOwnZone(t *testing.T) {
	read := func(zone string) Incident {
		body := "<rss><channel><item><title>API errors</title><link>https://s.example/incidents/a</link><description><![CDATA[" +
			"<p>Dec 15, 09:00 " + zone + "</p><p>Resolved - Requests failed between 16:00 and 16:30 UTC.</p>" +
			"<p>Dec 15, 08:10 " + zone + "</p><p>Investigating - We are investigating this issue.</p>" +
			"]]></description><pubDate>Tue, 15 Dec 2026 17:00:00 +0000</pubDate></item></channel></rss>"

		list, err := Parse("rss", []byte(body), "s.example", "https://s.example", readAt)
		if err != nil || len(list) != 1 {
			t.Fatalf("%s: %v, %d records", zone, err, len(list))
		}

		return list[0]
	}

	if got := read("PST"); !got.PostedAt.Equal(ts(t, "2026-12-15 16:10")) || !got.ResolvedAt.Equal(ts(t, "2026-12-15 17:00")) || !got.HasImpact() {
		t.Errorf("PST: posted %v, resolved %v, window %v", got.PostedAt, got.ResolvedAt, got.HasImpact())
	}

	for _, zone := range []string{"CET", "IST", "UTC+2"} {
		got := read(zone)
		if !got.PostedAt.IsZero() || !got.FirstPost().IsZero() || !got.ImpactStart.IsZero() || got.Open() || len(got.Updates) != 2 {
			t.Errorf("%s: posted %v, resolved %v, window from %v, %d updates", zone, got.PostedAt, got.ResolvedAt, got.ImpactStart, len(got.Updates))
		}
	}
}

func TestI121WorkRunOnAScheduleIsNoMaintenance(t *testing.T) {
	for title, want := range map[string]bool{"Scheduled jobs failing": false, "Scheduled database upgrade": true} {
		list, err := Parse("rss", []byte("<rss><channel><item><title>"+title+"</title><link>https://s.example/incidents/a</link>"+
			"<description>We are looking.</description><pubDate>Tue, 15 Dec 2026 17:00:00 +0000</pubDate></item></channel></rss>"), "s.example", "https://s.example", readAt)
		if err != nil || len(list) != 1 || list[0].Maintenance != want {
			t.Errorf("%q: %v, %+v; want maintenance %v", title, err, list, want)
		}
	}
}

// A window is not read from a record its vendor opened again, nor beside a
// vendor still investigating after the window ended.
func TestI122NoWindowWhereTheEndIsInDoubt(t *testing.T) {
	up := func(at, state, text string) Update {
		return Update{At: ts(t, "2026-12-16 "+at), State: state, Text: text}
	}

	const told = "Requests failed between 15:00 and 15:10 UTC."

	for name, c := range map[string]struct {
		updates []Update
		window  bool
	}{
		"investigating before the end": {[]Update{up("15:05", "investigating", "We are investigating errors."), up("17:00", "resolved", told)}, true},
		"investigating after the end":  {[]Update{up("15:20", "investigating", "We are investigating errors."), up("17:00", "resolved", told)}, false},
		"opened again":                 {[]Update{up("15:12", "resolved", "Resolved."), up("16:00", "monitoring", "Monitoring."), up("17:00", "resolved", told)}, false},
		"a window in brackets agrees":  {[]Update{up("17:00", "resolved", "Requests failed from 07:00 to 07:10 PT (15:00 to 15:10 UTC).")}, true},
		"a window in brackets differs": {[]Update{up("17:00", "resolved", "Requests failed from 07:00 to 07:10 PT (15:00 to 15:40 UTC).")}, false},
		"a window in brackets unread":  {[]Update{up("17:00", "resolved", "Requests failed from 15:00 to 15:10 UTC (16:00 to 16:10 XYZ).")}, false},
		"a window in brackets unended": {[]Update{up("17:00", "resolved", "Requests failed from 15:00 to 15:10 UTC (16:00 to later).")}, false},
	} {
		_, _, ok := ImpactOf(c.updates, ts(t, "2026-12-16 15:02"), ts(t, "2026-12-16 17:00"))
		if ok != c.window {
			t.Errorf("%s: window %v, want %v", name, ok, c.window)
		}
	}
}
