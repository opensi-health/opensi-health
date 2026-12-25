package account

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
)

// Price is what Pro costs, in whole US dollars before tax.
type Price struct{ Month, Year int }

// StandardPrice is what Pro costs while the settings name no other price. The
// floor starts there too.
var StandardPrice = Price{Month: 9, Year: 79}

// maxPrice keeps a slip of the finger out of the prices.
const maxPrice = 9999

// floorPrice is the least that a paying subscriber is ever charged for Pro. An
// operator sets it on /admin/offers and it is kept in the database; Offers.Load
// brings it here. (Pro that is given for free is no sale: see FreePros.)
var floorPrice atomic.Pointer[Price]

// Floor is the least that Pro is sold for now. No setting, no offer and no
// price at the payment provider goes below it.
func Floor() Price {
	if p := floorPrice.Load(); p != nil {
		return *p
	}

	return StandardPrice
}

// fullPrice is the price of the settings. It is set once, at the start.
var fullPrice atomic.Pointer[Price]

func settingsPrice() Price {
	if p := fullPrice.Load(); p != nil {
		return *p
	}

	return StandardPrice
}

// FullPrice is what Pro costs whoever takes no offer. With settings below the
// floor it is the floor, and checkout refuses a product that costs another
// price.
func FullPrice() Price {
	full, floor := settingsPrice(), Floor()

	return Price{Month: max(full.Month, floor.Month), Year: max(full.Year, floor.Year)}
}

// SetFullPrice sets it, at the start of the instance. It has to be the price
// of the products at the payment provider: checkout compares the two.
func SetFullPrice(p Price) { fullPrice.Store(&p) }

// ParseFullPrice reads PRO_PRICE_USD and PRO_PRICE_YEAR_USD. Empty is the
// standard price. A price that cannot stand is refused whole, with the reason,
// and the standard price is the full one. The floor is not known yet here:
// FullPrice compares the two.
func ParseFullPrice(month, year string) (Price, error) {
	p := StandardPrice

	for _, f := range []struct {
		raw, name string
		to        *int
	}{{month, "PRO_PRICE_USD", &p.Month}, {year, "PRO_PRICE_YEAR_USD", &p.Year}} {
		raw := strings.TrimPrefix(strings.TrimSpace(f.raw), "$")
		if raw == "" {
			continue
		}

		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxPrice {
			return StandardPrice, fmt.Errorf("%s is not a price in whole dollars", f.name)
		}

		*f.to = n
	}

	if p.Year >= 12*p.Month {
		return StandardPrice, fmt.Errorf("PRO_PRICE_YEAR_USD is not below twelve months of PRO_PRICE_USD")
	}

	return p, nil
}

// What Dodo Payments keeps of a payment, from dodopayments.com/pricing, read on
// 25 December 2026: 4% and 40 cents, 1.5% more for a card from outside the US,
// 0.5% for a subscription, 3% for PayPal or paying later, 5% of a payment that
// failed first and was recovered. Its guides take the percentage of the total
// with tax. The highest value added tax there is, 27%, is Hungary's.
const (
	dodoFixedCents   = 40
	dodoUsualPercent = 4 + 1.5 + 0.5
	dodoMostPercent  = dodoUsualPercent + 3 + 5
	highestTax       = 0.27
	dodoFeeRead      = "25 December 2026"
)

// keptOf is what is left of a price after Dodo's fee, in cents: of a usual
// payment, by a card from outside the US and without tax, and of the dearest.
func keptOf(usd int) (usual, least int) {
	cents := float64(100 * usd)

	return 100*usd - dodoFixedCents - int(math.Ceil(cents*dodoUsualPercent/100-1e-6)),
		100*usd - dodoFixedCents - int(math.Ceil(cents*(1+highestTax)*dodoMostPercent/100-1e-6))
}

// dollars writes a price: "$9".
func dollars(n int) string { return "$" + strconv.Itoa(n) }

// centsUSD writes a price in cents: "$9", "$12.50", "-$0.40".
func centsUSD(c int) string {
	if c < 0 {
		return "-" + centsUSD(-c)
	}

	if c%100 == 0 {
		return dollars(c / 100)
	}

	return fmt.Sprintf("$%d.%02d", c/100, c%100)
}
