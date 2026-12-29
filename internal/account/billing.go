package account

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Billing providers, as stored in subscriptions.provider.
const (
	Stripe   = "stripe"
	Razorpay = "razorpay"
)

// Providers is every payment provider a subscription or a webhook event can
// name. The provider columns of subscriptions and billing_events must take
// each of them: a migration test holds the two to the same list.
var Providers = []string{Stripe, Razorpay, Dodo}

// StripeTolerance is how old a Stripe webhook timestamp may be. It bounds
// how long a captured request can be replayed.
const StripeTolerance = 5 * time.Minute

// ErrBadSignature means a webhook did not come from the provider. The
// handler answers 400 and nothing is changed.
var ErrBadSignature = errors.New("webhook signature is not valid")

// ErrBillingOff is shown when checkout is asked for without keys.
var ErrBillingOff = httpx.BadRequest("Pro is not on sale yet. Join the waitlist and we email you when it is.")

// BillingConfig is read once from the environment.
type BillingConfig struct {
	StripeSecretKey     string
	StripeWebhookSecret string
	StripePricePro      string
	StripePriceTeam     string

	RazorpayKeyID         string
	RazorpayKeySecret     string
	RazorpayWebhookSecret string
	RazorpayPlanPro       string
	RazorpayPlanTeam      string

	DodoAPIKey            string
	DodoWebhookSecret     string
	DodoMode              string // test or live
	DodoProductProMonthly string
	DodoProductProYearly  string
	// DodoProductSponsor is a product paid once, whose price the checkout
	// names: the sponsor's sign. Without it the site sells none.
	DodoProductSponsor string
}

// BillingRepo is the storage billing needs. *store.Store implements it.
type BillingRepo interface {
	InsertBillingEvent(ctx context.Context, provider, eventID string, now time.Time) (bool, error)
	DeleteBillingEvent(ctx context.Context, provider, eventID string) error
	UpsertSubscription(ctx context.Context, sub store.Subscription) error
	UpdateSubscriptionIf(ctx context.Context, was store.Subscription, status string, cancelAtEnd bool, now time.Time) (bool, error)
	SubscriptionByTeam(ctx context.Context, teamID uint64) (store.Subscription, bool, error)
	SubscriptionByExternal(ctx context.Context, provider, externalID string) (store.Subscription, bool, error)
	SetTeamPlan(ctx context.Context, teamID uint64, plan string) error
	KeepFreePro(ctx context.Context, teamID uint64, now time.Time) (bool, error)
	TeamByID(ctx context.Context, teamID uint64) (store.Team, bool, error)
	KeepSoldPrice(ctx context.Context, p store.SoldPrice) error
	ForgetReadPrice(ctx context.Context, provider, externalID string, yearly bool) error
	Unpriced(ctx context.Context, provider string, paying []string, limit int) ([]string, error)
	KeepSoldPeriod(ctx context.Context, provider, externalID string, yearly bool, at time.Time) error
}

// Billing creates checkouts and applies the providers' webhooks.
type Billing struct {
	repo    BillingRepo
	cfg     BillingConfig
	baseURL string
	now     func() time.Time
	log     Logger
	http    *http.Client
	// audit is set by NewHandlers; nil records nothing.
	audit *Audit
	// operators emails the people on ADMIN_EMAILS; nil emails nobody. orphans
	// lets one such email a day go about one subscription or payment.
	operators func(ctx context.Context, subject, text string)
	orphans   *httpx.Limiter
	// asked limits how often Dodo is asked about one team's plan, and unread
	// holds the next question back after one that failed.
	asked, unread *httpx.Limiter
	// single looks first at an event about a payment or a refund that is no
	// subscription's. It is false when the event is none of its own.
	single func(ctx context.Context, payload []byte) (bool, error)

	// prices maps provider -> plan -> the provider's price or plan ID, and
	// plans is the reverse. They are lookups, not entitlement checks.
	prices map[string]map[Plan]string
	plans  map[string]map[string]Plan
	// yearly is the price paid a year at a time, where one is sold.
	yearly map[string]map[Plan]string

	// previewWait is how long one question about a price may take.
	previewWait time.Duration
	// read limits how often one subscription's price is read from Dodo.
	read *httpx.Limiter

	// API roots; tests replace them.
	stripeAPI   string
	razorpayAPI string
	dodoAPI     string
}

