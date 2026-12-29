package account

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Dodo is Dodo Payments, the merchant of record: it sells the plan to the
// buyer and charges the tax.
const Dodo = "dodo"

// Dodo's two modes. Test mode takes test cards only and is never offered to
// visitors: an operator on ADMIN_EMAILS can open its checkout to try the
// whole path on the real site before the live keys go in.
const (
	DodoTest = "test"
	DodoLive = "live"
)

// DodoTolerance is how old a Dodo webhook timestamp may be.
const DodoTolerance = 5 * time.Minute

// dodoAPIs is the API root of each mode.
var dodoAPIs = map[string]string{
	DodoTest: "https://test.dodopayments.com",
	DodoLive: "https://live.dodopayments.com",
}

// dodoPortals is where the customer portal of each mode is
// (docs.dodopayments.com/features/customer-portal, read 29 December 2026).
var dodoPortals = map[string]string{
	DodoTest: "https://test.customer.dodopayments.com",
	DodoLive: "https://customer.dodopayments.com",
}

// BillingPath is the page with "Manage subscription", the one form of ours that
// leads to Dodo. What leads to a checkout is a link, and no policy holds a link.
const BillingPath = "/app/billing"

// PortalHosts are the sites that form may lead to: none where Dodo is not set up.
func PortalHosts(cfg Getter) []string {
	if at := dodoPortals[strings.TrimSpace(cfg.Get("DODO_MODE"))]; at != "" && cfg.Get("DODO_API_KEY") != "" {
		return []string{at}
	}

	return nil
}

// dodoProblem says why the Dodo settings cannot be used, or "" when they
// can, or when none is set. A half-set configuration takes no payment: it is
// refused and logged, never guessed at.
func dodoProblem(c BillingConfig) string {
	set := c.DodoAPIKey != "" || c.DodoWebhookSecret != "" || c.DodoMode != "" ||
		c.DodoProductProMonthly != "" || c.DodoProductProYearly != "" || c.DodoProductSponsor != ""

	switch {
	case !set:
		return ""
	case dodoAPIs[c.DodoMode] == "":
		return "DODO_MODE must be test or live"
	case c.DodoAPIKey == "" || c.DodoWebhookSecret == "":
		return "DODO_API_KEY and DODO_WEBHOOK_SECRET must both be set"
	case c.DodoProductProMonthly == "":
		return "DODO_PRODUCT_PRO_MONTHLY must be set"
	}

	return ""
}

// dodoReady reports whether Dodo can take a payment in its mode.
func (b *Billing) dodoReady() bool {
	return b.cfg.DodoAPIKey != "" && dodoProblem(b.cfg) == ""
}

// DodoTesting reports whether Dodo is set up in test mode: checkout is open
// to operators only, and the site still says checkout is not open.
func (b *Billing) DodoTesting() bool { return b.dodoReady() && b.cfg.DodoMode == DodoTest }

// TestOffers reports, for an operator's test checkout, whether Dodo's test
// mode sells a plan by the month and by the year.
func (b *Billing) TestOffers(plan Plan) (monthly, yearly bool) {
	if !b.DodoTesting() || !SelfServe(plan) {
		return false, false
	}

	return b.prices[Dodo][plan] != "", b.prices[Dodo][plan] != "" && b.yearly[Dodo][plan] != ""
}

func (b *Billing) dodoCheckout(ctx context.Context, s *Session, plan Plan, yearly bool, sale sale) (string, error) {
	product := b.prices[Dodo][plan]
	if yearly {
		product = b.yearly[Dodo][plan]
	}

	team := strconv.FormatUint(s.TeamID, 10)

	// The price goes along and comes back with every event of the
	// subscription, so that Billing can say what this team pays.
	meta := map[string]string{"team_id": team, "plan": string(plan)}
	sale.note(meta, yearly, b.cfg.DodoWebhookSecret)

	// Cancelled, it comes back on the period it was for.
	back := b.baseURL + "/app/billing?msg=billing_cancel"
	if yearly {
		back += "&period=year"
	}

	order := map[string]any{
		"product_cart": []map[string]any{{"product_id": product, "quantity": 1}},
		"customer":     map[string]string{"email": s.Email},
		"metadata":     meta,
		// No box for a code: what the page said is what is asked, and nothing
		// can be added to an offer.
		"feature_flags": map[string]bool{"allow_discount_code": false},
		// The free trial the card states is set on the Dodo product itself,
		// so the checkout does not add one: two would add up.
		"return_url": b.baseURL + "/app/billing?msg=billing_ok",
		"cancel_url": back,
	}

	if sale.code != "" {
		order["discount_codes"] = []string{sale.code}
		// An offer ends: its checkout is not kept open for a day.
		order["session_expires_in_minutes"] = 60
	}

	var out struct {
		CheckoutURL string `json:"checkout_url"`
	}

	if err := b.dodo(ctx, http.MethodPost, "/checkouts", order, &out); err != nil {
		return "", err
	}

	return checkoutURL(out.CheckoutURL)
}

