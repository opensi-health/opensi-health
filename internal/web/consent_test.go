package web

import (
	"os"
	"strings"
	"testing"
)

// A page carries the cookie choice when, and only when, a library that can
// set a cookie is on. The file that holds the choice is loaded before the
// analytics files, so each of them reads the choice before it starts.
func TestCookieChoiceShowsOnlyWhenALibraryCanSetACookie(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                    string
		posthog, google, ahrefs bool
		want                    bool
	}{
		{"nothing on", false, false, false, false},
		{"Ahrefs only, which sets no cookie", false, false, true, false},
		{"Google Analytics", false, true, false, true},
		{"PostHog", true, false, false, true},
		{"all three", true, true, true, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := seoSite(t)

			if tc.posthog {
				w.PostHogKey, w.PostHogHost, w.PostHogAssets = phKey, phIngestUS, phAssetsUS
			}

			if tc.google {
				w.GoogleTagID = googleTestID
			}

			if tc.ahrefs {
				w.AhrefsKey = ahrefsTestID
			}

			for _, path := range []string{"/", "/status/openai", "/privacy"} {
				h, params := route(w, path)
				body := with(t, w, capsNone, h, params)

				for what, n := range map[string]int{
					"the notice":             strings.Count(body, `<div id="consent" hidden `),
					"the Accept button":      strings.Count(body, `data-consent="granted">Accept</button>`),
					"the Decline button":     strings.Count(body, `data-consent="denied">Decline</button>`),
					"the link to reopen it":  strings.Count(body, `data-consent="open"`),
					"the file of the choice": strings.Count(body, `/static/consent.js`),
				} {
					if (n == 1) != tc.want || n > 1 {
						t.Errorf("%s: %s is in the page %d times, want present=%v", path, what, n, tc.want)
					}
				}

				if !tc.want {
					continue
				}

				at := strings.Index(body, "/static/consent.js")
				for _, later := range []string{"/static/pulse.js", "/static/gtag.js"} {
					if i := strings.Index(body, later); i >= 0 && i < at {
						t.Errorf("%s: %s is loaded before the file of the choice", path, later)
					}
				}

				tag := body[strings.LastIndex(body[:at], "<script"):]
				tag = tag[:strings.Index(tag, ">")]

				if strings.Contains(tag, "defer") || strings.Contains(tag, "async") {
					t.Errorf("%s: the file of the choice is deferred (%s>), so an analytics file can start before it", path, tag)
				}

				if len(inlineScripts([]byte(body))) != 0 {
					t.Errorf("%s: the page has an inline script, which the policy refuses", path)
				}
			}

			h, params := route(w, "/privacy")
			text := with(t, w, capsNone, h, params)

			if has := strings.Contains(text, "analytics cookies are set only after you accept"); has != tc.want {
				t.Errorf("/privacy explains the cookie choice = %v, want %v", has, tc.want)
			}
		})
	}
}

// What the three files promise each other. Google's storage is denied before
// the tag is configured; PostHog starts in memory with no recording; and a
// visitor with no choice is treated as one who declined.
func TestAnalyticsFilesWaitForTheCookieChoice(t *testing.T) {
	t.Parallel()

	read := func(name string) string {
		t.Helper()

		b, err := os.ReadFile("../../web/static/" + name)
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	g := read("gtag.js")

	def, cfg := strings.Index(g, "gtag('consent', 'default'"), strings.Index(g, "gtag('config'")
	if def < 0 || cfg < 0 || def > cfg {
		t.Errorf("gtag.js: the default consent (at %d) does not come before the config call (at %d)", def, cfg)
	}

	for _, want := range []string{
		"analytics_storage: granted ? 'granted' : 'denied'",
		"ad_storage: 'denied'", "ad_user_data: 'denied'", "ad_personalization: 'denied'",
		"gtag('consent', 'update', { analytics_storage: e.detail.granted ? 'granted' : 'denied' })",
	} {
		if !strings.Contains(g, want) {
			t.Errorf("gtag.js does not hold %q", want)
		}
	}

	p := read("pulse.js")
	for _, want := range []string{
		"persistence: granted ? 'localStorage+cookie' : 'memory'",
		"disable_session_recording: !granted",
		"posthog.set_config({ persistence: e.detail.granted ? 'localStorage+cookie' : 'memory'",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("pulse.js does not hold %q", want)
		}
	}

	c := read("consent.js")
	for _, want := range []string{
		"granted: function () { return choice === 'granted'; }",
		"if (choice !== 'granted') clear();",
		"if (!choice) show(true);",
		"name.indexOf('_ga') !== 0 && name.indexOf('ph_') !== 0",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("consent.js does not hold %q", want)
		}
	}

	for name, body := range map[string]string{"gtag.js": g, "pulse.js": p} {
		if !strings.Contains(body, "window.opensiConsent && window.opensiConsent.granted()") {
			t.Errorf("%s does not read the choice, so it would start as if the visitor accepted or declined by chance", name)
		}
	}
}
