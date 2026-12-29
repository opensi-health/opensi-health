package account

// The whole life of a paid plan through the real handlers, against a fake
// Dodo: checkout, signed webhooks, Pro, the portal, cancellation, the end of
// the paid period and Free again. Nothing here reaches a payment provider.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
)

type fakeCall struct {
	line string // "METHOD path"
	body []byte
}

type paidFlow struct {
	*handlerRig
	cookie string
	s      *Session

	mu    sync.Mutex
	calls []fakeCall // each request to the fake
	msg   int
	// cancelledAtDodo is what a read of the subscription answers.
	cancelledAtDodo bool
	// dodoState is the status it answers ("" is active), readFails makes the
	// read fail, and beforeRead runs while the question is open.
	dodoState  string
	readFails  bool
	beforeRead func()
}

func newPaidFlow(t *testing.T) *paidFlow {
	t.Helper()

	f := &paidFlow{handlerRig: newHandlerRig(t, "https://health.example")}

	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)

		f.mu.Lock()
		f.calls = append(f.calls, fakeCall{req.Method + " " + req.URL.Path, body})
		f.mu.Unlock()

		if req.Header.Get("Authorization") != "Bearer dodo-key" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		switch {
		case req.URL.Path == "/checkouts/preview":
			cents := 900
			if bytes.Contains(body, []byte(dodoConfig(DodoLive).DodoProductProYearly)) {
				cents = 7900
			}

			fmt.Fprintf(w, `{"currency":"USD","recurring_breakup":{"subtotal":%d,"discount":0}}`, cents)
		case req.URL.Path == "/checkouts":
			_, _ = io.WriteString(w, `{"session_id":"cks_1","checkout_url":"https://checkout.dodo.invalid/cks_1"}`)
		case strings.HasSuffix(req.URL.Path, "/customer-portal/session"):
			_, _ = io.WriteString(w, `{"link":"https://portal.dodo.invalid/abc"}`)
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/subscriptions/"):
			if f.readFails {
				w.WriteHeader(http.StatusBadGateway)

				return
			}

			if f.beforeRead != nil {
				f.beforeRead()
			}

			status := cmp.Or(f.dodoState, "active")
			fmt.Fprintf(w, `{"status":%q,"cancel_at_next_billing_date":%t}`, status, f.cancelledAtDodo)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(fake.Close)

	d := f.h.d
	d.Billing = dodoConfig(DodoLive)
	f.h = NewHandlers(d)
	f.h.Billing.dodoAPI = fake.URL
	f.h.Probes.SetProbers(map[string]probe.Prober{
		catalog.KindHTTP: &fakeProber{getenv: f.h.Probes.getenv}, "llm.openai": &fakeProber{getenv: f.h.Probes.getenv},
	})
	f.cookie, f.s = f.signIn("ada@example.com")

	return f
}

// send delivers one signed webhook to the handler. next is days from now to
// the next billing date.
func (f *paidFlow) send(id, kind, status, sub string, next int, extra ...string) error {
	f.t.Helper()

	data := map[string]any{
		"payload_type": "Subscription", "subscription_id": sub, "status": status, "product_id": "pdt_monthly",
		"next_billing_date": f.clk.now().Add(time.Duration(next) * 24 * time.Hour).Format(time.RFC3339),
		"metadata":          map[string]string{"team_id": fmt.Sprint(f.s.TeamID), "plan": "pro"},
		"customer":          map[string]string{"customer_id": "cus_1"},
	}

	for _, flag := range extra {
		data[flag] = true
	}

	body, _ := json.Marshal(map[string]any{"type": kind, "timestamp": f.clk.now().Format(time.RFC3339), "data": data})

	return f.deliver(id, body, strconv.FormatInt(f.clk.now().Unix(), 10), "")
}

// deliver posts a body; with sig "" it is signed correctly.
func (f *paidFlow) deliver(id string, body []byte, ts, sig string) error {
	if sig == "" {
		sig = dodoSignature(id, ts, body)
	}

	ex := exchange("", nil)
	ex.Body = body
	ex.Header.Set("webhook-id", id)
	ex.Header.Set("webhook-timestamp", ts)
	ex.Header.Set("webhook-signature", sig)

	_, err := f.req(f.h.DodoWebhook, ex, "")

	return err
}

