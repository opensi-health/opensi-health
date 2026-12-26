package official

import (
	"strings"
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

	// The Grok app is the product "Grok", and none of those whose names begin
	// like it.
	app, err := parseFeed([]byte(xaiFeed), "Grok", now)
	if err != nil {
		t.Fatal(err)
	}

	if app.State != probe.OfficialMajor || app.IncidentTitle != "Login issues" || len(probe.UnpackNotices(app.Notices)) != 1 {
		t.Errorf("the Grok app = %v %q %s, want its own outage alone", app.State, app.IncidentTitle, app.Notices)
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

// I164: the page files one incident once for each part of a product that it
// touched, each with a link of its own. For the service it is one incident, by
// the page's id, open or closed.
func TestI164AnIncidentFiledForEachPartIsOne(t *testing.T) {
	entry := func(product, part, path, id, state string) string {
		return "<item><title>[" + product + ": " + part + "] Uploads failing</title><link>https://status.x.ai/" + path + "/" + id + "</link><guid>" + id + `</guid>
<category>disruption</category><category>` + state + `</category>
<description>&lt;h3&gt;` + state + `&lt;/h3&gt;&lt;p&gt;We are investigating.&lt;/p&gt;</description>
<pubDate>Fri, 25 Dec 2026 23:24:04 GMT</pubDate></item>`
	}
	now := time.Date(2026, 12, 25, 23, 40, 0, 0, time.UTC)
	feed := func(items ...string) []byte {
		return []byte(`<rss version="2.0"><channel>` + strings.Join(items, "") + `</channel></rss>`)
	}
	four := func(state string) []string {
		return []string{
			entry("Grok", "Android", "android-app", "ps_1", state), entry("Grok", "grok.com", "grok-com", "ps_1", state),
			entry("Grok", "Imagine", "imagine", "ps_1", state), entry("Grok", "iOS", "ios-app", "ps_1", state),
		}
	}
	read := func(product string, body []byte) probe.OfficialState {
		t.Helper()

		got, err := parseFeed(body, product, now)
		if err != nil {
			t.Fatal(err)
		}

		return got
	}

	open := read("Grok", feed(four("investigating")...))
	if n := probe.UnpackNotices(open.Notices); open.State != probe.OfficialPartial || len(n) != 1 || n[0].ID != "ps_1" || len(n[0].Updates) != 1 ||
		n[0].Updates[0].URL != "https://status.x.ai/android-app/ps_1" {
		t.Errorf("open in four parts = %v %+v, want one incident with one update", open.State, n)
	}

	// A part added in front later does not make it another incident.
	more := append([]string{entry("Grok", "API key page", "aaa", "ps_1", "investigating")}, four("investigating")...)
	if n := probe.UnpackNotices(read("Grok", feed(more...)).Notices); len(n) != 1 || n[0].ID != "ps_1" {
		t.Errorf("with a part added = %+v", n)
	}

	// Another incident beside it stays one of its own.
	two := append(four("investigating"), entry("Grok", "Voice", "voice", "ps_2", "investigating"))
	if n := probe.UnpackNotices(read("Grok", feed(two...)).Notices); len(n) != 2 {
		t.Errorf("two incidents = %+v", n)
	}

	over := read("Grok", feed(four("resolved")...))
	if e := probe.UnpackEnded(over.Ended); over.State != probe.OfficialOperational || len(e) != 1 || e[0].ID != "ps_1" {
		t.Errorf("closed in four parts = %v %+v, want one that ended", over.State, e)
	}

	// It lasts until it is over for every part, and is as bad as the worst.
	outage := func(s string) string { return strings.Replace(s, "disruption", "outage", 1) }
	info := func(s string) string { return strings.Replace(s, "disruption", "info", 1) }

	for name, c := range map[string]struct {
		items []string
		state string
		n     int
	}{
		"the first part over": {[]string{entry("Grok", "iOS", "ios-app", "ps_1", "resolved"), outage(entry("Grok", "grok.com", "grok-com", "ps_1", "investigating"))}, probe.OfficialMajor, 1},
		"the last part over":  {[]string{outage(entry("Grok", "grok.com", "grok-com", "ps_1", "investigating")), entry("Grok", "iOS", "ios-app", "ps_1", "resolved")}, probe.OfficialMajor, 1},
		"the first part less": {[]string{info(entry("Grok", "iOS", "ios-app", "ps_1", "investigating")), outage(entry("Grok", "grok.com", "grok-com", "ps_1", "investigating"))}, probe.OfficialMajor, 1},
	} {
		got := read("Grok", feed(c.items...))
		if n := probe.UnpackNotices(got.Notices); got.State != c.state || len(n) != c.n || n[0].ID != "ps_1" || len(probe.UnpackEnded(got.Ended)) != 0 {
			t.Errorf("%s = %v %+v, ended %s", name, got.State, n, got.Ended)
		}
	}

	// Each part's one entry is dated at its start: the incident began with the
	// earliest, whichever part is read, open or over.
	later := func(s string) string { return strings.Replace(s, "23:24:04", "23:34:04", 1) }
	start := time.Date(2026, 12, 25, 23, 24, 4, 0, time.UTC)

	apart := read("Grok", feed(outage(later(entry("Grok", "Android", "android-app", "ps_1", "investigating"))), entry("Grok", "grok.com", "grok-com", "ps_1", "investigating")))
	if !apart.IncidentStarted.Equal(start) || apart.State != probe.OfficialMajor {
		t.Errorf("parts of different dates = %v from %v, want from %v", apart.State, apart.IncidentStarted, start)
	}

	apart = read("Grok", feed(later(entry("Grok", "Android", "android-app", "ps_1", "resolved")), entry("Grok", "grok.com", "grok-com", "ps_1", "resolved")))
	if e := probe.UnpackEnded(apart.Ended); len(e) != 1 || !e[0].End.Equal(start) {
		t.Errorf("over, of different dates = %+v, want no date after the start", e)
	}

	// Where a part has an entry for each update, it is over with the last.
	apart = read("Grok", feed(entry("Grok", "Android", "android-app", "ps_1", "investigating"), strings.Replace(entry("Grok", "Android", "android-app", "ps_1", "resolved"), "23:24:04", "23:28:00", 1),
		entry("Grok", "grok.com", "grok-com", "ps_1", "investigating"), strings.Replace(entry("Grok", "grok.com", "grok-com", "ps_1", "resolved"), "23:24:04", "23:36:00", 1)))
	if e := probe.UnpackEnded(apart.Ended); len(e) != 1 || e[0].End.Format("15:04") != "23:36" {
		t.Errorf("closed one after the other = %+v, want 23:36", e)
	}

	// None of it is the API's, Cursor's or the bot's.
	for _, product := range []string{"Grok API", "Grok Build", "Grok Bot"} {
		if got := read(product, feed(four("investigating")...)); got.State != probe.OfficialOperational || got.Notices != "" {
			t.Errorf("%s = %v %s", product, got.State, got.Notices)
		}
	}
}
