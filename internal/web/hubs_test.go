package web

import (
	"strings"
	"testing"
)

// Each hub links every page of its family that answers, in the sitemap or not.
func TestHubsListTheirFamily(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()
	paths := w.pagePaths(s)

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
			t.Errorf("%s lists %d pages, want all %d", h.Path, got, want)
		}
	}
}
