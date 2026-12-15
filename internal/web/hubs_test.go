package web

import (
	"strings"
	"testing"
)

// Each hub answers with a list of exactly the sitemap's pages under it, so a
// URL shortened by hand is a page and every link on it is indexed.
func TestHubsListTheirFamily(t *testing.T) {
	w, _ := site(t)
	s := w.Engine.Snapshot().Public()
	paths := w.SitemapPaths(s)

	for _, h := range hubs {
		body := do(t, w.hubPage(h), in{}).body
		if !strings.Contains(body, ">"+h.Heading+"</h1>") {
			t.Errorf("%s has no heading %q", h.Path, h.Heading)
		}

		want := 0

		for _, p := range paths {
			rest, ok := strings.CutPrefix(p, h.Path+"/")
			if !ok || (h.Path == "/status" && strings.Contains(rest, "/")) {
				continue
			}

			want++

			if !strings.Contains(body, `href="`+p+`"`) {
				t.Errorf("%s does not link %s", h.Path, p)
			}
		}

		if got := len(w.hubLinks(s, h)); got != want {
			t.Errorf("%s lists %d pages, want the sitemap's %d", h.Path, got, want)
		}
	}
}
