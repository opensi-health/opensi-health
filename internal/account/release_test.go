package account

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// alsoStripe starts the instance again with Stripe selling Pro beside Dodo.
func (r *offerRig) alsoStripe() {
	r.t.Helper()

	cfg := dodoConfig(DodoLive)
	cfg.StripeSecretKey, cfg.StripeWebhookSecret, cfg.StripePricePro = "sk_test", whStripe, "price_pro"

	was := r.h
	d := was.d
	d.Billing = cfg
	r.h = NewHandlers(d)
	r.h.d.Renderer = was.d.Renderer
	r.h.Billing.dodoAPI = was.Billing.dodoAPI
	// No request leaves the test.
	r.h.Billing.stripeAPI = "http://127.0.0.1:1"

	if err := r.h.Offers.Load(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// Only Dodo can charge a lower price: beside another provider there is no
// offer, and nobody is charged another price than the one they were shown.
func TestNoOfferWhileAnotherProviderSellsPro(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	ctx := context.Background()

	if why := r.turnOn(r.draft("Launch offer", "2026-10-04", "2026-10-25")); why != "" {
		t.Fatal(why)
	}

	if page := r.show(""); !strings.Contains(page, "With the offer “Launch offer”.") {
		t.Errorf("Running is not the offer: %s", page[strings.Index(page, `id="of-now"`):][:200])
	}

	r.alsoStripe()

	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "12/99" {
		t.Errorf("an offer is shown beside Stripe: %s", ask(q))
	}

	if why := r.turnOn(r.draft("Another", "2026-11-04", "2026-11-25")); !strings.Contains(why, "Stripe or Razorpay sells Pro here too") {
		t.Errorf("turned on beside Stripe: %q", why)
	}

	if got := r.h.Billing.PricingProvider(false); got != Dodo {
		t.Errorf("the pricing page's link goes to %q", got)
	}

	var changed *PriceChanged

	_, err := r.h.Billing.Order(ctx, &Session{TeamID: 7, Role: store.RoleOwner, Email: "a@example.com"}, Order{Provider: Stripe, Plan: Pro, Shown: 900})
	if !errors.As(err, &changed) || changed.Cents != 1200 {
		t.Errorf("a checkout at Stripe for somebody shown $9: %v", err)
	}
}

// /admin says what everybody pays only of an offer that somebody can take.
func TestARunningOfferNeedsDodoToSellPro(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})

	if why := r.turnOn(r.draft("Launch offer", "2026-10-04", "2026-10-25")); why != "" {
		t.Fatal(why)
	}

	delete(r.h.Billing.prices[Dodo], Pro)

	if page := r.show(""); !strings.Contains(page, "No offer is on.") {
		t.Error("an offer runs where Dodo does not sell Pro")
	}
}

// A checkout opens only at a price that Dodo has just said: asked twice,
// briefly, and never guessed.
func TestCheckoutWaitsForThePriceAtDodo(t *testing.T) {
	for name, c := range map[string]struct {
		fail  int32 // how many previews give no answer
		slow  bool
		opens bool
	}{
		"once":            {1, false, true},
		"twice":           {2, false, false},
		"slow, then fine": {1, true, true},
		"slow":            {2, true, false},
	} {
		r := newOfferRig(t, Price{12, 99})

		var asked atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/checkouts/preview" && asked.Add(1) <= c.fail {
				if c.slow {
					// The body first, so that the end of the wait is seen.
					_, _ = io.ReadAll(req.Body)
					select {
					case <-req.Context().Done():
					case <-time.After(5 * time.Second):
					}

					return
				}

				w.WriteHeader(http.StatusInternalServerError)

				return
			}

			r.dodo.ServeHTTP(w, req)
		}))
		t.Cleanup(srv.Close)

		r.h.Billing.dodoAPI, r.h.Billing.previewWait = srv.URL, 200*time.Millisecond

		_, err := r.h.Billing.Order(context.Background(), &Session{TeamID: r.s.TeamID, Role: store.RoleOwner, Email: "ada@example.com"}, Order{Provider: Dodo, Plan: Pro})
		if opened := r.dodo.last != nil; opened != c.opens || (err == nil) != c.opens || !c.opens && !errors.Is(err, errNoPrice) {
			t.Errorf("%s: opened %v, %v", name, opened, err)
		}
	}
}

