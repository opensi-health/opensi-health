package account

import (
	"net/http"
	"strings"
	"time"
)

// Feature keys: one per thing a visitor can be told is "coming soon". They
// are the keys of the waitlist and of Capabilities.Live, and they are stored,
// so they never change.
const (
	FeatureSignin      = "signin"
	FeatureAlerts      = "alerts"
	FeatureWeeklyEmail = "weekly_email"
	FeaturePlanPro     = "plan_pro"
	FeaturePlanTeam    = "plan_team"
	FeatureAPI         = "api"
	FeatureProbes      = "private_probes"
)

// The two sentences the site says about the weekly email. Every place that
// promises it takes the sentence from Capabilities.WeeklyPromise.
const (
	weeklyLive = "We send one email a week."
	weeklySoon = "The weekly email is coming soon."

	// weeklyNotStarted is said to someone who is asking for it already.
	weeklyNotStarted = "The weekly email has not started yet."
)

// Capabilities is what this instance can do. It is computed once, from the
// configuration the services are built from (Deps.Capabilities), and every
// template and handler asks it instead of looking at a setting.
//
// Mail is true in dev mode too: the mail is written to the log, which is
// where a developer reads it. Delivers is the stricter question the jobs
// that send on their own ask.
type Capabilities struct {
	Dev         bool // MODE=dev
	Mail        bool // a transport is configured, or Dev
	Google      bool // Google sign-in is configured
	GitHub      bool // GitHub sign-in is configured
	SignIn      bool // a sign-in can complete: Mail, Google or GitHub
	Payments    bool // some provider can take a payment
	Unsubscribe bool // an unsubscribe link can be built (SESSION_SECRET)
	Vault       bool // credentials can be stored (ENCRYPTION_KEY)
	Rupees      bool // a provider charges the plans' rupee prices (Razorpay)
	DodoTest    bool // Dodo is in test mode: checkout is open to admins only
	Services    bool // a team can add websites and endpoints of its own (SITES_PRIVATE)
	Slack       bool // our Slack app is set: a channel is picked on Slack's own page
	Discord     bool // the same for Discord

	buy map[Plan]bool
}

// CapabilityState is one line of the set, for the log and for /admin.
type CapabilityState struct {
	Name string
	On   bool
}

// transport is the seam for mail: the one place that decides what delivers
// it. It returns nil when nothing is configured, and the log takes its place
// (NewHandlers). An adapter for another service is returned from here, and
// Capabilities.Mail follows.
func (d Deps) transport() Mailer {
	switch {
	case d.Mailer != nil:
		return d.Mailer
	case d.ResendAPIKey != "":
		return &Resend{Key: d.ResendAPIKey, From: d.EmailFrom, HTTP: &http.Client{Timeout: 10 * time.Second}}
	}

	return nil
}

// Capabilities derives the set from the configuration. Payments are asked of
// a Billing built from the same settings, so the rule for "this provider
// sells this plan" stays in billing.go.
func (d Deps) Capabilities() Capabilities {
	c := Capabilities{
		Dev:         d.Dev,
		Mail:        d.transport() != nil || d.Dev,
		Google:      d.GoogleClientID != "" && d.GoogleClientSecret != "",
		GitHub:      d.GitHubClientID != "" && d.GitHubClientSecret != "",
		Unsubscribe: d.SessionSecret != "",
		Vault:       d.Cipher.Enabled(),
		Services:    d.My != nil,
		Slack:       d.Approvals[ChannelSlack] != nil,
		Discord:     d.Approvals[ChannelDiscord] != nil,
		buy:         map[Plan]bool{},
	}
	c.SignIn = c.Mail || c.Google || c.GitHub

	b := NewBilling(nil, d.Billing, "", time.Now, nil)
	c.Payments = b.Configured()
	c.DodoTest = b.DodoTesting()

	for _, p := range b.Providers() {
		c.Rupees = c.Rupees || p == Razorpay
	}

	for _, card := range Catalogue() {
		if !SelfServe(card.Plan) {
			continue
		}

		for _, p := range b.Providers() {
			if b.Offers(p, card.Plan) {
				c.buy[card.Plan] = true
			}
		}
	}

	return c
}

// CanBuy reports whether a provider sells the plan.
func (c Capabilities) CanBuy(p Plan) bool { return c.buy[p] }

// paid reports whether any paid plan can be bought by a signed-in visitor.
func (c Capabilities) paid() bool {
	return c.SignIn && len(c.buy) > 0
}

// Delivers reports whether mail sent on a schedule reaches a mailbox: a
// transport, and not dev mode, where the log is not a mailbox.
func (c Capabilities) Delivers() bool { return c.Mail && !c.Dev }

// ByGoogle asks Live about one of the two ways to sign in. It is no feature of
// its own: nobody waits for it.
const ByGoogle = "google"

// Live reports whether the feature works on this instance. It is the one
// question an entry point asks: live, or "coming soon" with the waitlist.
// MODE=dev forces every entry point on, as it always did for local work.
func (c Capabilities) Live(feature string) bool {
	if feature == ByGoogle {
		return c.Google || c.Dev
	}

	if _, known := FeatureOf(feature); !known {
		return false
	}

	return c.Open(feature) || c.Dev
}