// ManagesSubscription reports whether the owner can change or cancel the
// team's plan on Dodo's own pages: the team pays through Dodo and Dodo is
// set up on this instance.
func (b *Billing) ManagesSubscription(sub store.Subscription) bool {
	return b.dodoReady() && sub.Provider == Dodo && sub.CustomerID != ""
}

// Portal opens a session on Dodo's customer portal for the team's payer,
// where the card can be changed and the plan cancelled, and returns its URL.
func (b *Billing) Portal(ctx context.Context, s *Session) (string, error) {
	if !s.Owner() {
		return "", httpx.Forbidden("Only the team owner can manage the subscription.")
	}

	sub, ok, err := b.repo.SubscriptionByTeam(ctx, s.TeamID)
	if err != nil {
		return "", err
	}

	if !ok || !b.ManagesSubscription(sub) {
		return "", httpx.BadRequest("This team has no subscription to manage here. Write to us and we will help.")
	}

	q := url.Values{"return_url": {b.baseURL + "/app/billing"}}
	u := b.dodoAPI + "/customers/" + url.PathEscape(sub.CustomerID) + "/customer-portal/session?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, http.NoBody)
	if err != nil {
		return "", err
	}

	req.Header.Set("Authorization", "Bearer "+b.cfg.DodoAPIKey)

	var out struct {
		Link string `json:"link"`
	}

	if err := b.call(req, &out); err != nil {
		return "", err
	}

	return checkoutURL(out.Link)
}

// confirmCancel asks Dodo whether a plan stored as renewing was cancelled for
// the end of its period, and stores it when it was. The stored value starts at
// "no" for plans that were cancelled before we kept it, and no event need
// follow until the period ends. A plan is asked about once an hour at most. A
// read that fails leaves the row as it is and is tried the next time.
func (b *Billing) confirmCancel(ctx context.Context, sub store.Subscription) store.Subscription {
	if !b.dodoReady() || sub.Provider != Dodo || sub.Status != "active" || sub.CancelAtPeriodEnd || sub.ExternalID == "" {
		return sub
	}

	key := idText(sub.TeamID)
	if b.unread.Full(key) || !b.asked.Allow(key) {
		return sub
	}

	status, cancelAtNext, err := b.readDodo(ctx, sub.ExternalID)
	if err == nil && status == "active" && cancelAtNext {
		sub, err = b.confirmed(ctx, sub, status, true)
	}

	if err != nil {
		b.asked.Refund(key)
		b.notRead(sub, err)
	}

	return sub
}

// confirmDeletion brings a team's subscription up to date before its owner's
// account is deleted. A checkout stored as unconfirmed is asked about each
// time: when Dodo says it is billed, the plan is stored as such, and that
// holds the deletion.
func (b *Billing) confirmDeletion(ctx context.Context, sub store.Subscription) store.Subscription {
	if sub.Status != "incomplete" {
		return b.confirmCancel(ctx, sub)
	}

	if !b.dodoReady() || sub.Provider != Dodo || sub.ExternalID == "" || b.unread.Full(idText(sub.TeamID)) {
		return sub
	}

	theirs, cancelAtNext, err := b.readDodo(ctx, sub.ExternalID)
	if status := dodoStatus[theirs]; err == nil && billed(status) {
		sub, err = b.confirmed(ctx, sub, status, cancelAtNext)
	}

	if err != nil {
		b.notRead(sub, err)
	}

	return sub
}

// confirmed stores what Dodo said of a subscription, unless the row changed
// while it was asked, and returns the row as it is now.
func (b *Billing) confirmed(ctx context.Context, was store.Subscription, status string, cancelAtEnd bool) (store.Subscription, error) {
	now := b.now()

	ok, err := b.repo.UpdateSubscriptionIf(ctx, was, status, cancelAtEnd, now)
	if err != nil {
		return was, err
	}

	if !ok {
		cur, found, err := b.repo.SubscriptionByTeam(ctx, was.TeamID)
		if err != nil || !found {
			return was, err
		}

		return cur, nil
	}

	cur := was
	cur.Status, cur.CancelAtPeriodEnd, cur.UpdatedAt = status, cancelAtEnd, now

	if was.Status == status {
		return cur, nil
	}

	c := change{teamID: was.TeamID, provider: was.Provider}
	if paying(status) {
		return cur, b.setPlan(ctx, c, ParsePlan(was.Plan))
	}

	return cur, b.setPlan(ctx, c, Free)
}

