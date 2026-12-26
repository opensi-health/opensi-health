package account

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

const (
	whStripe   = "whsec_test_stripe"
	whRazorpay = "whsec_test_razorpay"
)

func stripeHeader(payload []byte, secret string, at time.Time) string {
	ts := fmt.Sprint(at.Unix())

	return "t=" + ts + ",v1=" + hex.EncodeToString(sign(secret, []byte(ts), []byte("."), payload))
}

func TestVerifyStripe(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	payload := []byte(`{"id":"evt_1","type":"x"}`)
	good := stripeHeader(payload, whStripe, now)

	if err := VerifyStripe(payload, good, whStripe, now); err != nil {
		t.Fatalf("good signature refused: %v", err)
	}

	// A header computed outside this code (openssl dgst -sha256 -hmac over
	// `1800000000.{"id":"evt_1","type":"x"}`), so the scheme is pinned and
	// not merely self-consistent.
	const external = "t=1800000000,v1=b93ac60a763afaf88e26ebf259ae150456e10c17948f722b40157ad9cf8d22c1"
	if good != external {
		t.Fatalf("header = %s, want %s", good, external)
	}

	if err := VerifyStripe(payload, external, whStripe, now); err != nil {
		t.Fatalf("externally computed signature refused: %v", err)
	}

	// Stripe sends several v1 values while a secret is being rolled.
	rolled := "t=1800000000,v1=" + strings.Repeat("00", 32) + "," + strings.SplitN(good, ",", 2)[1]
	if err := VerifyStripe(payload, rolled, whStripe, now); err != nil {
		t.Fatalf("second v1 not accepted: %v", err)
	}

	bad := map[string]struct {
		payload []byte
		header  string
		secret  string
		now     time.Time
	}{
		"tampered payload":  {[]byte(`{"id":"evt_1","type":"y"}`), good, whStripe, now},
		"wrong secret":      {payload, good, "whsec_other", now},
		"empty secret":      {payload, stripeHeader(payload, "", now), "", now},
		"stale by 5m01s":    {payload, good, whStripe, now.Add(5*time.Minute + time.Second)},
		"from the future":   {payload, good, whStripe, now.Add(-5*time.Minute - time.Second)},
		"timestamp swapped": {payload, strings.Replace(good, "t=1800000000", "t=1800000001", 1), whStripe, now},
		"no v1":             {payload, "t=1800000000", whStripe, now},
		"v0 only":           {payload, strings.Replace(good, "v1=", "v0=", 1), whStripe, now},
		"no timestamp":      {payload, strings.SplitN(good, ",", 2)[1], whStripe, now},
		"empty header":      {payload, "", whStripe, now},
		"not hex":           {payload, "t=1800000000,v1=zzzz", whStripe, now},
	}

	for name, c := range bad {
		if err := VerifyStripe(c.payload, c.header, c.secret, c.now); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: got %v, want ErrBadSignature", name, err)
		}
	}

	// Exactly at the tolerance is still accepted.
	if err := VerifyStripe(payload, good, whStripe, now.Add(5*time.Minute)); err != nil {
		t.Errorf("signature exactly 5m old refused: %v", err)
	}
}

func TestVerifyRazorpay(t *testing.T) {
	payload := []byte(`{"event":"subscription.activated"}`)
	good := hex.EncodeToString(sign(whRazorpay, payload))

	if err := VerifyRazorpay(payload, good, whRazorpay); err != nil {
		t.Fatalf("good signature refused: %v", err)
	}

	for name, c := range map[string][3]string{
		"tampered body": {`{"event":"subscription.cancelled"}`, good, whRazorpay},
		"wrong secret":  {string(payload), good, "other"},
		"empty secret":  {string(payload), hex.EncodeToString(sign("", payload)), ""},
		"empty sig":     {string(payload), "", whRazorpay},
		"not hex":       {string(payload), "zz", whRazorpay},
		"truncated":     {string(payload), good[:32], whRazorpay},
	} {
		if err := VerifyRazorpay([]byte(c[0]), c[1], c[2]); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: got %v, want ErrBadSignature", name, err)
		}
	}
}

type billingRig struct {
	repo *fakeRepo
	clk  *clock
	b    *Billing
	team uint64
}

