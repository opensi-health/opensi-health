package web

import (
	"strings"
	"testing"
)

// On a launch day the operator sets LAUNCH_URL and every page carries one
// strip that links to the listing. Without the setting there is no strip, and
// a value that is not an https address is never put in a link.
func TestLaunchStripShowsOnlyForAnHTTPSAddress(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	const listing = "https://www.producthunt.com/posts/opensi-health"

	tests := []struct {
		name, set string
		want      bool
	}{
		{"not set", "", false},
		{"an https address", listing, true},
		{"plain http", "http://www.producthunt.com/posts/opensi-health", false},
		{"a script", "javascript:alert(1)", false},
		{"no host", "https:///posts", false},
		{"not an address", "product hunt", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w.LaunchURL = tc.set

			for _, path := range []string{"/", "/status/openai", "/tools"} {
				h, params := route(w, path)
				body := with(t, w, capsNone, h, params)

				has := strings.Contains(body, `id="launch-strip"`)
				if has != tc.want {
					t.Fatalf("%s with LAUNCH_URL=%q: strip shown = %v, want %v", path, tc.set, has, tc.want)
				}

				if tc.want {
					strip := body[strings.Index(body, `id="launch-strip"`):]
					strip = strip[:strings.Index(strip, "</div>")]

					if !strings.Contains(strip, `href="`+listing+`"`) || !strings.Contains(strip, `rel="noopener"`) {
						t.Errorf("%s: the strip does not link to the listing with rel=noopener: %q", path, strip)
					}

					if !strings.Contains(strip, "We are on Product Hunt today.") {
						t.Errorf("%s: the strip does not say where we are: %q", path, strip)
					}

					if n := strings.Count(body, `id="launch-strip"`); n != 1 {
						t.Errorf("%s: %d strips, want 1", path, n)
					}
				} else if tc.set != "" && strings.Contains(body, tc.set) {
					t.Errorf("%s: the refused value %q is in the page", path, tc.set)
				}
			}
		})
	}

	w.LaunchURL = ""
}
