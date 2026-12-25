package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// TestProWordsMatchTheCard pins that the pricing page's description and its
// "What is in Pro?" answer say what the Pro card says, and no more: no
// private checks of your own key, and a trial only where Pro can be bought.
func TestProWordsMatchTheCard(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	plans := w.Plans
	t.Cleanup(func() { w.Plans = plans })

	billing := account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"}
	live := account.Deps{ResendAPIKey: "re_1", SessionSecret: "s", Billing: billing}.Capabilities()

	if !live.Live(account.FeaturePlanPro) || capsMail.Live(account.FeaturePlanPro) {
		t.Fatal("the fixtures are not what this test says")
	}

	features := []string{"Alerts for unlimited services (Free: 3)", "Slack and webhook alerts", "Drift alerts", "10,000 API calls a month", "90 days of history in the data API"}
	w.Plans = []Plan{{Name: "Free", Price: "$0"}, {Name: "Pro", Price: "$9", Features: features}}

	answer := "Everything in Free, plus: " + strings.Join(features, "; ") + "."

	for _, tc := range []struct {
		name  string
		caps  Capabilities
		desc  string
		trial bool
	}{
		{"before Pro is sold", capsMail, "OpenSI Pro, with alerts as they happen for every service we track and drift alerts, is coming soon.", false},
		{"Pro sold", live, "Pro adds alerts as they happen for every service we track and drift alerts, with a 14-day free trial.", true},
	} {
		pricing := with(t, w, tc.caps, w.static_("pricing"), nil)

		mustHave(t, tc.name, pricing, tc.desc, "What is in Pro?", answer)

		if got := strings.Contains(pricing, "It starts with a 14-day free trial."); got != tc.trial {
			t.Errorf("%s: the Pro answer names the trial = %v, want %v", tc.name, got, tc.trial)
		}

		for _, stale := range []string{"Your key stays with you", "private probe", "Checks your own calls", "What does Pro check?"} {
			if strings.Contains(pricing, stale) {
				t.Errorf("%s: /pricing still says %q", tc.name, stale)
			}
		}
	}
}

// The pricing questions about paying are asked only where a plan can be
// bought, and say what the refund policy says.
func TestPricingPaidQuestions(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	billing := account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"}
	live := account.Deps{ResendAPIKey: "re_1", SessionSecret: "s", Billing: billing}.Capabilities()

	asked := []string{"Is there a free trial?", "Can I cancel any time?", "Can I get a refund?", "Do prices include tax?", "How does pricing work in India?"}

	pricing := with(t, w, live, w.static_("pricing"), nil)
	mustHave(t, "sold", pricing, append(asked, "14-day free trial", "within 7 days of your first payment", "Indian buyers pay in rupees, plus GST")...)

	soon := with(t, w, capsMail, w.static_("pricing"), nil)
	for _, q := range asked {
		if strings.Contains(soon, q) {
			t.Errorf("not sold: /pricing asks %q", q)
		}
	}
}
