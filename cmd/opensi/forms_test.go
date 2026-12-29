package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gofrHTTP "gofr.dev/pkg/gofr/http"

	"github.com/opensi-health/opensi-health/internal/account"
)

// A browser holds a form to form-action through every redirect, so the setup
// page names Slack and Discord there. No other page does, and nothing else in
// the policy changes.
func TestI144OnlyTheSetupPagesFormsLeadToSlackAndDiscord(t *testing.T) {
	const policy = "default-src 'self'; form-action 'self'; frame-ancestors 'none'"

	hosts := []string{"https://slack.com", "https://discord.com"}

	get := func(path string, hosts []string) string {
		rec := httptest.NewRecorder()
		h := securityHeaders("https://opensi.health", func(bool) string { return policy })(formsLeadTo(hosts, account.SetupPath, "/connect")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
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

type env map[string]string

func (e env) Get(k string) string { return e[k] }

func (e env) GetOrDefault(k, d string) string {
	if v := e[k]; v != "" {
		return v
	}

	return d
}

// "Manage subscription" is a form whose answer leads to Dodo's portal. The
// Billing page names the portal of the mode that is set up, and no other page
// names it.
func TestOnlyBillingsFormLeadsToThePortal(t *testing.T) {
	const policy = "object-src 'none'; form-action 'self'; frame-ancestors 'none'"

	for _, tc := range []struct{ mode, key, want string }{
		{"live", "k", " https://customer.dodopayments.com"},
		{" test ", "k", " https://test.customer.dodopayments.com"},
		{"live", "", ""}, {"", "k", ""}, {"other", "k", ""},
	} {
		s := settings{baseURL: "https://health.example", portal: account.PortalHosts(env{"DODO_MODE": tc.mode, "DODO_API_KEY": tc.key})}

		var h http.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
		mws := chain(s, func(bool) string { return policy }, "0", "", "", nil, t.Errorf)
		for i := len(mws) - 1; i >= 0; i-- {
			h = gofrHTTP.Middleware(mws[i])(h)
		}

		for path, want := range map[string]string{
			"/app/billing": tc.want, "/app/billing/portal": tc.want, "/app/billing/checkout": tc.want,
			"/app": "", "/app/billings": "", "/app/settings": "", "/pricing": "", "/sponsor": "", "/alerts": "",
		} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://health.example"+path, http.NoBody))

			if got := rec.Header().Get("Content-Security-Policy"); got != strings.Replace(policy, "'self'", "'self'"+want, 1) {
				t.Errorf("mode %q, %s: %s", tc.mode, path, got)
			}
		}
	}
}
