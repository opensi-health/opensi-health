package account

import (
	"context"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/store"
)

func (f *paidFlow) subscription() store.Subscription {
	f.t.Helper()

	sub, ok, err := f.h.Billing.Subscription(context.Background(), f.s.TeamID)
	if err != nil || !ok {
		f.t.Fatalf("subscription: %v, %v", ok, err)
	}

	return sub
}

func TestPastDueIsNotShownAsPaidThrough(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.active", "active", 30)
	paid := f.subscription().CurrentPeriodEnd
	f.ok("subscription.past_due", "past_due", 60)

	if got := f.subscription().CurrentPeriodEnd; !got.Equal(paid) {
		t.Errorf("past_due moved the paid period from %v to %v", paid, got)
	}

	for _, path := range []string{"/app", "/app/billing"} {
		page := f.pages(f.cookie, path)

		for _, want := range []string{"Pro stays on for now", "update your payment method"} {
			if !strings.Contains(strings.ToLower(page), strings.ToLower(want)) {
				t.Errorf("%s does not say %q", path, want)
			}
		}

		for _, not := range []string{"Paid through", "past_due"} {
			if strings.Contains(page, not) {
				t.Errorf("%s says %q while the payment is overdue", path, not)
			}
		}
	}
}

func TestLatePastDueDoesNotBringBackAnEndedPlan(t *testing.T) {
	for _, status := range []string{"cancelled", "expired", "failed", "on_hold"} {
		f := newPaidFlow(t)
		f.ok("subscription.active", "active", 30)
		f.ok("subscription."+status, status, 0)
		kept := f.subscription().Status
		f.ok("subscription.past_due", "past_due", 30)

		if got := f.plan(); got != Free {
			t.Errorf("past_due after %s: plan %s, want free", status, got)
		}

		if got := f.subscription().Status; got != kept {
			t.Errorf("past_due after %s: status %q, want %q", status, got, kept)
		}
	}

	f := newPaidFlow(t)
	f.ok("subscription.on_hold", "on_hold", 0)
	f.ok("subscription.active", "active", 30)
	f.ok("subscription.past_due", "past_due", 60)

	if f.plan() != Pro || f.subscription().Status != "past_due" {
		t.Errorf("active then past_due: plan %s, status %q", f.plan(), f.subscription().Status)
	}
}

func TestPastDueOfAnotherSubscriptionDoesNotReplaceAPayingOne(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.active", "active", 30)

	if err := f.send("msg_other", "subscription.past_due", "past_due", "sub_2", 30); err != nil {
		t.Fatal(err)
	}

	if sub := f.subscription(); sub.ExternalID != "sub_1" || sub.Status != "active" {
		t.Errorf("subscription %s is %q, want sub_1 active", sub.ExternalID, sub.Status)
	}
}

func TestQuietDriftAlertIsExplainedByProAndNotCounted(t *testing.T) {
	f := newPaidFlow(t)
	f.alerts.rules = append(f.alerts.rules,
		store.AlertRule{ID: 7, TeamID: f.s.TeamID, ServiceID: 7, Kind: store.RuleStatus},
		store.AlertRule{ID: 8, TeamID: f.s.TeamID, ServiceID: 8, Kind: store.RuleDrift})

	page := f.pages(f.cookie, "/app/alerts")

	if !strings.Contains(page, "Model drift alerts need") || strings.Contains(page, `id="quiet-alerts"`) {
		t.Error("a quiet drift alert is not explained by Pro alone")
	}

	// The meter counts what the number beside it counts: 1 of 3.
	if page = f.pages(f.cookie, "/app"); !strings.Contains(page, `style="width:33%"`) {
		t.Error("the meter does not show the one service watched of 3")
	}
}

func TestKeptChecksAndKeysAreWordedTruthfully(t *testing.T) {
	f, _, _ := downgraded(t)

	if page := f.pages(f.cookie, "/app/checks"); !strings.Contains(page, "Pro runs up to 5 checks again, the oldest first.") {
		t.Error("the Your own calls page does not say how many checks Pro runs")
	}

	if page := f.pages(f.cookie, "/app/keys"); !strings.Contains(page, "You can still revoke one.") {
		t.Error("a live key is not offered for revoking")
	}

	keys, err := f.h.Keys.List(context.Background(), f.s.TeamID)
	if err != nil {
		t.Fatal(err)
	}

	for _, k := range keys {
		if err := f.h.Keys.Revoke(context.Background(), f.s.TeamID, k.ID); err != nil {
			t.Fatal(err)
		}
	}

	page := f.pages(f.cookie, "/app/keys")
	if strings.Contains(page, "You can still revoke one.") || !strings.Contains(page, "All of these keys are revoked.") {
		t.Error("with every key revoked the page still offers to revoke one")
	}
}

// A renewal that could not be charged is not paid through any date.
func TestOnHoldIsNotShownAsPaidThrough(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.active", "active", 30)

	if page := f.pages(f.cookie, "/app/billing"); !strings.Contains(page, "Paid through") {
		t.Error("a paid plan does not say what it is paid through")
	}

	f.ok("subscription.on_hold", "on_hold", 60)

	page := f.pages(f.cookie, "/app/billing")
	if strings.Contains(page, "Paid through") || strings.Contains(page, "halted") || !strings.Contains(page, "On hold") {
		t.Error("a subscription on hold is not shown as one whose payment failed")
	}

	if strings.Contains(page, CancelWords) {
		t.Error("a plan that has stopped is said to stay on to the end of the month")
	}

	// The provider can charge it again: no second one is sold beside it.
	if strings.Contains(page, "/app/billing/checkout") {
		t.Error("a team on hold is offered a second subscription")
	}

	if _, err := f.h.Billing.open(context.Background(), f.s, Dodo, Pro, Order{}); err == nil || !strings.Contains(err.Error(), "on hold") {
		t.Errorf("a checkout while on hold: %v, want it refused", err)
	}
}