func (f *paidFlow) ok(kind, status string, next int) {
	f.t.Helper()
	f.msg++

	if err := f.send(fmt.Sprintf("msg_%d", f.msg), kind, status, "sub_1", next); err != nil {
		f.t.Fatalf("%s (%s): %v", kind, status, err)
	}
}

// plan reads the team's plan as the next request of the owner sees it.
func (f *paidFlow) plan() Plan {
	f.t.Helper()

	s, err := f.h.Auth.Lookup(context.Background(), f.cookie)
	if err != nil {
		f.t.Fatal(err)
	}

	f.s = s

	return s.Plan
}

func (f *paidFlow) checkout(period string) (any, error) {
	ex := exchange(f.cookie, nil)
	ex.Query = url.Values{"plan": {"pro"}, "period": {period}}

	return f.req(f.h.Checkout, ex, "")
}

func TestPaidPlanFromCheckoutToFreeAgain(t *testing.T) {
	f := newPaidFlow(t)

	// The pricing page's link names no provider.
	for _, period := range []string{"", "year"} {
		out, err := f.checkout(period)
		if err != nil {
			t.Fatal(err)
		}

		if got := location(t, out); got != "https://checkout.dodo.invalid/cks_1" {
			t.Fatalf("checkout %q went to %s", period, got)
		}
	}

	if f.plan() != Free {
		t.Fatal("opening a checkout changed the plan")
	}

	// Before each checkout Dodo is asked for the price.
	opened := slices.DeleteFunc(slices.Clone(f.calls), func(c fakeCall) bool { return c.line == "POST /checkouts/preview" })
	if len(opened) != 2 || len(f.calls) != 4 {
		t.Fatalf("%d requests to Dodo, %d of them checkouts, want 4 and 2", len(f.calls), len(opened))
	}

	f.calls = opened

	for i, product := range []string{"pdt_monthly", "pdt_yearly"} {
		var sent struct {
			Cart []struct {
				Product string `json:"product_id"`
			} `json:"product_cart"`
			Metadata map[string]string `json:"metadata"`
			Cancel   string            `json:"cancel_url"`
		}

		if err := json.Unmarshal(f.calls[i].body, &sent); err != nil || f.calls[i].line != "POST /checkouts" || len(sent.Cart) != 1 ||
			sent.Cart[0].Product != product || sent.Metadata["team_id"] != fmt.Sprint(f.s.TeamID) || sent.Metadata["plan"] != "pro" {
			t.Errorf("checkout %d: %s %s", i, f.calls[i].line, f.calls[i].body)
		}

		// Cancelled, Billing opens on the period that was being bought.
		if end := []string{"msg=billing_cancel", "msg=billing_cancel&period=year"}[i]; !strings.HasSuffix(sent.Cancel, "/app/billing?"+end) {
			t.Errorf("checkout %d comes back to %q", i, sent.Cancel)
		}
	}

	// A forged or an old delivery changes nothing and is answered 400.
	body := []byte(`{"type":"subscription.active","data":{"subscription_id":"sub_1","status":"active","product_id":"pdt_monthly",` +
		`"metadata":{"team_id":"` + fmt.Sprint(f.s.TeamID) + `"}}}`)
	now := strconv.FormatInt(f.clk.now().Unix(), 10)
	old := strconv.FormatInt(f.clk.now().Add(-time.Hour).Unix(), 10)

	for name, err := range map[string]error{
		"forged": f.deliver("msg_bad", body, now, "v1,AAAA"),
		"old":    f.deliver("msg_old", body, old, ""),
	} {
		if statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s delivery: %v, want 400", name, err)
		}
	}

	if f.plan() != Free {
		t.Fatal("a refused delivery changed the plan")
	}

	f.ok("subscription.active", "active", 30)

	if f.plan() != Pro {
		t.Fatalf("after activation: %s", f.plan())
	}

	// Pro: no second checkout, and the portal opens.
	out, err := f.checkout("")
	if !strings.Contains(html(t, out), "already has an active subscription") {
		t.Fatalf("a second checkout: %T %v", out, err)
	}

	page := f.pages(f.cookie, "/app/billing")
	if !strings.Contains(page, "Manage subscription") {
		t.Error("the Billing page of a paying owner has no Manage subscription")
	}

	out, err = f.req(f.h.BillingPortal, exchange(f.cookie, url.Values{"csrf": {f.s.CSRF}}), "")
	if err != nil || location(t, out) != "https://portal.dodo.invalid/abc" {
		t.Fatalf("portal: %v %v", out, err)
	}

	if got := f.calls[len(f.calls)-1].line; got != "POST /customers/cus_1/customer-portal/session" {
		t.Errorf("the portal asked %s", got)
	}

	// Cancelled at the next billing date: Dodo keeps the subscription active
	// until then, and so does the plan.
	if err := f.send("msg_scheduled", "subscription.updated", "active", "sub_1", 30, "cancel_at_next_billing_date"); err != nil {
		t.Fatal(err)
	}

	if f.plan() != Pro {
		t.Fatal("a scheduled cancellation ended the plan early")
	}

	// The period ends.
	f.clk.add(30 * 24 * time.Hour)
	f.cookie, f.s = f.signIn("ada@example.com") // the session has expired by now
	f.ok("subscription.cancelled", "cancelled", 0)

	if f.plan() != Free {
		t.Fatalf("after the cancellation: %s", f.plan())
	}

	// The same delivery again changes nothing and is accepted.
	sets := f.repo.planSets
	if err := f.send(fmt.Sprintf("msg_%d", f.msg), "subscription.cancelled", "cancelled", "sub_1", 0); err != nil || f.repo.planSets != sets {
		t.Errorf("a duplicate: %v, %d plan writes", err, f.repo.planSets-sets)
	}

	// Buying again works, and a late event of the old subscription does not
	// end the new one.
	out, err = f.checkout("")
	if err != nil || location(t, out) != "https://checkout.dodo.invalid/cks_1" {
		t.Fatalf("buying again: %v %v", out, err)
	}

	if err := f.send("msg_new", "subscription.active", "active", "sub_2", 30); err != nil {
		t.Fatal(err)
	}

	if err := f.send("msg_late", "subscription.expired", "expired", "sub_1", 0); err != nil {
		t.Fatal(err)
	}

	if f.plan() != Pro {
		t.Fatalf("an old subscription's expiry ended the new plan: %s", f.plan())
	}
}