// Once the full price is raised, who pays already is not told the new price as
// theirs: theirs is read from Dodo, or not named.
func TestARaisedPriceIsNotAnOldSubscribersPrice(t *testing.T) {
	for name, c := range map[string]struct {
		answer, want string
		kept         int
	}{
		"read":          {`{"recurring_pre_tax_amount":900,"currency":"USD","payment_frequency_interval":"Month","payment_frequency_count":1}`, "$9 a month before tax", 9},
		"yearly":        {`{"recurring_pre_tax_amount":7900,"currency":"USD","payment_frequency_interval":"Year","payment_frequency_count":1}`, "$79 a year before tax", 79},
		"tax inside":    {`{"recurring_pre_tax_amount":900,"currency":"USD","payment_frequency_interval":"Month","payment_frequency_count":1,"tax_inclusive":true}`, "By email after each payment", 0},
		"another money": {`{"recurring_pre_tax_amount":900,"currency":"EUR","payment_frequency_interval":"Month","payment_frequency_count":1}`, "By email after each payment", 0},
		"no answer":     {``, "By email after each payment", 0},
	} {
		r := newOfferRig(t, Price{12, 99})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/subscriptions/") && c.answer != "" {
				_, _ = io.WriteString(w, c.answer)

				return
			}

			http.NotFound(w, req)
		}))
		t.Cleanup(srv.Close)

		r.h.Billing.dodoAPI = srv.URL
		r.sold("m1", "active", map[string]any{"team_id": fmt.Sprint(r.s.TeamID), "plan": "pro"}, "pdt_monthly")

		// The read for /admin, or the one for Billing: once an hour.
		if name == "read" {
			r.h.Billing.ReadUnpriced(context.Background())

			if p := r.repo.sold["sub_1"]; p.USD != 9 && len(r.repo.sold) != 1 {
				t.Errorf("/admin read %+v", r.repo.sold)
			}
		}

		page := r.pages(r.cookie, "/app/billing")
		if !strings.Contains(page, c.want) || !strings.Contains(page, "The price for new subscribers.") {
			t.Errorf("%s: Billing lacks %q or says nothing of the card's price", name, c.want)
		}

		usd := 0
		for _, p := range r.repo.sold {
			usd = p.USD
		}

		if usd != c.kept {
			t.Errorf("%s: kept $%d, want $%d", name, usd, c.kept)
		}
	}
}

// Removing a passkey takes the proof that adding one does, is told by email
// and ends the other sessions.
func TestRemovingAPasskeyTakesAProof(t *testing.T) {
	r := passkeyRig(t)
	b, other, d := r.browser(t), r.browser(t), newDevice(t)
	b.signUp("ada@example.com", goodOne)

	if err := b.add(d); err != nil {
		t.Fatal(err)
	}

	for _, k := range r.repo.passkeys {
		if want := ", " + r.clk.now().Format("2 Jan 2006"); !strings.HasSuffix(k.Name, want) {
			t.Errorf("a passkey without a name is called %q", k.Name)
		}
	}

	named := newDevice(t)
	o := b.asked(true)

	if _, _, err := b.do(r.h.PasskeyAdd, url.Values{"csrf": {b.session().CSRF}, "state": {o.State}, "answer": {named.make(o)}, "name": {"  Work laptop "}}, nil); err != nil {
		t.Fatal(err)
	}

	if page, _, _ := b.do(r.h.PasskeysPage, nil, nil); !strings.Contains(page, "Work laptop") {
		t.Error("the name it was given is not on the page")
	}

	if err := other.enter("ada@example.com", goodOne); err != nil {
		t.Fatal(err)
	}

	remove := func() error {
		_, _, err := b.do(r.h.PasskeyRemove, url.Values{"csrf": {b.session().CSRF}, "id": {passkeyID(d.id)}}, nil)

		return err
	}

	proof := b.jar[provedCookie]
	delete(b.jar, provedCookie)

	if err := remove(); !errors.Is(err, ErrProveFirst) || len(r.repo.passkeys) != 2 || other.session() == nil {
		t.Fatalf("removed without a proof: %v", err)
	}

	if page, _, _ := b.do(r.h.PasskeysPage, nil, nil); strings.Contains(page, `action="`+passkeysPath+`/remove"`) {
		t.Error("the page offers to remove before the proof")
	}

	b.jar[provedCookie] = proof
	mails := r.mail.count()

	if err := remove(); err != nil || len(r.repo.passkeys) != 1 {
		t.Fatalf("remove: %v", err)
	}

	if other.session() != nil || b.session() == nil {
		t.Error("the other sessions did not end, or this one did")
	}

	if m := r.mail.last(); r.mail.count() != mails+1 || m.To != "ada@example.com" || !strings.Contains(strings.ToLower(m.Subject), "passkey") {
		t.Errorf("the email about it: %+v", m.Subject)
	}
}
