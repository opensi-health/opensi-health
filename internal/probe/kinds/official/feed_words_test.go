package official

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// "Down", "outage" or "unavailable" somewhere in the body of a notice is not
// an outage of the whole service: its title says that, or a whole phrase in
// the body ("the API is down"). The first three are notices as their
// feeds gave them in 2026, cut to the entry.
func TestAWordInTheBodyOfANoticeIsNoMajorOutage(t *testing.T) {
	now := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)

	for name, c := range map[string]struct{ title, body, want string }{
		"OpenRouter, one model": {"Elevated errors on inclusionAI: Ling 3.0 Flash",
			"<strong>Identified</strong> - Ling 3.0 Flash (inclusionai/ling-3.0-flash) is currently unavailable from its provider. We are monitoring and will return the model to normal service once available.",
			probe.OfficialPartial},
		"OpenRouter, an upstream outage": {"Failing requests on Meta Provider",
			"<strong>Identified</strong> - We have identified an upstream outage affecting Meta Muse models on OpenRouter.", probe.OfficialDegraded},
		"Hugging Face, in the title": {"Hub unavailable", "Hugging Face platform is unavailable from most regions in the world. We are working on a mitigation.",
			probe.OfficialMajor},

		"some users":         {"Dashboard is slow", "The dashboard may be unavailable for some users.", probe.OfficialDegraded},
		"scaled down":        {"Slow responses", "We have scaled down a pool while we investigate.", probe.OfficialDegraded},
		"a phrase":           {"API errors", "The API is down.", probe.OfficialMajor},
		"a major outage":     {"API errors", "We are investigating a major outage.", probe.OfficialMajor},
		"title, major":       {"Major outage of the API", "We are looking.", probe.OfficialMajor},
		"title, partial":     {"Partial outage of the API", "We are looking.", probe.OfficialPartial},
		"plural error rates": {"Issue with the API", "We see elevated errors; some requests are down.", probe.OfficialPartial},
	} {
		got, err := parseFeed([]byte("<rss><channel><item><title>"+c.title+"</title><description><![CDATA["+c.body+
			"]]></description><pubDate>Tue, 22 Dec 2026 18:43:16 +0000</pubDate></item></channel></rss>"), "", now,
			whose{names: []string{"Hugging Face", "Hub"}})
		if err != nil || got.State != c.want {
			t.Errorf("%s: %s (%v), want %s", name, got.State, err, c.want)
		}
	}

	// Filed under a severity, the page is taken at its word.
	got, err := parseFeed([]byte("<rss><channel><item><title>API errors</title><category>outage</category><description>We are looking.</description>"+
		"<pubDate>Tue, 22 Dec 2026 18:43:16 +0000</pubDate></item></channel></rss>"), "", now)
	if err != nil || got.State != probe.OfficialMajor {
		t.Errorf("filed as an outage: %s (%v)", got.State, err)
	}
}

// A body that says the whole service is out is a major outage though the
// title is neutral; one that says it of a part, or that may be so, is not.
func TestABodyThatSaysTheServiceIsOutIsAMajorOutage(t *testing.T) {
	now := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)
	read := func(body string) string {
		got, err := parseFeed([]byte("<rss><channel><item><title>API issue</title><description><![CDATA["+body+
			"]]></description><pubDate>Tue, 22 Dec 2026 18:43:16 +0000</pubDate></item></channel></rss>"), "", now, whose{names: []string{"ChatGPT"}})
		if err != nil {
			t.Fatal(err)
		}

		return got.State
	}

	for _, body := range []string{
		"The API is currently unavailable.",
		"The API is completely unavailable. All requests are failing.",
		"ChatGPT is unavailable for all users.",
		"We are experiencing an outage of the API.",
		"All services have been down since 14:00 UTC.",
		"The API is now down.",
		"This is a total outage.",
		"There is a widespread outage affecting all customers.",
		"We are investigating. The service is completely down. Some engineers are on it.",
	} {
		if got := read(body); got != probe.OfficialMajor {
			t.Errorf("%q: %v, want a major outage", body, got)
		}
	}

	for _, body := range []string{
		"The API is down for some users in Asia",
		"Error counts are down to normal levels",
		"the dashboard may be unavailable for some users",
		"we have scaled down",
		"The console is unavailable.",
		"The docs are now down.",
		"One model is currently unavailable.",
		"A subset of requests is failing, and one region might be completely down.",
		"The API is no longer down.",
		"The full outage has been resolved.",
		"Traffic has been scaled down.",
		"Error rates have been down to normal.",
	} {
		if got := read(body); got == probe.OfficialMajor {
			t.Errorf("%q: read as a major outage", body)
		}
	}
}

func TestWorkRunOnAScheduleIsNoMaintenance(t *testing.T) {
	for title, want := range map[string]bool{
		"Scheduled jobs failing": false, "Scheduled tasks are delayed": false,
		"Scheduled maintenance": true, "Scheduled database upgrade": true, "Maintenance of scheduled jobs": true,
	} {
		if got := feedMaintenance(feedItem{Title: title}); got != want {
			t.Errorf("%q: maintenance %v, want %v", title, got, want)
		}
	}
}