func newBillingRig(t *testing.T) *billingRig {
	t.Helper()

	r := &billingRig{repo: newFakeRepo(), clk: newClock()}

	owner, _ := r.repo.CreateUser(context.Background(), "ada@example.com", "", "", r.clk.now())
	r.team, _ = r.repo.CreateTeam(context.Background(), "Ada's team", owner, r.clk.now())

	r.b = NewBilling(r.repo, BillingConfig{
		StripeSecretKey: "sk_test", StripeWebhookSecret: whStripe, StripePricePro: "price_pro", StripePriceTeam: "price_team",
		RazorpayKeyID: "rzp_id", RazorpayKeySecret: "rzp_secret", RazorpayWebhookSecret: whRazorpay,
		RazorpayPlanPro: "plan_pro", RazorpayPlanTeam: "plan_team",
	}, "https://health.example", r.clk.now, nil)

	return r
}

func (r *billingRig) stripe(t *testing.T, event map[string]any) error {
	t.Helper()

	payload, _ := json.Marshal(event)

	return r.b.HandleStripe(context.Background(), payload, stripeHeader(payload, whStripe, r.clk.now()))
}

func (r *billingRig) subscriptionEvent(id, kind, status, price string) map[string]any {
	return map[string]any{
		"id": id, "type": kind,
		"data": map[string]any{"object": map[string]any{
			"id": "sub_1", "customer": "cus_1", "status": status, "current_period_end": r.clk.now().Add(30 * 24 * time.Hour).Unix(),
			"metadata": map[string]string{"team_id": fmt.Sprint(r.team), "plan": "pro"},
			"items":    map[string]any{"data": []any{map[string]any{"price": map[string]string{"id": price}}}},
		}},
	}
}

func TestStripeWebhookSetsThePlan(t *testing.T) {
	r := newBillingRig(t)

	if err := r.stripe(t, r.subscriptionEvent("evt_1", "customer.subscription.created", "active", "price_pro")); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "pro" {
		t.Fatalf("plan = %q, want pro", got)
	}

	sub := r.repo.subs[r.team]
	if sub.Provider != Stripe || sub.ExternalID != "sub_1" || sub.CustomerID != "cus_1" || sub.Status != "active" || sub.Plan != "pro" {
		t.Fatalf("subscription = %+v", sub)
	}

	if !sub.CurrentPeriodEnd.Equal(r.clk.now().Add(30 * 24 * time.Hour)) {
		t.Fatalf("period end = %v", sub.CurrentPeriodEnd)
	}

	// The price on the subscription wins over the metadata: an upgrade made
	// in Stripe moves the team to Team.
	if err := r.stripe(t, r.subscriptionEvent("evt_2", "customer.subscription.updated", "active", "price_team")); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "team" {
		t.Fatalf("plan after upgrade = %q, want team", got)
	}
}

func TestStripeWebhookIsIdempotent(t *testing.T) {
	r := newBillingRig(t)
	ev := r.subscriptionEvent("evt_1", "customer.subscription.created", "active", "price_pro")

	if err := r.stripe(t, ev); err != nil {
		t.Fatal(err)
	}

	// The team is moved by hand; a replay of evt_1 must not move it back.
	_ = r.repo.SetTeamPlan(context.Background(), r.team, "enterprise")
	sets := r.repo.planSets

	for i := 0; i < 3; i++ {
		if err := r.stripe(t, ev); err != nil {
			t.Fatalf("duplicate delivery %d was not acknowledged: %v", i+1, err)
		}
	}

	if r.repo.planSets != sets || r.repo.plan(r.team) != "enterprise" {
		t.Fatalf("a duplicate event was processed: plan %q, %d writes since", r.repo.plan(r.team), r.repo.planSets-sets)
	}
}

