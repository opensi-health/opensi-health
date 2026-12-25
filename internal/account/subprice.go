package account

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// What a subscription costs that was bought before we kept that, read from
// Dodo's subscription. It matters once the full price has been raised: until
// then everybody pays the same.

// priceReads is the most subscriptions that one opening of /admin asks about,
// and priceWait how long it waits for all of them.
const (
	priceReads = 5
	priceWait  = 4 * time.Second
)

// Raised reports whether the full price is not the one Pro started with: from
// then on somebody who pays already may pay another price than a new buyer.
func Raised() bool { return FullPrice() != StandardPrice }

// readPrice asks Dodo what a subscription costs, once an hour at most, and
// keeps the answer. It keeps nothing that is not a plain price in whole
// dollars before tax: another currency, tax included, or a discount that may
// or may not be in the amount.
func (b *Billing) readPrice(ctx context.Context, externalID string) {
	if !b.dodoReady() || externalID == "" || !b.read.Allow(externalID) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var out struct {
		Cents     int    `json:"recurring_pre_tax_amount"`
		Currency  string `json:"currency"`
		Interval  string `json:"payment_frequency_interval"`
		Every     int    `json:"payment_frequency_count"`
		Inclusive bool   `json:"tax_inclusive"`
		Discounts []any  `json:"discounts"`
		Discount  string `json:"discount_id"`
	}

	if err := b.dodo(ctx, http.MethodGet, "/subscriptions/"+url.PathEscape(externalID), nil, &out); err != nil {
		b.log.Errorf("billing: reading the price of dodo subscription %s: %v", externalID, err)

		return
	}

	if out.Currency != "USD" || out.Inclusive || len(out.Discounts) > 0 || out.Discount != "" || out.Every != 1 ||
		out.Cents <= 0 || out.Cents%100 != 0 || out.Cents > 100*maxPrice || (out.Interval != "Month" && out.Interval != "Year") {
		return
	}

	if err := b.repo.KeepSoldPrice(ctx, store.SoldPrice{
		Provider: Dodo, ExternalID: externalID, USD: out.Cents / 100, Yearly: out.Interval == "Year", SoldAt: b.now(),
	}); err != nil {
		b.log.Errorf("billing: the price of dodo subscription %s was not stored: %v", externalID, err)
	}
}

// ReadUnpriced reads a few of the prices that are not kept, for /admin: all at
// once, and in priceWait at most.
func (b *Billing) ReadUnpriced(ctx context.Context) {
	if !Raised() || !b.dodoReady() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, priceWait)
	defer cancel()

	ids, err := b.repo.Unpriced(ctx, Dodo, payingStatuses, 4*priceReads)
	if err != nil {
		b.log.Errorf("billing: listing subscriptions without a price: %v", err)

		return
	}

	// One that was asked about within the hour is passed over, so the ones
	// that give no price do not stand in the way of the rest for ever.
	var wg sync.WaitGroup

	asked := 0

	for _, id := range ids {
		if asked == priceReads {
			break
		}

		if !b.read.Full(id) {
			asked++

			wg.Go(func() { b.readPrice(ctx, id) })
		}
	}

	wg.Wait()
}