// NewBilling builds the billing service. With no keys it is inert:
// Providers is empty and every webhook is refused.
func NewBilling(repo BillingRepo, cfg BillingConfig, baseURL string, now func() time.Time, log Logger) *Billing {
	b := &Billing{
		repo: repo, cfg: cfg, baseURL: strings.TrimRight(baseURL, "/"), now: now, log: orNop(log),
		http:      &http.Client{Timeout: 15 * time.Second},
		stripeAPI: "https://api.stripe.com", razorpayAPI: "https://api.razorpay.com", dodoAPI: dodoAPIs[cfg.DodoMode],
		prices: map[string]map[Plan]string{
			Stripe:   {Pro: cfg.StripePricePro, Team: cfg.StripePriceTeam},
			Razorpay: {Pro: cfg.RazorpayPlanPro, Team: cfg.RazorpayPlanTeam},
			Dodo:     {Pro: cfg.DodoProductProMonthly},
		},
		yearly: map[string]map[Plan]string{Dodo: {Pro: cfg.DodoProductProYearly}},
		plans:  map[string]map[string]Plan{Stripe: {}, Razorpay: {}, Dodo: {}},

		previewWait: previewWait, read: httpx.NewLimiter(1, time.Hour),
		orphans: httpx.NewLimiter(1, mailWindow), asked: httpx.NewLimiter(1, time.Hour),
		unread: httpx.NewLimiter(1, unreadWait),
	}

	b.read.SetClock(now)
	b.orphans.SetClock(now)
	b.asked.SetClock(now)
	b.unread.SetClock(now)

	for _, prices := range []map[string]map[Plan]string{b.prices, b.yearly} {
		for provider, byPlan := range prices {
			for plan, id := range byPlan {
				if id == "" {
					delete(byPlan, plan)
					continue
				}

				b.plans[provider][id] = plan
			}
		}
	}

	if problem := dodoProblem(cfg); problem != "" {
		b.log.Errorf("billing: %s: Dodo Payments takes no payment", problem)
	}

	return b
}

func orNop(l Logger) Logger {
	if l == nil {
		return nopLogger{}
	}

	return l
}

// Providers lists the providers checkout can use, Stripe first.
func (b *Billing) Providers() []string {
	var out []string

	if b.cfg.StripeSecretKey != "" && len(b.prices[Stripe]) > 0 {
		out = append(out, Stripe)
	}

	if b.cfg.RazorpayKeyID != "" && b.cfg.RazorpayKeySecret != "" && len(b.prices[Razorpay]) > 0 {
		out = append(out, Razorpay)
	}

	// Test mode is for the operator alone; see DodoTesting.
	if b.dodoReady() && b.cfg.DodoMode == DodoLive {
		out = append(out, Dodo)
	}

	return out
}

// Configured reports whether any provider can take a payment.
func (b *Billing) Configured() bool { return len(b.Providers()) > 0 }

// Offers reports whether a provider has a price for a plan.
func (b *Billing) Offers(provider string, plan Plan) bool {
	for _, p := range b.Providers() {
		if p == provider {
			return b.prices[provider][plan] != ""
		}
	}

	return false
}

// OffersYearly reports whether a provider sells a plan a year at a time.
func (b *Billing) OffersYearly(provider string, plan Plan) bool {
	return b.Offers(provider, plan) && b.yearly[provider][plan] != ""
}

// SoldElsewhere reports whether a provider other than Dodo sells Pro here.
// Only Dodo can charge the lower price of an offer, so while one does there is
// no offer.
func (b *Billing) SoldElsewhere() bool { return b.Offers(Stripe, Pro) || b.Offers(Razorpay, Pro) }

// PricingProvider is who takes the payment of a link on the pricing page,
// which the link names: Dodo where it sells Pro so, else the first that does.
func (b *Billing) PricingProvider(yearly bool) string {
	sells := b.Offers
	if yearly {
		sells = b.OffersYearly
	}

	if sells(Dodo, Pro) {
		return Dodo
	}

	for _, p := range b.Providers() {
		if sells(p, Pro) {
			return p
		}
	}

	return ""
}

// Subscription returns the team's subscription, if it has one.
func (b *Billing) Subscription(ctx context.Context, teamID uint64) (store.Subscription, bool, error) {
	return b.repo.SubscriptionByTeam(ctx, teamID)
}

// Order is what a buyer asks checkout for.
type Order struct {
	Provider string // "" takes the first provider that sells the plan
	Plan     Plan
	Yearly   bool // pay a year at a time, where the provider sells that
	// Test opens Dodo's test-mode checkout. The caller allows it to
	// operators only.
	Test bool
	// Line is the price as this instance has it now, and Shown the one, in
	// cents, that the page with the button showed; 0 is an old link that did
	// not say. Checkout opens only at the price that was shown.
	Line  Line
	Shown int
}

// Checkout creates a hosted monthly checkout for a plan and returns its URL.
func (b *Billing) Checkout(ctx context.Context, s *Session, provider string, plan Plan) (string, error) {
	return b.Order(ctx, s, Order{Provider: provider, Plan: plan})
}

