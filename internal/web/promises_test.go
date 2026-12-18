package web

import (
	"strings"
	"testing"
)

// The terms, the about page and the pricing questions describe what this
// instance sells right now. A sentence about paid plans, private probes or
// API keys is there only where the feature is live.
func TestTermsAboutAndPricingPromiseOnlyWhatIsLive(t *testing.T) {
	w, _ := seoSite(t)

	tests := []struct {
		path string
		paid []string
	}{
		{"/terms", []string{"Paid plans", "Private probes may only", "Respect the quota of your plan"}},
		{"/about", []string{"Paid plans add", "email alerts the moment trouble starts"}},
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
// and its answer names the weekly email. The text beside the form says so.
func TestReportFormSaysItIsTheWeeklyEmail(t *testing.T) {
	w, now := seoSite(t)

	months := w.Reports.Months(w.Engine.Snapshot().Public(), now)
	if len(months) == 0 {
		t.Fatal("the fixture has no monthly report")
	}

	path := "/reports/" + months[0]
	h, params := route(w, path)

	soon := with(t, w, capsNone, h, params)
	block := squeeze(soon[strings.Index(soon, `id="report-email"`):strings.Index(soon, "</main>")])

	if !strings.Contains(block, "The report comes once a month, in the weekly email.") {
		t.Errorf("%s: the block beside the form does not say the report comes with the weekly email: %q", path, block)
	}
}
