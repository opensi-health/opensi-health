package web

import (
	"strings"
	"testing"
)

const (
	wantAhrefsOrigin = "https://analytics.ahrefs.com"
	ahrefsTestID     = "R932kywhUwU28aQj5VD1IA"
)

// With AHREFS_KEY set, every page loads the Ahrefs Web Analytics script with
// that key, the policy lets that one origin serve a script and receive the
// events, and the privacy page names it. Without the setting, or with a value
// that is not a key, nothing of it is in a page or in the policy: a copy of
// this program does not report to somebody's account by default.
func TestAhrefsScriptPolicyAndPrivacyFollowTheSetting(t *testing.T) {
	t.Parallel()

	tag := `<script src="` + wantAhrefsOrigin + `/analytics.js" data-key="` + ahrefsTestID + `" async></script>`

	tests := []struct {
		name, set string
		want      bool
	}{
		{"not set", "", false},
		{"a key", ahrefsTestID, true},
		{"markup", `"><script>alert(1)</script>`, false},
		{"an address", "https://evil.example/x.js", false},
		{"too short", "abc", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := seoSite(t)
			w.AhrefsKey = tc.set

			for _, path := range []string{"/", "/status/openai", "/privacy"} {
				h, params := route(w, path)
				body := with(t, w, capsNone, h, params)

				if n := strings.Count(body, tag); (n == 1) != tc.want || n > 1 {
					t.Fatalf("%s with AHREFS_KEY=%q: %d script tags, want present=%v", path, tc.set, n, tc.want)
				}

				if !tc.want && strings.Contains(body, "analytics.ahrefs.com") {
					t.Errorf("%s with AHREFS_KEY=%q: the page names the Ahrefs origin", path, tc.set)
				}
			}

			policy := w.CSP(false)

			for _, d := range []string{"script-src", "connect-src"} {
				var got string

				for _, part := range strings.Split(policy, "; ") {
					if strings.HasPrefix(part, d+" ") {
						got = part
					}
				}

				if has := strings.Contains(got, " "+wantAhrefsOrigin); has != tc.want {
					t.Errorf("AHREFS_KEY=%q: %s is %q, names the origin = %v, want %v", tc.set, d, got, has, tc.want)
				}

				if tc.want && !strings.Contains(got, " 'self'") {
					t.Errorf("%s is %q: it does not keep 'self', so the site's own requests are refused", d, got)
				}
			}

			h, params := route(w, "/privacy")
			text := with(t, w, capsNone, h, params)

			if has := strings.Contains(text, "Ahrefs Web Analytics"); has != tc.want {
				t.Errorf("AHREFS_KEY=%q: /privacy names Ahrefs = %v, want %v", tc.set, has, tc.want)
			}

			if tc.want {
				for _, lie := range []string{"no analytics script is loaded", "No third-party font or advertising script is loaded"} {
					if strings.Contains(text, lie) {
						t.Errorf("/privacy says %q while the Ahrefs script is loaded", lie)
					}
				}
			}
		})
	}
}

// The origin is added to the policy PostHog already has, in each of its
// three shapes, and never takes the PostHog origins out.
func TestAhrefsOriginJoinsEachPostHogPolicy(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	w.AhrefsKey = ahrefsTestID

	if got, want := w.CSP(false), "base-uri 'self'; object-src 'none'; form-action 'self'; script-src 'self' "+wantAhrefsOrigin+
		"; connect-src 'self' "+wantAhrefsOrigin+"; frame-ancestors 'none'"; got != want {
		t.Errorf("PostHog off:\n got %s\nwant %s", got, want)
	}

	w.PostHogKey, w.cspAssets, w.cspIngest = phKey, phAssetsUS, phIngestUS

	if got, want := w.CSP(false), "base-uri 'self'; object-src 'none'; form-action 'self'; script-src 'self' "+phAssetsUS+" "+wantAhrefsOrigin+
		"; connect-src 'self' "+phIngestUS+" "+wantAhrefsOrigin+"; worker-src 'self' blob: data:; frame-ancestors 'none'"; got != want {
		t.Errorf("PostHog direct:\n got %s\nwant %s", got, want)
	}

	w.cspAssets, w.cspIngest = "", ""

	if got, want := w.CSP(false), "base-uri 'self'; object-src 'none'; form-action 'self'; script-src 'self' "+wantAhrefsOrigin+
		"; connect-src 'self' "+wantAhrefsOrigin+"; worker-src 'self' blob: data:; frame-ancestors 'none'"; got != want {
		t.Errorf("PostHog through this site:\n got %s\nwant %s", got, want)
	}
}
