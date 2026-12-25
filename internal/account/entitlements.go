// Package account is sign-in, sessions, teams, billing, API keys, private
// probes and the newsletter: everything that belongs to a signed-in visitor.
package account

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// This file is the only place in the program that knows what a plan
// includes. Everything else asks one of the Can*/Limits functions below and
// never compares plan names, so a change to a plan is a change to this file.

// Plan is the value of teams.plan.
type Plan string

const (
	Free       Plan = "free"
	Pro        Plan = "pro"
	Team       Plan = "team"
	Enterprise Plan = "enterprise"
)

// Plans lists every plan in the order the pricing page shows them.
var Plans = []Plan{Free, Pro, Team, Enterprise}

// ParsePlan reads a stored plan. Anything unknown is Free: a typo in the
// database must never grant a paid feature.
func ParsePlan(s string) Plan {
	for _, p := range Plans {
		if string(p) == s {
			return p
		}
	}

	return Free
}

// Unlimited is the value of a numeric limit that has no ceiling. It is
// negative on purpose: zero is a real limit ("none"), as in the free plan's
// zero private probes.
const Unlimited = -1

// Alert channel kinds, as stored in alert_channels.kind.
const (
	ChannelEmail   = "email"
	ChannelSlack   = "slack"
	ChannelDiscord = "discord"
	ChannelWebhook = "webhook"
)

// ChannelKinds lists every channel kind, in the order the dashboard offers
// them.
var ChannelKinds = []string{ChannelEmail, ChannelSlack, ChannelDiscord, ChannelWebhook}

// Limits is what one plan includes. Numeric fields may be Unlimited.
type Limits struct {
	MaxAlertServices int      // services a team can have alert rules for
	Channels         []string // alert channel kinds the plan may send to
	// InstantEmail: an email alert is sent when it happens. Without it the
	// plan's email alerts wait for one daily digest.
	InstantEmail bool
	// OwnEmails is how many emails a UTC day a team gets at once about its
	// own services, on every plan. The other channels have no such number.
	OwnEmails     int
	DriftAlerts   bool
	PrivateProbes int
	// Services is how many private targets a team may have while My services
	// is on (SITES_PRIVATE): its websites and endpoints, and on a plan with
	// PrivateProbes also its checks of model calls. It then takes the place
	// of PrivateProbes. FastestCheck is the shortest interval of a website.
	Services         int
	FastestCheck     time.Duration
	Seats            int
	HistoryDays      int
	APICallsPerMonth int
	SLAReports       bool
	Ads              bool
	Exports          bool
}

var limits = map[Plan]Limits{
	Free: {
		MaxAlertServices: 3, Channels: ChannelKinds, PrivateProbes: 0, Services: 20, FastestCheck: 5 * time.Minute, OwnEmails: 4, Seats: 1,
		HistoryDays: 7, APICallsPerMonth: 0, Ads: true,
	},
	Pro: {
		MaxAlertServices: Unlimited, Channels: ChannelKinds, InstantEmail: true,
		DriftAlerts: true, PrivateProbes: 5, Services: 100, FastestCheck: time.Minute, OwnEmails: 20, Seats: 1, HistoryDays: 90, APICallsPerMonth: 10_000,
	},
	Team: {
		MaxAlertServices: Unlimited, Channels: ChannelKinds, InstantEmail: true,
		DriftAlerts: true, PrivateProbes: 15, Services: 100, FastestCheck: time.Minute, OwnEmails: 20, Seats: 10, HistoryDays: 365, APICallsPerMonth: 200_000,
		SLAReports: true,
	},
	Enterprise: {
		MaxAlertServices: Unlimited, Channels: ChannelKinds, InstantEmail: true,
		DriftAlerts: true, PrivateProbes: Unlimited, Services: 100, FastestCheck: time.Minute, OwnEmails: 20, Seats: Unlimited, HistoryDays: Unlimited,
		APICallsPerMonth: Unlimited, SLAReports: true, Exports: true,
	},
}

