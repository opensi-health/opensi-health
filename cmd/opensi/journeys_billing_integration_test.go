//go:build integration

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/notify"
)

// A Dodo event as their documents describe it: the envelope, and in data the
// whole subscription in its latest state. Nothing here was sent by Dodo.
type dodoEvent struct {
	id, kind, status string
	sub              string // "" is the journey's one subscription
	team             uint64
	product          string    // "" is Pro by the month
	next             time.Time // next_billing_date
	cancelling       bool      // cancel_at_next_billing_date
	sentAt           time.Time // zero: now, on the app's clock
	key              string    // "": the right one
}

const journeySub = "sub_journey"

func (e dodoEvent) body(now time.Time) string {
	if e.sub == "" {
		e.sub = journeySub
	}

	if e.product == "" {
		e.product = dodoMonthly
	}

	data := map[string]any{
		"payload_type": "Subscription", "subscription_id": e.sub, "status": e.status, "product_id": e.product, "quantity": 1,
		"currency": "USD", "recurring_pre_tax_amount": 900, "tax_inclusive": false, "trial_period_days": 0,
		"payment_frequency_count": 1, "payment_frequency_interval": "Month", "subscription_period_count": 20, "subscription_period_interval": "Year",
		"created_at": now.Format(time.RFC3339Nano), "previous_billing_date": now.Format(time.RFC3339Nano), "next_billing_date": e.next.Format(time.RFC3339Nano),
		"cancel_at_next_billing_date": e.cancelling, "cancelled_at": nil, "on_demand": false, "addons": []any{}, "meters": []any{},
		"customer": map[string]any{"customer_id": "cus_journey", "email": "ada@acme.example", "name": "Ada"},
		"metadata": map[string]string{"team_id": strconv.FormatUint(e.team, 10), "plan": "pro"},
	}

	if e.status == "past_due" {
		data["past_due_ends_at"] = now.Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
	}

	raw, _ := json.Marshal(map[string]any{
		"business_id": "bus_journey", "type": e.kind, "timestamp": now.Format(time.RFC3339Nano), "data": data,
	})

	return string(raw)
}

// dodo posts a signed event and returns the answer. The signature is made
// here, from the Standard Webhooks rule: "v1," and the base64 HMAC-SHA256,
// under the decoded secret, of the ID, a dot, the time, a dot and the body.
func (j *journey) dodo(e dodoEvent) (int, string) {
	j.t.Helper()

	at := e.sentAt
	if at.IsZero() {
		at = j.clock()
	}

	if e.key == "" {
		e.key = dodoSecret
	}

	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(e.key, "whsec_"))
	if err != nil {
		j.t.Fatal(err)
	}

	body, ts := e.body(j.clock()), strconv.FormatInt(at.Unix(), 10)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(e.id + "." + ts + "." + body))

	req, err := http.NewRequest(http.MethodPost, j.base+"/webhooks/dodo", strings.NewReader(body))
	if err != nil {
		j.t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", e.id)
	req.Header.Set("webhook-timestamp", ts)
	req.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(m.Sum(nil)))

	return j.do(req)
}

// takes posts an event that has to be answered 200.
func (j *journey) takes(e dodoEvent) {
	j.t.Helper()

	if code, body := j.dodo(e); code != http.StatusOK {
		j.t.Fatalf("%s with status %s answered %d: %s", e.kind, e.status, code, body)
	}
}

