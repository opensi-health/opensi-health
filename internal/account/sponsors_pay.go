package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What a sponsor pays, and what is paid back, through Dodo Payments.

// offered is what an order can pay for now, and what it would get for it.
type offered struct {
	Kind     string
	Price    int // in the smallest unit
	Currency string
	From, To time.Time
	Now      bool // it starts with the payment
}

// next is what this order can pay for at this moment, if anything.
func (s *Sponsors) next(o store.SponsorOrder) (offered, bool) {
	var (
		set, live = s.book()
		now       = s.now()
	)

	if o.State != store.SponsorApproved || !set.On || s.product() == "" || o.Test != s.testing() {
		return offered{}, false
	}

	if o.Paid() {
		to, ok := sponsor.CanSecure(live, o.ID, now)
		ok = ok && o.FailedAt.IsZero() && !sponsor.IsDark(o)

		return offered{Kind: sponsor.KindSecure, Price: 100 * set.Secure, Currency: set.Currency, From: now, To: to, Now: true}, ok
	}

	from := sponsor.FreeFor(live, o, now)

	return offered{
		Kind: sponsor.KindSlot, Price: o.Price, Currency: o.Currency, From: from, To: from.AddDate(0, 0, sponsor.Days(o.Length)), Now: from.Equal(now),
	}, now.Before(payBy(o))
}

// shown is the promise of an offer as the form carries it: "now", or the
// moment it starts. What the page said has to be what is still true.
func (f offered) shown() string {
	if f.Now {
		return f.Kind + " now"
	}

	return f.Kind + " " + strconv.FormatInt(f.From.Unix(), 10)
}

// checkout opens the payment page of an order, for the price and the dates
// that its own page showed.
func (s *Sponsors) checkout(ctx context.Context, ip string, o store.SponsorOrder, shown string) (string, error) {
	f, ok := s.next(o)
	if !ok || f.shown() != shown {
		return "", errSponsorMoved
	}

	if err := s.limits.try(o.ID, ip); err != nil {
		return "", err
	}

	// Nobody pays for a sign that its website would keep dark. A look that could
	// not tell counts for nothing.
	if o.Unsure > 0 || s.now().Sub(o.CheckedAt) > sponsorFresh {
		done, err := s.alone(ip)
		if err != nil {
			return "", err
		}

		p := s.lookAgain(ctx, o, s.check.Still)

		done()

		if p != nil {
			return "", errSponsorSite(p)
		}

		was := o.CheckedAt
		o.CheckedAt, o.Unsure = s.now(), 0

		if _, err := s.repo.SaveSponsorCheck(ctx, o, was, ""); err != nil {
			return "", err
		}
	}

	b := s.h.Billing
	order := map[string]any{
		"product_cart":     []map[string]any{{"product_id": s.product(), "quantity": 1, "amount": f.Price}},
		"billing_currency": f.Currency,
	}

	// Dodo is asked for the price first. A product that is not set up to take
	// ours would ask for another.
	var asked struct {
		Currency string `json:"currency"`
		Now      struct {
			Subtotal int `json:"subtotal"`
			Discount int `json:"discount"`
		} `json:"current_breakup"`
	}

	if err := b.dodo(ctx, http.MethodPost, "/checkouts/preview", order, &asked); err != nil {
		b.log.Errorf("sponsors: the price at Dodo: %v", err)

		return "", errSponsorPay
	}

	if asked.Currency != f.Currency || asked.Now.Subtotal-asked.Now.Discount != f.Price {
		b.log.Errorf("sponsors: Dodo asks %d %s where the page says %d %s. DODO_PRODUCT_SPONSOR must be a product that is paid once, with a price the buyer names, "+
			"tax not included, and a lowest price below ours", asked.Now.Subtotal-asked.Now.Discount, asked.Currency, f.Price, f.Currency)

		return "", errSponsorPay
	}

	order["customer"] = map[string]string{"email": o.Email}
	order["metadata"] = map[string]string{"sponsor_order": idText(o.ID)}
	order["feature_flags"] = map[string]bool{"allow_discount_code": false, "allow_currency_selection": false}
	order["return_url"] = s.orderURL(o)
	order["cancel_url"] = s.orderURL(o)

	var out struct {
		SessionID   string `json:"session_id"`
		CheckoutURL string `json:"checkout_url"`
	}

	if err := b.dodo(ctx, http.MethodPost, "/checkouts", order, &out); err != nil {
		b.log.Errorf("sponsors: open a checkout: %v", err)

		return "", errSponsorPay
	}

	to, err := checkoutURL(out.CheckoutURL)
	if err != nil || out.SessionID == "" {
		b.log.Errorf("sponsors: Dodo opened no checkout: %v", err)

		return "", errSponsorPay
	}

	// Stored before the buyer gets there: only a payment on this page counts.
	return to, s.repo.OpenedSponsorCheckout(ctx, store.SponsorCheckout{
		SessionID: out.SessionID, OrderID: o.ID, Kind: f.Kind, Price: f.Price, Currency: f.Currency, From: f.From, To: f.To, OpenedAt: s.now(),
	})
}

