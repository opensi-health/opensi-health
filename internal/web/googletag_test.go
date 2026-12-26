package web

import (
	"strings"
	"testing"
)

const googleTestID = "G-XWW2101E6L"

// With GOOGLE_TAG_ID set, every page loads Google's library for that ID and
// our own small file that starts it (the policy allows no inline script), the
// policy names Google's origins, and the privacy page says that Google
// Analytics is used and that it sets cookies. Without the setting, or with a
// value that is not a tag ID, nothing of it is in a page or in the policy.
func TestGoogleTagPolicyAndPrivacyFollowTheSetting(t *testing.T) {
	t.Parallel()

	library := `<script async src="https://www.googletagmanager.com/gtag/js?id=` + googleTestID + `"></script>`

	tests := []struct {
		name, set string
		want      bool
	}{
		{"not set", "", false},
		{"a tag ID", googleTestID, true},
		{"markup", `G-X"><script>alert(1)</script>`, false},
		{"an address", "https://evil.example/x.js", false},
		{"an old property ID", "UA-12345-1", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := seoSite(t)
			w.GoogleTagID = tc.set

			for _, path := range []string{"/", "/status/openai", "/privacy"} {
				h, params := route(w, path)
				body := with(t, w, capsNone, h, params)

				if n := strings.Count(body, library); (n == 1) != tc.want || n > 1 {
					t.Fatalf("%s with GOOGLE_TAG_ID=%q: %d library tags, want present=%v", path, tc.set, n, tc.want)
				}

				starter := strings.Contains(body, `gtag.js" data-id="`+googleTestID+`"></script>`) ||
					(strings.Contains(body, `data-id="`+googleTestID+`"`) && strings.Contains(body, "/static/gtag"))
				if starter != tc.want {
					t.Errorf("%s with GOOGLE_TAG_ID=%q: our starter file is loaded = %v, want %v", path, tc.set, starter, tc.want)
				}

				if !tc.want && strings.Contains(body, "googletagmanager.com") {
					t.Errorf("%s with GOOGLE_TAG_ID=%q: the page names Google's origin", path, tc.set)
				}

				if len(inlineScripts([]byte(body))) != 0 && tc.want {
					t.Errorf("%s: the page has an inline script, which the policy refuses", path)
				}
			}

			policy := w.CSP(false)

			want := map[string][]string{
				"script-src":  {"'self'", "https://*.googletagmanager.com"},
				"connect-src": {"'self'", "https://*.google-analytics.com", "https://*.analytics.google.com", "https://*.googletagmanager.com"},
			}

			for d, origins := range want {
				var got string

				for _, part := range strings.Split(policy, "; ") {
					if strings.HasPrefix(part, d+" ") {
						got = part
					}
				}

				for _, o := range origins[1:] {
					if has := strings.Contains(got+" ", " "+o+" "); has != tc.want {
						t.Errorf("GOOGLE_TAG_ID=%q: %s is %q, names %s = %v, want %v", tc.set, d, got, o, has, tc.want)
					}
				}

				if tc.want && !strings.Contains(got, " 'self'") {
					t.Errorf("%s is %q: it does not keep 'self'", d, got)
				}
			}

			h, params := route(w, "/privacy")
			text := with(t, w, capsNone, h, params)

			if has := strings.Contains(text, "Google Analytics"); has != tc.want {
				t.Errorf("GOOGLE_TAG_ID=%q: /privacy names Google Analytics = %v, want %v", tc.set, has, tc.want)
			}

			if tc.want {
				if !strings.Contains(text, "sets cookies") {
					t.Error("/privacy does not say that Google Analytics sets cookies")
				}

				for _, lie := range []string{"no analytics script is loaded", "No third-party font or advertising script is loaded"} {
					if strings.Contains(text, lie) {
						t.Errorf("/privacy says %q while Google's script is loaded", lie)
					}
				}
			}
		})
	}
}

// Ahrefs and Google together: each origin is in the policy once.
func TestGoogleTagAndAhrefsShareOnePolicy(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	w.AhrefsKey, w.GoogleTagID = ahrefsTestID, googleTestID

	want := "base-uri 'self'; object-src 'none'; form-action 'self'; " +
		"script-src 'self' https://analytics.ahrefs.com https://*.googletagmanager.com; " +
		"connect-src 'self' https://analytics.ahrefs.com https://*.google-analytics.com https://*.analytics.google.com https://*.googletagmanager.com; " +
		"frame-ancestors 'none'"
	if got := w.CSP(false); got != want {
		t.Errorf("policy:\n got %s\nwant %s", got, want)
	}
}
