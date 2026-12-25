package official

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Entries of providers' own history feeds, read on 2026-12-25, none with a
// severity filed: the title, a sentence of the text, and what the words say.
// Beside them, words that are no outage of the whole service.
func TestTheWordsOfAFeedEntrySayHowBad(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	const (
		degraded = probe.OfficialDegraded
		partial  = probe.OfficialPartial
		major    = probe.OfficialMajor
	)

	for _, c := range []struct{ title, body, want string }{
		{"Facility issue in us-east2-a", "A small number are still unavailable while we finish hardware checks and the last repairs.", partial},
		{"Facility issue in us-east2-a", "Some instances are currently unavailable.", partial},
		{"Search ingestion delayed in US Region", "Additionally, analytics and gateway manager filtering by newly-created objects may also be unavailable.", partial},
		// Processing is late, and playback catches up.
		{"Delayed processing for desktop app recordings", "Video playback may be unavailable or incomplete for a while after a call ends.", degraded},
		// Two actions of some accounts: the title says nothing of a level, and the text that it was no outage.
		{"Some Outlook accounts cannot archive nor delete certain messages", "After a significant investigation, we've confirmed this was not a widespread outage.", degraded},
		{"Intermittent errors on the Arcade API", "Since approximately 01:06 UTC, the Arcade API (api.arcade.dev) has been briefly unavailable several times.", partial},
		// The outage is GitHub's: Render's own builds and deploys are degraded, as its title says.
		{"Degraded builds/deploys (all regions)", "GitHub continues to report an outage, https://www.githubstatus.com.", degraded},
		{"Degraded performance of API operations due to slow database operations", "Our database cluster performance has further degraded, and the whole platform is facing a major outage.", major},
		// One surface of Zyte's, its dashboard at app.zyte.com: nothing is said of its APIs.
		{"Zyte Dashboard is inaccessible", "We are currently experiencing service disruption affecting app.zyte.com.", partial},
		{"Service disruption", "We are currently investigating an issue where Figma Services are degraded or unavailable because of failures with AWS and other dependencies.", major},
		{"Major Outage: All Workloads Impacted", "We are currently experiencing a major outage due to an outage on our cloud provider (GCP).", major},
		{"API and platform outage", "Between 05:10 and 06:42 UTC on December 19 (12:10 to 1:42am ET), Beam's API rejected requests with 401 errors.", major},
		{"SambaNova Cloud Down", "SambaNova Cloud Down we are investigating the issue", major},
		{"Downtime Due to Post-Release Sync", "We had an outage on our platform.", major},
		{"Temporary Downtime Caused by Cloudflare Issue", "We are looking.", major},
		{"Scheduled downtime", "We are looking.", probe.OfficialMaintenance},
		{"Brief downtime for one region", "We are looking.", degraded},
		// Neon's ES-2331348, as it read while it was open.
		{"ES-2331348", "Between 21:45 UTC and 22:11UTC on November 2, 2026, customers may have experienced errors or unavailability across the Neon Console and API.", partial},

		{"Model issue", "The Llama 4 model is currently unavailable.", partial},
		{"Export issue", "Exports are unavailable.", partial},
		{"Slow deploys", "GitHub is down, so deploys are slow.", degraded},
		{"Deploy issue", "GitHub is down, so deploys are slow.", partial},
		{"API issue", "This is not a major outage.", degraded},
		{"API issue", "The status page is unavailable.", partial},
		{"API issue", "The API is down and will be fixed shortly.", major},
		{"API issue", "The API is down, but we hope to have it restored soon.", major},
		{"API issue", "The API is down in Europe.", partial},
		{"API issue", "The API isn't down.", degraded},
		{"API issue", "We are experiencing an outage of the export tool.", partial},
		{"API issue", "All services except chat are down.", partial},
	} {
		got, err := parseFeed([]byte("<rss><channel><item><title>"+c.title+"</title><description><![CDATA["+c.body+
			"]]></description><pubDate>Fri, 25 Dec 2026 11:00:00 +0000</pubDate></item></channel></rss>"), "", now)
		if err != nil || got.State != c.want {
			t.Errorf("%q / %q: %s (%v), want %s", c.title, c.body, got.State, err, c.want)
		}
	}

	// The service's own name is the whole of it, and "the API" only where the
	// service is one.
	body := []byte("<rss><channel><item><title>Issue</title><description>Figma is down. </description>" +
		"<pubDate>Fri, 25 Dec 2026 11:00:00 +0000</pubDate></item></channel></rss>")
	if got, _ := parseFeed(body, "", now, whose{names: []string{"Figma"}}); got.State != major {
		t.Errorf("its own name: %s", got.State)
	}

	body = []byte("<rss><channel><item><title>Issue</title><description>The API is down.</description>" +
		"<pubDate>Fri, 25 Dec 2026 11:00:00 +0000</pubDate></item></channel></rss>")
	if got, _ := parseFeed(body, "", now, whose{names: []string{"Figma"}, noAPI: true}); got.State != partial {
		t.Errorf("an API of a service that is no API: %s", got.State)
	}
}