// LimitsFor returns what a plan includes. An unknown plan gets Free's limits.
func LimitsFor(p Plan) Limits {
	l, ok := limits[p]
	if !ok {
		l = limits[Free]
	}

	// The caller gets its own slice; the table stays immutable.
	l.Channels = append([]string(nil), l.Channels...)

	return l
}

// Refusal is the error of a Can* check. Its text is written for the visitor
// and says which plan lifts the limit.
type Refusal struct {
	Message string
}

func (r Refusal) Error() string { return r.Message }

// StatusCode makes GoFr answer 403 when a refusal is returned from a handler.
func (Refusal) StatusCode() int { return 403 }

func refuse(format string, args ...any) error { return Refusal{Message: fmt.Sprintf(format, args...)} }

// quantity words a limit with what it counts: "1 seat", "10 seats",
// "unlimited seats".
func quantity(n int, one, many string) string {
	switch n {
	case Unlimited:
		return "unlimited " + many
	case 1:
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", n, many)
}

// within reports whether one more fits under a limit when current are in use.
func within(limit, current int) bool { return limit == Unlimited || current < limit }

// CanAddAlert reports whether a team that already alerts on current services
// may add one more.
func CanAddAlert(p Plan, current int) error {
	l := LimitsFor(p)
	if within(l.MaxAlertServices, current) {
		return nil
	}

	return refuse("The %s plan includes alerts for %s. Upgrade to Pro for unlimited alerts.", Name(p), quantity(l.MaxAlertServices, "service", "services"))
}

// CanAddAlerts reports whether a team with alerts for covered services may
// add a pick that brings adding new ones. The pick is taken whole or not at
// all; a pick of one is refused in the words of CanAddAlert.
func CanAddAlerts(p Plan, covered, adding int) error {
	lim := LimitsFor(p).MaxAlertServices
	if lim == Unlimited || covered+adding <= lim {
		return nil
	}

	// With no room left, the words of CanAddAlert: there is no number to give.
	room := lim - covered
	if room <= 0 {
		return CanAddAlert(p, covered)
	}

	return refuse("The %s plan includes alerts for %s. You can add %s. Upgrade to Pro for unlimited alerts.",
		Name(p), quantity(lim, "service", "services"), quantity(room, "more service", "more services"))
}

// AlertActive reports whether the rule for a team's position-th service
// (1-based, oldest first) still fires. After a downgrade the rules stay; the
// ones beyond the plan's allowance go quiet.
func AlertActive(p Plan, position int) bool {
	return within(LimitsFor(p).MaxAlertServices, position-1)
}

// CanUseChannel reports whether a plan may send alerts to a channel kind.
func CanUseChannel(p Plan, kind string) error {
	for _, k := range LimitsFor(p).Channels {
		if k == kind {
			return nil
		}
	}

	for _, k := range ChannelKinds {
		if k == kind {
			return refuse("The %s plan does not include %s alerts. Upgrade to Pro to add them.", Name(p), channelName(kind))
		}
	}

	return refuse("That kind of channel is not known. Choose email, Slack, Discord or webhook. For Google Chat, choose webhook.")
}

// OwnMail is a team's email about its own services today: how many went out,
// how many its plan includes, and whether the next one would wait for the
// daily email.
type OwnMail struct {
	Used, Limit int
	Out         bool
}

// InstantEmail reports whether a plan's email alerts go out when they
// happen. Otherwise they wait for the daily digest.
func InstantEmail(p Plan) bool { return LimitsFor(p).InstantEmail }

// channelName is a channel kind as it is written in a sentence.
func channelName(kind string) string {
	switch kind {
	case ChannelSlack:
		return "Slack"
	case ChannelDiscord:
		return "Discord"
	}

	return kind
}

// CanUseDriftAlerts reports whether a plan includes model-drift alerts.
func CanUseDriftAlerts(p Plan) error {
	if LimitsFor(p).DriftAlerts {
		return nil
	}

	return refuse("The %s plan does not include drift alerts. Upgrade to Pro to add them.", Name(p))
}

// CanAddPrivateProbe reports whether a team with current private probes may
// add one more.
func CanAddPrivateProbe(p Plan, current int) error {
	l := LimitsFor(p)
	if within(l.PrivateProbes, current) {
		return nil
	}

	if l.PrivateProbes == 0 {
		return refuse("The %s plan does not include private probes. Upgrade to Pro for %d.", Name(p), LimitsFor(Pro).PrivateProbes)
	}

	return refuse("The %s plan includes %s. Upgrade for more.", Name(p), quantity(l.PrivateProbes, "private probe", "private probes"))
}

// PrivateProbeActive reports whether a team's position-th private probe
// (1-based, oldest first) still runs.
func PrivateProbeActive(p Plan, position int) bool {
	return within(LimitsFor(p).PrivateProbes, position-1)
}

// CanAddSeat reports whether a team with current members may add one more.
func CanAddSeat(p Plan, current int) error {
	l := LimitsFor(p)
	if within(l.Seats, current) {
		return nil
	}

	// Only Pro is sold: a plan with more seats is arranged by contact.
	if l.Seats == 1 {
		return refuse("The %s plan has a single seat. Contact us for more seats.", Name(p))
	}

	return refuse("The %s plan includes %s. Contact us for more.", Name(p), quantity(l.Seats, "seat", "seats"))
}

// SeatLimit is the number of seats a plan includes. It may be Unlimited.
func SeatLimit(p Plan) int { return LimitsFor(p).Seats }

// SeatActive reports whether the holder of a team's position-th seat
// (1-based: the owner first, then members in the order they joined) can act
// in the team. After a downgrade the members stay; the ones beyond the plan's
// seats cannot act in the team until its plan includes their seat again. The
// owner always can: a team nobody could act in could not be upgraded either.
func SeatActive(p Plan, role string, position int) bool {
	return role == store.RoleOwner || within(SeatLimit(p), position-1)
}

// seatReason tells a member why a team's seat is not theirs to use. It is
// shown in the team switcher and when a switch is refused.
func seatReason(teamName string, p Plan) string {
	return fmt.Sprintf("%q is on the %s plan, which includes %s. Your seat is beyond that, so you cannot act in this team. "+
		"Nothing was deleted: your access returns as soon as the plan includes your seat.",
		teamName, Name(p), quantity(SeatLimit(p), "seat", "seats"))
}

// CanCreateAPIKey reports whether a plan includes keyed API access.
func CanCreateAPIKey(p Plan) error {
	if LimitsFor(p).APICallsPerMonth != 0 {
		return nil
	}

	return refuse("The %s plan does not include API keys. Upgrade to Pro for %s calls a month.", Name(p), grouped(LimitsFor(Pro).APICallsPerMonth))
}

// HistoryWindow is how far back a plan may read history. bounded is false
// when the plan has no limit, in which case the duration is zero and must
// not be used as a cut-off.
func HistoryWindow(p Plan) (window time.Duration, bounded bool) {
	d := LimitsFor(p).HistoryDays
	if d == Unlimited {
		return 0, false
	}

	return time.Duration(d) * 24 * time.Hour, true
}

// APIQuota is the number of keyed API calls a plan includes per month.
// bounded is false when the plan has no limit.
func APIQuota(p Plan) (calls int64, bounded bool) {
	n := LimitsFor(p).APICallsPerMonth
	if n == Unlimited {
		return 0, false
	}

	return int64(n), true
}

// APICallAllowed reports whether a team that has made used calls this month
// may make one more.
func APICallAllowed(p Plan, used int64) bool {
	quota, bounded := APIQuota(p)

	return !bounded || used < quota
}

// ShowAds reports whether pages shown to this plan carry ads.
func ShowAds(p Plan) bool { return LimitsFor(p).Ads }

// HasSLAReports reports whether a plan includes SLA reports.
func HasSLAReports(p Plan) bool { return LimitsFor(p).SLAReports }

// CanExport reports whether a plan includes data exports.
func CanExport(p Plan) bool { return LimitsFor(p).Exports }

// SelfServe reports whether a plan can be bought through checkout. Free
// needs no checkout and Enterprise is sold by contact.
func SelfServe(p Plan) bool { return p == Pro || p == Team }

// Name is the display name of a plan.
func Name(p Plan) string {
	switch p {
	case Pro:
		return "Pro"
	case Team:
		return "Team"
	case Enterprise:
		return "Enterprise"
	}

	return "Free"
}

// Card is one plan on the pricing page.
type Card struct {
	Plan     Plan
	Name     string
	PriceUSD string // "$9", or "" when sold by contact
	PriceINR string // "₹749"
	Period   string // "per month", or ""
	// PerYear is the price when paid a year at a time ("$79"), or "" when
	// the plan is only sold by the month.
	PerYear string
	// MonthOffer and YearOffer say, when the price of that period comes from
	// an offer, until when it can be had, how long it stays and what the full
	// price is.
	MonthOffer, YearOffer string
	Contact               bool
	Features              []string
}

// The card lines about email alerts: a plan sends them when they happen, or
// in one email a day.
const (
	InstantEmailFeature = "Email alerts as they happen"
	DigestEmailFeature  = "Email alerts once a day, in one mail"
)

// DriftAlertsFeature is the card's line about drift alerts. A page shows it
// only once a model has a drift score (WithoutDriftAlerts).
const DriftAlertsFeature = "Drift alerts"

// WithoutDriftAlerts is a card's lines without the one about drift alerts,
// for while there are no drift scores to alert on.
func WithoutDriftAlerts(features []string) []string {
	out := make([]string, 0, len(features))

	for _, f := range features {
		if f != DriftAlertsFeature {
			out = append(out, f)
		}
	}

	return out
}

// TrialDays is the free trial a paid plan bought through checkout starts
// with, monthly or yearly alike.
const TrialDays = 14

// Trial is the card's line about the free trial.
func Trial() string { return fmt.Sprintf("%d-day free trial", TrialDays) }

// Save is what paying a year at a time saves on twelve months, in words
// ("Save 27%"), or "" when the card has no yearly price.
func (c Card) Save() string {
	month, err1 := strconv.Atoi(strings.TrimPrefix(c.PriceUSD, "$"))
	year, err2 := strconv.Atoi(strings.TrimPrefix(c.PerYear, "$"))

	if err1 != nil || err2 != nil || month <= 0 || year >= 12*month {
		return ""
	}

	return fmt.Sprintf("Save %d%%", (100*(12*month-year)+6*month)/(12*month))
}

// Catalogue returns the plan cards for the pricing page, at the full price. An
// offer that runs is put on by Quote.Put.
func Catalogue() []Card {
	return []Card{
		{
			Plan: Free, Name: Name(Free), PriceUSD: "$0", PriceINR: "₹0",
			Features: append(append([]string{"Live status of every service"}, allowances(Free, "")...), "Status badges and RSS feed", WeeklyFeature),
		},
		{Plan: Pro, Name: Name(Pro), PriceUSD: dollars(FullPrice().Month), PriceINR: "₹749", Period: "per month", PerYear: dollars(FullPrice().Year), Features: proFeatures()},
		{
			Plan: Team, Name: Name(Team), PriceUSD: "$99", PriceINR: "₹4,999", Period: "per month",
			Features: append([]string{"Everything in " + Name(Pro)}, allowances(Team, Pro)...),
		},
		{
			Plan: Enterprise, Name: Name(Enterprise), Contact: true,
			Features: append([]string{"Everything in " + Name(Team)}, allowances(Enterprise, Team)...),
		},
	}
}

// EverythingInFree starts the Pro card.
const EverythingInFree = "Everything in Free, plus"

// ownCallsSuffix ends the card's line about checks of the buyer's own calls.
const ownCallsSuffix = " of your own calls"

// CancelWords is how a paid plan is cancelled, as the pricing page and the
// Billing page both say it.
const CancelWords = "The team owner can cancel under Billing in the dashboard, with Manage subscription, " +
	"or you can write to us from the address you signed in with and we cancel within one working day. " +
	"The plan stays active until the end of the month or year you paid for, and you are not charged again."

// proFeatures is the Pro card: what Pro adds to Free that works today,
// written from its Limits. The checks of the buyer's own calls come first.
func proFeatures() []string {
	out := []string{EverythingInFree}

	if n := LimitsFor(Pro).PrivateProbes; n > 0 {
		out = append(out, quantity(n, "check", "checks")+ownCallsSuffix)
	}

	for _, f := range allowances(Pro, Free) {
		if !strings.HasSuffix(f, "private probes") && !strings.HasSuffix(f, "private probe") {
			out = append(out, f)
		}
	}

	return out
}

// grouped writes a count with its thousands grouped: "10,000".
func grouped(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}

	return s
}

