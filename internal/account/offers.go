package account

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// An offer is a lower price of Pro for those who start within its days. It is
// true or it is not made: the full price is what everybody else pays, the page
// says when the offer ends, and after that the page and the checkout ask the
// full price. No page says "was", counts down or counts what is left.

const (
	// offerMaxDays is the longest an offer to everybody runs, and
	// linkMaxDays one that only its link shows. A price that is always there
	// is the price, and the full one would be made up.
	offerMaxDays = 62
	linkMaxDays  = 366
	// offerAhead is how far ahead an offer can be planned.
	offerAhead     = 366
	offerNameMax   = 40
	offerCodeMax   = 24
	offerBuyersMax = 100000
	offerKeepMax   = 3
	offerList      = 100 // rows read; the operators' page shows them all
)

// OffersRepo is the storage of offers. *store.Store implements it.
type OffersRepo interface {
	Offers(ctx context.Context, limit int) ([]store.Offer, error)
	OfferByID(ctx context.Context, id uint64) (store.Offer, bool, error)
	CreateOffer(ctx context.Context, o store.Offer, now time.Time) (uint64, error)
	ChangeOffer(ctx context.Context, o store.Offer) (bool, error)
	DeleteOffer(ctx context.Context, id uint64) (bool, error)
	TurnOnOffer(ctx context.Context, o store.Offer, now time.Time, limit int, may func([]store.Offer) error) (bool, error)
	StopOffer(ctx context.Context, id uint64, now time.Time) (bool, error)
	OfferFloor(ctx context.Context) (month, year int, ok bool, err error)
	ChangeOfferFloor(ctx context.Context, was, to [2]int, now time.Time) (bool, error)
	KeepSoldPrice(ctx context.Context, p store.SoldPrice) error
	SoldPriceOf(ctx context.Context, provider, externalID string) (store.SoldPrice, bool, error)
	OfferPricesHeld(ctx context.Context, statuses []string, now time.Time, trialDays int) (int, error)
	YearlyUnpriced(ctx context.Context, paying []string, plan string) (int, error)
	KeepSoldPeriod(ctx context.Context, provider, externalID string, yearly bool, at time.Time) error
	SoldPerMonth(ctx context.Context, paying []string, now time.Time, trialDays int) (usd float64, n int, err error)
}

// Offers knows what Pro costs now.
type Offers struct {
	repo    OffersRepo
	billing *Billing
	now     func() time.Time
	log     Logger

	mu     sync.RWMutex
	list   []store.Offer
	held   int // subscriptions that still pay an offer's price
	loaded bool
}

// Load reads the offers and the floor again: at the start, after each change,
// and once a minute, which is how the number of buyers comes in and how another
// instance learns of a change.
func (o *Offers) Load(ctx context.Context) error {
	if err := o.loadFloor(ctx); err != nil {
		return err
	}

	list, err := o.repo.Offers(ctx, offerList)
	if err != nil {
		return err
	}

	// Subscriptions on hold or paused keep their price too.
	held, err := o.repo.OfferPricesHeld(ctx, append([]string{"halted", "paused"}, payingStatuses...), o.now(), TrialDays)
	if err != nil {
		return err
	}

	o.mu.Lock()
	o.list, o.held, o.loaded = list, held, true
	o.mu.Unlock()

	return nil
}

// loadFloor brings the floor in force here, before anything is compared with it.
func (o *Offers) loadFloor(ctx context.Context) error {
	month, year, ok, err := o.repo.OfferFloor(ctx)
	if err != nil || !ok {
		return err
	}

	floor, set := Price{Month: month, Year: year}, settingsPrice()
	if was := floorPrice.Swap(&floor); (was == nil || *was != floor) && (set.Month < floor.Month || set.Year < floor.Year) {
		o.log.Errorf("PRO_PRICE_USD and PRO_PRICE_YEAR_USD say %s and %s, below %s and %s, the least that Pro is sold for: the full price is %s and %s",
			dollars(set.Month), dollars(set.Year), dollars(floor.Month), dollars(floor.Year), dollars(FullPrice().Month), dollars(FullPrice().Year))
	}

	return nil
}