// dodoPayment is a payment at Dodo, from its API or in an event.
type dodoPayment struct {
	PaymentID string `json:"payment_id"`
	SessionID string `json:"checkout_session_id"`
	Status    string `json:"status"`
	Total     int    `json:"total_amount"`
	Currency  string `json:"currency"`
	Cart      []struct {
		ProductID string `json:"product_id"`
	} `json:"product_cart"`
	Refunds  []dodoRefund      `json:"refunds"`
	Metadata map[string]string `json:"metadata"`
}

type dodoRefund struct {
	RefundID  string            `json:"refund_id"`
	PaymentID string            `json:"payment_id"`
	Status    string            `json:"status"`
	Reason    string            `json:"reason"`
	Metadata  map[string]string `json:"metadata"`
}

// event looks at a signed event of Dodo's. It is false for one that is not
// about a sponsor.
func (s *Sponsors) event(ctx context.Context, payload []byte) (bool, error) {
	var ev struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}

	if err := json.Unmarshal(payload, &ev); err != nil {
		return false, nil //nolint:nilerr // the billing code answers it
	}

	switch ev.Type {
	case "payment.succeeded":
		var p dodoPayment
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			return false, nil //nolint:nilerr // none of ours
		}

		return s.settle(ctx, p)
	case "refund.succeeded", "refund.failed":
		var r dodoRefund
		if err := json.Unmarshal(ev.Data, &r); err != nil {
			return false, nil //nolint:nilerr // none of ours
		}

		return s.refundEvent(ctx, r)
	}

	return false, nil
}

// settle gives a payment what it paid for. It counts only when it was made on
// a checkout page that we opened: anything else a payment says of itself, its
// buyer may have written. The same payment changes nothing the second time.
func (s *Sponsors) settle(ctx context.Context, p dodoPayment) (bool, error) {
	if p.SessionID == "" || p.PaymentID == "" || p.Status != "succeeded" {
		return false, nil
	}

	c, ok, err := s.repo.SponsorCheckout(ctx, p.SessionID)
	if err != nil {
		return false, err
	}

	if !ok {
		if p.Metadata["sponsor_order"] != "" {
			s.h.d.Logger.Errorf("sponsors: payment %q says it is for a sponsor's sign, but we know no checkout of it. Look at it in the Dodo dashboard", p.PaymentID)
		}

		return false, nil
	}

	now := s.now()
	pay := store.SponsorPayment{OrderID: c.OrderID, Kind: c.Kind, PaymentID: p.PaymentID, ProductID: s.product(), Total: p.Total, Currency: p.Currency, PaidAt: now}

	if len(p.Cart) > 0 && p.Cart[0].ProductID != "" {
		pay.ProductID = p.Cart[0].ProductID
	}

	fresh, err := s.repo.ChangeSponsors(ctx, c.OrderID, &pay, now, func(b store.SponsorBook) (store.SponsorChange, error) {
		i := slices.IndexFunc(b.Payments, func(k store.SponsorPayment) bool { return k.PaymentID == p.PaymentID })
		if i < 0 {
			return store.SponsorChange{}, errors.New("the payment is not in the book")
		}

		// Of two payments at once the second one decides by a later clock.
		return sponsor.Pay(b, b.Payments[i], c, s.now()), nil
	})
	if err != nil {
		return false, err
	}

	if fresh && (p.Currency != c.Currency || p.Total < c.Price) {
		s.h.d.Logger.Errorf("sponsors: order %d: Dodo took %d %s where we asked %d %s before tax, so it bought nothing and is owed back", c.OrderID, p.Total, p.Currency, c.Price, c.Currency)
	}

	if fresh {
		s.h.d.Logger.Infof("sponsors: order %d paid (%s)", c.OrderID, c.Kind)
		s.changed(ctx)
	}

	return true, nil
}

