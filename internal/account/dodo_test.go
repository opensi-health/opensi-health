package account

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// whDodo is a Standard Webhooks secret: "whsec_" and base64 of the key
// "dodo-test-secret".
const whDodo = "whsec_ZG9kby10ZXN0LXNlY3JldA=="

func dodoSignature(id, ts string, payload []byte) string {
	m := hmac.New(sha256.New, dodoKey(whDodo))
	_, _ = m.Write([]byte(id + "." + ts + "."))
	_, _ = m.Write(payload)

	return "v1," + base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func TestVerifyDodo(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	payload := []byte(`{"type":"subscription.active"}`)
	good := dodoSignature("msg_1", "1800000000", payload)

	// Computed outside this code (openssl dgst -sha256 -hmac
	// dodo-test-secret over `msg_1.1800000000.{"type":"subscription.active"}`),
	// so the scheme is pinned and not merely self-consistent.
	const external = "v1,guN6Ld8L+D/2birJIvBLPBjkb5Olu3ZDmM4Wd2UvwBU="
	if good != external {
		t.Fatalf("signature = %s, want %s", good, external)
	}

	if err := VerifyDodo(payload, "msg_1", "1800000000", external, whDodo, now); err != nil {
		t.Fatalf("good signature refused: %v", err)
	}

	// Several signatures while a secret is rolled.
	if err := VerifyDodo(payload, "msg_1", "1800000000", "v1,AAAA "+good, whDodo, now); err != nil {
		t.Fatalf("second signature not accepted: %v", err)
	}

	for name, c := range map[string]struct {
		payload          []byte
		id, ts, sig, key string
		now              time.Time
	}{
		"tampered body":   {[]byte(`{"type":"subscription.cancelled"}`), "msg_1", "1800000000", good, whDodo, now},
		"another id":      {payload, "msg_2", "1800000000", good, whDodo, now},
		"another time":    {payload, "msg_1", "1800000001", good, whDodo, now},
		"wrong secret":    {payload, "msg_1", "1800000000", good, "whsec_b3RoZXI=", now},
		"empty secret":    {payload, "msg_1", "1800000000", good, "", now},
		"no id":           {payload, "", "1800000000", good, whDodo, now},
		"no signature":    {payload, "msg_1", "1800000000", "", whDodo, now},
		"v2":              {payload, "msg_1", "1800000000", strings.Replace(good, "v1,", "v2,", 1), whDodo, now},
		"stale by 5m01s":  {payload, "msg_1", "1800000000", good, whDodo, now.Add(5*time.Minute + time.Second)},
		"from the future": {payload, "msg_1", "1800000000", good, whDodo, now.Add(-5*time.Minute - time.Second)},
		"no timestamp":    {payload, "msg_1", "", good, whDodo, now},
	} {
		if err := VerifyDodo(c.payload, c.id, c.ts, c.sig, c.key, c.now); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: got %v, want ErrBadSignature", name, err)
		}
	}
}

func dodoConfig(mode string) BillingConfig {
	return BillingConfig{
		DodoAPIKey: "dodo-key", DodoWebhookSecret: whDodo, DodoMode: mode,
		DodoProductProMonthly: "pdt_monthly", DodoProductProYearly: "pdt_yearly",
	}
}

// Dodo takes payments only when every setting is there and the mode is
// named; test mode is never offered to visitors.
func TestDodoSettings(t *testing.T) {
	for name, c := range map[string]struct {
		cfg              BillingConfig
		problem          bool
		offered, testing bool
	}{
		"nothing set": {BillingConfig{}, false, false, false},
		"live":        {dodoConfig(DodoLive), false, true, false},
		"test":        {dodoConfig(DodoTest), false, false, true},
		"no mode":     {dodoConfig(""), true, false, false},
		"odd mode":    {dodoConfig("production"), true, false, false},
		"no secret": {func() BillingConfig {
			c := dodoConfig(DodoLive)
			c.DodoWebhookSecret = ""

			return c
		}(), true, false, false},
		"no product": {func() BillingConfig {
			c := dodoConfig(DodoLive)
			c.DodoProductProMonthly = ""

			return c
		}(), true, false, false},
	} {
		log := &logLines{}
		b := NewBilling(newFakeRepo(), c.cfg, "https://health.example", time.Now, log)

		if got := strings.Contains(log.text(), "Dodo Payments takes no payment"); got != c.problem {
			t.Errorf("%s: problem logged = %v, want %v (%v)", name, got, c.problem, log.text())
		}

		if got := b.Offers(Dodo, Pro); got != c.offered {
			t.Errorf("%s: offers Pro = %v, want %v", name, got, c.offered)
		}

		if got := b.DodoTesting(); got != c.testing {
			t.Errorf("%s: testing = %v, want %v", name, got, c.testing)
		}

		if b.Offers(Dodo, Team) {
			t.Errorf("%s: Dodo sells Team", name)
		}

		// The keys never reach the log.
		if text := log.text(); strings.Contains(text, "dodo-key") || strings.Contains(text, whDodo) {
			t.Errorf("%s: a secret is in the log: %s", name, text)
		}
	}
}