// Line is the price of one period, and the offer it comes from, if any.
type Line struct {
	USD   int
	Full  int
	Offer *store.Offer
}

// Quote is what Pro costs somebody who starts now.
type Quote struct {
	Month, Year Line
	// Known: the code that was asked for belongs to an offer that runs.
	Known bool
	// OfferTerms: an offer is on, or somebody still pays an offer's price,
	// so the terms say how offers work.
	OfferTerms bool
}

// Line is the price of the period that is asked for.
func (q Quote) Line(yearly bool) Line {
	if yearly {
		return q.Year
	}

	return q.Month
}

// FullQuote is the price without an offer.
func FullQuote() Quote {
	f := FullPrice()

	return Quote{Month: Line{USD: f.Month, Full: f.Month}, Year: Line{USD: f.Year, Full: f.Year}}
}

// Quote is what everybody is asked now, or somebody who came through the link
// with a code. While checkout is not open there is no offer: nobody could take
// it. Two offers never add up: each period has the lower price of the two.
func (o *Offers) Quote(ctx context.Context, code string) Quote {
	if o == nil {
		return FullQuote()
	}

	q := o.quote(ctx, code)
	if !o.billing.Offers(Dodo, Pro) {
		// No offer to take, but one may still be paid.
		full := FullQuote()
		full.OfferTerms = q.OfferTerms

		return full
	}

	return q
}

// TestQuote is the same for an operator's test checkout.
func (o *Offers) TestQuote(ctx context.Context, code string) Quote {
	if o == nil || !o.billing.DodoTesting() {
		return FullQuote()
	}

	return o.quote(ctx, code)
}

func (o *Offers) quote(ctx context.Context, code string) Quote {
	o.mu.RLock()
	loaded := o.loaded
	o.mu.RUnlock()

	if !loaded {
		if err := o.Load(ctx); err != nil {
			o.log.Errorf("offers: %v", err)

			return FullQuote()
		}
	}

	o.mu.RLock()
	defer o.mu.RUnlock()

	q, code := FullQuote(), cleanOfferCode(code)
	q.OfferTerms = o.held > 0

	for i := range o.list {
		f := o.list[i]
		// An offer for those who have its link is on too.
		q.OfferTerms = q.OfferTerms || o.state(f) == offerRuns

		if o.state(f) != offerRuns || (f.Code != "" && f.Code != code) {
			continue
		}

		q.Known = q.Known || (code != "" && f.Code == code)

		if f.Month < q.Month.USD {
			q.Month.USD, q.Month.Offer = f.Month, &f
		}

		if f.Year < q.Year.USD {
			q.Year.USD, q.Year.Offer = f.Year, &f
		}
	}

	return q
}

// Put writes what is asked now on the card of Pro.
func (q Quote) Put(c Card) Card {
	if c.Plan != Pro {
		return c
	}

	c.PriceUSD, c.PerYear = dollars(q.Month.USD), dollars(q.Year.USD)
	c.MonthOffer, c.YearOffer = q.Month.words(false), q.Year.words(true)

	return c
}

// words is the line under a price that comes from an offer: its name, the last
// day to start, how long the price stays, and the full price.
func (l Line) words(yearly bool) string {
	if l.Offer == nil {
		return ""
	}

	period, first := "a month", quantity(12*l.Offer.KeepYears, "payment", "payments")
	if yearly {
		period, first = "a year", quantity(l.Offer.KeepYears, "payment", "payments")
	}

	keep := "You keep this price for as long as you stay subscribed. The full price is " + dollars(l.Full) + " " + period + "."
	if l.Offer.KeepYears > 0 {
		keep = "It is the price of your first " + first + ". After that you pay the full price, " + dollars(l.Full) + " " + period + "."
		if yearly && l.Offer.KeepYears == 1 {
			keep = "It is the price of your first payment. After that you pay the full price, " + dollars(l.Full) + " " + period + "."
		}
	}

	return l.Offer.Name + ", if you start by " + longDay(throughDay(l.Offer.EndsAt)) + " (UTC). " + keep
}