// sentence starts a line with a capital: "unlimited seats" → "Unlimited seats".
func sentence(s string) string {
	if s == "" {
		return s
	}

	return strings.ToUpper(s[:1]) + s[1:]
}

// allowances is the lines of a plan's card that state what the plan holds.
// Each is written from the plan's Limits and nothing else, so a card cannot
// promise what no check grants. With above set, only what the plan adds to
// that one is listed: its card opens with "Everything in …".
func allowances(p, above Plan) []string {
	l := LimitsFor(p)

	// base is the plan this card builds on; with none, every line is new.
	base, building := Limits{Seats: 1, Ads: true}, above != ""
	if building {
		base = LimitsFor(above)
	}

	var out []string

	has := func(kinds []string, kind string) bool {
		for _, k := range kinds {
			if k == kind {
				return true
			}
		}

		return false
	}
	posted := func(kinds []string) bool { return has(kinds, ChannelSlack) || has(kinds, ChannelWebhook) }

	if !building || l.MaxAlertServices != base.MaxAlertServices {
		switch {
		case l.MaxAlertServices == Unlimited && building && base.MaxAlertServices != Unlimited:
			out = append(out, fmt.Sprintf("Alerts for unlimited services (%s: %d)", Name(above), base.MaxAlertServices))
		case l.MaxAlertServices == Unlimited:
			out = append(out, "Alerts for unlimited services")
		case posted(l.Channels):
			out = append(out, "Alerts for "+quantity(l.MaxAlertServices, "service", "services"))
		default:
			out = append(out, "Email alerts for "+quantity(l.MaxAlertServices, "service", "services"))
		}
	}

	if posted(l.Channels) && !posted(base.Channels) {
		if has(l.Channels, ChannelDiscord) {
			out = append(out, "Slack, Discord, Google Chat and webhook alerts")
		} else {
			out = append(out, "Slack and webhook alerts")
		}
	}

	switch {
	case l.InstantEmail && !base.InstantEmail:
		out = append(out, InstantEmailFeature)
	case has(l.Channels, ChannelEmail) && !l.InstantEmail && !building:
		out = append(out, DigestEmailFeature)
	}

	if l.DriftAlerts && !base.DriftAlerts {
		out = append(out, DriftAlertsFeature)
	}

	if l.Seats != base.Seats {
		out = append(out, sentence(quantity(l.Seats, "seat", "seats")))
	}

	if l.PrivateProbes != base.PrivateProbes {
		out = append(out, sentence(quantity(l.PrivateProbes, "private probe", "private probes")))
	}

	if l.SLAReports && !base.SLAReports {
		out = append(out, "SLA reports")
	}

	if l.APICallsPerMonth != base.APICallsPerMonth {
		switch l.APICallsPerMonth {
		case 0:
		case Unlimited:
			out = append(out, "Unlimited API calls")
		default:
			out = append(out, grouped(l.APICallsPerMonth)+" API calls a month")
		}
	}

	// The history window only limits what a key may read through the API.
	// With no limit there is nothing to state: what we keep is not a plan's.
	if l.APICallsPerMonth != 0 && l.HistoryDays != Unlimited && l.HistoryDays != base.HistoryDays {
		out = append(out, historyFeature(l.HistoryDays))
	}

	if !l.Ads && base.Ads {
		out = append(out, NoAdsFeature)
	}

	return out
}

