package account

import (
	"slices"
	"strings"
	"testing"
)

var allFeatures = []string{
	FeatureSignin, FeatureAlerts, FeatureWeeklyEmail, FeaturePlanPro, FeaturePlanTeam, FeatureAPI, FeatureProbes,
}

// The capability set for every configuration that matters. The expectation
// is written out per case, so a rule that changes shows here.
func TestCapabilitiesFromConfiguration(t *testing.T) {
	stripe := BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro", StripePriceTeam: "price_team"}
	stripeProOnly := BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"}
	razorpay := BillingConfig{RazorpayKeyID: "id", RazorpayKeySecret: "secret", RazorpayPlanTeam: "plan_team"}
	both := BillingConfig{
		StripeSecretKey: "sk", StripePricePro: "price_pro",
		RazorpayKeyID: "id", RazorpayKeySecret: "secret", RazorpayPlanTeam: "plan_team",
	}
	keyOnly := BillingConfig{StripeSecretKey: "sk"}
	halfRazorpay := BillingConfig{RazorpayKeyID: "id", RazorpayPlanPro: "plan_pro"}

	type want struct {
		mail, signIn, payments, pro, team, delivers bool
		live                                        []string
	}

	cases := []struct {
		name string
		d    Deps
		want want
	}{
		{"nothing configured", Deps{}, want{}},
		{"a session secret alone", Deps{SessionSecret: "s"}, want{}},
		{
			"Resend, no session secret", Deps{ResendAPIKey: "re_1"},
			want{mail: true, signIn: true, delivers: true, live: []string{FeatureSignin, FeatureAlerts}},
		},
		{
			"Resend and a session secret", Deps{ResendAPIKey: "re_1", SessionSecret: "s"},
			want{mail: true, signIn: true, delivers: true, live: []string{FeatureSignin, FeatureAlerts, FeatureWeeklyEmail}},
		},
		{
			"an adapter handed in by the program", Deps{Mailer: &fakeMailer{}, SessionSecret: "s"},
			want{mail: true, signIn: true, delivers: true, live: []string{FeatureSignin, FeatureAlerts, FeatureWeeklyEmail}},
		},
		{
			"Google only", Deps{GoogleClientID: "id", GoogleClientSecret: "secret", SessionSecret: "s"},
			want{signIn: true, live: []string{FeatureSignin}},
		},
		{"Google client ID without its secret", Deps{GoogleClientID: "id"}, want{}},
		{
			"dev mode", Deps{Dev: true},
			want{mail: true, signIn: true, live: allFeatures},
		},
		{
			"dev mode with Resend", Deps{Dev: true, ResendAPIKey: "re_1"},
			want{mail: true, signIn: true, live: allFeatures},
		},
		{"Stripe without any sign-in", Deps{Billing: stripe}, want{payments: true, pro: true, team: true}},
		{
			// Pro's lead way keeps no key, so Pro is sold without the vault.
			"Google and Stripe, both plans", Deps{GoogleClientID: "id", GoogleClientSecret: "secret", Billing: stripe},
			want{signIn: true, payments: true, pro: true, team: true, live: []string{FeatureSignin, FeaturePlanPro, FeaturePlanTeam, FeatureAPI, FeatureProbes}},
		},
		{
			"Google and Stripe, with the vault", Deps{GoogleClientID: "id", GoogleClientSecret: "secret", Billing: stripe, Cipher: testCipher(t)},
			want{signIn: true, payments: true, pro: true, team: true, live: []string{FeatureSignin, FeaturePlanPro, FeaturePlanTeam, FeatureAPI, FeatureProbes}},
		},
		{
			"Resend and Stripe with a price for Pro only", Deps{ResendAPIKey: "re_1", Billing: stripeProOnly},
			want{mail: true, signIn: true, delivers: true, payments: true, pro: true, live: []string{FeatureSignin, FeatureAlerts, FeaturePlanPro, FeatureAPI, FeatureProbes}},
		},
		{
			"Resend, Stripe for Pro and the vault", Deps{ResendAPIKey: "re_1", Billing: stripeProOnly, Cipher: testCipher(t)},
			want{mail: true, signIn: true, delivers: true, payments: true, pro: true, live: []string{FeatureSignin, FeatureAlerts, FeaturePlanPro, FeatureAPI, FeatureProbes}},
		},
		{
			"Resend and Razorpay with a plan for Team only", Deps{ResendAPIKey: "re_1", Billing: razorpay},
			want{mail: true, signIn: true, delivers: true, payments: true, team: true, live: []string{FeatureSignin, FeatureAlerts, FeaturePlanTeam, FeatureAPI, FeatureProbes}},
		},
		{
			"Resend, Pro on Stripe and Team on Razorpay", Deps{ResendAPIKey: "re_1", Billing: both},
			want{mail: true, signIn: true, delivers: true, payments: true, pro: true, team: true, live: []string{FeatureSignin, FeatureAlerts, FeaturePlanPro, FeaturePlanTeam, FeatureAPI, FeatureProbes}},
		},
		{
			"a Stripe key with no price", Deps{ResendAPIKey: "re_1", Billing: keyOnly},
			want{mail: true, signIn: true, delivers: true, live: []string{FeatureSignin, FeatureAlerts}},
		},
		{
			"a Razorpay key ID without its secret", Deps{ResendAPIKey: "re_1", Billing: halfRazorpay},
			want{mail: true, signIn: true, delivers: true, live: []string{FeatureSignin, FeatureAlerts}},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.d.Capabilities()

			if got.Mail != c.want.mail || got.SignIn != c.want.signIn || got.Payments != c.want.payments ||
				got.CanBuy(Pro) != c.want.pro || got.CanBuy(Team) != c.want.team || got.Delivers() != c.want.delivers {
				t.Errorf("mail=%v signIn=%v payments=%v pro=%v team=%v delivers=%v, want %+v",
					got.Mail, got.SignIn, got.Payments, got.CanBuy(Pro), got.CanBuy(Team), got.Delivers(), c.want)
			}

			var live []string

			for _, f := range allFeatures {
				if got.Live(f) {
					live = append(live, f)
				}
			}

			if !slices.Equal(live, c.want.live) {
				t.Errorf("live features = %v, want %v", live, c.want.live)
			}

			// Free and Enterprise are never bought here, whatever is configured.
			if got.CanBuy(Free) || got.CanBuy(Enterprise) || got.CanBuy("nonsense") {
				t.Error("a plan that has no checkout is reported as buyable")
			}

			// A key that is not a feature is never live, dev mode included.
			if got.Live("") || got.Live("everything") {
				t.Error("an unknown feature is reported as live")
			}

			// What the handlers build agrees with the type: the mailer is the
			// log exactly when no transport is configured.
			h := NewHandlers(c.d)
			if _, isLog := h.Mailer.(LogMailer); got.Mail != (!isLog || got.Dev) {
				t.Errorf("the mailer is %T with Mail=%v Dev=%v", h.Mailer, got.Mail, got.Dev)
			}

			if h.Billing.Configured() != got.Payments || h.Auth.GoogleEnabled() != got.Google {
				t.Error("the services disagree with the capability set")
			}
		})
	}
}

