package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/wording"
)

func TestParseSeller(t *testing.T) {
	t.Parallel()

	if seller, problem := ParseSeller("  Ada Example, an individual in India "); seller != "Ada Example, an individual in India" || problem != "" {
		t.Errorf("a name: %q %q", seller, problem)
	}

	if seller, problem := ParseSeller(""); seller != "" || problem != "" {
		t.Errorf("empty: %q %q", seller, problem)
	}

	if seller, problem := ParseSeller(strings.Repeat("x", 121)); seller != "" || problem == "" {
		t.Errorf("too long: %q %q; want nothing sold and a reason", seller, problem)
	}
}

// selling sets w up to sell its paid plans, and returns the undo.
func selling(w *Web) func() {
	w.MakerName, w.ContactEmail, w.Seller = "Ada Example", "ada@example.org", "Ada Example, an individual in India"

	return func() { w.MakerName, w.ContactEmail, w.Seller = "", "", "" }
}

// Dodo Payments, the merchant of record, verifies a seller by their site:
// terms, privacy, a refund and cancellation policy and a contact, linked from
// every page. Where nothing is sold the site says nothing about purchases.
func TestTheRefundPolicyIsLinkedWhereSomethingIsSold(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	page := func(path string) string {
		h, params := route(w, path)

		return with(t, w, capsNone, h, params)
	}

	// Nothing for sale: no link, a page that says so and is not indexed, and
	// the terms and privacy pages say nothing about purchases.
	for _, path := range []string{"/", "/status/openai", "/terms"} {
		if strings.Contains(footOf(t, page(path)), `href="/refund"`) {
			t.Errorf("%s links the refund policy with nothing for sale", path)
		}
	}

	refund := page("/refund")
	mustHave(t, "/refund, nothing sold", refund, "Nothing is sold on this site", `name="robots" content="noindex`)
	mustLack(t, "/refund, nothing sold", refund, "Dodo Payments", `id="refund-policy"`)
	mustLack(t, "/terms, nothing sold", page("/terms"), `id="purchases"`)
	mustLack(t, "/privacy, nothing sold", page("/privacy"), `id="purchases"`)
	mustLack(t, "/pricing, nothing sold", page("/pricing"), `id="checkout-soon"`, `id="tax"`, "Dodo Payments")

	for _, p := range w.SitemapPaths(w.Engine.Snapshot()) {
		if p == "/refund" {
			t.Error("the sitemap lists /refund with nothing for sale")
		}
	}

	// A seller with no contact address sells nothing: a buyer would have
	// nowhere to ask for a refund.
	undo := selling(w)
	w.ContactEmail = ""

	if w.Selling() {
		t.Error("an offer with no contact address is for sale")
	}

	undo()

	defer selling(w)()

	for _, path := range []string{"/", "/status/openai", "/tools", "/terms", "/privacy", "/refund"} {
		if foot := footOf(t, page(path)); strings.Count(foot, `href="/refund"`) != 1 {
			t.Errorf("%s: the footer does not link the refund policy once", path)
		}
	}

	refund = page("/refund")
	mustHave(t, "/refund", refund,
		"Ada Example, an individual in India", "Dodo Payments", "merchant of record",
		"Pro:</strong> $9 per month, or $79 per year.", "adds sales tax or VAT where it applies", "renews at the end of each month or year you paid for", "You can cancel at any time",
		"within 7 days of your first payment", "within 3 working days", "Checkout is not open yet",
		`href="mailto:ada@example.org"`, "does not take away any right")
	mustLack(t, "/refund", refund, "free trial", "Team", "Nothing is sold on this site", `name="robots" content="noindex`)

	terms := page("/terms")
	mustHave(t, "/terms", terms, `id="purchases"`, "Ada Example, an individual in India", "Dodo Payments", `href="/refund"`, "never changes a status", "renews at the end of each month or year you paid for, until you cancel")

	// Dodo Payments checks the published prices before it takes a payment,
	// so while the plans are sold the pricing page shows them, and says
	// that checkout is not open; the buttons still lead to the waitlist.
	// The cards as the program builds them while checkout is not open: a
	// paid plan's button leads to its waitlist and the card hides its price.
	plans := w.Plans
	defer func() { w.Plans = plans }()

	w.Plans = []Plan{
		{Name: "Free", Price: "$0", CTA: "Start free", Href: "/signin", Features: []string{"Email alerts for 3 services"}},
		{Name: "Pro", CTA: "Coming soon", Href: "/waitlist?feature=plan_pro", Features: []string{"Alerts for unlimited services"}, Featured: true},
		{Name: "Team", CTA: "Coming soon", Href: "/waitlist?feature=plan_team", Features: []string{"10 seats"}},
		{Name: "Enterprise", Price: "Contact", CTA: "Talk to us", Href: "/about", Contact: true},
	}

	pricing := page("/pricing")
	mustHave(t, "/pricing", pricing, `id="checkout-soon"`, "nobody can be charged today", "/waitlist?feature=plan_pro", "$79<small", "Save 27%", `id="period-month" value="month" checked`, `id="tax"`, "adds sales tax or VAT where it applies")
	// One paid plan is offered; the others stay in the code, off the page.
	mustLack(t, "/pricing", pricing, "/waitlist?feature=plan_team", "10 seats")

	for _, c := range soldPlans(account.FullQuote()) {
		mustHave(t, "/pricing", pricing, c.Price+`<small`)
	}

	mustHave(t, "/privacy", page("/privacy"), `id="purchases"`, "We never see your card number")

	// The pages a buyer reads follow the wording rule of the site.
	for _, path := range []string{"/", "/terms", "/privacy", "/refund", "/pricing"} {
		for _, s := range wording.Slips(shown(t, path, page(path)), thirdParty(w)...) {
			t.Errorf("%s while selling: %q", path, s)
		}
	}

	listed := false
	for _, p := range w.SitemapPaths(w.Engine.Snapshot()) {
		listed = listed || p == "/refund"
	}

	if !listed {
		t.Error("the sitemap does not list /refund while something is for sale")
	}
}
