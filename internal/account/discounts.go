package account

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The price at Dodo Payments. An offer is there as two discounts, one for each
// product, that take off the difference to the full price. Checkout puts the
// right one in, names it beside what it takes off, and has no box to type
// another.
//
// Before a buyer is sent to checkout, Dodo is asked what it would charge. Only
// when that is the price the buyer was shown does checkout open.

// dodo calls Dodo's API with a JSON body (nil for none) and reads the answer
// into out (nil for none).
func (b *Billing) dodo(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader = http.NoBody

	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}

		r = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, b.dodoAPI+path, r)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+b.cfg.DodoAPIKey)
	req.Header.Set("Content-Type", "application/json")

	return b.call(req, out)
}

// product is the Dodo product of Pro for a period, "" when it is not sold so.
func (b *Billing) product(yearly bool) string {
	if yearly {
		return b.yearly[Dodo][Pro]
	}

	return b.prices[Dodo][Pro]
}

func (b *Billing) sellsYearly() bool { return b.product(true) != "" }

// dodoPrice asks Dodo what each payment for Pro would be, before tax, in US
// cents, with a discount's code or without one. The answer is the price after
// the free trial, in dollars whatever currency the buyer will pay in.
// errNoSuchDiscount says that Dodo does not take the code (any more).
func (b *Billing) dodoPrice(ctx context.Context, yearly bool, code string) (cents int, err error) {
	order := map[string]any{
		"product_cart":     []map[string]any{{"product_id": b.product(yearly), "quantity": 1}},
		"billing_currency": "USD",
	}
	if code != "" {
		order["discount_codes"] = []string{code}
	}

	var out struct {
		Currency  string `json:"currency"`
		Recurring *struct {
			Subtotal int `json:"subtotal"`
			Discount int `json:"discount"`
		} `json:"recurring_breakup"`
	}

	if err := b.dodo(ctx, http.MethodPost, "/checkouts/preview", order, &out); err != nil {
		var st providerStatus
		if code != "" && errors.As(err, &st) && (st.code == http.StatusNotFound || st.code == http.StatusUnprocessableEntity) {
			return 0, errNoSuchDiscount
		}

		return 0, err
	}

	if out.Recurring == nil || out.Currency != "USD" {
		return 0, errors.New("dodo named no price in dollars")
	}

	return out.Recurring.Subtotal - out.Recurring.Discount, nil
}

// checkProduct makes sure that a product costs at Dodo what the site says it
// does without an offer.
func (b *Billing) checkProduct(ctx context.Context, yearly bool, usd int) error {
	period := "month"
	if yearly {
		period = "year"
	}

	cents, err := b.dodoPrice(ctx, yearly, "")
	if err != nil {
		return b.providerError("the full price", err)
	}

	if cents != 100*usd {
		return httpx.BadRequest(fmt.Sprintf("The product at Dodo Payments costs %s a %s, and the full price here is %s. Change one of them first.", centsUSD(cents), period, dollars(usd)))
	}

	return nil
}

// providerError logs what went wrong and says it in words that name no detail.
func (b *Billing) providerError(what string, err error) error {
	b.log.Errorf("offers: %s: %v", what, err)

	return httpx.Error{Code: http.StatusBadGateway, Message: "Dodo Payments did not answer as expected. Nothing is on. Please try again."}
}

