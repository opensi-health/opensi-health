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
		// Two actions of some accounts: the title says nothing of a level, and the text that it was no outage. Some accounts cannot: part of the service.
		{"Some Outlook accounts cannot archive nor delete certain messages", "After a significant investigation, we've confirmed this was not a widespread outage.", partial},
		{"Intermittent errors on the Arcade API", "Since approximately 01:06 UTC, the Arcade API (api.arcade.dev) has been briefly unavailable several times.", partial},
		// The outage is GitHub's: Render's own builds and deploys are degraded, as its title says.
		{"Degraded builds/deploys (all regions)", "GitHub continues to report an outage, https://www.githubstatus.com.", degraded},
		{"Degraded performance of API operations due to slow database operations", "Our database cluster performance has further degraded, and the whole platform is facing a major outage.", major},
		// One surface of Zyte's, its dashboard at app.zyte.com: nothing is said of its APIs.
		{"Zyte Dashboard is inaccessible", "We are currently experiencing service disruption affecting app.zyte.com.", partial},
		{"Service disruption", "We are currently investigating an issue where Figma Services are degraded or unavailable because of failures with AWS and other dependencies.", major},
		{"Major Outage: All Workloads Impacted", "We are currently experiencing a major outage due to an outage on our cloud provider (GCP).", major},
		// "Outage" in a title is a part of the service at most: the text says no more of the whole.
		{"API and platform outage", "Between 05:10 and 06:42 UTC on December 19 (12:10 to 1:42am ET), Beam's API rejected requests with 401 errors.", partial},
		{"SambaNova Cloud Down", "SambaNova Cloud Down we are investigating the issue", major},
		{"Downtime Due to Post-Release Sync", "We had an outage on our platform.", partial},
		// Labelbox rates this one minor, and the next none.
		{"Temporary Downtime Caused by Cloudflare Issue", "We are looking.", partial},
		{"AWS Outage Impacting Labelbox Platform", "We are looking.", degraded},
		{"Outage", "We are looking.", partial},
		{"Major outage", "We are looking.", major},
		{"Major outage of the dashboard", "We are looking.", partial},
		{"Scheduled downtime", "We are looking.", probe.OfficialMaintenance},
		{"Brief downtime for one region", "We are looking.", degraded},
		// Neon's ES-2331348, as it read while it was open.
		{"ES-2331348", "Between 21:45 UTC and 22:11UTC on November 2, 2026, customers may have experienced errors or unavailability across the Neon Console and API.", partial},

		{"Model issue", "The Llama 4 model is currently unavailable.", partial},
		{"Export issue", "Exports are unavailable.", partial},
		{"Slow deploys", "GitHub is down, so deploys are slow.", degraded},
		{"Deploy issue", "GitHub is down, so deploys are slow.", degraded},
		{"API issue", "This is not a major outage.", degraded},
		{"API issue", "The status page is unavailable.", degraded},
		{"API issue", "The API is unavailable, but only for fine-tuning jobs.", partial},
		{"API issue", "The API has been down, but it is working again.", partial},
		{"API issue", "The API went down and we brought it back.", partial},
		{"API issue", "The API is down and will be fixed shortly", major},
		{"Downtime", "We are looking.", partial},
		{"Downtime caused by a database", "We are looking.", partial},
		{"Downtime for one model", "We are looking.", degraded},
		{"Downtime of exports", "We are looking.", degraded},
		{"Post-mortem: downtime last week", "We are looking.", degraded},
		{"Fine-tuning errors", "The service is down.", partial},
		{"Error counts", "Error counts are down to normal levels.", degraded},
		{"Slow API", "Latency is down to 200 ms.", degraded},
		{"Latency down to normal", "We are looking.", degraded},
		{"Deploy issue", "GitHub is down, so our deploys are slow.", degraded},
		{"Deploy issue", "There is an outage at AWS. We see no impact.", degraded},
		{"GitHub is down", "We are looking.", degraded},
		{"Studios not starting", "We are looking.", partial},
		{"API issue", "The API is down and will be fixed shortly.", major},
		{"API issue", "The API is down, but we hope to have it restored soon.", major},
		{"API issue", "The API is down in Europe.", partial},
		{"API issue", "The API isn't down.", degraded},
		{"API issue", "We are experiencing an outage of the export tool.", partial},
		{"API issue", "All services except chat are down.", partial},
	} {
		got, err := parseFeed([]byte("<rss><channel><item><title>"+c.title+"</title><description><![CDATA["+c.body+
			"]]></description><pubDate>Fri, 25 Dec 2026 11:00:00 +0000</pubDate></item></channel></rss>"), "", now,
			whose{names: []string{"SambaNova"}})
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

// "Down" and "unavailable" in a title are the whole service only where the
// title names nothing less.
func TestATitleSaysTheWholeServiceIsDownOnlyOfTheWhole(t *testing.T) {
	anthropic := []string{"Anthropic", "Claude API", "Claude", "claude.ai"}
	openai := []string{"OpenAI", "OpenAI API", "ChatGPT", "chatgpt.com"}
	hub := []string{"Hugging Face", "Hugging Face", "Hub", "Hugging Face Hub"}

	for _, c := range []struct {
		title string
		body  string
		names []string
		noAPI bool
		want  bool
	}{
		{title: "API down", want: true},
		{title: "Everything is down", want: true},
		{title: "Claude.ai down", names: anthropic, want: true},
		{title: "Service disruption on Claude services", names: anthropic, want: true},
		{title: "ChatGPT is unavailable", names: openai, want: true},
		{title: "Hub unavailable", names: hub, want: true},
		{title: "The Hugging Face Hub is down", names: hub, want: true},

		{title: "API is completely down", want: true},
		{title: "API is fully unavailable", want: true},
		{title: "API down for all users", want: true},
		{title: "API down in all regions", want: true},
		{title: "API is down again", want: true},
		{title: "Full service disruption", want: true},
		{title: "Total service disruption", want: true},
		{title: "Notice", body: "The DeepSeek API is unavailable.", names: []string{"DeepSeek"}, want: true},
		{title: "Notice", body: "All DeepSeek services are down.", names: []string{"DeepSeek"}, want: true},

		{title: "Dashboard down"},
		{title: "Dashboard is completely down"},
		{title: "Webhooks down for all users"},
		{title: "API down for some users"},
		{title: "Notice", body: "The DeepSeek dashboard is unavailable.", names: []string{"DeepSeek"}},
		{title: "Notice", body: "All DeepSeek webhook services are down.", names: []string{"DeepSeek"}},
		{title: "Docs site down"},
		{title: "Webhooks unavailable"},
		{title: "Some models unavailable"},
		{title: "Login is down for some users"},
		{title: "Partial service disruption"},
		{title: "Service disruption in eu-west-1"},
		{title: "Cloudflare down", names: openai},
		{title: "Shopping Research Feature Down", names: openai},
		{title: "Email login down", names: anthropic},
		{title: "Image generation unavailable in ChatGPT", names: openai},
		{title: "MCP apps unavailable on Claude.ai", names: anthropic},
		{title: "OpenAI website and Help Center content may be unavailable", names: openai},
		{title: "Was down yesterday"},
		{title: "API was down"},
		{title: "API slowed down"},
		{title: "Shutting down GPT-4 model", names: openai},
		{title: "Scaling down"},
		{title: "Dashboard not down"},
		{title: "API no longer unavailable"},
		{title: "GitHub unavailable", names: hub},
		{title: "API down", noAPI: true},
	} {
		got := severe(feedItem{Title: c.title, Description: c.body}, whose{names: c.names, noAPI: c.noAPI})
		if (got == probe.OfficialMajor) != c.want {
			t.Errorf("%q, %q: %s, major wanted: %v", c.title, c.body, got, c.want)
		}
	}
}
