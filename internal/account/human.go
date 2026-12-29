package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

const humanPrice = 9900 // paise, including tax

// HumanPayments shares the verified, replay-protected Dodo inbox. One-off
// orders have no effect on a team or its recurring subscription.
type HumanPayments struct {
	b       *Billing
	db      *store.Store
	product string
}

func (b *Billing) HumanPayments(db *store.Store, product string) *HumanPayments {
	h := &HumanPayments{b, db, product}
	previous := b.single
	b.single = func(ctx context.Context, body []byte) (bool, error) {
		handled, err := h.event(ctx, body)
		if handled || err != nil || previous == nil {
			return handled, err
		}
		return previous(ctx, body)
	}
	return h
}

func (h *HumanPayments) Ready() bool { return h.product != "" && h.b.dodoReady() }

func (h *HumanPayments) Checkout(ctx context.Context, s *Session) (string, error) {
	b := h.b
	if !h.Ready() {
		return "", errors.New("unavailable appointment pass")
	}
	order := map[string]any{
		"product_cart":     []map[string]any{{"product_id": h.product, "quantity": 1}},
		"billing_currency": "INR",
	}
	var price struct {
		Currency  string `json:"currency"`
		Total     int    `json:"total_price"`
		Recurring any    `json:"recurring_breakup"`
	}
	if err := b.dodo(ctx, http.MethodPost, "/checkouts/preview", order, &price); err != nil {
		return "", err
	}
	if price.Total != humanPrice || price.Currency != "INR" || price.Recurring != nil {
		return "", errors.New("check the appointment product and price")
	}
	order["feature_flags"] = map[string]bool{"allow_discount_code": false, "allow_currency_selection": false}
	order["customer"] = map[string]string{"email": s.Email}
	order["session_expires_in_minutes"] = 15
	order["return_url"] = b.baseURL + "/human"
	order["cancel_url"] = b.baseURL + "/human"
	var out struct {
		ID  string `json:"session_id"`
		URL string `json:"checkout_url"`
	}
	if err := b.dodo(ctx, http.MethodPost, "/checkouts", order, &out); err != nil {
		return "", err
	}
	to, err := checkoutURL(out.URL)
	if err != nil || out.ID == "" {
		return "", errors.New("missing appointment checkout")
	}
	return to, h.db.OpenHumanCheckout(ctx, s.UserID, b.DodoTesting(), out.ID, h.product, b.now())
}

func humanPaid(p dodoPayment, product string) bool {
	if p.PaymentID == "" || p.SessionID == "" || p.Status != "succeeded" || p.Currency != "INR" || p.Total != humanPrice || len(p.Cart) != 1 || p.Cart[0].ProductID != product {
		return false
	}
	for _, r := range p.Refunds {
		if r.Status == "succeeded" {
			return false
		}
	}
	return true
}

func (h *HumanPayments) event(ctx context.Context, raw []byte) (bool, error) {
	var ev struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return false, nil
	}
	test := h.b.DodoTesting()
	switch ev.Type {
	case "refund.succeeded", "dispute.opened", "dispute.lost":
		var refund dodoRefund
		if json.Unmarshal(ev.Data, &refund) != nil || refund.PaymentID == "" {
			return false, nil
		}
		return h.db.RevokeHuman(ctx, refund.PaymentID, test)
	case "payment.succeeded":
		var p dodoPayment
		if json.Unmarshal(ev.Data, &p) != nil || p.SessionID == "" {
			return false, nil
		}
		product, err := h.db.HumanProduct(ctx, p.SessionID, test)
		if err != nil || product == "" {
			return false, err
		}
		if !humanPaid(p, product) {
			return true, notApplied("unexpected appointment payment")
		}
		// A refund may have reached us before this payment event.
		var current dodoPayment
		if err := h.b.dodo(ctx, http.MethodGet, "/payments/"+url.PathEscape(p.PaymentID), nil, &current); err != nil {
			return true, err
		}
		if current.PaymentID != p.PaymentID || current.SessionID != p.SessionID || !humanPaid(current, product) {
			return true, notApplied("check appointment payment at Dodo")
		}
		return true, h.db.PayHuman(ctx, p.SessionID, p.PaymentID, h.b.now().Add(14*24*time.Hour))
	}
	return false, nil
}