// Open reports whether a feature is open by the configuration alone: what
// Live says without development mode, which opens everything on a
// developer's machine. The operators' waitlist goes by it.
func (c Capabilities) Open(feature string) bool {
	var live bool

	switch feature {
	case FeatureSignin:
		live = c.SignIn
	case FeatureAlerts:
		// The free alert is an email.
		live = c.Mail
	case FeatureWeeklyEmail:
		// The weekly email is never sent without an unsubscribe link.
		live = c.Mail && c.Unsubscribe
	case FeaturePlanPro:
		// Pro is checks of the buyer's own calls. The lead way, a check they
		// run that reports to us, keeps no key, so Pro is sold without
		// ENCRYPTION_KEY; only the optional way where we hold a key needs it.
		live = c.SignIn && c.buy[Pro]
	case FeaturePlanTeam:
		live = c.SignIn && c.buy[Team]
	case FeatureAPI:
		live = c.paid()
	case FeatureProbes:
		live = c.paid()
	default:
		return false
	}

	return live
}

// Given is the set for somebody who has Pro without having bought it: what
// Pro includes works for them whether or not it can be bought here.
func (c Capabilities) Given() Capabilities {
	c.buy = map[Plan]bool{Pro: true}

	return c
}

// WeeklyPromise is the one sentence the site says about the weekly email.
// KeepsKeys reports whether a customer can have us run a check with their
// own key: checks of their own calls are live and the key can be stored.
func (c Capabilities) KeepsKeys() bool { return c.Live(FeatureProbes) && (c.Vault || c.Dev) }

// StoresSecrets reports whether a Slack, Discord or webhook address can be
// kept: it is stored encrypted, so it needs ENCRYPTION_KEY.
func (c Capabilities) StoresSecrets() bool { return c.Vault }

func (c Capabilities) WeeklyPromise() string {
	if c.Live(FeatureWeeklyEmail) {
		return weeklyLive
	}

	return weeklySoon
}

// States lists the set by name: what the log says at start and what /admin
// shows. Names and on/off only; no value of any setting.
func (c Capabilities) States() []CapabilityState {
	return []CapabilityState{
		{"mail", c.Mail}, {"sign-in", c.SignIn}, {"Google sign-in", c.Google}, {"GitHub sign-in", c.GitHub}, {"payments", c.Payments},
		{"buy Pro", c.buy[Pro]}, {"buy Team", c.buy[Team]}, {"unsubscribe links", c.Unsubscribe},
		{"stored credentials", c.Vault}, {"dev mode", c.Dev}, {"Dodo test mode (admins only)", c.DodoTest},
		{"private services", c.Services}, {"Slack in one press", c.Slack}, {"Discord in one press", c.Discord},
	}
}

// Unlocked lists the features whose waitlist may be told "it is ready": the
// feature is live and a mail really leaves. In dev mode, and without mail,
// it is empty.
func (c Capabilities) Unlocked() []string {
	if !c.Delivers() {
		return nil
	}

	var out []string

	for _, f := range features {
		if c.Live(f.Key) {
			out = append(out, f.Key)
		}
	}

	return out
}

// WeeklyFeature is the line of the Free plan that names the weekly email.
// A plan card marks it "coming soon" while the email is not sent.
const WeeklyFeature = "Weekly email"

// ComingSoon is the label of a plan button whose plan cannot be bought, or
// started, yet.
const ComingSoon = "Join the waitlist"

// PlanFeature is the feature key of a plan's button: sign-in for Free, the
// plan itself for a plan that is bought. A plan sold by contact has none.
func PlanFeature(p Plan) string {
	switch p {
	case Free:
		return FeatureSignin
	case Pro:
		return FeaturePlanPro
	case Team:
		return FeaturePlanTeam
	}

	return ""
}

// NoAdsFeature is the line of a plan that says it shows no ads. No card
// says it: the site sells no ad space, so it is no feature of a plan.
const NoAdsFeature = "No ads"

// CardFeatures is a plan's feature list as a card shows it on this instance:
// only what works here. A line whose feature is not live (the weekly email
// without mail, an alert without a way to send it) is left out, not marked
// "coming soon": a card sells what a buyer gets today. "No ads" is left out
// too: the site sells no ad space, so it is no feature of a plan.
func (c Capabilities) CardFeatures(features []string) []string {
	out := make([]string, 0, len(features))

	for _, f := range features {
		switch {
		case f == NoAdsFeature:
		case f == WeeklyFeature && !c.Live(FeatureWeeklyEmail):
		case alertLine(f) && !c.Live(FeatureAlerts):
		case (strings.HasSuffix(f, "API calls a month") || strings.HasSuffix(f, "in the data API") || strings.HasPrefix(f, "Data API history")) && !c.Live(FeatureAPI):
		case strings.HasSuffix(f, ownCallsSuffix) && !c.Live(FeatureProbes):
		default:
			out = append(out, f)
		}
	}

	// A card with nothing under its first line has no first line either.
	if len(out) == 1 && out[0] == EverythingInFree {
		return out[:0]
	}

	return out
}

// alertLine reports whether a card's line promises an alert.
func alertLine(f string) bool {
	return strings.HasPrefix(f, "Email alerts") || strings.HasPrefix(f, "Alerts for") || strings.HasSuffix(f, " alerts")
}