func TestBadSignatureChangesNothing(t *testing.T) {
	r := newBillingRig(t)
	payload, _ := json.Marshal(r.subscriptionEvent("evt_1", "customer.subscription.created", "active", "price_pro"))
	ctx := context.Background()

	if err := r.b.HandleStripe(ctx, payload, stripeHeader(payload, "whsec_forged", r.clk.now())); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("got %v, want ErrBadSignature", err)
	}

	stale := stripeHeader(payload, whStripe, r.clk.now().Add(-10*time.Minute))
	if err := r.b.HandleStripe(ctx, payload, stale); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("replayed old request: got %v, want ErrBadSignature", err)
	}

	if err := r.b.HandleRazorpay(ctx, payload, "00", "evt"); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("razorpay: got %v, want ErrBadSignature", err)
	}

	if r.repo.plan(r.team) != "free" || len(r.repo.subs) != 0 || len(r.repo.events) != 0 {
		t.Fatalf("a forged webhook changed state: plan %q, %d subs, %d events",
			r.repo.plan(r.team), len(r.repo.subs), len(r.repo.events))
	}
}

// Without a webhook secret every webhook is refused: an unset secret must
// not mean "accept anything signed with the empty key".
func TestWebhookRefusedWithoutSecret(t *testing.T) {
	r := newBillingRig(t)
	r.b = NewBilling(r.repo, BillingConfig{}, "https://health.example", r.clk.now, nil)

	payload, _ := json.Marshal(r.subscriptionEvent("evt_1", "customer.subscription.created", "active", "price_pro"))

	if err := r.b.HandleStripe(context.Background(), payload, stripeHeader(payload, "", r.clk.now())); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("stripe: %v", err)
	}

	sig := hex.EncodeToString(sign("", payload))
	if err := r.b.HandleRazorpay(context.Background(), payload, sig, "e"); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("razorpay: %v", err)
	}

	if r.repo.plan(r.team) != "free" {
		t.Fatal("plan changed")
	}
}

func TestCancellationReturnsTheTeamToFree(t *testing.T) {
	r := newBillingRig(t)

	_ = r.stripe(t, r.subscriptionEvent("evt_1", "customer.subscription.created", "active", "price_pro"))

	// A late payment keeps the plan.
	_ = r.stripe(t, r.subscriptionEvent("evt_2", "customer.subscription.updated", "past_due", "price_pro"))
	if got := r.repo.plan(r.team); got != "pro" {
		t.Fatalf("past_due: plan = %q, want pro", got)
	}

	if err := r.stripe(t, r.subscriptionEvent("evt_3", "customer.subscription.deleted", "canceled", "price_pro")); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("after cancellation plan = %q, want free", got)
	}

	if sub := r.repo.subs[r.team]; sub.Status != "canceled" || sub.Plan != "pro" {
		t.Fatalf("subscription = %+v", sub)
	}
}

// A webhook must never grant a plan we do not sell, and never touch a team
// that does not exist.
func TestWebhookCannotGrantUnsoldPlans(t *testing.T) {
	r := newBillingRig(t)

	ev := r.subscriptionEvent("evt_1", "customer.subscription.created", "active", "price_unknown")
	ev["data"].(map[string]any)["object"].(map[string]any)["metadata"] = map[string]string{
		"team_id": fmt.Sprint(r.team), "plan": "enterprise",
	}

	if err := r.stripe(t, ev); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("plan = %q; an unknown price with plan=enterprise metadata was honoured", got)
	}

	ghost := r.subscriptionEvent("evt_2", "customer.subscription.created", "active", "price_pro")
	ghost["data"].(map[string]any)["object"].(map[string]any)["metadata"] = map[string]string{"team_id": "999999"}

	if err := r.stripe(t, ghost); err != nil {
		t.Fatal(err)
	}

	if len(r.repo.subs) != 0 {
		t.Fatal("a subscription was written for a team that does not exist")
	}
}

// If applying an event fails, the event is released so the provider's retry
// is processed instead of being acknowledged as a duplicate.
func TestFailedWebhookIsRetried(t *testing.T) {
	r := newBillingRig(t)
	ev := r.subscriptionEvent("evt_1", "customer.subscription.created", "active", "price_pro")

	r.repo.failPlan = true

	if err := r.stripe(t, ev); err == nil {
		t.Fatal("a failed write was reported as success")
	}

	if len(r.repo.events) != 0 {
		t.Fatal("the failed event is still recorded; its retry would be dropped")
	}

	r.repo.failPlan = false

	if err := r.stripe(t, ev); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "pro" {
		t.Fatalf("plan after retry = %q, want pro", got)
	}
}