// The states of an offer.
const (
	offerDraft   = "draft"
	offerPlanned = "planned"
	offerRuns    = "on"
	offerFull    = "full"    // its number of buyers is reached
	offerOver    = "over"    // its last day has passed
	offerStopped = "stopped" // an operator ended it before
	// offerOff: the full price or the provider's mode is not the one it was
	// turned on against, so what it takes off is not known to be right, or
	// another provider sells Pro too and could not charge the lower price.
	offerOff = "off"
)

func (o *Offers) state(f store.Offer) string {
	now := o.now()

	switch {
	case f.OnAt.IsZero():
		return offerDraft
	case !f.StoppedAt.IsZero():
		return offerStopped
	case !f.EndsAt.After(now):
		return offerOver
	case f.FullMonth != FullPrice().Month || f.FullYear != FullPrice().Year || f.Mode != o.billing.cfg.DodoMode,
		belowFloor(f, Floor()), o.billing.SoldElsewhere():
		return offerOff
	case f.StartsAt.After(now):
		return offerPlanned
	case f.MaxBuyers > 0 && f.Buyers >= f.MaxBuyers:
		return offerFull
	}

	return offerRuns
}

// cleanOfferCode is how a code is stored and compared: capitals and digits.
func cleanOfferCode(raw string) string {
	raw = strings.ToUpper(strings.TrimSpace(raw))
	if len(raw) > offerCodeMax {
		return ""
	}

	for _, r := range raw {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return ""
		}
	}

	return raw
}

func belowFloor(f store.Offer, floor Price) bool { return f.Month < floor.Month || f.Year < floor.Year }

// checkFloor says why the floor cannot be this. all are the offers there are.
func (o *Offers) checkFloor(p Price, all []store.Offer) error {
	for _, usd := range []int{p.Month, p.Year} {
		if usd < 0 || usd > maxPrice {
			return httpx.BadRequest("Type both prices in whole dollars.")
		}

		if _, least := keptOf(usd); least <= 0 {
			return httpx.BadRequest(fmt.Sprintf("Of %s nothing would be left after Dodo's fee, so nothing is sold for that.", dollars(usd)))
		}
	}

	full := settingsPrice()

	switch {
	case p.Year >= 12*p.Month:
		return httpx.BadRequest("The price of a year has to be below twelve months.")
	case p == Floor():
		return httpx.BadRequest("That is the lowest price already.")
	case p.Month > full.Month || p.Year > full.Year:
		return httpx.BadRequest(fmt.Sprintf("The full price is %s a month and %s a year, and the lowest price cannot be above it. Raise the full price first.", dollars(full.Month), dollars(full.Year)))
	}

	// What people were told stands until its last day, or until it is stopped.
	for _, f := range all {
		if !f.OnAt.IsZero() && f.StoppedAt.IsZero() && f.EndsAt.After(o.now()) && belowFloor(f, p) {
			return httpx.Error{Code: http.StatusConflict, Message: fmt.Sprintf("“%s” is turned on at %s a month and %s a year, below that. It runs to %s: wait for its end, or stop it first.",
				f.Name, dollars(f.Month), dollars(f.Year), longDay(throughDay(f.EndsAt)))}
		}
	}

	return nil
}

// ChangeFloor sets the least that Pro is sold for, from now on. was is the
// floor that the operator saw. Offers that are on and people who pay keep
// their price.
func (o *Offers) ChangeFloor(ctx context.Context, was, to Price) error {
	if err := o.Load(ctx); err != nil {
		return err
	}

	if Floor() != was {
		return errFloorChanged
	}

	all, err := o.repo.Offers(ctx, offerList)
	if err != nil {
		return err
	}

	if err := o.checkFloor(to, all); err != nil {
		return err
	}

	ok, err := o.repo.ChangeOfferFloor(ctx, [2]int{was.Month, was.Year}, [2]int{to.Month, to.Year}, o.now())
	if err != nil {
		return err
	}

	if !ok {
		return errFloorChanged
	}

	return o.Load(ctx)
}