// look asks Dodo about a payment that a buyer comes back from, so that the
// sign does not wait for the event about it.
func (s *Sponsors) look(ctx context.Context, o store.SponsorOrder, paymentID string) error {
	if paymentID == "" || len(paymentID) > 100 || s.product() == "" || !s.limits.tries.Allow(idText(o.ID)) {
		return nil
	}

	var p dodoPayment
	if err := s.h.Billing.dodo(ctx, http.MethodGet, "/payments/"+url.PathEscape(paymentID), nil, &p); err != nil {
		return err
	}

	_, err := s.settle(ctx, p)

	return err
}

// stop takes a sign down.
func (s *Sponsors) stop(ctx context.Context, id uint64, why string) error {
	now, done := s.now(), false

	_, err := s.repo.ChangeSponsors(ctx, id, nil, now, func(b store.SponsorBook) (store.SponsorChange, error) {
		c := sponsor.Stop(b, id, why, s.now())
		done = len(c.Orders) > 0

		return c, nil
	})
	if err != nil {
		return err
	}

	if !done {
		return errSponsorDown
	}

	s.changed(ctx)

	return nil
}

// refundMark names a refund of ours in the reason that goes along with it, so
// that it is found again when its answer got lost.
func refundMark(id uint64) string { return "(OpenSI refund " + idText(id) + ")" }

// pressRefund sends one refund: the minute job for each that is owed, or an
// operator for one that did not go through. Of two at once one sends it.
func (s *Sponsors) pressRefund(ctx context.Context, id uint64) error {
	r, p, err := s.refund(ctx, id)
	if err != nil {
		return err
	}

	won, err := s.repo.PressSponsorRefund(ctx, id, s.now())
	if err != nil {
		return err
	}

	if !won {
		return errSponsorPressed
	}

	r.State, r.Note = store.RefundAsked, ""

	return s.sendRefund(ctx, r, p)
}

// refund reads one, and refuses it when it belongs to the other mode of Dodo.
func (s *Sponsors) refund(ctx context.Context, id uint64) (store.SponsorRefund, store.SponsorPayment, error) {
	r, p, ok, err := s.repo.SponsorRefund(ctx, id)
	if err != nil {
		return r, p, err
	}

	if !ok {
		return r, p, errSponsorGone
	}

	o, ok, err := s.repo.SponsorOrder(ctx, r.OrderID)
	if err == nil && (!ok || o.Test != s.testing() || s.h.Billing == nil || !s.h.Billing.dodoReady()) {
		err = errSponsorMode
	}

	return r, p, err
}

func (s *Sponsors) move(ctx context.Context, r store.SponsorRefund, state, refundID, note string) error {
	from := []string{store.RefundAsked, store.RefundSent}
	mail := ""
	r.State, r.Note = state, note

	if refundID != "" {
		r.RefundID = refundID
	}

	switch state {
	case store.RefundDone:
		// A refund that Dodo called failed can still go through.
		from, mail, r.DoneAt = append(from, store.RefundFailed), "refunded", s.now()
	case store.RefundFailed:
		mail = "stuck"
	}

	_, err := s.repo.MoveSponsorRefund(ctx, r, from, mail, s.now())

	return err
}