func TestDodoCheckout(t *testing.T) {
	ctx := context.Background()

	var (
		auth string
		body map[string]any
		hits int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// The price is asked for first, and is the standard one.
		if req.URL.Path == "/checkouts/preview" {
			raw, _ := io.ReadAll(req.Body)
			cents := 900
			if strings.Contains(string(raw), dodoConfig(DodoLive).DodoProductProYearly) {
				cents = 7900
			}

			fmt.Fprintf(w, `{"currency":"USD","recurring_breakup":{"subtotal":%d,"discount":0}}`, cents)

			return
		}

		hits++
		auth = req.Header.Get("Authorization")
		body = nil
		_ = json.NewDecoder(req.Body).Decode(&body)

		if req.Method != http.MethodPost || req.URL.Path != "/checkouts" {
			http.NotFound(w, req)

			return
		}

		_, _ = io.WriteString(w, `{"session_id":"cks_1","checkout_url":"https://test.checkout.dodopayments.com/session/cks_1"}`)
	}))
	defer srv.Close()

	for _, mode := range []string{DodoLive, DodoTest} {
		r := newBillingRig(t)
		r.b = NewBilling(r.repo, dodoConfig(mode), "https://health.example", r.clk.now, nil)
		r.b.dodoAPI = srv.URL

		owner := &Session{TeamID: r.team, Email: "ada@example.com", Role: store.RoleOwner}
		test := mode == DodoTest

		for _, yearly := range []bool{false, true} {
			to, err := r.b.Order(ctx, owner, Order{Provider: Dodo, Plan: Pro, Yearly: yearly, Test: test})
			if err != nil || to != "https://test.checkout.dodopayments.com/session/cks_1" {
				t.Fatalf("%s yearly=%v: Order = %q, %v", mode, yearly, to, err)
			}

			want := map[bool]string{false: "pdt_monthly", true: "pdt_yearly"}[yearly]
			cart := body["product_cart"].([]any)[0].(map[string]any)
			meta := body["metadata"].(map[string]any)

			if auth != "Bearer dodo-key" || cart["product_id"] != want || cart["quantity"] != 1.0 ||
				meta["team_id"] != fmt.Sprint(r.team) || meta["plan"] != "pro" ||
				body["customer"].(map[string]any)["email"] != "ada@example.com" ||
				body["return_url"] != "https://health.example/app/billing?msg=billing_ok" {
				t.Fatalf("%s yearly=%v: request auth %q body %v", mode, yearly, auth, body)
			}

			// The trial is the product's own: the checkout adds none, so
			// the two cannot add up.
			if _, ok := body["subscription_data"]; ok {
				t.Fatalf("%s yearly=%v: subscription_data = %v, want none", mode, yearly, body["subscription_data"])
			}
		}

		before := hits

		// Test mode opens only as a test order, and live mode never as one.
		if _, err := r.b.Order(ctx, owner, Order{Provider: Dodo, Plan: Pro, Test: !test}); err == nil {
			t.Errorf("%s: an order with Test=%v was opened", mode, !test)
		}

		if _, err := r.b.Order(ctx, owner, Order{Provider: Dodo, Plan: Team, Test: test}); err == nil {
			t.Errorf("%s: Team was sold through Dodo", mode)
		}

		member := &Session{TeamID: r.team, Email: "bob@example.com", Role: store.RoleMember}
		if _, err := r.b.Order(ctx, member, Order{Provider: Dodo, Plan: Pro, Test: test}); statusOf(err) != http.StatusForbidden {
			t.Errorf("%s: a member started a checkout: %v", mode, err)
		}

		if hits != before {
			t.Errorf("%s: a refused order reached Dodo", mode)
		}
	}

	// A yearly order where no yearly product is set is refused.
	cfg := dodoConfig(DodoLive)
	cfg.DodoProductProYearly = ""
	b := NewBilling(newFakeRepo(), cfg, "https://health.example", time.Now, nil)
	b.dodoAPI = srv.URL

	if _, err := b.Order(ctx, &Session{TeamID: 1, Role: store.RoleOwner}, Order{Provider: Dodo, Plan: Pro, Yearly: true}); err == nil {
		t.Error("a yearly order was opened with no yearly product")
	}
}