// checkOffer says why an offer cannot be stored, whatever its state.
func checkOffer(f store.Offer) error {
	switch {
	case f.Name == "" || len([]rune(f.Name)) > offerNameMax:
		return httpx.BadRequest(fmt.Sprintf("Give it a name of up to %d characters: buyers see it.", offerNameMax))
	case belowFloor(f, Floor()):
		return httpx.BadRequest(fmt.Sprintf("No offer goes below %s a month or %s a year.", dollars(Floor().Month), dollars(Floor().Year)))
	case f.Month > maxPrice || f.Year >= 12*f.Month:
		return httpx.BadRequest("The price of a year has to be below twelve months.")
	case f.KeepYears < 0 || f.KeepYears > offerKeepMax:
		return httpx.BadRequest("Pick how long a buyer keeps the price.")
	case f.MaxBuyers < 0 || f.MaxBuyers > offerBuyersMax:
		return httpx.BadRequest("Type how many can take it, or leave it empty for no limit.")
	}

	return nil
}

// days is how many days an offer runs, or ran.
func days(from, to time.Time) int { return int((to.Sub(from) + 24*time.Hour - 1) / (24 * time.Hour)) }

// checkTurnOn says why a draft cannot be turned on. all are the offers there
// are.
func (o *Offers) checkTurnOn(f store.Offer, all []store.Offer) error {
	full, now := FullPrice(), o.now()

	if err := checkOffer(f); err != nil {
		return err
	}

	longest := offerMaxDays
	if f.Code != "" {
		longest = linkMaxDays
	}

	switch {
	case !o.billing.dodoReady():
		return httpx.BadRequest("Checkout is not set up, so nobody could take it.")
	case o.billing.SoldElsewhere():
		return httpx.BadRequest("Stripe or Razorpay sells Pro here too, and only Dodo Payments can charge a lower price. Take their keys out of the settings first.")
	case f.Month > full.Month || f.Year > full.Year || f.Month == full.Month && f.Year == full.Year:
		return httpx.BadRequest(fmt.Sprintf("The full price is %s a month and %s a year, so this offer takes nothing off. Raise the full price first (PRO_PRICE_USD and PRO_PRICE_YEAR_USD, with the products at Dodo Payments).",
			dollars(full.Month), dollars(full.Year)))
	case f.StartsAt.IsZero() || f.EndsAt.IsZero():
		return httpx.BadRequest("Pick its first and its last day.")
	case !f.EndsAt.After(now):
		return httpx.BadRequest("Its last day has passed. Change its days.")
	case !f.EndsAt.After(f.StartsAt):
		return httpx.BadRequest("Its last day is before its first.")
	case days(f.StartsAt, f.EndsAt) > longest:
		return httpx.BadRequest(fmt.Sprintf("It can run %d days at most: a price that is always there is no offer.", longest))
	case f.StartsAt.After(now.AddDate(0, 0, offerAhead)):
		return httpx.BadRequest("Pick a first day within a year.")
	}

	for _, other := range all {
		if other.ID == f.ID || other.OnAt.IsZero() {
			continue
		}

		if err := o.checkBeside(f, other); err != nil {
			return err
		}
	}

	return nil
}