func TestCheckoutSessionCompleted(t *testing.T) {
	r := newBillingRig(t)

	session := func(id, paid string) map[string]any {
		return map[string]any{"id": id, "type": "checkout.session.completed", "data": map[string]any{"object": map[string]any{
			"client_reference_id": fmt.Sprint(r.team), "subscription": "sub_9", "customer": "cus_9",
			"payment_status": paid, "metadata": map[string]string{"team_id": fmt.Sprint(r.team), "plan": "team"},
		}}}
	}

	// Not paid yet: recorded, but no plan.
	if err := r.stripe(t, session("evt_1", "unpaid")); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("unpaid checkout gave plan %q", got)
	}

	if err := r.stripe(t, session("evt_2", "paid")); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "team" {
		t.Fatalf("plan = %q, want team", got)
	}
}

func TestRazorpayWebhook(t *testing.T) {
	r := newBillingRig(t)
	ctx := context.Background()

	event := func(kind, status string, notes any) []byte {
		b, _ := json.Marshal(map[string]any{"event": kind, "payload": map[string]any{"subscription": map[string]any{
			"entity": map[string]any{
				"id": "sub_rzp", "plan_id": "plan_team", "customer_id": "cust_1", "status": status,
				"current_end": r.clk.now().Add(30 * 24 * time.Hour).Unix(), "notes": notes,
			},
		}}})

		return b
	}

	send := func(payload []byte, id string) error {
		return r.b.HandleRazorpay(ctx, payload, hex.EncodeToString(sign(whRazorpay, payload)), id)
	}

	activated := event("subscription.activated", "active", map[string]string{"team_id": fmt.Sprint(r.team)})

	if err := send(activated, "evt_a"); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "team" {
		t.Fatalf("plan = %q, want team", got)
	}

	// Duplicate by header ID.
	sets := r.repo.planSets
	if err := send(activated, "evt_a"); err != nil || r.repo.planSets != sets {
		t.Fatalf("duplicate: err %v, %d extra writes", err, r.repo.planSets-sets)
	}

	// Without the header, the body identifies the event.
	charged := event("subscription.charged", "active", []any{})
	if err := send(charged, ""); err != nil {
		t.Fatal(err)
	}

	sets = r.repo.planSets
	if err := send(charged, ""); err != nil || r.repo.planSets != sets {
		t.Fatalf("duplicate without an event ID: err %v, %d extra writes", err, r.repo.planSets-sets)
	}

	// Razorpay sends notes as [] when empty; the team is found by the
	// subscription ID.
	if err := send(event("subscription.cancelled", "cancelled", []any{}), "evt_c"); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("after cancellation plan = %q, want free", got)
	}

	// The event ID header is not covered by the signature. A captured
	// "activated" body sent again under a new ID must not bring the plan back.
	if err := send(activated, "evt_replayed"); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("after a replayed activation plan = %q, want free", got)
	}
}