func (r *billingRig) dodo(t *testing.T, id string, event map[string]any) error {
	t.Helper()

	payload, _ := json.Marshal(event)
	ts := fmt.Sprint(r.clk.now().Unix())

	return r.b.HandleDodo(context.Background(), payload, id, ts, dodoSignature(id, ts, payload))
}

func (r *billingRig) dodoEvent(kind, status, product string, meta map[string]string) map[string]any {
	return map[string]any{
		"business_id": "bus_1", "type": kind, "timestamp": r.clk.now().Format(time.RFC3339),
		"data": map[string]any{
			"payload_type": "Subscription", "subscription_id": "sub_dodo_1", "status": status, "product_id": product,
			"next_billing_date": r.clk.now().Add(30 * 24 * time.Hour).Format(time.RFC3339),
			"metadata":          meta,
			"customer":          map[string]string{"customer_id": "cus_dodo_1", "email": "ada@example.com"},
		},
	}
}

func TestDodoWebhookSetsAndEndsThePlan(t *testing.T) {
	r := newBillingRig(t)
	r.b = NewBilling(r.repo, dodoConfig(DodoTest), "https://health.example", r.clk.now, nil)
	meta := map[string]string{"team_id": fmt.Sprint(r.team), "plan": "pro"}

	// Created but not paid: nothing changes.
	if err := r.dodo(t, "msg_0", r.dodoEvent("subscription.updated", "pending", "pdt_monthly", meta)); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("a pending subscription gave plan %q", got)
	}

	if err := r.dodo(t, "msg_1", r.dodoEvent("subscription.active", "active", "pdt_yearly", meta)); err != nil {
		t.Fatal(err)
	}

	sub := r.repo.subs[r.team]
	if got := r.repo.plan(r.team); got != "pro" || sub.Provider != Dodo || sub.ExternalID != "sub_dodo_1" ||
		sub.CustomerID != "cus_dodo_1" || sub.Status != "active" || !sub.CurrentPeriodEnd.Equal(r.clk.now().Add(30*24*time.Hour)) {
		t.Fatalf("after activation: plan %q, subscription %+v", got, sub)
	}

	// A replay is applied once: a plan moved by hand stays.
	_ = r.repo.SetTeamPlan(context.Background(), r.team, "enterprise")

	if err := r.dodo(t, "msg_1", r.dodoEvent("subscription.active", "active", "pdt_yearly", meta)); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "enterprise" {
		t.Fatalf("a replay moved the plan to %q", got)
	}

	_ = r.repo.SetTeamPlan(context.Background(), r.team, "pro")

	// Later events find the team through the stored subscription, without
	// metadata. A renewal that cannot be charged ends the plan.
	if err := r.dodo(t, "msg_2", r.dodoEvent("subscription.on_hold", "on_hold", "pdt_monthly", nil)); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("on hold: plan %q, want free", got)
	}

	if err := r.dodo(t, "msg_3", r.dodoEvent("subscription.active", "active", "pdt_monthly", nil)); err != nil {
		t.Fatal(err)
	}

	if err := r.dodo(t, "msg_4", r.dodoEvent("subscription.cancelled", "cancelled", "pdt_monthly", nil)); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("cancelled: plan %q, want free", got)
	}
}