// Order creates a hosted checkout for an order and returns its URL.
func (b *Billing) Order(ctx context.Context, s *Session, o Order) (string, error) {
	provider, plan := o.Provider, o.Plan

	if o.Test {
		if !b.DodoTesting() || (provider != "" && provider != Dodo) {
			return "", httpx.BadRequest("Test checkout is not set up.")
		}

		return b.open(ctx, s, Dodo, plan, o)
	}

	if !b.Configured() {
		return "", ErrBillingOff
	}

	// The pricing page links to a plan and names no provider: the first one
	// that sells the plan takes the payment.
	if provider == "" {
		for _, p := range b.Providers() {
			if b.Offers(p, plan) {
				provider = p

				break
			}
		}
	}

	if !b.Offers(provider, plan) {
		return "", httpx.BadRequest("That plan cannot be bought here.")
	}

	return b.open(ctx, s, provider, plan, o)
}

// open checks who may buy and that the plan is sold as asked, then asks the
// provider for its checkout page.
func (b *Billing) open(ctx context.Context, s *Session, provider string, plan Plan, o Order) (string, error) {
	yearly := o.Yearly

	if !SelfServe(plan) || b.prices[provider][plan] == "" || (yearly && b.yearly[provider][plan] == "") {
		return "", httpx.BadRequest("That plan cannot be bought here.")
	}

	if !s.Owner() {
		return "", httpx.Forbidden("Only the team owner can change the plan.")
	}

	// A second checkout would start a second subscription and bill twice.
	if sub, ok, err := b.repo.SubscriptionByTeam(ctx, s.TeamID); err != nil {
		return "", err
	} else if ok && paying(sub.Status) {
		return "", httpx.BadRequest("This team already has an active subscription. Write to us to change it.")
	} else if ok && sub.Status == "paused" && b.OnHold(sub) {
		return "", httpx.BadRequest("This team's subscription is paused. Resume it under Manage subscription, so you don’t pay twice.")
	} else if ok && b.OnHold(sub) {
		return "", httpx.BadRequest("This team's subscription is on hold, because the last payment failed. Update your payment method under Manage subscription, so you don’t pay twice.")
	}

	// Only Dodo can be asked what it will charge, and only there is there a
	// lower price: elsewhere checkout opens for the full price alone.
	if full := 100 * FullQuote().Line(yearly).USD; provider != Dodo && plan == Pro && o.Shown != 0 && o.Shown != full {
		return "", &PriceChanged{Cents: full, Yearly: yearly}
	}

	switch provider {
	case Stripe:
		return b.stripeCheckout(ctx, s, plan)
	case Dodo:
		sale, err := b.settle(ctx, o)
		if err != nil {
			return "", err
		}

		return b.dodoCheckout(ctx, s, plan, yearly, sale)
	}

	return b.razorpayCheckout(ctx, s, plan)
}

func (b *Billing) stripeCheckout(ctx context.Context, s *Session, plan Plan) (string, error) {
	team := strconv.FormatUint(s.TeamID, 10)

	form := url.Values{
		"mode":                                 {"subscription"},
		"success_url":                          {b.baseURL + "/app/billing?msg=billing_ok"},
		"cancel_url":                           {b.baseURL + "/app/billing?msg=billing_cancel"},
		"client_reference_id":                  {team},
		"customer_email":                       {s.Email},
		"line_items[0][price]":                 {b.prices[Stripe][plan]},
		"line_items[0][quantity]":              {"1"},
		"metadata[team_id]":                    {team},
		"metadata[plan]":                       {string(plan)},
		"subscription_data[metadata][team_id]": {team},
		"subscription_data[metadata][plan]":    {string(plan)},
		"subscription_data[trial_period_days]": {strconv.Itoa(TrialDays)},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.stripeAPI+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}

	req.SetBasicAuth(b.cfg.StripeSecretKey, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	var out struct {
		URL string `json:"url"`
	}

	if err := b.call(req, &out); err != nil {
		return "", err
	}

	return checkoutURL(out.URL)
}

// razorpayCycles is how many monthly charges a Razorpay subscription is
// created for; Razorpay requires a finite count.
const razorpayCycles = 60

func (b *Billing) razorpayCheckout(ctx context.Context, s *Session, plan Plan) (string, error) {
	body, err := json.Marshal(map[string]any{
		"plan_id":         b.prices[Razorpay][plan],
		"total_count":     razorpayCycles,
		"quantity":        1,
		"customer_notify": 1,
		// The first charge waits for the free trial to end.
		"start_at": b.now().Add(TrialDays * 24 * time.Hour).Unix(),
		"notes":    map[string]string{"team_id": strconv.FormatUint(s.TeamID, 10), "plan": string(plan)},
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.razorpayAPI+"/v1/subscriptions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}

	req.SetBasicAuth(b.cfg.RazorpayKeyID, b.cfg.RazorpayKeySecret)
	req.Header.Set("Content-Type", "application/json")

	var out struct {
		ShortURL string `json:"short_url"`
	}

	if err := b.call(req, &out); err != nil {
		return "", err
	}

	return checkoutURL(out.ShortURL)
}

func (b *Billing) call(req *http.Request, out any) error {
	resp, err := b.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}

	if resp.StatusCode >= 300 {
		// The body can name the customer; the status is enough for the log.
		return providerStatus{req.URL.Host, resp.StatusCode}
	}

	if out == nil {
		return nil
	}

	return json.Unmarshal(body, out)
}

// providerStatus is a provider's answer that is no success.
type providerStatus struct {
	host string
	code int
}

func (e providerStatus) Error() string { return fmt.Sprintf("%s answered %d", e.host, e.code) }

// checkoutURL refuses to redirect a visitor anywhere but an https page.
func checkoutURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("provider returned no checkout URL")
	}

	return raw, nil
}

