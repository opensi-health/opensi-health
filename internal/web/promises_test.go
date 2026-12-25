package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// The terms, the about page and the pricing questions describe what this
// instance sells right now. A sentence about paid plans, private probes or
// API keys is there only where the feature is live.
func TestTermsAboutAndPricingPromiseOnlyWhatIsLive(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	tests := []struct {
		path string
		paid []string
	}{
		{"/terms", []string{"Paid plans", "Private probes may only", "Respect the quota of your plan"}},
		{"/about", []string{"Paid plans add", "email alerts sent as they happen"}},
		{"/pricing", []string{"How does pricing work in India?", "Is there a free trial?", "Can I cancel any time?"}},
	}

	for _, tc := range tests {
		h, params := route(w, tc.path)

		none := with(t, w, capsNone, h, params)
		for _, s := range tc.paid {
			if strings.Contains(none, s) {
				t.Errorf("%s with nothing for sale still says %q", tc.path, s)
			}
		}

		all := with(t, w, capsAll, h, params)
		for _, s := range tc.paid {
			if !strings.Contains(all, s) {
				t.Errorf("%s with everything live does not say %q", tc.path, s)
			}
		}
	}

	// The sponsor line went with v0.1.7: nothing on the about page sells
	// a slot.
	if h, params := route(w, "/about"); strings.Contains(with(t, w, capsAll, h, params), "sponsor") {
		t.Error("/about still mentions a sponsor slot")
	}

	// The about page still says how the site is paid for.
	h, params := route(w, "/about")
	if none := with(t, w, capsNone, h, params); !strings.Contains(none, "The public status site is free.") || !strings.Contains(none, `href="/contribute"`) {
		t.Error("/about with nothing for sale does not say the site is free, or has no link to /contribute")
	}
}

// The form on the report page puts the address on the weekly email's list,
// and its answer names the weekly email. The text beside the form promises
// that email as it is, live or not, and no monthly report by email.
func TestReportFormSaysItIsTheWeeklyEmail(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)

	months := w.Reports.Months(w.Engine.Snapshot().Public(), now)
	if len(months) == 0 {
		t.Fatal("the fixture has no monthly report")
	}

	path := "/reports/" + months[0]
	h, params := route(w, path)

	const holds = "the incidents we recorded and how long they lasted, with uptime, speed and quality drift figures where we have them."

	for name, c := range map[string]struct {
		caps account.Capabilities
		want string
	}{
		"live": {capsMail, "Once a week: " + holds},
		"soon": {capsNone, "The weekly email is coming soon. It will come once a week: " + holds},
	} {
		page := with(t, w, c.caps, h, params)
		block := squeeze(page[strings.Index(page, `id="report-email"`):strings.Index(page, "</main>")])

		if !strings.Contains(block, c.want) {
			t.Errorf("%s %s: the block does not say what the weekly email holds: %q", path, name, block)
		}

		for _, bad := range []string{"monthly", "month,", "report comes", "the report"} {
			if strings.Contains(strings.ToLower(block), bad) {
				t.Errorf("%s %s: the block promises the report by email (%q): %q", path, name, bad, block)
			}
		}
	}

	w.Caps = testCaps
}
