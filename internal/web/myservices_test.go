package web

import (
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
)

// The pages of a team's own services run no script that counts or records a
// visit, whatever is switched on for the rest of the app. The sidebar has
// one place for them, and "Your own calls" is a part of it.
func TestMyServicesPagesRunNoAnalytics(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w = withPostHog(t, w, "https://eu.i.posthog.com", "https://eu-assets.i.posthog.com")
	w.AhrefsKey, w.GoogleTagID = ahrefsTestID, "G-ABCDEF1234"
	w.Viewer = func(*gofr.Context) Viewer {
		return Viewer{SignedIn: true, ID: "user_1", Email: "ada@example.com", Services: true}
	}

	page := func(section string) string {
		data := map[string]any{"Section": section, "Title": "x", "My": map[string]any{"Limit": 3, "Used": 0, "Add": map[string]any{}}}

		res := do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, "app_dashboard", data) }, in{})
		if res.code != 200 || !strings.Contains(res.body, "</html>") {
			t.Fatalf("%s: %d %.300s", section, res.code, res.body)
		}

		return res.body
	}

	scripts := []string{"pulse.js", "data-posthog", "analytics.ahrefs.com", "googletagmanager.com", "gtag.js", "consent.js"}

	mustHave(t, "the alerts page", page("alerts"), scripts...)

	body := page("services")
	mustLack(t, "My services", body, scripts...)
	mustHave(t, "My services", body, `href="/app/services" aria-current="page"`, "<h1>My services</h1>")
	mustLack(t, "the sidebar", body, `href="/app/checks"`)
}

// Off, no page of the site says a word of it; on, the privacy page, the API
// page, the guides and the operators' page do.
func TestPagesFollowTheSwitchOfMyServices(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "t"} }

	for path, words := range map[string][]string{
		"/privacy":          {`id="services"`, "Your private services:", "up to 90 days", "Remove a service and all of it is deleted."},
		"/docs/api":         {"GET /my/services"},
		"/guides/channels":  {"service.failing, service.recovered and service.paused"},
		"/guides/own-calls": {"You find them under “My services”. Pro includes 100 services, these checks among them."},
	} {
		h, params := route(w, path)

		w.PrivateChecks = nil
		mustLack(t, path+" while off", with(t, w, capsPaid, h, params), words...)

		w.PrivateChecks = func() float64 { return 12 }
		mustHave(t, path+" while on", with(t, w, capsPaid, h, params), words...)
	}

	mustHave(t, "the operators' page", do(t, w.admin, in{}).body, "Private services", "12 of 2400 a minute")

	w.PrivateChecks = nil
	mustLack(t, "the operators' page while off", do(t, w.admin, in{}).body, "Private services")
}