// ---- signatures ----

func sign(secret string, parts ...[]byte) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	for _, p := range parts {
		_, _ = m.Write(p)
	}

	return m.Sum(nil)
}

// VerifyStripe checks a Stripe-Signature header ("t=<unix>,v1=<hex>[,v1=…]")
// against the raw payload: HMAC-SHA256 over "<t>.<payload>", and a timestamp
// no further than StripeTolerance from now.
func VerifyStripe(payload []byte, header, secret string, now time.Time) error {
	if secret == "" {
		return ErrBadSignature
	}

	var (
		ts   string
		sigs [][]byte
	)

	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")

		switch k {
		case "t":
			ts = v
		case "v1":
			if raw, err := hex.DecodeString(v); err == nil {
				sigs = append(sigs, raw)
			}
		}
	}

	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return ErrBadSignature
	}

	want := sign(secret, []byte(ts), []byte("."), payload)
	match := false

	for _, s := range sigs {
		if hmac.Equal(s, want) {
			match = true
		}
	}

	if !match {
		return ErrBadSignature
	}

	if age := now.Sub(time.Unix(sec, 0)); age > StripeTolerance || age < -StripeTolerance {
		return ErrBadSignature
	}

	return nil
}

// VerifyRazorpay checks X-Razorpay-Signature: hex HMAC-SHA256 of the raw
// body under the webhook secret.
func VerifyRazorpay(payload []byte, signature, secret string) error {
	got, err := hex.DecodeString(strings.TrimSpace(signature))
	if secret == "" || err != nil || !hmac.Equal(got, sign(secret, payload)) {
		return ErrBadSignature
	}

	return nil
}

// ---- webhooks ----

// change is what one webhook event means for a team.
type change struct {
	teamID     uint64
	provider   string
	externalID string
	customerID string
	plan       Plan // the plan that was bought
	status     string
	periodEnd  time.Time
	// cancelAtEnd: the buyer cancelled and the period runs out.
	cancelAtEnd bool
	// sold is what the subscription was sold for; nil when it does not say.
	sold *store.SoldPrice
	// yearly is the period of the product that is paid now, when periodKnown.
	yearly, periodKnown bool
}

// paying reports whether a subscription status keeps the paid plan. A late
// payment keeps it: the provider retries, and tells us if it gives up.
func paying(status string) bool { return slices.Contains(payingStatuses, status) }

// PayingStatuses are the subscription statuses that keep a paid plan.
func PayingStatuses() []string { return slices.Clone(payingStatuses) }

// payingStatuses are the subscription statuses that keep a paid plan.
var payingStatuses = []string{"active", "trialing", "past_due", "pending"}

// OnHold reports whether a subscription waits for its owner, who can pay or
// resume it under Manage subscription: Dodo goes on trying to charge one on
// hold, and a paused one is taken up again there. A second one beside it could
// bill twice.
func (b *Billing) OnHold(sub store.Subscription) bool {
	return b.ManagesSubscription(sub) && (sub.Status == "halted" || sub.Status == "paused")
}

// ended reports whether a status means the subscription is over.
func ended(status string) bool {
	switch status {
	case "canceled", "cancelled", "unpaid", "incomplete_expired", "completed", "expired", "halted", "paused":
		return true
	}

	return false
}

// subscriptionView is a team's subscription as the pages show it.
type subscriptionView struct {
	Ending   bool   // cancelled, and still running to the end of what was paid
	Status   string // in words
	Pill     string // pill-* class
	Provider string
	// Renews is the day it is paid through, or "never" when that is not what
	// there is to say; Note says what is, where there is more.
	Renews string
	Note   string
	// Owes: the last payment failed, so what helps is another way to pay.
	Owes bool
	// Runs: it goes on until somebody cancels it.
	Runs bool
}