// historyFeature is the card's line about the data API's history. What a key
// may read starts no earlier than what we hold, so the line does not claim
// the whole window (WithHistorySince).
func historyFeature(days int) string {
	return fmt.Sprintf("Data API history from our first reading, up to %d days", days)
}

// WithHistorySince is a card's lines with the history line dated: since is
// the first reading we hold. Once it is older than the window, the line says
// the window. A zero since leaves the lines as they are.
func WithHistorySince(features []string, since, now time.Time) []string {
	if since.IsZero() {
		return features
	}

	out := append([]string(nil), features...)

	for i, f := range out {
		for _, p := range []Plan{Pro, Team} {
			days := LimitsFor(p).HistoryDays
			if days == Unlimited || f != historyFeature(days) {
				continue
			}

			if now.Sub(since) >= time.Duration(days)*24*time.Hour {
				out[i] = fmt.Sprintf("%d days of history in the data API", days)
			} else {
				out[i] = fmt.Sprintf("Data API history since %s, up to %d days", since.UTC().Format("2 Jan 2006"), days)
			}
		}
	}

	return out
}

// QuotaLine is a plan's keyed API allowance in words, as /docs/api lists it.
func QuotaLine(p Plan) string {
	l := LimitsFor(p)

	switch l.APICallsPerMonth {
	case 0:
		return "no API keys"
	case Unlimited:
		if l.HistoryDays == Unlimited {
			return "unlimited calls, no plan limit on history"
		}

		return fmt.Sprintf("unlimited calls, history window %d days", l.HistoryDays)
	}

	if l.HistoryDays == Unlimited {
		return grouped(l.APICallsPerMonth) + " calls a month, no plan limit on history"
	}

	return fmt.Sprintf("%s calls a month, history window %d days", grouped(l.APICallsPerMonth), l.HistoryDays)
}

