package account

import (
	stdhtml "html"
	"strings"
	"testing"
)

// Billing compares the plans with the same lines as the pricing card: only
// what works here, drift alerts only once there is a score, and the same
// words about cancelling.
func TestBillingSaysWhatThePricingCardSays(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.caps = Capabilities{Mail: true, SignIn: true, buy: map[Plan]bool{Pro: true}}
	cookie, _ := r.signIn("ada@example.com")

	page := func() string {
		out, err := r.page("/app/billing", cookie)
		if err != nil {
			t.Fatal(err)
		}

		return stdhtml.UnescapeString(html(t, out))
	}

	var want []string

	for _, c := range Catalogue() {
		if c.Plan == Pro {
			want = r.h.caps.CardFeatures(WithoutDriftAlerts(c.Features))
		}
	}

	if len(want) == 0 || want[0] != "Everything in Free, plus" {
		t.Fatalf("the Pro card starts %q", want)
	}

	got := page()
	for _, line := range want {
		if !strings.Contains(got, line) {
			t.Errorf("billing lacks %q", line)
		}
	}

	// With no subscription there is nothing to cancel.
	if strings.Contains(got, CancelWords) {
		t.Error("billing tells somebody with no subscription how to cancel")
	}

	if strings.Contains(got, DriftAlertsFeature) {
		t.Error("billing offers drift alerts with no score to alert on")
	}

	r.h.d.DriftScored = func() bool { return true }

	if !strings.Contains(page(), DriftAlertsFeature) {
		t.Error("billing does not offer drift alerts once there are scores")
	}
}