func TestDodoWebhookNeverGuesses(t *testing.T) {
	r := newBillingRig(t)
	log := &logLines{}
	r.b = NewBilling(r.repo, dodoConfig(DodoLive), "https://health.example", r.clk.now, log)

	// A subscription event that cannot be applied is a failed delivery, not
	// a 200: Dodo retries it, and it is never recorded as done.
	for name, ev := range map[string]map[string]any{
		"no team":      r.dodoEvent("subscription.active", "active", "pdt_monthly", nil),
		"unknown team": r.dodoEvent("subscription.active", "active", "pdt_monthly", map[string]string{"team_id": "999"}),
		"unsold plan":  r.dodoEvent("subscription.active", "active", "pdt_other", map[string]string{"team_id": fmt.Sprint(r.team), "plan": "enterprise"}),
		"odd status":   r.dodoEvent("subscription.active", "trialing_forever", "pdt_monthly", map[string]string{"team_id": fmt.Sprint(r.team)}),
	} {
		if err := r.dodo(t, "msg_"+name, ev); statusOf(err) != http.StatusUnprocessableEntity {
			t.Errorf("%s: delivery = %v, want 422", name, err)
		}

		if got := r.repo.plan(r.team); got != "free" {
			t.Fatalf("%s: plan became %q", name, got)
		}
	}

	if len(r.repo.events) != 0 {
		t.Errorf("%d unapplied events were recorded as done", len(r.repo.events))
	}

	// A payment, refund or dispute is acknowledged: the subscription events
	// carry the change.
	if err := r.dodo(t, "msg_payment", r.dodoEvent("payment.succeeded", "succeeded", "pdt_monthly", map[string]string{"team_id": fmt.Sprint(r.team)})); err != nil {
		t.Errorf("payment event: not acknowledged: %v", err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("a payment event moved the plan to %q", got)
	}

	if !strings.Contains(log.text(), "names no known team") {
		t.Errorf("an unmatched subscription was not logged: %v", log.text())
	}

	// A bad signature, or no Dodo settings at all, changes nothing.
	payload, _ := json.Marshal(r.dodoEvent("subscription.active", "active", "pdt_monthly", map[string]string{"team_id": fmt.Sprint(r.team)}))
	ts := fmt.Sprint(r.clk.now().Unix())

	if err := r.b.HandleDodo(context.Background(), payload, "msg_x", ts, "v1,AAAA"); !errors.Is(err, ErrBadSignature) {
		t.Errorf("bad signature: %v", err)
	}

	off := NewBilling(r.repo, BillingConfig{}, "https://health.example", r.clk.now, nil)
	if err := off.HandleDodo(context.Background(), payload, "msg_x", ts, dodoSignature("msg_x", ts, payload)); !errors.Is(err, ErrBadSignature) {
		t.Errorf("without settings: %v", err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("plan became %q", got)
	}
}

// The first delivery of a Dodo activation that fails is released, so Dodo's
// retry of the same event makes the team Pro. Before the provider columns
// took "dodo", the first delivery failed and the retry was answered 200 as
// a duplicate, with the team left on Free.
func TestADodoActivationThatFailsIsAppliedOnTheRetry(t *testing.T) {
	r := newBillingRig(t)
	cfg := dodoConfig(DodoTest)
	meta := map[string]string{"team_id": fmt.Sprint(r.team), "plan": "pro"}
	ev := r.dodoEvent("subscription.active", "active", "pdt_monthly", meta)

	r.b = NewBilling(brokenBilling{r.repo, "UpsertSubscription"}, cfg, "https://health.example", r.clk.now, nil)

	if err := r.dodo(t, "msg_1", ev); !errors.Is(err, errDown) {
		t.Fatalf("first delivery = %v, want the storage error", err)
	}

	if len(r.repo.events) != 0 || r.repo.plan(r.team) != "free" {
		t.Fatalf("after the failure: %d events kept, plan %q", len(r.repo.events), r.repo.plan(r.team))
	}

	r.b = NewBilling(r.repo, cfg, "https://health.example", r.clk.now, nil)

	if err := r.dodo(t, "msg_1", ev); err != nil {
		t.Fatalf("the retry = %v", err)
	}

	if got, sub := r.repo.plan(r.team), r.repo.subs[r.team]; got != "pro" || sub.Provider != Dodo {
		t.Fatalf("after the retry: plan %q, subscription %+v", got, sub)
	}

	// A subscription event that was not applied is retried too: once the
	// team exists to match, the same event is applied.
	r2 := newBillingRig(t)
	r2.b = NewBilling(r2.repo, cfg, "https://health.example", r2.clk.now, nil)
	lost := r2.dodoEvent("subscription.active", "active", "pdt_monthly", map[string]string{"team_id": "999"})

	if err := r2.dodo(t, "msg_9", lost); statusOf(err) != http.StatusUnprocessableEntity {
		t.Fatalf("an unmatched activation = %v, want 422", err)
	}

	fixed := r2.dodoEvent("subscription.active", "active", "pdt_monthly", map[string]string{"team_id": fmt.Sprint(r2.team)})
	if err := r2.dodo(t, "msg_9", fixed); err != nil || r2.repo.plan(r2.team) != "pro" {
		t.Fatalf("the redelivery = %v, plan %q", err, r2.repo.plan(r2.team))
	}
}

func TestDodoPortal(t *testing.T) {
	ctx := context.Background()

	var (
		auth, path, ret string
		hits            int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits++
		auth, path, ret = req.Header.Get("Authorization"), req.URL.Path, req.URL.Query().Get("return_url")

		if req.Method != http.MethodPost {
			http.NotFound(w, req)

			return
		}

		_, _ = io.WriteString(w, `{"link":"https://customer.dodopayments.com/session/abc"}`)
	}))
	defer srv.Close()

	r := newBillingRig(t)
	r.b = NewBilling(r.repo, dodoConfig(DodoLive), "https://health.example", r.clk.now, nil)
	r.b.dodoAPI = srv.URL

	owner := &Session{TeamID: r.team, Email: "ada@example.com", Role: store.RoleOwner}

	// No subscription yet: nothing to manage, and Dodo is not asked.
	if _, err := r.b.Portal(ctx, owner); statusOf(err) != http.StatusBadRequest || hits != 0 {
		t.Fatalf("Portal with no subscription = %v after %d calls", err, hits)
	}

	if err := r.dodo(t, "evt_portal", r.dodoEvent("subscription.active", "active", "pdt_monthly",
		map[string]string{"team_id": fmt.Sprint(r.team), "plan": "pro"})); err != nil {
		t.Fatal(err)
	}

	sub, ok, _ := r.repo.SubscriptionByTeam(ctx, r.team)
	if !ok || !r.b.ManagesSubscription(sub) {
		t.Fatalf("subscription %+v cannot be managed", sub)
	}

	member := &Session{TeamID: r.team, Email: "bob@example.com", Role: store.RoleMember}
	if _, err := r.b.Portal(ctx, member); statusOf(err) != http.StatusForbidden || hits != 0 {
		t.Fatalf("a member opened the portal: %v", err)
	}

	to, err := r.b.Portal(ctx, owner)
	if err != nil || to != "https://customer.dodopayments.com/session/abc" {
		t.Fatalf("Portal = %q, %v", to, err)
	}

	if auth != "Bearer dodo-key" || path != "/customers/cus_dodo_1/customer-portal/session" || ret != "https://health.example/app/billing" {
		t.Fatalf("request auth %q path %q return %q", auth, path, ret)
	}

	// A subscription paid some other way is not sent to Dodo.
	sub.Provider = "stripe"
	if r.b.ManagesSubscription(sub) {
		t.Error("a Stripe subscription would open Dodo's portal")
	}
}