// notRead logs a question Dodo did not answer and holds the next one back.
func (b *Billing) notRead(sub store.Subscription, err error) {
	b.unread.Allow(idText(sub.TeamID))
	b.log.Errorf("billing: reading dodo subscription %s: %v", sub.ExternalID, err)
}

// unreadWait is how long after a failed read Dodo is left alone.
const unreadWait = 5 * time.Minute

// readDodo reads the status of one subscription from Dodo.
func (b *Billing) readDodo(ctx context.Context, id string) (status string, cancelAtNext bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.dodoAPI+"/subscriptions/"+url.PathEscape(id), http.NoBody)
	if err != nil {
		return "", false, err
	}

	req.Header.Set("Authorization", "Bearer "+b.cfg.DodoAPIKey)

	var out struct {
		Status       string `json:"status"`
		CancelAtNext bool   `json:"cancel_at_next_billing_date"`
	}

	if err := b.call(req, &out); err != nil {
		return "", false, err
	}

	return out.Status, out.CancelAtNext, nil
}

// dodoKey is the HMAC key of a Dodo webhook secret: Standard Webhooks
// secrets are "whsec_" and base64. A secret that is not base64 is used as
// it is.
func dodoKey(secret string) []byte {
	raw := strings.TrimPrefix(secret, "whsec_")
	if key, err := base64.StdEncoding.DecodeString(raw); err == nil && len(key) > 0 {
		return key
	}

	return []byte(raw)
}

// VerifyDodo checks a Dodo webhook (Standard Webhooks): webhook-signature
// holds space-separated "v1,<base64>" signatures, each an HMAC-SHA256 over
// "<webhook-id>.<webhook-timestamp>.<raw body>", and the timestamp must be
// within DodoTolerance of now.
func VerifyDodo(payload []byte, id, timestamp, signature, secret string, now time.Time) error {
	if secret == "" || id == "" {
		return ErrBadSignature
	}

	sec, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return ErrBadSignature
	}

	m := hmac.New(sha256.New, dodoKey(secret))
	_, _ = m.Write([]byte(id + "." + timestamp + "."))
	_, _ = m.Write(payload)
	want := m.Sum(nil)

	match := false

	for _, part := range strings.Fields(signature) {
		version, sig, _ := strings.Cut(part, ",")
		if got, err := base64.StdEncoding.DecodeString(sig); version == "v1" && err == nil && hmac.Equal(got, want) {
			match = true
		}
	}

	if !match {
		return ErrBadSignature
	}

	if age := now.Sub(time.Unix(sec, 0)); age > DodoTolerance || age < -DodoTolerance {
		return ErrBadSignature
	}

	return nil
}

// HandleDodo verifies and applies one Dodo webhook. The webhook-id is signed,
// so it identifies the event: a redelivery is applied once. A subscription
// event that cannot be applied is answered 422, never 200: the event is
// released, Dodo shows the delivery as failed and retries it, and a retry
// after the operator has fixed the cause is applied.
func (b *Billing) HandleDodo(ctx context.Context, payload []byte, id, timestamp, signature string) error {
	if !b.dodoReady() {
		return ErrBadSignature
	}

	if err := VerifyDodo(payload, id, timestamp, signature, b.cfg.DodoWebhookSecret, b.now()); err != nil {
		return err
	}

	return b.once(ctx, Dodo, id, func() error {
		if b.single != nil {
			if done, err := b.single(ctx, payload); done || err != nil {
				return err
			}
		}

		c, ok, err := b.dodoChange(ctx, payload)
		if err != nil || !ok {
			return err
		}

		return b.apply(ctx, c)
	})
}

// notApplied is the answer to a subscription event that changed nothing
// because it could not be matched to a team, a plan or a status.
func notApplied(why string) error {
	return httpx.Error{Code: http.StatusUnprocessableEntity, Message: "event not applied: " + why}
}

// dodoStatus puts a Dodo subscription status in the words apply knows. It has
// every status of Dodo's API (SubscriptionStatus, read 2026-12-22).
//
// A renewal that could not be charged leaves the subscription past_due while
// the grace period set in Dodo's dashboard runs, and the buyer keeps the plan;
// with no grace period, or once it is over, it is on_hold and the paid plan
// ends. Dodo keeps trying to charge in both, and says "active" once it did.
var dodoStatus = map[string]string{
	"pending":   "incomplete", // not paid yet: the plan stays as it is
	"active":    "active",
	"past_due":  "past_due", // Dodo's grace period: the buyer keeps the plan
	"on_hold":   "halted",
	"paused":    "paused",
	"cancelled": "cancelled",
	"failed":    "incomplete_expired",
	"expired":   "expired",
}