// viewSubscription words a subscription. A status is shown in our words,
// whoever sent it, and a day is called paid for only while it is.
func viewSubscription(s *Session, sub store.Subscription) subscriptionView {
	v := subscriptionView{Provider: providerName(sub.Provider), Renews: "never", Status: "Not paid yet", Pill: "pill-nodata"}
	plan := Name(ParsePlan(sub.Plan))
	pay := providerName(Dodo)

	if sub.Provider != Dodo {
		pay = "the payment provider"
	}

	switch {
	// First: a payment that is owed is still tried after a cancellation.
	case sub.Status == "past_due" || sub.Status == "pending":
		v.Status, v.Pill = "Payment failed", "pill-degraded"
		v.Owes, v.Runs = true, !sub.CancelAtPeriodEnd
		v.Note = plan + " stays on for now, and " + pay + " tries again."
	case paying(sub.Status) && sub.CancelAtPeriodEnd:
		v.Status, v.Ending = "Cancelled", true
		until := "the end of the time you paid for"

		if !sub.CurrentPeriodEnd.IsZero() {
			until = s.Day(sub.CurrentPeriodEnd)
		}

		v.Note = plan + " stays until " + until + ", and you are not charged again."
	case paying(sub.Status):
		v.Status, v.Pill, v.Renews = "Active", "pill-ok", s.Day(sub.CurrentPeriodEnd)
		v.Runs = true
	case sub.Status == "halted" || sub.Status == "unpaid":
		v.Status, v.Pill = "On hold", "pill-major"
		v.Owes = true
		v.Note = "The last payment failed, so the paid plan has stopped."

		if sub.Provider == Dodo {
			v.Note += " Pay with a working payment method under Manage subscription to get " + plan + " back."
		}
	case sub.Status == "paused":
		v.Status = "Paused"
		v.Note = "The subscription is paused."

		if sub.Provider == Dodo {
			v.Note += " Resume it under Manage subscription to get " + plan + " back."
		}
	case ended(sub.Status):
		v.Status = "Ended"
	}

	return v
}

// HandleStripe verifies and applies one Stripe webhook.
func (b *Billing) HandleStripe(ctx context.Context, payload []byte, signature string) error {
	if err := VerifyStripe(payload, signature, b.cfg.StripeWebhookSecret, b.now()); err != nil {
		return err
	}

	var ev struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Object json.RawMessage `json:"object"`
		} `json:"data"`
	}

	if err := json.Unmarshal(payload, &ev); err != nil || ev.ID == "" {
		return httpx.BadRequest("malformed event")
	}

	return b.once(ctx, Stripe, ev.ID, func() error {
		c, ok, err := b.stripeChange(ctx, ev.Type, ev.Data.Object)
		if err != nil || !ok {
			return err
		}

		return b.apply(ctx, c)
	})
}

// HandleRazorpay verifies and applies one Razorpay webhook. The
// X-Razorpay-Event-Id header is not part of what Razorpay signs, so it cannot
// identify the event: a captured body sent again under a new ID would be
// applied a second time. The signed body is its own identity instead; a
// redelivery is byte-identical.
func (b *Billing) HandleRazorpay(ctx context.Context, payload []byte, signature, _ string) error {
	if err := VerifyRazorpay(payload, signature, b.cfg.RazorpayWebhookSecret); err != nil {
		return err
	}

	eventID := "body-" + HashToken(string(payload))

	return b.once(ctx, Razorpay, eventID, func() error {
		c, ok, err := b.razorpayChange(ctx, payload)
		if err != nil || !ok {
			return err
		}

		return b.apply(ctx, c)
	})
}

// once runs fn for an event that has not been seen. The insert comes first,
// so of two deliveries of one event only one runs fn. If fn fails the row is
// removed again, so the provider's retry is processed.
func (b *Billing) once(ctx context.Context, provider, eventID string, fn func() error) error {
	fresh, err := b.repo.InsertBillingEvent(ctx, provider, eventID, b.now())
	if err != nil || !fresh {
		return err
	}

	if err := fn(); err != nil {
		if delErr := b.repo.DeleteBillingEvent(ctx, provider, eventID); delErr != nil {
			b.log.Errorf("billing: event %s/%s failed and could not be released: %v", provider, eventID, delErr)
		}

		return err
	}

	return nil
}

