package web

import (
	"context"
	"strings"

	"github.com/opensi-health/opensi-health/internal/account"
)

// EnvSeller names who sells the paid plans of this instance, in words a buyer
// can check: "Ada Example, an individual in India". Empty means this
// instance sells nothing: no refund policy is linked and no page talks about
// purchases.
const EnvSeller = "SELLER"

// maxSeller bounds SELLER: it is a name and a few words, not a paragraph.
const maxSeller = 120

// ParseSeller reads SELLER. A value too long to be a name is refused, and the
// reason is returned for the log.
func ParseSeller(raw string) (seller, problem string) {
	seller = strings.TrimSpace(raw)
	if len(seller) > maxSeller {
		return "", EnvSeller + " is longer than 120 characters: nothing is sold"
	}

	return seller, ""
}

// Selling reports whether this instance sells its paid plans. A sale needs
// someone who sells and an address a buyer can write to for a refund;
// without both, nothing is offered. Whether checkout is open is another
// question (Can "plan_pro"): the policy and the prices are published before
// the payment provider is switched on, because the provider checks them
// before it lets the site take a payment.
func (w *Web) Selling() bool {
	_, email := maker(w.MakerName, w.ContactEmail)

	return w.Seller != "" && email != ""
}

// sold is the one paid plan an instance that sells offers: one plan, one
// job, sold by the month or by the year. The other plans stay in the code
// and are not offered.
const sold = account.Pro

// SoldPlan is the paid plan as the refund policy states it.
type SoldPlan struct {
	Name, Price, Period, PerYear string
	Offer, YearOffer             string
}

// quote is what Pro costs now.
func (w *Web) quote(ctx context.Context, code string) account.Quote {
	if w.Quote == nil {
		return account.FullQuote()
	}

	return w.Quote(ctx, code)
}

// withQuote puts what is asked now on the card of the plan that can be bought: its
// two prices, what they come from, and buttons that carry them to checkout.
func withQuote(ps []Plan, q account.Quote, code string, provider func(yearly bool) string) []Plan {
	if provider == nil {
		provider = func(bool) string { return "" }
	}

	out := append([]Plan(nil), ps...)

	for i := range out {
		p := &out[i]
		if p.Name != account.Name(sold) || !strings.HasPrefix(p.Href, "/app/billing/checkout") {
			continue
		}

		c := q.Put(account.Card{Plan: sold})
		p.Price, p.Offer, p.Href = c.PriceUSD, c.MonthOffer, account.CheckoutPath(provider(false), false, q, code)

		if p.YearPrice != "" {
			p.YearPrice, p.YearOffer, p.YearHref, p.Save = c.PerYear, c.YearOffer, account.CheckoutPath(provider(true), true, q, code), c.Save()
		}
	}

	return out
}

// soldPlans is the paid plan a buyer can be charged for, with what it costs
// now.
func soldPlans(q account.Quote) []SoldPlan {
	var out []SoldPlan

	for _, c := range account.Catalogue() {
		if c = q.Put(c); c.Plan == sold && c.PriceUSD != "" {
			out = append(out, SoldPlan{Name: c.Name, Price: c.PriceUSD, Period: c.Period, PerYear: c.PerYear, Offer: c.MonthOffer, YearOffer: c.YearOffer})
		}
	}

	return out
}