func (b *Billing) dodoChange(ctx context.Context, payload []byte) (change, bool, error) {
	c := change{provider: Dodo}

	var ev struct {
		Type string `json:"type"`
		Data struct {
			PayloadType     string            `json:"payload_type"`
			PaymentID       string            `json:"payment_id"`
			SubscriptionID  string            `json:"subscription_id"`
			Status          string            `json:"status"`
			ProductID       string            `json:"product_id"`
			NextBillingDate time.Time         `json:"next_billing_date"`
			CancelAtNext    bool              `json:"cancel_at_next_billing_date"`
			Metadata        map[string]string `json:"metadata"`
			Customer        struct {
				CustomerID string `json:"customer_id"`
			} `json:"customer"`
		} `json:"data"`
	}

	if err := json.Unmarshal(payload, &ev); err != nil {
		return c, false, httpx.BadRequest("malformed event")
	}

	d := ev.Data

	// A payment changes nothing by itself. One for a team that is not there
	// is money nobody gets anything for.
	if ev.Type == "payment.succeeded" && d.Metadata["team_id"] != "" {
		_, _, ok, err := b.team(ctx, Dodo, d.Metadata["team_id"], d.SubscriptionID)
		if err == nil && !ok {
			b.orphan(ctx, Dodo, d.PaymentID)
		}

		return c, false, err
	}

	if !strings.HasPrefix(ev.Type, "subscription.") || d.SubscriptionID == "" {
		return c, false, nil // a payment, refund or dispute: the subscription events say what changes
	}

	status, known := dodoStatus[d.Status]
	if !known {
		b.log.Errorf("billing: dodo subscription %s has status %q; nothing changed", d.SubscriptionID, d.Status)

		return c, false, notApplied("unknown subscription status")
	}

	teamID, sub, ok, err := b.team(ctx, Dodo, d.Metadata["team_id"], d.SubscriptionID)
	if err != nil {
		return c, false, err
	}

	// An event that pays for nothing, of a team that is not there: the
	// account was deleted. There is nothing to end, and a retry would find
	// the same.
	if !ok && ended(status) {
		b.log.Infof("billing: dodo subscription %s is %s and its team is gone; nothing to change", d.SubscriptionID, d.Status)

		return c, false, nil
	}

	if !ok {
		// Never guess whose plan this is: the operator matches it by hand.
		b.orphan(ctx, Dodo, d.SubscriptionID)

		return c, false, notApplied("subscription names no known team")
	}

	// A subscription that is not known yet reaches a team that pays through
	// another one only with the mark of our checkout: a payment link takes
	// its metadata, the team included, from its address.
	// An event that could not take that team's row anyway, such as the late
	// end of an older subscription, is left to apply.
	takes := paying(status) && status != "past_due"

	if takes && sub.ExternalID != d.SubscriptionID && !marked(d.Metadata, b.cfg.DodoWebhookSecret) {
		cur, has, err := b.repo.SubscriptionByTeam(ctx, teamID)
		if err != nil {
			return c, false, err
		}

		if has && (paying(cur.Status) || billed(cur.Status)) {
			b.unmatched(ctx, Dodo, d.SubscriptionID, teamID)

			return c, false, notApplied("subscription could not be matched to a team")
		}
	}

	c.teamID, c.externalID, c.customerID, c.status = teamID, d.SubscriptionID, d.Customer.CustomerID, status
	c.plan = ParsePlan(sub.Plan)

	if p := ParsePlan(d.Metadata["plan"]); SelfServe(p) {
		c.plan = p
	}

	// The product is the truth about what was bought.
	if p, ok := b.plans[Dodo][d.ProductID]; ok {
		c.plan = p
	}

	// Cancelled at the end of the period it is still active, and every event
	// says so until the buyer takes it back. Over, it is not about to end.
	c.cancelAtEnd = d.CancelAtNext && paying(status)

	c.yearly, c.periodKnown = d.ProductID != "" && d.ProductID == b.yearly[Dodo][c.plan], d.ProductID != ""
	c.sold = soldFrom(d.Metadata, c.yearly, c.periodKnown, b.cfg.DodoWebhookSecret)

	c.periodEnd = sub.CurrentPeriodEnd
	// While past_due the next billing date ends a period that is not paid, so
	// the date stored before stays.
	if !d.NextBillingDate.IsZero() && c.status != "past_due" {
		c.periodEnd = d.NextBillingDate.UTC()
	}

	if !SelfServe(c.plan) && paying(c.status) {
		b.log.Errorf("billing: dodo subscription %s has no known plan; nothing changed", c.externalID)

		return c, false, notApplied("subscription has no known plan")
	}

	return c, true, nil
}