func TestCheckout(t *testing.T) {
	r := newBillingRig(t)
	ctx := context.Background()

	var (
		form url.Values
		auth string
		body map[string]any
	)

	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_ = req.ParseForm()
		form = req.PostForm
		auth, _, _ = req.BasicAuth()

		_, _ = io.WriteString(w, `{"url":"https://checkout.stripe.com/c/pay/cs_test_1"}`)
	}))
	defer stripeSrv.Close()

	rzpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_ = json.NewDecoder(req.Body).Decode(&body)

		_, _ = io.WriteString(w, `{"id":"sub_1","short_url":"https://rzp.io/i/abc"}`)
	}))
	defer rzpSrv.Close()

	r.b.stripeAPI, r.b.razorpayAPI = stripeSrv.URL, rzpSrv.URL

	owner := &Session{TeamID: r.team, Email: "ada@example.com", Role: store.RoleOwner}

	to, err := r.b.Checkout(ctx, owner, Stripe, Pro)
	if err != nil || to != "https://checkout.stripe.com/c/pay/cs_test_1" {
		t.Fatalf("Checkout = %q, %v", to, err)
	}

	team := fmt.Sprint(r.team)
	if auth != "sk_test" || form.Get("mode") != "subscription" || form.Get("line_items[0][price]") != "price_pro" ||
		form.Get("client_reference_id") != team || form.Get("subscription_data[metadata][team_id]") != team ||
		form.Get("metadata[plan]") != "pro" || form.Get("customer_email") != "ada@example.com" {
		t.Fatalf("stripe request: auth %q form %v", auth, form)
	}

	to, err = r.b.Checkout(ctx, owner, Razorpay, Team)
	if err != nil || to != "https://rzp.io/i/abc" {
		t.Fatalf("razorpay Checkout = %q, %v", to, err)
	}

	if body["plan_id"] != "plan_team" || body["notes"].(map[string]any)["team_id"] != team {
		t.Fatalf("razorpay request: %v", body)
	}

	// Refusals.
	if _, err := r.b.Checkout(ctx, owner, Stripe, Enterprise); err == nil {
		t.Error("Enterprise was sold through checkout")
	}

	if _, err := r.b.Checkout(ctx, owner, Stripe, Free); err == nil {
		t.Error("Free was sold through checkout")
	}

	if _, err := r.b.Checkout(ctx, owner, "paypal", Pro); err == nil {
		t.Error("an unknown provider was accepted")
	}

	member := &Session{TeamID: r.team, Email: "bob@example.com", Role: store.RoleMember}
	if _, err := r.b.Checkout(ctx, member, Stripe, Pro); statusOf(err) != http.StatusForbidden {
		t.Errorf("a member started a checkout: %v", err)
	}

	// A team that already pays cannot start a second subscription.
	_ = r.repo.UpsertSubscription(ctx, store.Subscription{TeamID: r.team, Provider: Stripe, ExternalID: "sub_1", Status: "active"})

	if _, err := r.b.Checkout(ctx, owner, Stripe, Team); err == nil {
		t.Error("a second subscription was started")
	}
}

func TestBillingNotConfigured(t *testing.T) {
	b := NewBilling(newFakeRepo(), BillingConfig{}, "https://health.example", time.Now, nil)

	if b.Configured() || len(b.Providers()) != 0 {
		t.Fatal("billing reports configured with no keys")
	}

	_, err := b.Checkout(context.Background(), &Session{Role: store.RoleOwner}, Stripe, Pro)
	if !errors.Is(err, ErrBillingOff) || err.Error() != "Pro is not on sale yet. Join the waitlist and we email you when it is." {
		t.Fatalf("got %v", err)
	}

	// A key without any price is still not configured.
	b = NewBilling(newFakeRepo(), BillingConfig{StripeSecretKey: "sk"}, "", time.Now, nil)
	if b.Configured() {
		t.Fatal("a secret key with no price counts as configured")
	}
}