// refundWaits is how long a refund that could not be sent waits for its next
// try. After the last one it is an operator's.
var refundWaits = []time.Duration{10 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour, 48 * time.Hour}

// notSent is a try that surely sent nothing.
func (s *Sponsors) notSent(ctx context.Context, r store.SponsorRefund, p store.SponsorPayment, note string) error {
	if r.Tries < len(refundWaits) {
		r.NextAt = s.now().Add(refundWaits[r.Tries])
		r.Tries++

		if r.NextAt.Before(p.PaidAt.Add(sponsorRefundIn)) {
			return s.move(ctx, r, store.RefundOwed, "", note)
		}
	}

	return s.move(ctx, r, store.RefundFailed, "", note)
}

func (s *Sponsors) answered(ctx context.Context, r store.SponsorRefund, d dodoRefund) error {
	switch d.Status {
	case "succeeded":
		return s.move(ctx, r, store.RefundDone, d.RefundID, "")
	case "failed":
		return s.move(ctx, r, store.RefundFailed, d.RefundID, "Dodo Payments could not send it. The Dodo dashboard says why.")
	}

	return s.move(ctx, r, store.RefundSent, d.RefundID, "Dodo Payments is working on it.")
}

func (s *Sponsors) sendRefund(ctx context.Context, r store.SponsorRefund, p store.SponsorPayment) error {
	b := s.h.Billing

	// Whatever goes wrong before the request that pays, nothing was sent, and
	// it is tried again.
	fail := func(note string) error { return s.notSent(ctx, r, p, note) }

	if d, ok, err := s.sent(ctx, r, p); err != nil {
		b.log.Errorf("sponsors: look at the payment of refund %d: %v", r.ID, err)

		return fail("Dodo Payments did not answer, so nothing was sent.")
	} else if ok {
		return s.answered(ctx, r, d)
	}

	var lines struct {
		Items []struct {
			ID   string `json:"items_id"`
			Left int    `json:"refundable_amount"`
		} `json:"items"`
		Part bool `json:"partial_refund_allowed"`
	}

	if err := b.dodo(ctx, http.MethodGet, "/payments/"+url.PathEscape(p.PaymentID)+"/line-items?currency="+url.QueryEscape(p.Currency), nil, &lines); err != nil || len(lines.Items) == 0 {
		b.log.Errorf("sponsors: the lines of the payment of refund %d: %v", r.ID, err)

		return fail("Dodo Payments did not say what can be paid back, so nothing was sent.")
	}

	whole := r.Amount >= p.Total

	switch line := lines.Items[0]; {
	// What is left counts the tax, as the refund does. A whole refund names no
	// sum, and Dodo refuses one that is too large itself.
	case !whole && line.Left < r.Amount:
		return fail(fmt.Sprintf("Dodo Payments can pay back only %s of this payment. Part of it may have been paid back already.", money(line.Left, p.Currency)))
	case !whole && !lines.Part:
		return fail("Dodo Payments does not take a part refund of this payment now.")
	}

	order := map[string]any{
		"payment_id": p.PaymentID,
		"reason":     fmt.Sprintf("Sponsor sign on OpenSI Health: %d of %d days unused %s", r.Unused, r.Of, refundMark(r.ID)),
		"metadata":   map[string]string{"sponsor_refund": idText(r.ID)},
	}

	if !whole {
		order["currency"] = p.Currency
		order["items"] = []map[string]any{{"item_id": lines.Items[0].ID, "amount": r.Amount, "tax_inclusive": true}}
	}

	var out dodoRefund

	err := b.dodo(ctx, http.MethodPost, "/refunds", order, &out)

	var st providerStatus

	switch {
	case err == nil && out.RefundID != "":
		return s.answered(ctx, r, out)
	case errors.As(err, &st) && st.code >= 400 && st.code < 500 && st.code != http.StatusRequestTimeout:
		b.log.Errorf("sponsors: refund %d: %v", r.ID, err)

		return fail(fmt.Sprintf("Dodo Payments did not take it (answer %d). Usually the payment is over 30 days old, or the balance at Dodo is too small.", st.code))
	}

	// It may have gone through. Only a look at Dodo can tell.
	b.log.Errorf("sponsors: refund %d has no answer: %v", r.ID, err)

	return s.move(ctx, r, store.RefundAsked, "", "Dodo Payments did not say yes or no. Look again before anything else.")
}