// apply writes the subscription and the plan it entitles the team to.
func (b *Billing) apply(ctx context.Context, c change) error {
	// A team has one subscription row. An event that pays for nothing and is
	// about another subscription (a first checkout whose payment failed and
	// that the provider expires a day later) must neither replace the row of
	// the subscription the team pays for nor end its plan. A past_due one is
	// not paid either, and arriving late it must not bring back the plan of a
	// subscription that is over.
	if !paying(c.status) || c.status == "past_due" {
		cur, ok, err := b.repo.SubscriptionByTeam(ctx, c.teamID)
		if err != nil {
			return err
		}

		same := cur.Provider == c.provider && cur.ExternalID == c.externalID

		if ok && !same && (paying(cur.Status) || billed(cur.Status)) {
			b.log.Infof("billing: %s subscription %s is %s; team %d has %s, left as it is",
				c.provider, c.externalID, c.status, c.teamID, cur.ExternalID)

			return nil
		}

		if ok && same && c.status == "past_due" && ended(cur.Status) {
			b.log.Infof("billing: %s subscription %s is %s; team %d's is %s, left as it is",
				c.provider, c.externalID, c.status, c.teamID, cur.Status)

			return nil
		}

		// Nor does an event of a checkout that is still unconfirmed, arriving
		// after the subscription it began has been billed.
		if ok && same && c.status == "incomplete" && billed(cur.Status) {
			b.log.Infof("billing: %s subscription %s is %s; team %d's is %s, left as it is",
				c.provider, c.externalID, c.status, c.teamID, cur.Status)

			return nil
		}
	}

	// Read before the row is written: an event that pays can take it from
	// another subscription that is paid too.
	var other store.Subscription

	if paying(c.status) && c.status != "past_due" {
		cur, ok, err := b.repo.SubscriptionByTeam(ctx, c.teamID)
		if err != nil {
			return err
		}

		if ok && (cur.Provider != c.provider || cur.ExternalID != c.externalID) && paying(cur.Status) {
			other = cur
		}
	}

	if err := b.repo.UpsertSubscription(ctx, store.Subscription{
		TeamID: c.teamID, Provider: c.provider, ExternalID: c.externalID, CustomerID: c.customerID,
		Plan: string(c.plan), Status: c.status, CurrentPeriodEnd: c.periodEnd,
		CancelAtPeriodEnd: c.cancelAtEnd, UpdatedAt: b.now(),
	}); err != nil {
		return err
	}

	if other.ExternalID != "" {
		b.twice(ctx, c, other)
	}

	// The price is a line on the Billing page. The plan does not wait for it.
	if c.sold == nil && c.periodKnown && paying(c.status) {
		if err := b.repo.ForgetReadPrice(ctx, c.provider, c.externalID, c.yearly); err != nil {
			b.log.Errorf("billing: the old price of %s subscription %s was not dropped: %v", c.provider, c.externalID, err)
		}
	}

	// Without a price, the period still says how a yearly one is counted.
	if c.sold == nil && c.periodKnown && c.yearly && paying(c.status) {
		if err := b.repo.KeepSoldPeriod(ctx, c.provider, c.externalID, true, b.now()); err != nil {
			b.log.Errorf("billing: the period of %s subscription %s was not stored: %v", c.provider, c.externalID, err)
		}
	}

	if c.sold != nil && paying(c.status) {
		p := *c.sold
		p.Provider, p.ExternalID, p.SoldAt = c.provider, c.externalID, b.now()

		if err := b.repo.KeepSoldPrice(ctx, p); err != nil {
			b.log.Errorf("billing: the price of %s subscription %s was not stored: %v", c.provider, c.externalID, err)
		}
	}

	switch {
	case paying(c.status):
		return b.setPlan(ctx, c, c.plan)
	case ended(c.status):
		return b.setPlan(ctx, c, Free)
	}

	// In between (created, incomplete, authenticated): nothing is paid yet
	// and nothing has ended, so the team's plan stays as it is.
	return nil
}

// billed reports whether a stored subscription has been billed and has not
// ended: active, on hold, paused or with a payment owed.
func billed(status string) bool {
	return status == "active" || status == "halted" || status == "paused" || status == "past_due"
}

// setPlan stores the plan a subscription entitles the team to. The audit log
// gets a row when the plan really changed (a renewal changes nothing) and
// when the change could not be stored. The provider did this, not a member,
// so the system is the actor.
func (b *Billing) setPlan(ctx context.Context, c change, to Plan) error {
	from, known := "", false

	if b.audit.Enabled() {
		if t, ok, err := b.repo.TeamByID(ctx, c.teamID); err == nil && ok {
			from, known = string(ParsePlan(t.Plan)), true
		}
	}

	// A payment that is over does not end a Pro that was given for free.
	kept, err := false, error(nil)
	if to == Free {
		kept, err = b.repo.KeepFreePro(ctx, c.teamID, b.now())
	}

	switch {
	case kept:
		to = Pro
	case err == nil:
		err = b.repo.SetTeamPlan(ctx, c.teamID, string(to))
	}

	e := Entry{
		TeamID: c.teamID, Action: ActPlanChanged, TargetType: targetTeam, TargetID: idText(c.teamID),
		Detail: Detail{Provider: c.provider},
	}

	switch {
	case err != nil:
		e.Outcome = OutcomeError
		b.audit.Record(ctx, e)
	case !known || from != string(to):
		e.Detail.From, e.Detail.To = from, string(to)
		b.audit.Record(ctx, e)
	}

	return err
}

