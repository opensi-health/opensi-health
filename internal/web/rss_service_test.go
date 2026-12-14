package web

import (
	"encoding/xml"
	"strings"
	"testing"
)

// One provider's feed lists that provider's incidents and nobody else's.
func TestAProvidersFeedListsOnlyItsOwnIncidents(t *testing.T) {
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
	w, _ := site(t)

	body := do(t, w.status, in{path: map[string]string{"slug": "anthropic"}}).body
	if !strings.Contains(body, `href="/rss/anthropic.xml"`) {
		t.Error("the Anthropic status page does not link /rss/anthropic.xml")
	}
}
