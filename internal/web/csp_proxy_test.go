package web

import (
	"strings"
	"testing"
)

// With the proxy on, the browser talks to us only: the tag names our own
// path, the policy names no other origin, and a blocker that refuses
// PostHog's hosts has nothing to refuse.
func TestAnalyticsThroughOurOwnAddress(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	d := w.Deps
	d.PostHogKey, d.PostHogHost, d.PostHogAssets, d.PostHogProxy = phKey, phIngestUS, phAssetsUS, "/pulse"

	on, err := New(d)
	if err != nil {
		t.Fatal(err)
	}

	const policy = "base-uri 'self'; object-src 'none'; form-action 'self'; script-src 'self'; connect-src 'self'; worker-src 'self' blob: data:; frame-ancestors 'none'"
	if got := on.CSP(false); got != policy {
		t.Errorf("policy with the proxy:\n got %s\nwant %s", got, policy)
	}

	home := do(t, on.home, in{}).body

	a := attrs(analyticsTag.FindString(home))
	if !strings.HasPrefix(a["src"], "/static/pulse.js?v=") {
		t.Errorf("the tag loads %q, want our own /static/pulse.js", a["src"])
	}

	if a["data-posthog-key"] != phKey || a["data-posthog-host"] != "/pulse" || a["data-posthog-assets"] != "/pulse" || a["data-posthog-ui"] != "https://us.posthog.com" {
		t.Errorf("the tag carries %v", a)
	}

	if strings.Contains(home, "i.posthog.com") {
		t.Errorf("a page names a PostHog host although everything goes through /pulse")
	}

	// The file a blocker would refuse by name is gone.
	if res := do(t, on.asset, in{path: map[string]string{"path": "analytics.js"}}); res.code != 404 {
		t.Errorf("/static/analytics.js: %d, want 404", res.code)
	}

	js := do(t, on.asset, in{path: map[string]string{"path": "pulse.js"}})
	if js.code != 200 || !strings.Contains(js.body, "data-posthog-ui") || !strings.Contains(js.body, "ui_host") {
		t.Errorf("/static/pulse.js: %d, and it must pass the app address to the library", js.code)
	}

	// Crawlers have no business under the proxy path.
	if robots := do(t, on.robots, in{}).body; !strings.Contains(robots, "Disallow: /pulse/") {
		t.Errorf("robots.txt does not exclude /pulse/")
	}

	// The privacy page says where the library comes from now.
	privacy := squeeze(do(t, on.static_("privacy"), in{}).body)
	if !strings.Contains(privacy, "through our own address") || strings.Contains(privacy, "loaded from PostHog’s servers") {
		t.Errorf("/privacy does not say the library is served through our own address")
	}
}
