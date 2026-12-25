package vendor

import (
	"testing"
	"time"
)

// A window is read only from a sentence that is as a whole one of a known few,
// with nothing else the vendor wrote of the incident saying more.
func TestI122OnlyAWholeKnownSentenceIsAWindow(t *testing.T) {
	const posted, resolved = "2026-12-15 14:10", "2026-12-15 17:00"

	for _, text := range []string{
		"Between 14:00 and 15:00 UTC, Cloudflare experienced an outage. Our service was degraded as a result.",
		"AWS us-east-1 was unavailable between 14:00 and 15:00 UTC, which slowed our recovery.",
		"Users saw errors between 14:00 and 15:00 UTC, and a smaller number for another hour.",
		"Chat failed between 14:00 and 14:20 UTC. Images failed for a further hour.",
		"Users saw errors between 14:00 and 15:00 UTC in us-east-1. Other regions had errors for longer.",
		"We saw total downtime between 14:00 and 15:00 UTC. Partial degradation lasted two more hours.",
		"Users saw errors between 14:00 and 15:00 UTC. Partial degradation lasted two more hours.",
		"Requests began to fail between 14:00 and 14:10 UTC.",
		"Users first experienced errors between 14:00 and 14:10 UTC.",
		"Between 14:00 and 14:05 UTC, a primary node failed, causing errors for customers.",
		"We failed over to a standby between 14:00 and 14:05 UTC.",
		"In the first incident, requests failed between 14:00 and 14:05 UTC. In the second, all of them did.",
		"During the first phase, requests failed between 14:00 and 14:05 UTC.",
		"If you saw errors between 14:00 and 15:00 UTC, please retry.",
		"Jobs that failed between 14:00 and 15:00 UTC need a rerun.",
		"Requests failed between 14:00 and 15:00 UTC. Some still fail.",
		"Requests failed between 14:00 and 15:00 UTC. They failed again later.",
		"Requests failed between 14:00 and 15:00 UTC. Correction: it was longer.",
		"Requests failed between 14:00 and 15:00 UTC. A fix was deployed at 15:30 UTC.",
		"Requests failed between 14:00 and 15:00 UTC to Cloudflare.",
		"Requests to our partner failed between 14:00 and 15:00 UTC.",
		"Between 14:00 and 15:00 UTC, the dashboard was slow and customers saw errors.",
		"Since 13:00 UTC, requests have been failing. Users saw errors between 14:00 and 15:00 UTC.",
		"Since 15:00 UTC, images have been failing. Users saw errors between 14:00 and 15:00 UTC.",
	} {
		if got, ok := Impact(text, ts(t, posted), ts(t, resolved)); ok {
			t.Errorf("%q: read %v to %v", text, got.Start, got.End)
		}
	}

	for _, text := range []string{
		"Users saw errors between 14:00 and 15:00 UTC.",
		"Between 14:00 and 15:00 UTC, some users experienced elevated errors when using Claude.",
		"Most requests failed from 14:00 to 15:00 UTC.",
		"Between 14:00 and 15:00 UTC on December 15, API calls returned errors.",
		"Customers may have experienced timeouts or increased latency between 14:00 and 15:00 UTC.",
	} {
		got, ok := Impact(text, ts(t, posted), ts(t, resolved))
		if !ok || !got.Start.Equal(ts(t, "2026-12-15 14:00")) || !got.End.Equal(ts(t, "2026-12-15 15:00")) {
			t.Errorf("%q: read %v, %v to %v", text, ok, got.Start, got.End)
		}
	}

	// Another text of the record takes the window away just the same.
	i := Incident{Updates: []Update{
		{At: ts(t, posted), State: "investigating", Text: "Some requests have been failing for longer than an hour."},
		{At: ts(t, resolved), State: "resolved", Text: "Users saw errors between 14:00 and 15:00 UTC."},
	}}
	i.settle(time.Time{}, time.Time{})

	if i.readImpact(); i.HasImpact() {
		t.Errorf("read %v to %v", i.ImpactStart, i.ImpactEnd)
	}
}

// Beside the window stand only sentences of a closed list: any other, in the
// update that states it or in another, leaves no window.
func TestI122NothingElseStandsBesideAWindow(t *testing.T) {
	const window = "Users saw errors between 14:00 and 15:00 UTC."

	read := func(updates ...Update) bool {
		_, _, ok := ImpactOf(updates, ts(t, "2026-12-15 14:10"), ts(t, "2026-12-15 17:00"))

		return ok
	}
	first := func(at, text string) Update { return Update{At: ts(t, at), State: "investigating", Text: text} }
	last := func(text string) Update { return Update{At: ts(t, "2026-12-15 17:00"), State: "resolved", Text: text} }

	for _, s := range []string{
		"Latency stayed elevated afterwards.", "Claude Code remains degraded.", "Error rates have remained elevated since then.",
		"The EU region recovered later.", "Full recovery took 2h.", "Full recovery took 90 mins.", "Full recovery came at 1540 UTC.",
		"Update: the times above are wrong.", "Previous incident:", "Peak impact:", "Impact on Batches was not over then.",
	} {
		if read(last(window + " " + s)) {
			t.Errorf("read with %q in the same update", s)
		}

		if read(first("2026-12-15 14:10", s), last(window)) {
			t.Errorf("read with %q in another update", s)
		}
	}

	for _, s := range []string{"Previous incident: " + window, "Peak impact: " + window} {
		if read(last(s)) {
			t.Errorf("read %q", s)
		}
	}

	for _, s := range []string{
		"The issue has been resolved.", "This has been resolved.", "A fix has been deployed and we are monitoring for recovery.",
		"We apologize for any inconvenience.", "Thank you for your patience.",
	} {
		if !read(first("2026-12-15 14:10", "We are investigating this issue."), last(window+" "+s)) {
			t.Errorf("not read with %q", s)
		}
	}

	// A start alone beside it: of the window's own start and day, saying that
	// requests or customers fail, and posted no later than the window's end.
	for s, want := range map[string]bool{
		"Since 14:00 UTC, requests have been failing.":                 true,
		"Since 14:00 UTC on December 15, customers have seen errors.":  true,
		"Since 14:00 UTC on December 14, requests have been failing.":  false,
		"Since 14:00 UTC the API is healthy.":                          false,
		"Since 14:00 UTC, requests are no longer failing.":             false,
		"Since 14:00 UTC, the image service has been failing.":         false,
		"Since 13:00 UTC, requests have been failing.":                 false,
		"Since 14:00 UTC yesterday, requests have been failing.":       false,
		"Since 14:00 UTC, requests have been failing for some 2 hrs.":  false,
		"Since 14:00 UTC, requests failed and then stayed slow after.": false,
	} {
		if got := read(first("2026-12-15 14:10", s), last(window)); got != want {
			t.Errorf("%q beside the window: read %v, want %v", s, got, want)
		}

		if read(first("2026-12-15 16:00", s), last(window)) {
			t.Errorf("%q posted after the window: read", s)
		}
	}
}