func TestEveryDodoEndStatusGivesFree(t *testing.T) {
	for _, status := range []string{"on_hold", "paused", "cancelled", "failed", "expired"} {
		f := newPaidFlow(t)
		f.ok("subscription.active", "active", 30)
		f.ok("subscription."+status, status, 30)

		if got := f.plan(); got != Free {
			t.Errorf("%s: plan %s, want free", status, got)
		}

		if status == "on_hold" || status == "paused" {
			back := map[string]string{"on_hold": "subscription.active", "paused": "subscription.unpaused"}[status]
			f.ok(back, "active", 30)

			if got := f.plan(); got != Pro {
				t.Errorf("active again after %s: plan %s", status, got)
			}
		}
	}
}

// Dodo's grace period (docs.dodopayments.com/features/subscription#grace-period)
// sends subscription.past_due with status "past_due": the buyer keeps access.
func TestDodoPastDueIsAccepted(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.active", "active", 30)

	if err := f.send("msg_due", "subscription.past_due", "past_due", "sub_1", 30); err != nil {
		t.Errorf("a subscription.past_due delivery was refused: %v", err)
	}

	if f.plan() != Pro {
		t.Error("past_due ended the plan during the grace period")
	}
}

// downgraded is a team that used Pro (five alerts, one check) and is on Free.
func downgraded(t *testing.T) (f *paidFlow, token, key string) {
	t.Helper()

	f = newPaidFlow(t)
	f.ok("subscription.active", "active", 30)

	for id := uint32(7); id < 12; id++ {
		f.alerts.rules = append(f.alerts.rules, store.AlertRule{ID: uint64(id), TeamID: f.s.TeamID, ServiceID: id, Kind: store.RuleStatus})
	}

	token, err := f.h.Probes.CreateReported(context.Background(), f.s.TeamID, Pro,
		ProbeInput{Name: "nightly-summary-check", Kind: "llm.openai", Model: "gpt-x", ServiceID: 7})
	if err != nil {
		t.Fatal(err)
	}

	if key, err = f.h.Keys.Create(context.Background(), f.s.TeamID, Pro, "ci"); err != nil {
		t.Fatal(err)
	}

	f.ok("subscription.cancelled", "cancelled", 0)

	if f.plan() != Free {
		t.Fatalf("plan %s", f.plan())
	}

	return f, token, key
}