// sent finds a refund of ours among those of its payment: by the number Dodo
// gave it, or by our mark on it. One that failed is not sent, unless it is the
// one that we wait for.
func (s *Sponsors) sent(ctx context.Context, r store.SponsorRefund, p store.SponsorPayment) (dodoRefund, bool, error) {
	var at dodoPayment
	if err := s.h.Billing.dodo(ctx, http.MethodGet, "/payments/"+url.PathEscape(p.PaymentID), nil, &at); err != nil {
		return dodoRefund{}, false, err
	}

	for _, d := range at.Refunds {
		known := r.RefundID != "" && d.RefundID == r.RefundID
		ours := known || strings.Contains(d.Reason, refundMark(r.ID)) || d.Metadata["sponsor_refund"] == idText(r.ID)

		if ours && (d.Status != "failed" || known && r.State == store.RefundSent) {
			return d, true, nil
		}
	}

	return dodoRefund{}, false, nil
}

// lookAtRefund asks Dodo what became of a refund that was pressed.
func (s *Sponsors) lookAtRefund(ctx context.Context, id uint64) error {
	r, p, err := s.refund(ctx, id)
	if err != nil {
		return err
	}

	if r.State != store.RefundAsked && r.State != store.RefundSent {
		return nil
	}

	d, ok, err := s.sent(ctx, r, p)

	switch {
	case err != nil:
		return s.h.Billing.providerError("a refund", err)
	case ok:
		return s.answered(ctx, r, d)
	// Dodo took this one. Whether it went through can't be told from here, so it
	// is never sent again by itself.
	case r.State == store.RefundSent:
		return s.move(ctx, r, store.RefundFailed, "", "Dodo Payments took it, and no longer lists it. Look in the Dodo dashboard before anything else.")
	case s.now().Sub(r.PressedAt) > 10*time.Minute:
		return s.notSent(ctx, r, p, "Dodo Payments has no such refund, so nothing was sent.")
	}

	return nil
}

// refundEvent takes what Dodo says of a refund that we asked for.
func (s *Sponsors) refundEvent(ctx context.Context, d dodoRefund) (bool, error) {
	id, err := strconv.ParseUint(d.Metadata["sponsor_refund"], 10, 64)
	if err != nil {
		return false, nil //nolint:nilerr // a refund made by hand, of whatever was bought
	}

	r, p, ok, err := s.repo.SponsorRefund(ctx, id)
	if err != nil || !ok || p.PaymentID != d.PaymentID {
		return false, err
	}

	// While a second try is under way, an event about the first one is old.
	if old := r.RefundID != "" && r.RefundID == d.RefundID; (r.State == store.RefundAsked) == old && r.RefundID != "" {
		return true, nil
	}

	return true, s.answered(ctx, r, d)
}

// byHand notes that a refund was paid another way: Dodo takes none for a
// payment that is over 30 days old.
func (s *Sponsors) byHand(ctx context.Context, id uint64) error {
	r, _, ok, err := s.repo.SponsorRefund(ctx, id)
	if err != nil {
		return err
	}

	if !ok {
		return errSponsorGone
	}

	r.State, r.Note, r.DoneAt = store.RefundByHand, "", s.now()

	moved, err := s.repo.MoveSponsorRefund(ctx, r, []string{store.RefundOwed, store.RefundFailed}, "refunded", s.now())
	if err == nil && !moved {
		err = errSponsorPressed
	}

	return err
}