// Offered reports whether a plan is offered to anyone: Free and Pro. Team and
// Enterprise stay in the code, for teams already on them, and are not shown
// on the pricing page, in billing or in any upsell.
func Offered(p Plan) bool { return p == Free || p == Pro }

// Upgrades returns the cards of the plans a team on p can buy through
// checkout: the offered self-serve plans above its own.
func Upgrades(p Plan) []Card {
	rank := map[Plan]int{}
	for i, q := range Plans {
		rank[q] = i
	}

	var out []Card

	for _, c := range Catalogue() {
		if SelfServe(c.Plan) && Offered(c.Plan) && rank[c.Plan] > rank[ParsePlan(string(p))] {
			out = append(out, c)
		}
	}

	return out
}

// googleChatHost is the host of every Google Chat incoming webhook.
const googleChatHost = "chat.googleapis.com"

// IsGoogleChat reports whether a webhook URL is a Google Chat incoming
// webhook: https, the host exactly chat.googleapis.com and a path under
// /v1/spaces/. Such a channel is posted Chat's own {"text": ...}, unsigned;
// a host that only looks like it gets the signed event JSON.
func IsGoogleChat(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}

	return u.Scheme == "https" && strings.EqualFold(u.Host, googleChatHost) && strings.HasPrefix(u.Path, "/v1/spaces/")
}

// ChannelName is what a channel is called: the name its team gave it, or
// else what it is.
func ChannelName(c store.AlertChannel) string {
	if c.Name != "" {
		return c.Name
	}

	return ChannelLabel(c.Kind, c.Target)
}

// ChannelLabel is what a channel is. A webhook to Google Chat
// is named for it; its target, the host and the end of the URL, says so.
func ChannelLabel(kind, target string) string {
	switch kind {
	case ChannelEmail:
		return "Email"
	case ChannelSlack:
		return "Slack"
	case ChannelDiscord:
		return "Discord"
	case ChannelWebhook:
		if strings.HasPrefix(strings.ToLower(target), googleChatHost+" ") {
			return "Google Chat"
		}

		return "Webhook"
	}

	return kind
}