// Every status of Dodo's subscription (SubscriptionStatus in their API) is
// known, and does to the plan what their documents say of access: active and
// past_due keep it, on hold and paused revoke it until it is active again.
func TestI65EveryDodoStatusIsApplied(t *testing.T) {
	for status, want := range map[string]string{
		"pending": "pro", // says nothing yet: the plan stays as it is
		"active":  "pro", "past_due": "pro",
		"on_hold": "free", "paused": "free", "cancelled": "free", "failed": "free", "expired": "free",
	} {
		r := newBillingRig(t)
		r.b = NewBilling(r.repo, dodoConfig(DodoLive), "https://health.example", r.clk.now, nil)
		meta := map[string]string{"team_id": fmt.Sprint(r.team), "plan": "pro"}

		if err := r.dodo(t, "msg_1", r.dodoEvent("subscription.active", "active", "pdt_monthly", meta)); err != nil {
			t.Fatal(err)
		}

		if err := r.dodo(t, "msg_2", r.dodoEvent("subscription.updated", status, "pdt_monthly", meta)); err != nil {
			t.Errorf("%s: delivery = %v", status, err)
		}

		if got := r.repo.plan(r.team); got != want {
			t.Errorf("%s: plan %q, want %q", status, got, want)
		}
	}
}

// Cancelled at the end of the period: the plan stays, the subscription keeps
// that it ends, and it forgets it when the buyer takes it back or it is over.
func TestI66ACancellationAtThePeriodsEndIsKept(t *testing.T) {
	r := newBillingRig(t)
	r.b = NewBilling(r.repo, dodoConfig(DodoLive), "https://health.example", r.clk.now, nil)
	meta := map[string]string{"team_id": fmt.Sprint(r.team), "plan": "pro"}

	for i, c := range []struct {
		status          string
		cancelling      bool
		plan            string
		kept            bool
		statusWord, say string
	}{
		{"active", false, "pro", false, "Active", ""},
		{"active", true, "pro", true, "Cancelled", "Cancelled. Pro stays until "},
		{"active", false, "pro", false, "Active", ""},
		{"active", true, "pro", true, "Cancelled", "and you are not charged again."},
		// A payment that is owed is still tried: "not charged again" would
		// not be true.
		{"past_due", true, "pro", true, "Payment failed", "Pro stays on for now, and Dodo Payments tries again."},
		{"cancelled", true, "free", false, "Ended", ""},
	} {
		ev := r.dodoEvent("subscription.updated", c.status, "pdt_monthly", meta)
		ev["data"].(map[string]any)["cancel_at_next_billing_date"] = c.cancelling

		if err := r.dodo(t, fmt.Sprintf("msg_%d", i), ev); err != nil {
			t.Fatal(err)
		}

		sub := r.repo.subs[r.team]
		if got := r.repo.plan(r.team); got != c.plan || sub.CancelAtPeriodEnd != c.kept {
			t.Errorf("step %d: plan %q, cancelled at the end %v; want %q, %v", i, got, sub.CancelAtPeriodEnd, c.plan, c.kept)
		}

		if v := viewSubscription(&Session{}, sub); v.Status != c.statusWord || !strings.Contains(v.Note, c.say) || (c.say == "") != (v.Note == "") {
			t.Errorf("step %d reads %+v, want %q and %q", i, v, c.statusWord, c.say)
		}
	}
}

