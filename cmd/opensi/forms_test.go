package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A browser holds a form to form-action through every redirect, so the setup
// page names Slack and Discord there. No other page does, and nothing else in
// the policy changes.
func TestI144OnlyTheSetupPagesFormsLeadToSlackAndDiscord(t *testing.T) {
	const policy = "default-src 'self'; form-action 'self'; frame-ancestors 'none'"

	hosts := []string{"https://slack.com", "https://discord.com"}

	get := func(path string, hosts []string) string {
		rec := httptest.NewRecorder()
		h := securityHeaders("https://opensi.health", func(bool) string { return policy })(formsLeadTo(hosts)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))

		return rec.Header().Get("Content-Security-Policy")
	}

	want := strings.Replace(policy, "form-action 'self'", "form-action 'self' https://slack.com https://discord.com", 1)

	for _, p := range []string{"/alerts", "/alerts/connect", "/alerts/manage?token=x", "/connect/slack/callback?code=c"} {
		if got := get(p, hosts); got != want {
			t.Errorf("%s: %s", p, got)
		}

		if got := get(p, nil); got != policy {
			t.Errorf("%s with neither app: %s", p, got)
		}
	}

	for _, p := range []string{"/", "/alertsx", "/app/alerts", "/signin", "/connected"} {
		if got := get(p, hosts); got != policy {
			t.Errorf("%s: %s", p, got)
		}
	}
}