// A provider answering with a non-https URL must not become a redirect.
func TestCheckoutURLMustBeHTTPS(t *testing.T) {
	for _, u := range []string{"", "javascript:alert(1)", "http://checkout.stripe.com/x", "//evil.example"} {
		if _, err := checkoutURL(u); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
}

// A team has one subscription row, but a provider can hold a second, dead
// subscription for it: a first checkout whose card was declined leaves an
// incomplete subscription that Stripe expires a day later. The end of that
// one must neither end the plan the team pays for nor replace its row.
func TestEndOfAnotherSubscriptionKeepsThePaidPlan(t *testing.T) {
	r := newBillingRig(t)

	event := func(evt, sub, kind, status string) map[string]any {
		ev := r.subscriptionEvent(evt, kind, status, "price_pro")
		ev["data"].(map[string]any)["object"].(map[string]any)["id"] = sub

		return ev
	}

	for _, ev := range []map[string]any{
		event("evt_1", "sub_failed", "customer.subscription.created", "incomplete"),
		event("evt_2", "sub_paid", "customer.subscription.created", "active"),
	} {
		if err := r.stripe(t, ev); err != nil {
			t.Fatal(err)
		}
	}

	if got := r.repo.plan(r.team); got != "pro" {
		t.Fatalf("plan = %q, want pro", got)
	}

	for i, c := range []struct{ kind, status string }{
		{"customer.subscription.updated", "incomplete_expired"},
		{"customer.subscription.deleted", "canceled"},
		{"customer.subscription.updated", "incomplete"},
	} {
		if err := r.stripe(t, event(fmt.Sprintf("evt_dead_%d", i), "sub_failed", c.kind, c.status)); err != nil {
			t.Fatalf("%s/%s: %v", c.kind, c.status, err)
		}

		if got := r.repo.plan(r.team); got != "pro" {
			t.Fatalf("%s/%s of another subscription set the plan to %q", c.kind, c.status, got)
		}

		if sub := r.repo.subs[r.team]; sub.ExternalID != "sub_paid" || sub.Status != "active" {
			t.Fatalf("%s/%s of another subscription replaced the paid one: %+v", c.kind, c.status, sub)
		}
	}

	// The same holds across providers.
	payload, _ := json.Marshal(map[string]any{"event": "subscription.cancelled", "payload": map[string]any{
		"subscription": map[string]any{"entity": map[string]any{
			"id": "sub_rzp_dead", "plan_id": "plan_pro", "status": "cancelled",
			"notes": map[string]string{"team_id": fmt.Sprint(r.team)},
		}},
	}})

	if err := r.b.HandleRazorpay(context.Background(), payload, hex.EncodeToString(sign(whRazorpay, payload)), "evt_rzp"); err != nil {
		t.Fatal(err)
	}

	if got, sub := r.repo.plan(r.team), r.repo.subs[r.team]; got != "pro" || sub.ExternalID != "sub_paid" {
		t.Fatalf("a Razorpay cancellation ended a Stripe subscription: plan %q, %+v", got, sub)
	}

	// The paid subscription's own end still returns the team to Free.
	if err := r.stripe(t, event("evt_end", "sub_paid", "customer.subscription.deleted", "canceled")); err != nil {
		t.Fatal(err)
	}

	if got := r.repo.plan(r.team); got != "free" {
		t.Fatalf("after the paid subscription ended plan = %q, want free", got)
	}

	// With nothing paid left, a new subscription takes the row.
	if err := r.stripe(t, event("evt_new", "sub_next", "customer.subscription.created", "active")); err != nil {
		t.Fatal(err)
	}

	if got, sub := r.repo.plan(r.team), r.repo.subs[r.team]; got != "pro" || sub.ExternalID != "sub_next" {
		t.Fatalf("a new subscription after the end: plan %q, %+v", got, sub)
	}
}

// brokenBilling fails the call named in fail.
type brokenBilling struct {
	BillingRepo
	fail string
}

func (b brokenBilling) InsertBillingEvent(ctx context.Context, provider, id string, now time.Time) (bool, error) {
	if b.fail == "InsertBillingEvent" {
		return false, errDown
	}

	return b.BillingRepo.InsertBillingEvent(ctx, provider, id, now)
}

func (b brokenBilling) UpsertSubscription(ctx context.Context, sub store.Subscription) error {
	if b.fail == "UpsertSubscription" {
		return errDown
	}

	return b.BillingRepo.UpsertSubscription(ctx, sub)
}

func (b brokenBilling) SubscriptionByTeam(ctx context.Context, teamID uint64) (store.Subscription, bool, error) {
	if b.fail == "SubscriptionByTeam" {
		return store.Subscription{}, false, errDown
	}

	return b.BillingRepo.SubscriptionByTeam(ctx, teamID)
}

func (b brokenBilling) SubscriptionByExternal(ctx context.Context, provider, id string) (store.Subscription, bool, error) {
	if b.fail == "SubscriptionByExternal" {
		return store.Subscription{}, false, errDown
	}

	return b.BillingRepo.SubscriptionByExternal(ctx, provider, id)
}

func (b brokenBilling) TeamByID(ctx context.Context, teamID uint64) (store.Team, bool, error) {
	if b.fail == "TeamByID" {
		return store.Team{}, false, errDown
	}

	return b.BillingRepo.TeamByID(ctx, teamID)
}

func (b brokenBilling) DeleteBillingEvent(ctx context.Context, provider, id string) error {
	if b.fail == "DeleteBillingEvent+SetTeamPlan" {
		return errDown
	}

	return b.BillingRepo.DeleteBillingEvent(ctx, provider, id)
}

func (b brokenBilling) SetTeamPlan(ctx context.Context, teamID uint64, plan string) error {
	if b.fail == "DeleteBillingEvent+SetTeamPlan" {
		return errDown
	}

	return b.BillingRepo.SetTeamPlan(ctx, teamID, plan)
}

// Whatever fails while an event is applied, the delivery is an error and the
// event is released, so the provider's retry is processed.
func TestWebhookStorageFailuresAreRetried(t *testing.T) {
	for _, fail := range []string{"InsertBillingEvent", "SubscriptionByExternal", "TeamByID", "UpsertSubscription", "SubscriptionByTeam"} {
		r := newBillingRig(t)
		cfg := r.b.cfg

		// An ended event reads the team's current subscription first.
		status, kind := "active", "customer.subscription.created"
		if fail == "SubscriptionByTeam" {
			status, kind = "canceled", "customer.subscription.deleted"
		}

		ev := r.subscriptionEvent("evt_1", kind, status, "price_pro")

		r.b = NewBilling(brokenBilling{r.repo, fail}, cfg, "https://health.example", r.clk.now, nil)

		if err := r.stripe(t, ev); !errors.Is(err, errDown) {
			t.Errorf("%s fails: delivery = %v", fail, err)
		}

		if len(r.repo.events) != 0 || r.repo.plan(r.team) != "free" {
			t.Errorf("%s fails: %d events kept, plan %q", fail, len(r.repo.events), r.repo.plan(r.team))
		}

		r.b = NewBilling(r.repo, cfg, "https://health.example", r.clk.now, nil)

		if err := r.stripe(t, ev); err != nil || len(r.repo.events) != 1 {
			t.Errorf("%s: the retry = %v, %d events", fail, err, len(r.repo.events))
		}
	}

	// If even the release fails the delivery is still an error, and it is logged.
	r := newBillingRig(t)
	log := &captureLog{}
	r.b = NewBilling(brokenBilling{r.repo, "DeleteBillingEvent+SetTeamPlan"}, r.b.cfg, "https://health.example", r.clk.now, log)

	if err := r.stripe(t, r.subscriptionEvent("evt_1", "customer.subscription.created", "active", "price_pro")); !errors.Is(err, errDown) {
		t.Fatalf("delivery = %v", err)
	}

	if !strings.Contains(log.text(), "evt_1") {
		t.Fatalf("an event that could not be released was not logged: %q", log.text())
	}
}

func TestStripeSubscriptionDetails(t *testing.T) {
	r := newBillingRig(t)
	end := r.clk.now().Add(30 * 24 * time.Hour).Truncate(time.Second)

	// The newer API puts the period end on the item, and sends the customer
	// expanded; a second signature in the header is a secret being rotated.
	ev := r.subscriptionEvent("evt_1", "customer.subscription.created", "trialing", "price_team")
	obj := ev["data"].(map[string]any)["object"].(map[string]any)
	obj["customer"] = map[string]any{"id": "cus_expanded", "email": "ada@example.com"}
	obj["current_period_end"] = 0
	obj["items"] = map[string]any{"data": []any{map[string]any{"price": map[string]string{"id": "price_team"}, "current_period_end": end.Unix()}}}

	payload, _ := json.Marshal(ev)
	header := stripeHeader(payload, "whsec_old", r.clk.now()) + ",v1=" + hex.EncodeToString(sign(whStripe, []byte(fmt.Sprint(r.clk.now().Unix())), []byte("."), payload))

	if err := r.b.HandleStripe(context.Background(), payload, header); err != nil {
		t.Fatal(err)
	}

	sub, ok, err := r.b.Subscription(context.Background(), r.team)
	if err != nil || !ok || sub.CustomerID != "cus_expanded" || !sub.CurrentPeriodEnd.Equal(end) || sub.Plan != "team" || sub.Status != "trialing" {
		t.Fatalf("subscription = %+v, %v, %v", sub, ok, err)
	}

	if r.repo.plan(r.team) != "team" {
		t.Fatalf("a trial gave plan %q", r.repo.plan(r.team))
	}

	// A later event without a customer keeps the one we know, and one with an
	// unknown price keeps the plan that was bought.
	ev = r.subscriptionEvent("evt_2", "customer.subscription.updated", "active", "price_renamed")
	obj = ev["data"].(map[string]any)["object"].(map[string]any)
	obj["customer"], obj["metadata"] = nil, map[string]string{}

	if err := r.stripe(t, ev); err != nil {
		t.Fatal(err)
	}

	if sub := r.repo.subs[r.team]; sub.CustomerID != "cus_expanded" || sub.Plan != "team" || r.repo.plan(r.team) != "team" {
		t.Fatalf("after an event with no customer and an unknown price: %+v, plan %q", sub, r.repo.plan(r.team))
	}

	if _, ok, err := r.b.Subscription(context.Background(), 999); ok || err != nil {
		t.Fatalf("subscription of a team without one: %v, %v", ok, err)
	}

	for raw, want := range map[string]string{`"cus_1"`: "cus_1", `{"id":"cus_2","name":"x"}`: "cus_2", `null`: "", `42`: "", ``: "", `{"name":"x"}`: ""} {
		if got := jsonID(json.RawMessage(raw)); got != want {
			t.Errorf("jsonID(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestStatusesThatPayAndEnd(t *testing.T) {
	for status, want := range map[string][2]bool{
		"active": {true, false}, "trialing": {true, false}, "past_due": {true, false}, "pending": {true, false},
		"canceled": {false, true}, "cancelled": {false, true}, "unpaid": {false, true}, "incomplete_expired": {false, true},
		"completed": {false, true}, "expired": {false, true}, "halted": {false, true}, "paused": {false, true},
		"incomplete": {false, false}, "created": {false, false}, "authenticated": {false, false}, "": {false, false}, "ACTIVE": {false, false},
	} {
		if paying(status) != want[0] || ended(status) != want[1] {
			t.Errorf("%q: paying %v, ended %v; want %v", status, paying(status), ended(status), want)
		}
	}

	// A status that is neither leaves the team's plan as it is, whichever it was.
	for _, plan := range []string{"free", "team"} {
		r := newBillingRig(t)
		_ = r.repo.SetTeamPlan(context.Background(), r.team, plan)

		if err := r.stripe(t, r.subscriptionEvent("evt_1", "customer.subscription.updated", "incomplete", "price_pro")); err != nil {
			t.Fatal(err)
		}

		if got := r.repo.plan(r.team); got != plan {
			t.Errorf("an incomplete subscription moved %s to %q", plan, got)
		}
	}
}

func TestCheckoutFailures(t *testing.T) {
	r := newBillingRig(t)
	owner := &Session{TeamID: r.team, Email: "ada@example.com", Role: store.RoleOwner}

	var hits int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++

		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"description":"key rzp_secret is wrong for ada@example.com"}}`)
	}))
	defer srv.Close()

	r.b.stripeAPI, r.b.razorpayAPI = srv.URL, srv.URL

	for _, provider := range []string{Stripe, Razorpay} {
		_, err := r.b.Checkout(context.Background(), owner, provider, Pro)
		if err == nil || strings.Contains(err.Error(), "ada@example.com") || strings.Contains(err.Error(), "rzp_secret") || !strings.Contains(err.Error(), "401") {
			t.Errorf("%s refusing the request: %v", provider, err)
		}
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	before := hits

	for _, provider := range []string{Stripe, Razorpay} {
		if _, err := r.b.Checkout(cancelled, owner, provider, Pro); !errors.Is(err, context.Canceled) {
			t.Errorf("%s with a cancelled request: %v", provider, err)
		}
	}

	if hits != before {
		t.Fatal("a cancelled checkout reached the provider")
	}

	broken := NewBilling(brokenBilling{r.repo, "SubscriptionByTeam"}, r.b.cfg, "https://health.example", r.clk.now, nil)
	if _, err := broken.Checkout(context.Background(), owner, Stripe, Pro); !errors.Is(err, errDown) {
		t.Fatalf("checkout when the subscription cannot be read: %v", err)
	}

	// Each provider offers only the plans it has a price for.
	partial := NewBilling(r.repo, BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro", RazorpayKeyID: "id", RazorpayPlanTeam: "plan_team"},
		"https://health.example", r.clk.now, nil)

	if got := partial.Providers(); !reflect.DeepEqual(got, []string{Stripe}) {
		t.Fatalf("providers = %v; Razorpay has no key secret", got)
	}

	if !partial.Offers(Stripe, Pro) || partial.Offers(Stripe, Team) || partial.Offers(Razorpay, Team) || partial.Offers("paypal", Pro) {
		t.Fatal("Offers does not follow the configured prices")
	}
}