// checkBeside keeps the full price a real one. Two offers to everybody never
// run at once, and after one everybody is asked the full price for at least as
// long as it ran.
func (o *Offers) checkBeside(f, other store.Offer) error {
	end := other.EndsAt
	if !other.StoppedAt.IsZero() {
		end = other.StoppedAt
	}

	if f.Code != "" || other.Code != "" {
		if f.Code != "" && f.Code == other.Code && end.After(o.now()) {
			return httpx.BadRequest("Another offer has this code and is not over. Pick another code.")
		}

		return nil
	}

	// Stopped before it began: nobody ever saw it.
	if !end.After(other.StartsAt) {
		return nil
	}

	ran := days(other.StartsAt, end)
	earliest := end.AddDate(0, 0, ran)

	switch {
	case !f.EndsAt.After(other.StartsAt):
		if back := f.EndsAt.AddDate(0, 0, days(f.StartsAt, f.EndsAt)); back.After(other.StartsAt) {
			return httpx.BadRequest(fmt.Sprintf("“%s” begins on %s, too soon after this one: the full price has to stand in between for as long as this offer runs.", other.Name, longDay(other.StartsAt)))
		}
	case f.StartsAt.Before(earliest):
		return httpx.BadRequest(fmt.Sprintf("“%s” ran for %s, so everybody has to be asked the full price for at least as long after it. This one can begin on %s.",
			other.Name, quantity(ran, "day", "days"), longDay(earliest.Add(24*time.Hour-time.Second))))
	}

	return nil
}

var (
	errOfferGone    = httpx.Error{Code: http.StatusNotFound, Message: "That offer is not in the list any more."}
	errOfferChanged = httpx.Error{Code: http.StatusConflict, Message: "The offer changed meanwhile. Look at it again."}
	errFloorChanged = httpx.Error{Code: http.StatusConflict, Message: "The lowest price or an offer changed meanwhile. Look at it again."}
	errOfferSeen    = httpx.Error{Code: http.StatusConflict, Message: "It was turned on, so people may have seen it. Stop it and make a new one."}
)

// TurnOn checks a draft again, makes its discounts at the payment provider,
// has the provider say what a buyer would pay, and opens it only when that is
// the offer's price.
func (o *Offers) TurnOn(ctx context.Context, id uint64) (store.Offer, error) {
	f, ok, err := o.repo.OfferByID(ctx, id)
	if err != nil {
		return f, err
	}

	if !ok {
		return f, errOfferGone
	}

	if !f.OnAt.IsZero() {
		return f, errOfferChanged
	}

	if err := o.loadFloor(ctx); err != nil {
		return f, err
	}

	all, err := o.repo.Offers(ctx, offerList)
	if err != nil {
		return f, err
	}

	if err := o.checkTurnOn(f, all); err != nil {
		return f, err
	}

	full := FullPrice()
	f.FullMonth, f.FullYear, f.Mode = full.Month, full.Year, o.billing.cfg.DodoMode

	// What was made is taken back when the offer does not open.
	open := false

	defer func() {
		if !open {
			o.billing.dropDiscounts(context.WithoutCancel(ctx), f.MonthRef, f.YearRef)
		}
	}()

	for _, p := range []struct {
		yearly    bool
		usd, full int
		code, ref *string
	}{{false, f.Month, full.Month, &f.MonthCode, &f.MonthRef}, {true, f.Year, full.Year, &f.YearCode, &f.YearRef}} {
		if p.yearly && !o.billing.sellsYearly() {
			continue
		}

		if err := o.billing.checkProduct(ctx, p.yearly, p.full); err != nil {
			return f, err
		}

		if p.usd == p.full {
			continue
		}

		if *p.code, *p.ref, err = o.billing.makeDiscount(ctx, f, p.yearly, p.full-p.usd); err != nil {
			return f, err
		}

		cents, err := o.billing.dodoPrice(ctx, p.yearly, *p.code)
		if err != nil {
			return f, o.billing.providerError("the price with the offer", err)
		}

		if cents != 100*p.usd {
			o.log.Errorf("offers: %q comes out at %d cents at Dodo, not %d", f.Name, cents, 100*p.usd)

			return f, httpx.Error{Code: http.StatusBadGateway, Message: "Dodo Payments would charge " + centsUSD(cents) + " and not " + dollars(p.usd) + ". The offer stays off."}
		}
	}

	// Asked again with nobody else turning one on: two that were turned on at
	// the same moment did not see each other above.
	if open, err = o.repo.TurnOnOffer(ctx, f, o.now(), offerList, func(all []store.Offer) error { return o.checkTurnOn(f, all) }); err != nil {
		return f, err
	}

	if !open {
		return f, errOfferChanged
	}

	return f, o.Load(ctx)
}