// makeDiscount makes one of an offer's two discounts at Dodo: off dollars less
// on one product, for as many payments as a buyer keeps the price.
//
// It has no last day there, since Dodo's guides do not say whether a discount
// that expires during the free trial is still taken off the first payment.
// The site names the code only in a checkout it opens while the offer runs.
// The code itself is not tied to that: a payment link of Dodo's takes one in
// its address, so whoever has a code can use it there, after the offer too,
// until the discount is deleted at Dodo or its usage limit is reached.
func (b *Billing) makeDiscount(ctx context.Context, f store.Offer, yearly bool, off int) (code, ref string, err error) {
	// The site opens the offer on its first day, so no start is given here:
	// that way Dodo can be asked for the price before that day.
	code = discountCode(f.Name)
	d := map[string]any{
		"type": "flat", "amount": 100 * off, "code": code, "name": f.Name,
		"restricted_to": []string{b.product(yearly)},
		"currency_options": []map[string]any{
			{"currency": "USD", "is_default": true, "max_amount_possible": 100 * off, "minimum_subtotal": 0},
		},
		// The card can be changed and the plan paused without losing it.
		"preserve_on_plan_change": true,
		"metadata":                map[string]string{"offer_id": strconv.FormatUint(f.ID, 10)},
	}

	if f.KeepYears > 0 {
		d["subscription_cycles"] = f.KeepYears
		if !yearly {
			d["subscription_cycles"] = 12 * f.KeepYears
		}
	}

	if f.MaxBuyers > 0 {
		d["usage_limit"] = f.MaxBuyers
	}

	var out struct {
		ID string `json:"discount_id"`
	}

	if err := b.dodo(ctx, http.MethodPost, "/discounts", d, &out); err != nil {
		return "", "", b.providerError("making the discount", err)
	}

	if out.ID == "" {
		return "", "", b.providerError("making the discount", errors.New("the answer names no discount"))
	}

	return code, out.ID, nil
}

// discountCode is what checkout calls a discount: the offer's name, and letters
// that nobody can guess, 16 characters at most: Dodo's limit.
func discountCode(name string) string {
	word := strings.Map(func(r rune) rune {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}

		return -1
	}, strings.ToUpper(name))

	return word[:min(len(word), 6)] + rand.Text()[:10]
}

// dropDiscounts deletes discounts that nobody bought through.
func (b *Billing) dropDiscounts(ctx context.Context, refs ...string) {
	for _, ref := range refs {
		if ref == "" {
			continue
		}

		if err := b.dodo(ctx, http.MethodDelete, "/discounts/"+url.PathEscape(ref), nil, nil); err != nil {
			b.log.Errorf("offers: the discount %s at Dodo was not deleted: %v", ref, err)
		}
	}
}

// sale is what a checkout is opened for.
type sale struct {
	line  Line
	cents int    // each payment, before tax
	code  string // the discount's, "" without an offer
}

// noted is what of the metadata says what was sold.
var noted = []string{"team_id", "plan", "period", "usd", "offer_id", "keep_years", "full_usd"}

// noteSign is the mark of a checkout that the site itself opened, over the
// team and what was sold. A payment link of Dodo's takes metadata from its
// address, so these count for more with the mark.
func noteSign(key string, meta map[string]string) string {
	var b strings.Builder
	for _, k := range noted {
		b.WriteString("|" + meta[k])
	}

	return hmacHex(key, "sale"+b.String())
}

// marked reports whether the metadata is what a checkout of ours wrote.
func marked(meta map[string]string, key string) bool {
	return key != "" && httpx.Equal(meta["mark"], noteSign(key, meta))
}

// note writes the sale into the metadata of the subscription, under key.
func (s sale) note(meta map[string]string, yearly bool, key string) {
	// The team is marked whatever the price turns out to be.
	defer func() { meta["mark"] = noteSign(key, meta) }()

	meta["period"] = "month"
	if yearly {
		meta["period"] = "year"
	}

	if s.cents%100 != 0 || s.cents == 0 {
		return // not a price of ours: Billing then names none
	}

	meta["usd"] = strconv.Itoa(s.cents / 100)

	if s.code != "" {
		meta["offer_id"] = strconv.FormatUint(s.line.Offer.ID, 10)
		meta["keep_years"] = strconv.Itoa(s.line.Offer.KeepYears)
		meta["full_usd"] = strconv.Itoa(s.line.Full)
	}
}

