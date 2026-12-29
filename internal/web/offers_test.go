package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
)

// offerSite sells Pro through an open checkout. page reads an address without
// emptying the cache first; forget empties it.
func offerSite(t *testing.T) (w *Web, page func(string) string, forget func()) {
	t.Helper()

	w, _ = seoSite(t)
	undo, plans := selling(w), w.Plans
	w.Plans, w.Caps = proPlan(), capsAll

	t.Cleanup(func() { undo(); w.Plans, w.Quote = plans, nil })

	forget = func() {
		w.mu.Lock()
		w.cache = map[string]cached{}
		w.mu.Unlock()
	}
	forget()

	return w, func(address string) string {
		t.Helper()

		path, query, _ := strings.Cut(address, "?")
		h, params := route(w, path)

		body, code, _ := call(t, h, params, query)
		if code != 200 {
			t.Fatalf("%s: status %d", address, code)
		}

		return body
	}, forget
}

func proPlan() []Plan {
	return []Plan{
		{Name: "Free", Price: "$0", CTA: "Start free", Href: "/signin", Features: []string{"Live status"}},
		{Name: "Pro", Price: "$9", Suffix: " /mo", YearPrice: "$79", YearSuffix: " /yr", YearHref: "/app/billing/checkout?plan=pro&period=year", Save: "Save 27%",
			CTA: "Choose Pro", Href: "/app/billing/checkout?plan=pro", Features: []string{"Alerts as they happen"}},
	}
}

// quoteOf is $12 and $99, and $9 and $79 through the offer with a code; "" is
// an offer to everybody.
func quoteOf(offerCode string, keep int) func(context.Context, string) account.Quote {
	o := &store.Offer{Name: "Launch offer", Code: offerCode, EndsAt: time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), KeepYears: keep}

	return func(_ context.Context, code string) account.Quote {
		q := account.Quote{Month: account.Line{USD: 12, Full: 12}, Year: account.Line{USD: 99, Full: 99}}
		if o.Code != "" && o.Code != code {
			return q
		}

		q.Month.USD, q.Month.Offer, q.Year.USD, q.Year.Offer, q.Known = 9, o, 79, o, o.Code != ""
		q.OfferTerms = true

		return q
	}
}

// The pricing page, its questions, the data for search engines and the refund
// page all name the price that checkout asks, and say what it comes from.
func TestEveryPageNamesThePriceOfTheOffer(t *testing.T) {
	w, page, forget := offerSite(t)
	w.Quote = quoteOf("", 0)

	const month = "Launch offer, if you start by 31 January 2027 (UTC). You keep this price for as long as you stay subscribed. The full price is $12 a month."

	pricing := page("/pricing")
	mustHave(t, "/pricing", pricing, "$9<small", "$79<small", month, "The full price is $99 a year.", "Save 27%", "How does the offer work?",
		"checkout?plan=pro&amp;price=900", "checkout?plan=pro&amp;period=year&amp;price=7900")
	mustHave(t, "/refund", page("/refund"), "$9 per month, or $79 per year", "Monthly: Launch offer")
	mustHave(t, "/terms", page("/terms"), "Offers do not add up")

	// What nobody ever paid is not called an earlier price, and nothing
	// hurries the reader.
	low := strings.ToLower(pricing)
	for _, never := range []string{"<s>", "<del", "line-through", " was $", "regular price", "hurry", "only today", " left", "countdown"} {
		if strings.Contains(low, never) {
			t.Errorf("/pricing holds %q", never)
		}
	}

	// It is over: the same pages, with nobody's help.
	w.Quote = quoteOf("NOBODY", 0)
	forget()

	pricing = page("/pricing")
	mustHave(t, "/pricing", pricing, "$12<small", "$99<small", "price=1200", "price=9900", "Save 31%")
	mustLack(t, "/pricing", pricing, "Launch offer", "$9<", "$79", "How does the offer work?")
	mustHave(t, "/refund", page("/refund"), "$12 per month, or $99 per year")
	mustLack(t, "/terms", page("/terms"), "Offers do not add up", "An offer lowers the price")
}