// jsonID reads a field that Stripe sends as an ID string, or as the whole
// object when it was expanded.
func jsonID(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}

	var o struct {
		ID string `json:"id"`
	}

	_ = json.Unmarshal(raw, &o)

	return o.ID
}

// team resolves the team an event is about: the ID we put in the metadata
// at checkout, or else the subscription we already know. A team that does
// not exist yields ok=false and the event is acknowledged without effect.
func (b *Billing) team(ctx context.Context, provider, hint, externalID string) (teamID uint64, known store.Subscription, ok bool, err error) {
	if externalID != "" {
		var found bool

		known, found, err = b.repo.SubscriptionByExternal(ctx, provider, externalID)
		if err != nil {
			return 0, known, false, err
		}

		if found {
			return known.TeamID, known, true, nil
		}
	}

	teamID, perr := strconv.ParseUint(hint, 10, 64)
	if perr != nil || teamID == 0 {
		return 0, known, false, nil
	}

	_, ok, err = b.repo.TeamByID(ctx, teamID)

	return teamID, known, ok, err
}

// twice tells the operators that a team pays through two subscriptions: c,
// which the team's row now holds, and other, which it held before. Once a
// day for the same two, whichever of them the row holds.
func (b *Billing) twice(ctx context.Context, c change, other store.Subscription) {
	b.log.Errorf("billing: team %d has two paid subscriptions, %s %s and %s %s", c.teamID, c.provider, c.externalID, other.Provider, other.ExternalID)

	pair := []string{c.provider + " " + c.externalID, other.Provider + " " + other.ExternalID}
	sort.Strings(pair)

	if b.operators == nil || !b.orphans.Allow("twice "+pair[0]+" "+pair[1]) {
		return
	}

	b.operators(ctx, "A team that pays twice", "Team "+strconv.FormatUint(c.teamID, 10)+" has two subscriptions that are paid: "+
		providerName(other.Provider)+" "+other.ExternalID+" and "+providerName(c.provider)+" "+c.externalID+
		". The team's plan now follows "+c.externalID+".\n\n"+
		"Refund or cancel one of them in the payment provider's dashboard. If "+c.externalID+
		" is the one that ends, the team goes to Free until "+other.ExternalID+" is billed again.\n")
}

// orphan records a payment for a team that is not there, which someone has to
// look at: the account may have been deleted while the payment was on its
// way. ref is the provider's ID of the subscription or the payment.
func (b *Billing) orphan(ctx context.Context, provider, ref string) {
	b.log.Errorf("billing: %s %s names no known team; nothing changed", provider, ref)

	if b.operators == nil || !b.orphans.Allow(provider+" "+ref) {
		return
	}

	b.operators(ctx, "A payment for a team that does not exist", "A "+providerName(provider)+" event about "+ref+
		" names a team that does not exist, so nothing changed here.\n\nCheck it in the payment provider's dashboard: "+
		"someone may be paying for a plan that no team has. Cancel or refund it there if so.\n")
}

// unmatched records a subscription that names a team which pays through
// another one, without the mark of a checkout the site opened for that team.
// Someone has to look at it.
func (b *Billing) unmatched(ctx context.Context, provider, ref string, teamID uint64) {
	b.log.Errorf("billing: %s subscription %s could not be matched to team %d, which has another subscription; nothing changed", provider, ref, teamID)

	if b.operators == nil || !b.orphans.Allow(provider+" "+ref) {
		return
	}

	b.operators(ctx, "A payment that could not be matched to a team", "A "+providerName(provider)+" event about "+ref+
		" names team "+strconv.FormatUint(teamID, 10)+", which has another subscription that has not ended, and it does not carry the mark of our checkout, so nothing changed here.\n\n"+
		"Check it in the payment provider's dashboard: someone may be paying for a plan that no team got. Cancel or refund it there if so.\n")
}

type stripeSubscription struct {
	ID               string            `json:"id"`
	Customer         json.RawMessage   `json:"customer"`
	Status           string            `json:"status"`
	CurrentPeriodEnd int64             `json:"current_period_end"`
	Metadata         map[string]string `json:"metadata"`
	Items            struct {
		Data []struct {
			CurrentPeriodEnd int64 `json:"current_period_end"`
			Price            struct {
				ID string `json:"id"`
			} `json:"price"`
		} `json:"data"`
	} `json:"items"`
}