// soldFrom reads what note wrote, and nothing else. yearly is the period of the product that the
// subscription is for now, when that is known: after a change of period the
// price that was noted is not the one that is paid, and none is named.
func soldFrom(meta map[string]string, yearly, known bool, key string) *store.SoldPrice {
	if !marked(meta, key) {
		return nil
	}

	num := func(key string) int {
		n, err := strconv.Atoi(meta[key])
		if err != nil || n < 0 || n > maxPrice*100 {
			return 0
		}

		return n
	}

	p := &store.SoldPrice{USD: num("usd"), Yearly: meta["period"] == "year", KeepYears: num("keep_years"), FullUSD: num("full_usd")}
	if p.USD == 0 {
		return nil
	}

	p.OfferID, _ = strconv.ParseUint(meta["offer_id"], 10, 64)

	if known && yearly != p.Yearly {
		p.USD, p.Yearly, p.KeepYears, p.FullUSD = 0, yearly, 0, 0
	}

	return p
}

// PriceChanged stops a checkout: what Dodo would charge is not what the buyer
// was shown. They are asked with the true price.
type PriceChanged struct {
	Cents  int
	Yearly bool
	// Offer is the name of the offer that the price comes from, or "".
	Offer string
}

func (e *PriceChanged) Error() string {
	return "The price is " + centsUSD(e.Cents) + " now."
}

// previewTries and previewWait are how long a buyer waits for Dodo to say
// the price before being asked to try again.
const (
	previewTries = 2
	previewWait  = 4 * time.Second
)

var errNoPrice = httpx.Error{Code: http.StatusBadGateway, Message: "We couldn’t confirm the price. Please try again in a minute."}

// confirmPrice is dodoPrice for a buyer who waits: a short wait, and once more.
func (b *Billing) confirmPrice(ctx context.Context, yearly bool, code string) (cents int, err error) {
	for range previewTries {
		one, cancel := context.WithTimeout(ctx, b.previewWait)
		cents, err = b.dodoPrice(one, yearly, code)
		cancel()

		if err == nil || errors.Is(err, errNoSuchDiscount) || ctx.Err() != nil {
			break
		}
	}

	return cents, err
}

// settle finds the price that checkout will ask and compares it with the one
// the buyer was shown. A price that Dodo did not say opens no checkout.
func (b *Billing) settle(ctx context.Context, o Order) (sale, error) {
	s := sale{line: o.Line, cents: 100 * o.Line.USD}
	if s.cents == 0 {
		full := FullQuote().Line(o.Yearly)
		s.line, s.cents = full, 100*full.USD
	}

	shown := o.Shown
	if shown == 0 {
		shown = s.cents
	}

	if f := s.line.Offer; f != nil {
		code := f.MonthCode
		if o.Yearly {
			code = f.YearCode
		}

		cents, err := b.confirmPrice(ctx, o.Yearly, code)

		switch {
		case err == nil && code != "" && cents == s.cents:
			s.code = code
		case err == nil || errors.Is(err, errNoSuchDiscount):
			b.log.Errorf("offers: %q does not give its price at Dodo (%d cents, %v): sold at the full price", f.Name, cents, err)
		default:
			b.log.Errorf("offers: dodo did not say the price of a checkout: %v", err)

			return s, errNoPrice
		}
	}

	if s.code == "" {
		cents, err := b.confirmPrice(ctx, o.Yearly, "")
		if err != nil {
			b.log.Errorf("billing: dodo did not say the price of a checkout: %v", err)

			return s, errNoPrice
		}

		s.cents, s.line.Offer = cents, nil
	}

	floor := Floor().Month
	if o.Yearly {
		floor = Floor().Year
	}

	if s.cents < 100*floor {
		b.log.Errorf("billing: checkout stopped: Dodo would charge %d cents, below the floor of %d dollars", s.cents, floor)

		return s, httpx.Error{Code: http.StatusConflict, Message: "The price at checkout is not right at the moment, so we stopped before you pay. Nothing was charged. Please try again later."}
	}

	if s.cents != shown {
		e := &PriceChanged{Cents: s.cents, Yearly: o.Yearly}
		if s.line.Offer != nil {
			e.Offer = s.line.Offer.Name
		}

		return s, e
	}

	return s, nil
}

// readCents reads the price that a checkout link carries, 0 for none.
func readCents(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 || n > 100*maxPrice {
		return 0
	}

	return n
}
