package official

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// A status.x.ai feed in its own shape: one entry per affected product, each
// titled "[Group: Component] Title" and filed under a severity and a state.
const xaiFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>xAI Status</title>
<item><title>[Grok Build: Desktop] Tab completion requests failing</title>
<link>https://status.x.ai/incidents/ps_1#build-desktop</link><guid>ps_1</guid>
<category>outage</category>
<description>&lt;h3&gt;Status: INVESTIGATING&lt;/h3&gt;&lt;p&gt;Severity: outage&lt;/p&gt;</description>
<pubDate>Sat, 12 Dec 2026 10:00:00 +0000</pubDate></item>
<item><title>[Grok API: Chat] Elevated latency on chat completions</title>
<link>https://status.x.ai/incidents/ps_2#api-chat</link><guid>ps_2</guid>
<category>disruption</category><category>resolved</category>
<description>&lt;h3&gt;Status: RESOLVED&lt;/h3&gt;&lt;p&gt;Severity: disruption&lt;/p&gt;</description>
<pubDate>Sat, 12 Dec 2026 09:00:00 +0000</pubDate></item>
<item><title>[Grok: grok.com] Login issues</title>
<link>https://status.x.ai/incidents/ps_3#grok-com</link><guid>ps_3</guid>
<category>outage</category>
<description>&lt;h3&gt;Status: INVESTIGATING&lt;/h3&gt;</description>
<pubDate>Sat, 12 Dec 2026 11:00:00 +0000</pubDate></item>
</channel></rss>`

// I23: on a status page shared by several products, a service reads only the
// entries of its own product. Cursor is "Grok Build" on status.x.ai and xAI's
// API is "Grok API"; an outage of one is never the other's, and the product's
// name is not part of the title shown.
func TestI23ASharedFeedIsReadOnlyForTheServicesOwnProduct(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	cursor, err := parseFeed([]byte(xaiFeed), "Grok Build", now)
	if err != nil {
		t.Fatal(err)
	}

	if cursor.State != probe.OfficialMajor || cursor.IncidentTitle != "Tab completion requests failing" {
		t.Errorf("Cursor (Grok Build) = %v %q, want a major outage titled without its product", cursor.State, cursor.IncidentTitle)
	}

	api, err := parseFeed([]byte(xaiFeed), "Grok API", now)
	if err != nil {
		t.Fatal(err)
	}

	if api.State != probe.OfficialOperational {
		t.Errorf("xAI API (Grok API) = %v %q: its only incident is resolved, and grok.com and Grok Build are other products",
			api.State, api.IncidentTitle)
	}

	none, err := parseFeed([]byte(xaiFeed), "Grok Bot", now)
	if err != nil {
		t.Fatal(err)
	}

	if none.State != probe.OfficialOperational {
		t.Errorf("a product with no entry = %v, want operational", none.State)
	}

	// The group is read from the title; a component after the colon is not
	// a group of its own.
	for title, want := range map[string]string{
		"[Grok API: Chat] API model outage": "Grok API",
		"[Grok Bot] Slow replies":           "Grok Bot",
		"No product named":                  "",
	} {
		if g, _ := group(title); g != want {
			t.Errorf("group(%q) = %q, want %q", title, g, want)
		}
	}
}

// I24: a feed that files an entry under its severity and state is taken at
// its word, and a Datadog page's "Resolved - " closes the incident.
func TestI24AFeedsOwnSeverityAndStateComeFirst(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	disruption := `<rss version="2.0"><channel><item><title>[Grok API: Images] Image generation slow</title>
<link>https://status.x.ai/i/4</link><category>disruption</category>
<description>Status: INVESTIGATING. Some requests are down.</description>
<pubDate>Sat, 12 Dec 2026 11:30:00 +0000</pubDate></item></channel></rss>`

	got, err := parseFeed([]byte(disruption), "Grok API", now)
	if err != nil {
		t.Fatal(err)
	}

	if got.State != probe.OfficialPartial {
		t.Errorf("a disruption = %v, want a partial outage whatever its text says", got.State)
	}

	// status.openrouter.ai, a Datadog page: the newest update opens the body.
	datadog := `<rss version="2.0"><channel>
<item><title>Azure provider down</title><link>https://status.openrouter.ai/incidents/a</link><category>incident</category>
<description>&lt;small&gt;Dec 12, 11:40 UTC&lt;/small&gt;&lt;br&gt;&lt;strong&gt;Resolved&lt;/strong&gt; - Requests to Azure succeed again.&lt;br&gt;&lt;small&gt;Dec 12, 11:00 UTC&lt;/small&gt;&lt;br&gt;&lt;strong&gt;Investigating&lt;/strong&gt; - Azure is returning errors.</description>
<pubDate>Sat, 12 Dec 2026 11:40:00 +0000</pubDate></item></channel></rss>`

	got, err = parseFeed([]byte(datadog), "", now)
	if err != nil {
		t.Fatal(err)
	}

	if got.State != probe.OfficialOperational {
		t.Errorf("a Datadog incident marked Resolved = %v %q, want operational", got.State, got.IncidentTitle)
	}

	open := `<rss version="2.0"><channel>
<item><title>Meta models returning errors</title><link>https://status.openrouter.ai/incidents/b</link><category>incident</category>
<description>&lt;small&gt;Dec 12, 11:00 UTC&lt;/small&gt;&lt;br&gt;&lt;strong&gt;Investigating&lt;/strong&gt; - Elevated error rates on Meta models.</description>
<pubDate>Sat, 12 Dec 2026 11:00:00 +0000</pubDate></item></channel></rss>`

	got, err = parseFeed([]byte(open), "", now)
	if err != nil {
		t.Fatal(err)
	}

	if got.State != probe.OfficialPartial || got.IncidentTitle != "Meta models returning errors" {
		t.Errorf("an open Datadog incident = %v %q, want a partial outage with its title", got.State, got.IncidentTitle)
	}
}
