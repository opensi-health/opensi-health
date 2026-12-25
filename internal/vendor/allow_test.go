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
		"Since 14:00 UTC, requests have been failing. Users saw errors between 14:00 and 15:00 UTC.",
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
