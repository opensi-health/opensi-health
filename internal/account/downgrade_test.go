package account

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/store"
)

// A service is as old as its first rule, as the dispatcher counts it, and a
// plan without drift alerts sends none.
func TestQuietRulesAreTheOnesThePlanDoesNotSend(t *testing.T) {
	rules := []store.AlertRule{
		{ID: 9, ServiceID: 1, Enabled: true, Kind: store.RuleDrift}, {ID: 5, ServiceID: 4, Enabled: true, Kind: store.RuleStatus},
		{ID: 1, ServiceID: 1, Enabled: true, Kind: store.RuleStatus}, {ID: 2, ServiceID: 2, Enabled: true, Kind: store.RuleStatus},
		{ID: 3, ServiceID: 3, Enabled: true, Kind: store.RuleStatus},
	}

	quiet, sent := quietRules(Free, rules)
	if len(quiet) != 2 || !quiet[9] || !quiet[5] || len(sent) != 3 || sent[4] {
		t.Errorf("Free: quiet %v, sent %v", quiet, sent)
	}

	if quiet, sent = quietRules(Pro, rules); len(quiet) != 0 || len(sent) != 4 {
		t.Errorf("Pro: quiet %v, sent %v", quiet, sent)
	}
}

func TestAfterADowngradeAKeyCanStillBeRevoked(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.active", "active", 30)

	if _, err := f.h.Keys.Create(t.Context(), f.s.TeamID, Pro, "ci-key"); err != nil {
		t.Fatal(err)
	}

	f.ok("subscription.cancelled", "cancelled", 0)

	page := f.pages(f.cookie, "/app/keys")
	if !strings.Contains(page, "Revoke the API key ci-key") || !strings.Contains(page, "they don’t work on the Free plan") {
		t.Error("the page does not list the key, or does not say that its calls are refused")
	}

	if strings.Contains(page, `href="#add-key"`) {
		t.Error("Free offers a new key")
	}
}
