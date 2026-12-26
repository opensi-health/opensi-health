package catalog

import (
	"slices"
	"testing"
)

// I25: a status page shared by several products is read for the service's
// own product, and a link to it says whose page it is. Cursor, the Grok app
// and xAI's API share status.x.ai; OpenRouter reads its own page.
func TestI25ASharedPageIsReadPerProductAndLabelledAsShared(t *testing.T) {
	c := embedded(t)

	target := func(slug string) string {
		for _, m := range c.Service(slug).Monitors {
			if m.Mode == ModeOfficial {
				return m.Target
			}
		}

		t.Fatalf("%s has no official monitor", slug)

		return ""
	}

	for slug, want := range map[string]string{
		"cursor":     "https://status.x.ai/feed.xml#component=Grok%20Build",
		"grok":       "https://status.x.ai/feed.xml#component=Grok",
		"xai":        "https://status.x.ai/feed.xml#component=Grok%20API",
		"openrouter": "https://status.openrouter.ai/history.rss",
	} {
		if got := target(slug); got != want {
			t.Errorf("%s reads %s, want %s", slug, got, want)
		}
	}

	if got := c.Service("cursor").OfficialLink(); got != "Official status page (status.x.ai, shared with xAI)" {
		t.Errorf("Cursor's link says %q", got)
	}

	if got := c.Service("claude-code").OfficialLink(); got != "Official status page (status.claude.com, shared with Anthropic)" {
		t.Errorf("Claude Code's link says %q", got)
	}

	// xAI's source says what it covers: the API's entries, not the app's.
	if got := c.Service("xai").OfficialLink(); got != "Official status page (status.x.ai, for the Grok API, not the Grok app)" {
		t.Errorf("xAI's link says %q", got)
	}

	if got := c.Service("grok").OfficialLink(); got != "Official status page (status.x.ai, shared with xAI, for the Grok app on the web, iOS and Android, not Grok Bot)" {
		t.Errorf("the Grok app's link says %q", got)
	}

	// The app is a service, no name of xAI's, and "Grok" alone, which a vendor
	// says of the models, blames neither.
	if s := c.Resolve("grok"); s == nil || s.Slug != "grok" || c.Named("grok") != nil || c.Resolve("grok-api").Slug != "xai" {
		t.Errorf("grok is %+v", s)
	}

	if got := c.CalledNames("grok"); slices.Contains(got, "Grok") || len(got) == 0 {
		t.Errorf("the Grok app is called %q", got)
	}

	for _, slug := range []string{"openrouter"} {
		if got := c.Service(slug).OfficialLink(); got != "Official status page" {
			t.Errorf("%s's own page is linked as %q", slug, got)
		}
	}
}

// A page that also lists other companies' parts says little of the service
// by a part that is up.
func TestAPageWithOtherCompaniesPartsIsMixed(t *testing.T) {
	c := embedded(t)

	for slug, want := range map[string]bool{"windsurf": true, "descript": true, "writer": true, "mistral": false, "livekit": false} {
		s := c.Service(slug)
		if s == nil {
			t.Fatalf("no %s", slug)
		}

		for _, m := range s.Monitors {
			if m.Mode == ModeOfficial && m.Mixed != want {
				t.Errorf("%s: mixed %v, want %v", slug, m.Mixed, want)
			}
		}
	}
}