// The offer of a group is on the page of its link, and on no other copy.
func TestTheOfferOfALinkIsNotKeptForEverybody(t *testing.T) {
	w, page, _ := offerSite(t)
	w.Quote = quoteOf("FRIENDS", 1)

	with := page("/pricing?offer=friends")
	mustHave(t, "the link", with, "$79<small", "It is the price of your first payment. After that you pay the full price, $99 a year.", "price=7900&amp;offer=FRIENDS", "noindex")

	plain := page("/pricing")
	mustHave(t, "/pricing", plain, "$99<small", "price=9900")
	mustLack(t, "/pricing", plain, "Launch offer", "FRIENDS", "offer-gone")

	gone := page("/pricing?offer=gone77")
	mustHave(t, "an old link", gone, "$99<small", `id="offer-gone"`)
	mustLack(t, "an old link", gone, "gone77", "GONE77")
}

// The buttons of the pricing page name who takes the payment, so that a
// price shown is not asked of a provider that cannot charge it.
func TestThePricingLinksNameTheProvider(t *testing.T) {
	w, page, _ := offerSite(t)
	w.Quote, w.Provider = quoteOf("", 0), func(yearly bool) string { return account.Dodo }

	t.Cleanup(func() { w.Provider = nil })

	if body := page("/pricing"); strings.Count(body, "provider=dodo") < 2 {
		t.Error("the pricing page's links name no provider")
	}
}

// Prices open on the monthly one: the first choice, the one that is picked, and
// the first price in the data for search engines. The yearly choice says what
// it saves, and a link that names the year opens on the year.
func TestThePricesOpenOnTheMonthlyOne(t *testing.T) {
	w, page, forget := offerSite(t)
	w.Quote = quoteOf("", 0)

	const (
		month = `id="period-month" value="month"`
		year  = `id="period-year" value="year"`
	)

	inOrder := func(name, body string, parts ...string) {
		t.Helper()

		at := 0
		for _, p := range parts {
			i := strings.Index(body[at:], p)
			if i < 0 {
				t.Errorf("%s: %q is missing, or not after what comes before it in %q", name, p, parts)

				return
			}

			at += i + len(p)
		}
	}

	open := page("/pricing")
	inOrder("/pricing", open, month+" checked>Monthly</label>", year+`>Yearly <span class="save">Save 27%</span></label>`,
		`data-period="month">$9<small> /mo`, `data-period="year">$79<small> /yr`,
		`price=900" data-period="month"`, `price=7900" data-period="year"`)

	// The kept copy of the one is not given for the other.
	named := page("/pricing?period=year")
	inOrder("the link of the year", named, month+">Monthly</label>", year+" checked>Yearly")
	mustHave(t, "/pricing again", page("/pricing"), month+" checked")

	for i, block := range strings.Split(open, `<script type="application/ld+json">`)[1:] {
		block, _, _ = strings.Cut(block, "</script>")
		if y, m := strings.Index(block, "$79"), strings.Index(block, "$9 "); y >= 0 && (m < 0 || y < m) {
			t.Errorf("structured data %d names the yearly price first: %s", i, block)
		}
	}

	inOrder("/refund", page("/refund"), "$9 per month", "$79 per year")

	// The same while checkout is not open and the button is the waitlist's.
	w.Plans = []Plan{{Name: "Free", Price: "$0", CTA: "Start free", Href: "/signup"}, {Name: "Pro", CTA: "Coming soon", Href: "/waitlist?feature=plan_pro"}}
	w.Caps = capsNone
	forget()
	inOrder("/pricing before checkout opens", page("/pricing"), month+" checked>Monthly", year+">Yearly", "$9<small", "$79<small", "/waitlist?feature=plan_pro")

	// The stylesheet hides the year until it is picked.
	mustHave(t, "look.css", lookCSS(t), `.periods:not(:has(#period-year:checked)) [data-period="year"]`, `.periods:has(#period-year:checked) [data-period="month"]`)
}
