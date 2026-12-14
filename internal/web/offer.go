package web

import (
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
}

// soldPlans is the paid plan a buyer can be charged for, with its prices,
// from the one place prices are defined (account.Catalogue).
func soldPlans() []SoldPlan {
	var out []SoldPlan

	for _, c := range account.Catalogue() {
		if c.Plan == sold && c.PriceUSD != "" {
			out = append(out, SoldPlan{Name: c.Name, Price: c.PriceUSD, Period: c.Period, PerYear: c.PerYear})
		}
	}

	return out
}