// Stop ends one before its last day. Who bought keeps the price. Nothing is
// changed at Dodo: see makeDiscount.
func (o *Offers) Stop(ctx context.Context, id uint64) (store.Offer, error) {
	f, ok, err := o.repo.OfferByID(ctx, id)
	if err != nil {
		return f, err
	}

	if !ok {
		return f, errOfferGone
	}

	if ok, err = o.repo.StopOffer(ctx, id, o.now()); err != nil {
		return f, err
	}

	if !ok {
		return f, errOfferChanged
	}

	if err := o.Load(ctx); err != nil {
		return f, err
	}

	return f, nil
}

// SoldPerMonth is what the paying subscriptions bring in a month, going by what
// each was sold for. n is how many of them have a known price.
func (o *Offers) SoldPerMonth(ctx context.Context) (usd float64, n int, err error) {
	return o.repo.SoldPerMonth(ctx, payingStatuses, o.now(), TrialDays)
}

// YearlyUnpriced counts the paying subscriptions to Pro that are by the year
// and whose price is not known.
func (o *Offers) YearlyUnpriced(ctx context.Context) (int, error) {
	return o.repo.YearlyUnpriced(ctx, payingStatuses, string(Pro))
}

// errNoSuchDiscount: the provider answered that a discount cannot be used.
var errNoSuchDiscount = errors.New("the payment provider does not take the discount")

// checkoutPath is the link that opens checkout. It carries the price that the
// page shows next to it.
func checkoutPath(plan Plan, provider string, yearly bool, q Quote, code string) string {
	return checkoutAt(plan, provider, yearly, 100*q.Line(yearly).USD, code)
}

func checkoutAt(plan Plan, provider string, yearly bool, cents int, code string) string {
	to := "/app/billing/checkout?plan=" + string(plan)
	if provider != "" {
		to += "&provider=" + url.QueryEscape(provider)
	}

	if yearly {
		to += "&period=year"
	}

	to += "&price=" + strconv.Itoa(cents)

	if code != "" {
		to += "&offer=" + code
	}

	return to
}

// CheckoutPath is the same for the pricing page.
func CheckoutPath(provider string, yearly bool, q Quote, code string) string {
	return checkoutPath(Pro, provider, yearly, q, code)
}

// CleanOfferCode reads the code in an offer's link, "" when it is none.
func CleanOfferCode(raw string) string { return cleanOfferCode(raw) }

// priceCheckView asks a buyer about a price that is not the one they saw.
type priceCheckView struct {
	Price, Period string // "$12", "a month"
	Offer         string // the offer that it comes from, or ""
	URL           string
}

func (h *Handlers) priceCheck(e *PriceChanged, provider, code string) *priceCheckView {
	v := &priceCheckView{Price: centsUSD(e.Cents), Period: "a month", Offer: e.Offer, URL: checkoutAt(Pro, provider, e.Yearly, e.Cents, code)}
	if e.Yearly {
		v.Period = "a year"
	}

	return v
}

// pays says what a subscription costs its team, "" when that is not known.
func (o *Offers) pays(ctx context.Context, sub store.Subscription) (string, error) {
	p, ok, err := o.repo.SoldPriceOf(ctx, sub.Provider, sub.ExternalID)
	if err != nil || !ok || p.USD == 0 {
		return "", err
	}

	period, n := "a month", 12*p.KeepYears
	if p.Yearly {
		period, n = "a year", p.KeepYears
	}

	out := dollars(p.USD) + " " + period + " before tax"

	switch {
	case p.OfferID != 0 && p.KeepYears == 0:
		out += ", for as long as you stay subscribed"
	case p.OfferID != 0 && n == 1:
		out += " for the first payment, then the full price, " + dollars(p.FullUSD) + " " + period
	case p.OfferID != 0:
		out += fmt.Sprintf(" for the first %d payments, then the full price, %s %s", n, dollars(p.FullUSD), period)
	}

	return out, nil
}
