package analytics

import "testing"

func TestOffWithoutAKey(t *testing.T) {
	tr, err := New("", "")
	if err != nil || tr.Enabled() || tr.Key != "" {
		t.Fatalf("no key must give a disabled tracker: %+v %v", tr, err)
	}

	// None of these may panic or send anything.
	tr.Capture("user_1", "x", map[string]any{"a": 1})
	tr.Close()

	var nilTracker *Tracker

	nilTracker.Capture("", "x", nil)
	nilTracker.Close()
}

func TestAssetHost(t *testing.T) {
	for host, want := range map[string]string{
		"https://us.i.posthog.com": "https://us-assets.i.posthog.com",
		"https://eu.i.posthog.com": "https://eu-assets.i.posthog.com",
		"https://ph.example.com":   "https://ph.example.com", // self-hosted or reverse-proxied
	} {
		if got := (&Tracker{Host: host}).AssetHost(); got != want {
			t.Errorf("AssetHost(%s) = %s, want %s", host, got, want)
		}
	}
}

// Endpoint is what stands between a configured host and two places where a
// stray character is an injection: a Content-Security-Policy header and an
// HTML attribute. Anything that is not a plain http(s) address gives nothing.
func TestEndpoint(t *testing.T) {
	for raw, want := range map[string][2]string{
		"https://us.i.posthog.com":            {"https://us.i.posthog.com", "https://us.i.posthog.com"},
		"https://eu.i.posthog.com/":           {"https://eu.i.posthog.com", "https://eu.i.posthog.com"},
		"https://us-assets.i.posthog.com":     {"https://us-assets.i.posthog.com", "https://us-assets.i.posthog.com"},
		"HTTPS://US.I.PostHog.com":            {"https://us.i.posthog.com", "https://us.i.posthog.com"},
		"  https://ph.example.com  ":          {"https://ph.example.com", "https://ph.example.com"},
		"https://ph.example.com\n":            {"https://ph.example.com", "https://ph.example.com"}, // surrounding space is dropped, not kept
		"https://ph.example.com:8443/ingest/": {"https://ph.example.com:8443/ingest", "https://ph.example.com:8443"},
		"https://example.com/_ph/v1":          {"https://example.com/_ph/v1", "https://example.com"},
		"http://127.0.0.1:8010":               {"http://127.0.0.1:8010", "http://127.0.0.1:8010"},
		"http://localhost:8010/":              {"http://localhost:8010", "http://localhost:8010"},
		"http://[::1]:8010":                   {"http://[::1]:8010", "http://[::1]:8010"},

		// Malformed, or able to say more than "this host".
		"":                                     {},
		"us.i.posthog.com":                     {},
		"//us.i.posthog.com":                   {},
		"ftp://us.i.posthog.com":               {},
		"javascript:alert(1)":                  {},
		"data:text/javascript,alert(1)":        {},
		"https://":                             {},
		"https:///static":                      {},
		"://not a url":                         {},
		"https://user:pw@ph.example.com":       {},
		"https://ph.example.com?x=1":           {},
		"https://ph.example.com/#f":            {},
		"https://*.posthog.com":                {},
		"https://ph.example.com; script-src *": {},
		"https://ph.example.com;script-src":    {},
		"https://ph.example.com 'unsafe-eval'": {},
		"https://ph.example.com/a b":           {},
		"https://ph.example.com/a;b":           {},
		"https://ph.example.com/'x'":           {},
		`https://ph.example.com/"><script>`:    {},
		"https://ph.example.com/a/../b":        {},
		"https://ph.example.com:port":          {},
		"https://ph.example.com:":              {},
		"https://ph,example.com":               {},
		"https://ph.example.com\r\nX-A: b":     {},
		"https://[::1":                         {},
	} {
		base, origin := Endpoint(raw)
		if base != want[0] || origin != want[1] {
			t.Errorf("Endpoint(%q) = %q, %q; want %q, %q", raw, base, origin, want[0], want[1])
		}
	}
}

// What the browser is pointed at for each kind of POSTHOG_HOST: where events
// go, and where the library is loaded from.
func TestBrowserHostsPerRegion(t *testing.T) {
	for _, c := range []struct{ host, ingest, assets string }{
		{"", "https://us.i.posthog.com", "https://us-assets.i.posthog.com"},
		{"https://us.i.posthog.com", "https://us.i.posthog.com", "https://us-assets.i.posthog.com"},
		{"https://eu.i.posthog.com", "https://eu.i.posthog.com", "https://eu-assets.i.posthog.com"},
		// A trailing slash is the same host, not a different one.
		{"https://eu.i.posthog.com/", "https://eu.i.posthog.com", "https://eu-assets.i.posthog.com"},
		// Self-hosted or reverse-proxied: one host serves both.
		{"https://ph.example.com", "https://ph.example.com", "https://ph.example.com"},
		{"https://ph.example.com:8443/", "https://ph.example.com:8443", "https://ph.example.com:8443"},
	} {
		tr, err := New("phc_test", c.host) // built, never used: nothing is sent
		if err != nil {
			t.Fatalf("New(%q): %v", c.host, err)
		}

		_, ingest := Endpoint(tr.Host)
		_, assets := Endpoint(tr.AssetHost())

		if ingest != c.ingest || assets != c.assets {
			t.Errorf("POSTHOG_HOST=%q: ingest %q, assets %q; want %q, %q", c.host, ingest, assets, c.ingest, c.assets)
		}

		tr.Close()
	}
}