// The waitlist is told "it is ready" only for a feature that is live, and
// only when a mail really leaves: never in dev mode, never without mail.
func TestUnlockedNeedsMailThatLeaves(t *testing.T) {
	stripe := BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"}

	cases := map[string]struct {
		d    Deps
		want []string
	}{
		"nothing":                 {Deps{}, nil},
		"dev":                     {Deps{Dev: true, SessionSecret: "s", Billing: stripe}, nil},
		"dev with Resend":         {Deps{Dev: true, ResendAPIKey: "re_1", SessionSecret: "s"}, nil},
		"Google and Stripe":       {Deps{GoogleClientID: "id", GoogleClientSecret: "x", Billing: stripe}, nil},
		"Resend":                  {Deps{ResendAPIKey: "re_1"}, []string{FeatureSignin, FeatureAlerts}},
		"Resend, secret, Stripe":  {Deps{ResendAPIKey: "re_1", SessionSecret: "s", Billing: stripe}, []string{FeatureSignin, FeatureAlerts, FeatureWeeklyEmail, FeaturePlanPro, FeatureAPI, FeatureProbes}},
		"adapter, secret, Stripe": {Deps{Mailer: &fakeMailer{}, SessionSecret: "s", Billing: stripe}, []string{FeatureSignin, FeatureAlerts, FeatureWeeklyEmail, FeaturePlanPro, FeatureAPI, FeatureProbes}},
	}

	for name, c := range cases {
		if got := c.d.Capabilities().Unlocked(); !slices.Equal(got, c.want) {
			t.Errorf("%s: unlocked = %v, want %v", name, got, c.want)
		}
	}
}

// The one sentence about the weekly email, in both states, and the set as the
// log and /admin show it: names and on/off, nothing of a value.
func TestWeeklyPromiseAndStates(t *testing.T) {
	on := Deps{ResendAPIKey: "re_secret_value", SessionSecret: "session-secret-value"}.Capabilities()
	off := Deps{ResendAPIKey: "re_secret_value"}.Capabilities()

	if got := on.WeeklyPromise(); got != "We send one email a week." {
		t.Errorf("promise with the weekly email live = %q", got)
	}

	if got := off.WeeklyPromise(); got != "The weekly email is coming soon." {
		t.Errorf("promise without an unsubscribe link = %q", got)
	}

	if got := (Deps{}).Capabilities().WeeklyPromise(); got != "The weekly email is coming soon." {
		t.Errorf("promise with nothing configured = %q", got)
	}

	states := on.States()
	names := map[string]bool{}

	for _, s := range states {
		names[s.Name] = s.On

		if strings.Contains(s.Name, "re_secret_value") || strings.Contains(s.Name, "session-secret-value") {
			t.Fatalf("a state carries a secret: %q", s.Name)
		}
	}

	for name, want := range map[string]bool{
		"mail": true, "sign-in": true, "Google sign-in": false, "GitHub sign-in": false, "payments": false, "buy Pro": false, "buy Team": false,
		"unsubscribe links": true, "stored credentials": false, "dev mode": false, "Dodo test mode (admins only)": false,
		"private services": false, "Slack in one press": false, "Discord in one press": false,
	} {
		if got, ok := names[name]; !ok || got != want {
			t.Errorf("state %q = %v (present %v), want %v", name, got, ok, want)
		}
	}

	if len(states) != 14 {
		t.Errorf("%d states, want 14: %+v", len(states), states)
	}
}
