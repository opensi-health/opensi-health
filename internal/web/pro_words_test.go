package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// TestProWordsMatchTheCard pins that the pricing page's description
// and "What does Pro check?" answer, and the home page's answer about your
// own API keys, say Pro works only where the Pro card does.
func TestProWordsMatchTheCard(t *testing.T) {
	w, _ := site(t)

	c, err := account.NewCipher(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}

	billing := account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"}
	live := account.Deps{ResendAPIKey: "re_1", SessionSecret: "s", Cipher: c, Billing: billing}.Capabilities()
	noMail := account.Deps{GoogleClientID: "id", GoogleClientSecret: "x", SessionSecret: "s", Cipher: c, Billing: billing}.Capabilities()

	if !live.Live(account.FeatureProbes) || !live.Live(account.FeatureAlerts) {
		t.Fatal("the live fixture does not run checks and alerts")
	}

	if !noMail.Live(account.FeatureProbes) || noMail.Live(account.FeatureAlerts) {
		t.Fatal("the no-mail fixture should run checks without alerts")
	}

	stale := []string{"private probes against your own keys", "Pro and Team plans run private probes"}

	cases := []struct {
		name      string
		caps      Capabilities
		desc, ans string
		home      string
	}{
		{"before Pro runs", capsMail, "OpenSI Pro is coming soon: it will check your own calls, your key kept on your side.", proChecksSoon, ownKeySoon},
		{"checks without alerts", noMail, "Alerts when they fail are coming soon.", proChecksNoAlerts, ownKeyAnswer},
		{"checks and alerts", live, "Pro checks your own calls, with your key kept on your side, and alerts you when they fail.", proChecks, ownKeyAnswer},
	}

	for _, tc := range cases {
		pricing := with(t, w, tc.caps, w.static_("pricing"), nil)
		home := with(t, w, tc.caps, w.home, nil)

		for _, want := range []string{tc.desc, tc.ans} {
			if !strings.Contains(pricing, want) {
				t.Errorf("%s: /pricing lacks %q", tc.name, want)
			}
		}

		if !strings.Contains(home, tc.home) {
			t.Errorf("%s: the home page lacks %q", tc.name, tc.home)
		}

		for _, s := range stale {
			if strings.Contains(pricing, s) || strings.Contains(home, s) {
				t.Errorf("%s: a page still says %q", tc.name, s)
			}
		}

		if tc.ans != proChecks && strings.Contains(pricing, "you get an email, a Slack message or a webhook") {
			t.Errorf("%s: /pricing says alerts are sent before they are", tc.name)
		}
	}
}

// The pricing page leads with checks you run, where your key stays with you.
// It offers to keep a key and run the check for you only where this instance
// can store a key, and then it says to make a separate low-limit one.
func TestPricingOffersKeyModeOnlyWhereKeysAreKept(t *testing.T) {
	w, _ := site(t)

	c, err := account.NewCipher(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}

	billing := account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"}
	keeps := account.Deps{ResendAPIKey: "re_1", SessionSecret: "s", Cipher: c, Billing: billing}.Capabilities()
	noVault := account.Deps{ResendAPIKey: "re_1", SessionSecret: "s", Billing: billing}.Capabilities()

	if !keeps.KeepsKeys() || noVault.KeepsKeys() || !noVault.Live(account.FeatureProbes) {
		t.Fatal("the fixtures are not what this test says")
	}

	const keyMode = "make a separate one with a low spending limit"

	for _, tc := range []struct {
		name string
		caps Capabilities
		key  bool
	}{
		{"with a vault", keeps, true},
		{"without a vault", noVault, false},
	} {
		pricing := with(t, w, tc.caps, w.static_("pricing"), nil)

		lead := strings.Index(pricing, "Your key stays with you")
		if lead < 0 {
			t.Errorf("%s: /pricing does not say your key stays with you", tc.name)
		}

		at := strings.Index(pricing, keyMode)
		if (at >= 0) != tc.key {
			t.Errorf("%s: /pricing offers key mode = %v, want %v", tc.name, at >= 0, tc.key)
		}

		if at >= 0 && at < lead {
			t.Errorf("%s: key mode comes before the way that keeps your key", tc.name)
		}
	}
}
