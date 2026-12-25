package account

import (
	"bytes"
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

// dodoProblem says why the Dodo settings cannot be used, or "" when they
// can, or when none is set. A half-set configuration takes no payment: it is
// refused and logged, never guessed at.
func dodoProblem(c BillingConfig) string {
	set := c.DodoAPIKey != "" || c.DodoWebhookSecret != "" || c.DodoMode != "" ||
		c.DodoProductProMonthly != "" || c.DodoProductProYearly != ""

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

func (b *Billing) dodoCheckout(ctx context.Context, s *Session, plan Plan, yearly bool) (string, error) {
	product := b.prices[Dodo][plan]
	if yearly {
		product = b.yearly[Dodo][plan]
	}

	team := strconv.FormatUint(s.TeamID, 10)

	body, err := json.Marshal(map[string]any{
		"product_cart": []map[string]any{{"product_id": product, "quantity": 1}},
		"customer":     map[string]string{"email": s.Email},
		"metadata":     map[string]string{"team_id": team, "plan": string(plan)},
		// The free trial the card states is set on the Dodo product itself,
		// so the checkout does not add one: two would add up.
		"return_url": b.baseURL + "/app/billing?msg=billing_ok",
		"cancel_url": b.baseURL + "/app/billing?msg=billing_cancel",
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.dodoAPI+"/checkouts", bytes.NewReader(body))
	if err != nil {
		return "", err
	}

	req.Header.Set("Authorization", "Bearer "+b.cfg.DodoAPIKey)
	req.Header.Set("Content-Type", "application/json")

	var out struct {
		CheckoutURL string `json:"checkout_url"`
	}

	if err := b.call(req, &out); err != nil {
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
		b.log.Errorf("billing: dodo subscription %s names no known team; nothing changed", d.SubscriptionID)

		return c, false, notApplied("subscription names no known team")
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