func TestAfterADowngradeTheLimitsHold(t *testing.T) {
	f, token, key := downgraded(t)

	for position := 1; position <= 5; position++ {
		if got := AlertActive(Free, position); got != (position <= 3) {
			t.Errorf("alert %d active = %v", position, got)
		}
	}

	ex := exchange("", nil)
	ex.Header.Set("Authorization", "Bearer "+token)
	ex.Body = []byte(`{"status":200,"latency_ms":812,"error":""}`)

	if _, err := f.req(f.h.CheckReport, ex, ""); statusOf(err) != http.StatusForbidden {
		t.Errorf("a report of a check beyond the plan: %v, want 403", err)
	}

	// No new key can be made, and a call with the one made on Pro is refused.
	if _, err := f.h.Keys.Create(context.Background(), f.s.TeamID, Free, "ci"); err == nil {
		t.Error("Free made an API key")
	}

	team, plan, err := f.h.Keys.Authenticate(context.Background(), key)
	if err != nil || team != f.s.TeamID || plan != Free {
		t.Fatalf("the Pro key is team %d on %s (%v)", team, plan, err)
	}

	if f.h.Keys.Allow(team, plan) {
		t.Error("a call with the Pro key is allowed on Free")
	}
}

var (
	tableRow = regexp.MustCompile(`(?s)<tr.*?</tr>`)
	htmlTag  = regexp.MustCompile(`<[^>]*>`)
	notSent  = regexp.MustCompile(`(?i)paused|inactive|not sending|not sent|no alerts? sent|beyond your plan|over the limit`)
)

// The team's alerts are Services 7 to 11, oldest first: Free sends the first
// three, so the rows of Service 10 and Service 11 must say they are not sent.
func TestAfterADowngradeTheAlertsPageMarksWhatIsNotSent(t *testing.T) {
	f, _, _ := downgraded(t)
	page := f.pages(f.cookie, "/app/alerts")

	rows := map[string]bool{} // service -> its row says it is not sent

	for _, row := range tableRow.FindAllString(page, -1) {
		text := htmlTag.ReplaceAllString(row, " ")
		for _, name := range []string{"OpenAI", "Status Only", "Service 9", "Service 10", "Service 11"} {
			if strings.Contains(text, name) {
				rows[name] = notSent.MatchString(text)
			}
		}
	}

	if len(rows) != 5 {
		t.Fatalf("the table has rows for %v, want all 5 alerts", rows)
	}

	var unmarked []string

	for name, marked := range rows {
		beyond := name == "Service 10" || name == "Service 11"

		switch {
		case beyond && !marked:
			unmarked = append(unmarked, name)
		case !beyond && marked:
			t.Errorf("%s still fires but is marked as not sent", name)
		}
	}

	if len(unmarked) > 0 {
		slices.Sort(unmarked)
		t.Errorf("alerts beyond the plan (%v) are not marked as not sent", unmarked)
	}

	if strings.Contains(page, "Your alerts cover 3 of 3 services") {
		t.Errorf("the Alerts page says %q to a team with 5 alerts, 3 of them sent", "Your alerts cover 3 of 3 services")
	}
}

func TestAfterADowngradeTheOverviewCountIsTrue(t *testing.T) {
	f, _, _ := downgraded(t)
	page := f.pages(f.cookie, "/app")

	m := regexp.MustCompile(`(?s)Services with an alert</span><span class="v">(\d+) <small>of (\d+)</small>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("the Overview has no watched count")
	}

	watched, _ := strconv.Atoi(m[1])
	limit, _ := strconv.Atoi(m[2])

	if watched > limit {
		t.Errorf("the Overview counts \"%d of %d\" services; only those whose alerts are sent count", watched, limit)
	}
}

func TestAfterADowngradeTheChecksCanStillBeSeen(t *testing.T) {
	f, _, _ := downgraded(t)
	page := f.pages(f.cookie, "/app/checks")

	if !strings.Contains(page, "nightly-summary-check") {
		t.Error("after a downgrade the Your own calls page does not list the team's check")
	}
}

// The words the pages use for cancelling are the ones the Billing page shows.
func TestBillingPageStatesHowToCancel(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.active", "active", 30)

	page := f.pages(f.cookie, "/app/billing")
	for _, want := range []string{"<dt>Payments by</dt><dd>Dodo Payments</dd>", "Manage subscription", "After you cancel you keep the plan to the end of what you paid for.", CancelWords} {
		if !strings.Contains(page, want) {
			t.Errorf("the Billing page does not say %q", want)
		}
	}
}