// A deleted account's subscription ends at Dodo after the team is gone. That
// is taken as done; one that is paid for is not, since someone pays for
// nothing.
func TestI67AnEndedSubscriptionOfAGoneTeamIsAcknowledged(t *testing.T) {
	r := newBillingRig(t)
	r.b = NewBilling(r.repo, dodoConfig(DodoLive), "https://health.example", r.clk.now, nil)
	gone := map[string]string{"team_id": "999", "plan": "pro"}

	for _, status := range []string{"cancelled", "expired", "failed", "on_hold", "paused"} {
		if err := r.dodo(t, "msg_"+status, r.dodoEvent("subscription.updated", status, "pdt_monthly", gone)); err != nil {
			t.Errorf("%s: delivery = %v, want it taken", status, err)
		}
	}

	for _, status := range []string{"active", "past_due", "pending"} {
		if err := r.dodo(t, "msg_"+status, r.dodoEvent("subscription.updated", status, "pdt_monthly", gone)); statusOf(err) != http.StatusUnprocessableEntity {
			t.Errorf("%s: delivery = %v, want 422", status, err)
		}
	}

	if len(r.repo.subs) != 0 {
		t.Errorf("stored for no team: %+v", r.repo.subs)
	}
}

// Dodo goes on collecting on a subscription on hold, and a paused one can be
// resumed: a second one beside it would be a second bill.
func TestI68NoSecondCheckoutWhileASubscriptionCanComeBack(t *testing.T) {
	var asked int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		_, _ = io.WriteString(w, `{"checkout_url":"https://checkout.dodopayments.com/session/1","currency":"USD","recurring_breakup":{"subtotal":900,"discount":0}}`)
	}))
	defer srv.Close()

	for status, refused := range map[string]bool{
		"active": true, "past_due": true, "on_hold": true, "paused": true, "cancelled": false, "expired": false, "failed": false,
	} {
		r := newBillingRig(t)
		r.b = NewBilling(r.repo, dodoConfig(DodoLive), "https://health.example", r.clk.now, nil)
		r.b.dodoAPI = srv.URL
		asked = 0

		meta := map[string]string{"team_id": fmt.Sprint(r.team), "plan": "pro"}
		if err := r.dodo(t, "msg_1", r.dodoEvent("subscription.updated", status, "pdt_monthly", meta)); err != nil {
			t.Fatal(err)
		}

		_, err := r.b.Order(context.Background(), &Session{TeamID: r.team, Role: store.RoleOwner}, Order{Plan: Pro})
		if (err != nil) != refused || (asked == 0) != refused {
			t.Errorf("%s: a new checkout = %v after %d calls to Dodo, want refused %v", status, err, asked, refused)
		}
	}
}