// do sends a request that is no browser's.
func (j *journey) do(req *http.Request) (int, string) {
	j.t.Helper()

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		j.t.Fatal(err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, string(raw)
}

// The life of a subscription, one Dodo event after the other, and what the
// Billing page says at each step.
func TestJourneyASubscription(t *testing.T) {
	j := startJourney(t)

	const day = 24 * time.Hour

	b := j.signUp("ada@acme.example")
	team := j.teamOf("ada@acme.example")

	billing := func() *browser { return b.open("/app/billing").at("/app/billing").answered(http.StatusOK) }

	billing().sees("You are on the Free plan.").lacks("Subscription")

	// "Upgrade to Pro" leads to Dodo's checkout, with the team in it, and
	// changes nothing until Dodo says that it was paid.
	b.follow("Upgrade to Pro")

	if b.url.Host != "checkout.dodopayments.com" {
		t.Fatalf("Upgrade to Pro leads to %s", b.url)
	}

	// Dodo is asked for the price first, and then for the checkout.
	calls := j.outside.host("live.dodopayments.com").all()
	if len(calls) != 2 || calls[0].Path != "/checkouts/preview" {
		t.Fatalf("Dodo got %+v, want the price and the checkout", calls)
	}

	asked := calls[1]
	if asked.Path != "/checkouts" || !strings.Contains(asked.Body, fmt.Sprintf(`"team_id":"%d"`, team)) || !strings.Contains(asked.Body, dodoMonthly) {
		t.Errorf("the checkout asked for is %s %s", asked.Path, asked.Body)
	}

	b.open("/app/billing?msg=billing_ok").sees("Your plan updates as soon as the payment is confirmed.", "You are on the Free plan.")

	// What is not Dodo's is refused, and changes nothing.
	first := j.clock().Add(30 * day)
	paid := dodoEvent{id: "msg_1", kind: "subscription.active", status: "active", team: team, next: first}

	forged := paid
	forged.key = "whsec_" + base64.StdEncoding.EncodeToString([]byte("someone else's secret"))

	old := paid
	old.sentAt = j.clock().Add(-6 * time.Minute)

	for name, e := range map[string]dodoEvent{"a bad signature": forged, "an old timestamp": old} {
		if code, _ := j.dodo(e); code != http.StatusBadRequest {
			t.Errorf("%s answered %d, want 400", name, code)
		}
	}

	billing().sees("You are on the Free plan.")

	// Paid.
	j.takes(paid)
	billing().sees("You are on the Pro plan.", "Active", "Next payment 21 Jan 2027", "Manage subscription").lacks("Upgrade to Pro", "Cancelled.")
	billing().sees("Payments by Dodo Payments")

	// A second checkout would be a second bill.
	b.open("/app/billing/checkout?plan=pro").answered(http.StatusBadRequest).sees("This team already has an active subscription.")

	// The card is changed and the plan cancelled on Dodo's own pages.
	billing().form("/app/billing/portal").press("Manage subscription")

	if b.url.Host != "customer.dodopayments.com" {
		t.Errorf("Manage subscription leads to %s", b.url)
	}

	// Renewed. A month on, the session of the first day has ended too.
	j.wait(30 * day)

	b = j.signUp("ada@acme.example")

	second := first.Add(31 * day)
	renewed := dodoEvent{id: "msg_2", kind: "subscription.renewed", status: "active", team: team, next: second}
	j.takes(renewed)
	billing().sees("You are on the Pro plan.", "Next payment 21 Feb 2027")

	// Dodo sends an event again when it did not hear the answer. The second
	// delivery is taken and does nothing, also when it comes late.
	j.takes(dodoEvent{id: "msg_1", kind: "subscription.active", status: "active", team: team, next: first})
	billing().sees("Next payment 21 Feb 2027")

	if n := j.count(`SELECT COUNT(*) FROM billing_events`); n != 2 {
		t.Errorf("%d events kept, want 2", n)
	}

	// Cancelled at the end of the period: Pro stays, and the page says until
	// when and that no money is taken. Taken back, it says neither.
	cancelling := dodoEvent{id: "msg_3", kind: "subscription.updated", status: "active", team: team, next: second, cancelling: true}
	j.takes(cancelling)
	billing().sees("You are on the Pro plan.", "Pro stays until 21 Feb 2027, and you are not charged again.").lacks("Next payment")

	j.takes(dodoEvent{id: "msg_4", kind: "subscription.updated", status: "active", team: team, next: second})
	billing().sees("Next payment 21 Feb 2027").lacks("Cancelled.")

	cancelling.id = "msg_5"
	j.takes(cancelling)
	billing().sees("Pro stays until 21 Feb 2027")

	// The period ends.
	j.wait(31 * day)

	b = j.signUp("ada@acme.example")
	j.takes(dodoEvent{id: "msg_6", kind: "subscription.cancelled", status: "cancelled", team: team, next: second, cancelling: true})
	billing().sees("You are on the Free plan.", "Ended", "Upgrade to Pro", "Your past payments are on Dodo Payments. You are not charged again.").lacks("Pro stays", "Next payment", "Change the card", `id="pays"`)

	// Bought again: a new subscription takes the place of the old one, and a
	// late word about the old one does not end it.
	third := j.clock().Add(365 * day)
	again := dodoEvent{id: "msg_7", kind: "subscription.active", status: "active", team: team, next: third, sub: "sub_second", product: dodoYearly}
	j.takes(again)
	billing().sees("You are on the Pro plan.", "Next payment 21 Feb 2028").lacks("Cancelled.")

	j.takes(dodoEvent{id: "msg_8", kind: "subscription.expired", status: "expired", team: team, next: second})
	billing().sees("You are on the Pro plan.", "Next payment 21 Feb 2028")

	// A renewal that is not paid. With a grace period set at Dodo the
	// customer keeps the plan while Dodo tries again; without, or when that
	// runs out, the team is on Free until it is paid.
	step := func(id, status string) *browser {
		t.Helper()

		j.takes(dodoEvent{id: id, kind: "subscription." + status, status: status, team: team, next: third, sub: "sub_second", product: dodoYearly})

		return billing()
	}

	const late = "The last payment failed"

	step("msg_9", "past_due").sees("You are on the Pro plan.", "Payment failed", "Pro stays on for now, and Dodo Payments tries again.").lacks("Next payment")
	step("msg_10", "on_hold").sees("You are on the Free plan.", "On hold", late, "Pay with a working payment method under Manage subscription to get Pro back.", "Manage subscription").
		lacks("Next payment", "Upgrade to Pro")

	// A new checkout now would bill twice: Dodo still collects on this one.
	b.open("/app/billing/checkout?plan=pro").answered(http.StatusBadRequest).sees("This team's subscription is on hold, because the last payment failed.")

	step("msg_11", "active").sees("You are on the Pro plan.", "Next payment 21 Feb 2028").lacks(late)
	step("msg_12", "paused").sees("You are on the Free plan.", "Paused", "The subscription is paused.").lacks("Upgrade to Pro")
	step("msg_13", "active").sees("You are on the Pro plan.")
	step("msg_14", "expired").sees("You are on the Free plan.", "Ended", "Upgrade to Pro")

	// Each change of plan is in the activity, once.
	if n := j.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'billing.plan_changed'`); n != 8 {
		t.Errorf("%d changes of plan recorded, want 8", n)
	}
}

// An event about a team that is not there: one that is paid for is answered
// 422, so that Dodo keeps it and shows it as failed; one that pays for
// nothing is done with, since an account can be deleted.
func TestJourneyAnEventOfAnUnknownTeam(t *testing.T) {
	j := startJourney(t)

	next := j.clock().Add(30 * 24 * time.Hour)

	for i, c := range []struct {
		status string
		want   int
	}{
		{"active", 422}, {"past_due", 422}, {"pending", 422},
		{"cancelled", 200}, {"expired", 200}, {"on_hold", 200}, {"paused", 200}, {"failed", 200},
		{"a status we do not know", 422},
	} {
		e := dodoEvent{id: fmt.Sprintf("msg_%d", i), kind: "subscription.updated", status: c.status, team: 999, next: next}

		// The second delivery gets the same answer.
		for range 2 {
			if code, body := j.dodo(e); code != c.want {
				t.Errorf("%s of a team that is not there answered %d, want %d: %s", c.status, code, c.want, body)
			}
		}
	}

	if n := j.count(`SELECT COUNT(*) FROM subscriptions`); n != 0 {
		t.Errorf("%d subscriptions stored for no team", n)
	}

	// Once the team is there, the paid event is applied when it comes again.
	b := j.signUp("ada@acme.example")
	j.takes(dodoEvent{id: "msg_0", kind: "subscription.updated", status: "active", team: j.teamOf("ada@acme.example"), next: next})
	b.open("/app/billing").sees("You are on the Pro plan.")
}

// Everything Pro adds stops when Pro ends, and is all there when it is back:
// the checks, the keys, the alerts past the third service, instant email and
// drift alerts.
func TestJourneyADowngradeStopsProAndKeepsEverything(t *testing.T) {
	j := startJourney(t)
	o := j.outside

	const ada = "ada@acme.example"

	b := j.signUp(ada)
	team := j.teamOf(ada)
	next := j.clock().Add(30 * 24 * time.Hour)

	plan := func(id, status string) {
		t.Helper()
		j.takes(dodoEvent{id: id, kind: "subscription." + status, status: status, team: team, next: next})
	}

	// On Free none of it can be had.
	b.open("/app/checks").sees("Upgrade to Pro")
	b.forge("/app/probes", map[string][]string{"name": {"x"}, "kind": {"llm.openai"}, "model": {"m"}}).answered(http.StatusForbidden).sees("Checks of your own calls are part of Pro, not of Free.")
	b.forge("/app/keys", map[string][]string{"name": {"x"}}).answered(http.StatusForbidden)

	plan("msg_1", "active")

	// Five services, a check of each kind, a key, a webhook.
	services := []string{"openai", "anthropic", "cursor", "openrouter", "github"}
	for _, s := range services {
		j.addAlert(b, s).sees("Alert added.")
	}

	hook := o.host(hookHost)
	j.addHook(b, hookURL)

	provider := o.host("llm.acme.example")
	provider.answers(always(http.StatusOK, modelAnswer))

	b.open("/app/checks").form("/app/probes").fill("name", "Chat in production").fill("kind", "llm.openai").fill("model", "acme-small").
		fill("base_url", "https://llm.acme.example/v1").fill("key", "sk-acme-secret").fill("every_s", "60").press("Add check").
		sees("Check added.").lacks("sk-acme-secret")

	b.open("/app/checks").form("/app/checks").fill("name", "Batch job").fill("service", "openai").fill("model", "acme-large").press("Add check").
		sees("is added.")
	token := b.part("reveal-value")

	b.open("/app/keys").form("/app/keys").fill("name", "CI").press("Create key").sees("API key created.")
	key := b.part("reveal-value")

	j.exec(`INSERT INTO alert_rules (team_id, user_id, service_id, kind, min_severity, created_at)
		SELECT team_id, user_id, service_id, 'drift', min_severity, created_at FROM alert_rules WHERE team_id = ? AND service_id = ?`,
		team, j.cat.Service("openai").ID)

	report := func() int {
		req, err := http.NewRequest(http.MethodPost, j.base+"/api/v1/checks/results", strings.NewReader(`{"status": 200, "latency_ms": 812, "error": ""}`))
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("Authorization", "Bearer "+token)

		code, _ := j.do(req)

		return code
	}

	call := func() (int, string) {
		req, err := http.NewRequest(http.MethodGet, j.base+"/api/v1/services/openai", nil)
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("X-API-Key", key)

		return j.do(req)
	}

	// What the drift runner tells main when a model's answers changed. An
	// evaluation needs a provider's key, so it is told here.
	run := uint64(0)
	drifts := func() {
		run++
		svc := j.cat.Service("openai")
		j.acct.disp.HandleDrift(t.Context(), notify.DriftEvent{
			ID: run, ServiceID: svc.ID, Service: svc.Slug, ServiceName: svc.Name, Model: "gpt", At: j.clock(), Score: 80, Baseline: 92, Summary: "Answers changed.",
		})
	}

	events := func(event string) int {
		n := 0
		for _, g := range hook.all() {
			if g.JSON(t)["event"] == event {
				n++
			}
		}

		return n
	}

	// paid checks that all of it works, and free that none of it does.
	paid := func(step string) {
		t.Helper()

		provider.forget()
		j.minute()

		if g := provider.all(); len(g) != 1 || g[0].Path != "/v1/chat/completions" || g[0].Header.Get("Authorization") != "Bearer sk-acme-secret" {
			t.Errorf("%s: our check called the provider as %+v, want one call with the customer's key", step, g)
		}

		b.open("/app/checks")

		if row := b.row("Chat in production"); !strings.Contains(row, "Operational") {
			t.Errorf("%s: our check reads %q", step, row)
		}

		if code := report(); code != http.StatusAccepted {
			t.Errorf("%s: a report answered %d, want 202", step, code)
		}

		if code, _ := call(); code != http.StatusOK {
			t.Errorf("%s: the API key answered %d, want 200", step, code)
		}

		hook.forget()
		drifts()

		if n := events("drift.detected"); n != 1 {
			t.Errorf("%s: %d drift alerts, want 1: %+v", step, n, hook.all())
		}

		mails := j.alertMails(ada, "OpenAI")

		for _, s := range services {
			j.outage(s, "Errors "+step)
		}

		if n := events("incident.opened"); n != 5 {
			t.Errorf("%s: %d of 5 outages alerted", step, n)
		}

		if n := j.alertMails(ada, "OpenAI"); n != mails+1 {
			t.Errorf("%s: %d mails of OpenAI's outage at once, want 1", step, n-mails)
		}

		for _, s := range services {
			j.recover(s)
		}
	}

	paid("on Pro")

	rows := func() string {
		out := ""
		for _, q := range []string{"alert_rules", "alert_channels", "private_targets", "api_keys"} {
			out += fmt.Sprintf("%s %d, ", q, j.count(`SELECT COUNT(*) FROM `+q+` WHERE team_id = ?`, team))
		}

		return out
	}

	stored := rows()

	plan("msg_2", "cancelled")

	provider.forget()
	hook.forget()
	j.minute()
	j.minute()

	if g := provider.all(); len(g) != 0 {
		t.Errorf("on Free our check still runs: %+v", g)
	}

	j.wait(time.Minute)

	if code := report(); code != http.StatusForbidden {
		t.Errorf("on Free a report answered %d, want 403", code)
	}

	if code, body := call(); code != http.StatusForbidden || !strings.Contains(body, "API keys are part of Pro") {
		t.Errorf("on Free the API key answered %d %s", code, body)
	}

	drifts()

	if g := hook.all(); len(g) != 0 {
		t.Errorf("on Free a drift alert went out: %+v", g)
	}

	mails := j.alertMails(ada, "OpenAI")

	for _, s := range services {
		j.outage(s, "Errors on Free")
	}

	told := map[string]bool{}
	for _, g := range hook.all() {
		inc, _ := g.JSON(t)["incident"].(map[string]any)
		told[fmt.Sprint(inc["service"])] = true
	}

	if len(told) != 3 || !told["openai"] || !told["anthropic"] || !told["cursor"] {
		t.Errorf("on Free the outages of %v were alerted, want the first three services", told)
	}

	if n := j.alertMails(ada, "OpenAI"); n != mails {
		t.Errorf("on Free %d mails went out at once", n-mails)
	}

	for _, s := range services {
		j.recover(s)
	}

	j.dailyEmail()

	all := o.mail(ada)
	if last := all[len(all)-1]; !strings.HasPrefix(last.Subject, "6 new alerts: ") || strings.Contains(last.Text, "GitHub") {
		t.Errorf("the digest on Free = %s", last)
	}

	b.open("/app/alerts").sees("Free covers 3 services.", "GitHub")

	if got := rows(); got != stored {
		t.Errorf("after the downgrade: %s want %s", got, stored)
	}

	j.wait(time.Minute)
	plan("msg_3", "active")
	paid("on Pro again")
}
