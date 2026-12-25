package web

import (
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// One provider's feed lists that provider's incidents and nobody else's.
func TestAProvidersFeedListsOnlyItsOwnIncidents(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	var want int

	for _, inc := range w.Engine.Snapshot().Public().Incidents {
		if inc.Service == "anthropic" {
			want++
		}
	}

	if want == 0 {
		t.Fatal("the fixture has no anthropic incident: the test proves nothing")
	}

	var feed struct {
		Title string `xml:"channel>title"`
		Items []struct {
			Title string `xml:"title"`
		} `xml:"channel>item"`
	}

	res := do(t, w.rssService, in{path: map[string]string{"slug": "anthropic"}})
	if err := xml.Unmarshal([]byte(res.body), &feed); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(feed.Title, "Anthropic") {
		t.Errorf("the feed is titled %q", feed.Title)
	}

	if len(feed.Items) != want {
		t.Errorf("the feed has %d items, want %d", len(feed.Items), want)
	}

	for _, item := range feed.Items {
		if !strings.HasPrefix(item.Title, "Anthropic") {
			t.Errorf("item %q is not Anthropic's", item.Title)
		}
	}

	if res := do(t, w.rssService, in{path: map[string]string{"slug": "no-such-api"}}); res.code != 404 {
		t.Errorf("an unknown service's feed answered %d, want 404", res.code)
	}
}

// The status page links its provider's feed.
func TestTheStatusPageLinksItsFeed(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	body := do(t, w.status, in{path: map[string]string{"slug": "anthropic"}}).body
	if !strings.Contains(body, `href="/rss/anthropic.xml"`) {
		t.Error("the Anthropic status page does not link /rss/anthropic.xml")
	}
}

// An item is titled with the provider's own title and dated by our first
// reading, newest first; its text keeps the provider's earlier start.
func TestAFeedItemHasTheProvidersTitleAndOurFirstReading(t *testing.T) {
	t.Parallel()

	var began, read time.Time

	w, _ := siteWith(t, func(now time.Time, id func(string) uint32) []incident.Incident {
		read = now.Add(-time.Hour).Truncate(time.Second)
		began = read.AddDate(0, 0, -44)
		mk := func(n uint64, start, vendor time.Time, title string) incident.Incident {
			return incident.Incident{
				ID: n, ServiceID: id("cloudflare"), Service: "cloudflare", ServiceName: "Cloudflare", StartedAt: start,
				Severity: status.Degraded, Current: status.Degraded,
				Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: title, VendorStarted: vendor},
			}
		}

		return []incident.Incident{mk(901, read, began, "Errors with Workers"), mk(902, read.Add(-24*time.Hour), time.Time{}, "Slow dashboard")}
	})

	var feed struct {
		Items []struct {
			Title string `xml:"title"`
			Date  string `xml:"pubDate"`
			Text  string `xml:"description"`
		} `xml:"channel>item"`
	}

	res := do(t, w.rssService, in{path: map[string]string{"slug": "cloudflare"}})
	if err := xml.Unmarshal([]byte(res.body), &feed); err != nil {
		t.Fatal(err)
	}

	if len(feed.Items) != 2 {
		t.Fatalf("%d items, want 2", len(feed.Items))
	}

	first := feed.Items[0]
	if first.Title != "Cloudflare degraded: Errors with Workers (ongoing)" || first.Date != read.UTC().Format(time.RFC1123Z) {
		t.Errorf("the first item is %q, dated %s", first.Title, first.Date)
	}

	if n := strings.Count(first.Text, "The provider gives "); n != 1 || !strings.Contains(first.Text, began.UTC().Format("15:04 UTC")+" as the start; we first read it at ") {
		t.Errorf("the text %q does not say once when it began", first.Text)
	}

	if feed.Items[1].Title != "Cloudflare degraded: Slow dashboard (ongoing)" || strings.Contains(feed.Items[1].Text, "The provider gives") {
		t.Errorf("the second item is %+v", feed.Items[1])
	}
}