func (b *Billing) stripeChange(ctx context.Context, kind string, object json.RawMessage) (change, bool, error) {
	c := change{provider: Stripe}

	switch kind {
	case "checkout.session.completed":
		var s struct {
			ClientReferenceID string            `json:"client_reference_id"`
			Subscription      json.RawMessage   `json:"subscription"`
			Customer          json.RawMessage   `json:"customer"`
			PaymentStatus     string            `json:"payment_status"`
			Metadata          map[string]string `json:"metadata"`
		}

		if err := json.Unmarshal(object, &s); err != nil {
			return c, false, httpx.BadRequest("malformed event")
		}

		c.externalID, c.customerID = jsonID(s.Subscription), jsonID(s.Customer)
		if c.externalID == "" {
			return c, false, nil // a one-off payment; not ours
		}

		hint := s.Metadata["team_id"]
		if hint == "" {
			hint = s.ClientReferenceID
		}

		teamID, known, ok, err := b.team(ctx, Stripe, hint, c.externalID)
		if err != nil || !ok {
			if err == nil && s.PaymentStatus == "paid" {
				b.orphan(ctx, Stripe, c.externalID)
			}

			return c, false, err
		}

		c.teamID, c.plan, c.periodEnd = teamID, ParsePlan(s.Metadata["plan"]), known.CurrentPeriodEnd
		c.status = "incomplete"

		if s.PaymentStatus == "paid" || s.PaymentStatus == "no_payment_required" {
			c.status = "active"
		}

	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		var s stripeSubscription
		if err := json.Unmarshal(object, &s); err != nil || s.ID == "" {
			return c, false, httpx.BadRequest("malformed event")
		}

		teamID, known, ok, err := b.team(ctx, Stripe, s.Metadata["team_id"], s.ID)
		if err != nil || !ok {
			if err == nil && kind != "customer.subscription.deleted" && paying(s.Status) {
				b.orphan(ctx, Stripe, s.ID)
			}

			return c, false, err
		}

		c.teamID, c.externalID, c.customerID, c.status = teamID, s.ID, jsonID(s.Customer), s.Status
		if kind == "customer.subscription.deleted" {
			c.status = "canceled"
		}

		// The price on the subscription is the truth about what was bought;
		// the metadata and the stored row are fallbacks for an unknown price.
		c.plan = ParsePlan(known.Plan)
		if p := ParsePlan(s.Metadata["plan"]); SelfServe(p) {
			c.plan = p
		}

		end := s.CurrentPeriodEnd

		for _, it := range s.Items.Data {
			if p, ok := b.plans[Stripe][it.Price.ID]; ok {
				c.plan = p
			}

			if it.CurrentPeriodEnd > end {
				end = it.CurrentPeriodEnd
			}
		}

		if end > 0 {
			c.periodEnd = time.Unix(end, 0).UTC()
		}

	default:
		return c, false, nil
	}

	// An event that names no plan we sell must not hand out a paid plan.
	if !SelfServe(c.plan) && paying(c.status) {
		b.log.Errorf("billing: stripe subscription %s has no known plan; ignored", c.externalID)

		return c, false, nil
	}

	return c, true, nil
}

func (b *Billing) razorpayChange(ctx context.Context, payload []byte) (change, bool, error) {
	c := change{provider: Razorpay}

	var ev struct {
		Event   string `json:"event"`
		Payload struct {
			Subscription struct {
				Entity struct {
					ID         string          `json:"id"`
					PlanID     string          `json:"plan_id"`
					CustomerID string          `json:"customer_id"`
					Status     string          `json:"status"`
					CurrentEnd int64           `json:"current_end"`
					Notes      json.RawMessage `json:"notes"`
				} `json:"entity"`
			} `json:"subscription"`
		} `json:"payload"`
	}

	if err := json.Unmarshal(payload, &ev); err != nil {
		return c, false, httpx.BadRequest("malformed event")
	}

	e := ev.Payload.Subscription.Entity
	if !strings.HasPrefix(ev.Event, "subscription.") || e.ID == "" {
		return c, false, nil
	}

	// Razorpay sends notes as an object, or as an empty array when unset.
	notes := map[string]any{}
	_ = json.Unmarshal(e.Notes, &notes)

	hint, _ := notes["team_id"].(string)

	teamID, known, ok, err := b.team(ctx, Razorpay, hint, e.ID)
	if err != nil || !ok {
		if err == nil && paying(e.Status) {
			b.orphan(ctx, Razorpay, e.ID)
		}

		return c, false, err
	}

	c.teamID, c.externalID, c.customerID, c.status = teamID, e.ID, e.CustomerID, e.Status
	c.plan = ParsePlan(known.Plan)

	if p, ok := b.plans[Razorpay][e.PlanID]; ok {
		c.plan = p
	}

	if e.CurrentEnd > 0 {
		c.periodEnd = time.Unix(e.CurrentEnd, 0).UTC()
	}

	if !SelfServe(c.plan) && paying(c.status) {
		b.log.Errorf("billing: razorpay subscription %s has no known plan; ignored", c.externalID)

		return c, false, nil
	}

	return c, true, nil
}

// providerName is the name of a payment provider as a customer knows it.
func providerName(p string) string {
	switch p {
	case Dodo:
		return "Dodo Payments"
	case Stripe:
		return "Stripe"
	case Razorpay:
		return "Razorpay"
	}

	return p
}
