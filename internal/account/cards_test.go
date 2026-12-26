package account

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// The pricing cards state allowances. Every such line is written from the
// plan's Limits, so a card cannot promise what the plan does not hold: the
// test changes a limit and expects the card to follow.

func card(t *testing.T, p Plan) string {
	t.Helper()

	for _, c := range Catalogue() {
		if c.Plan == p {
			return strings.Join(c.Features, " | ")
		}
	}

	t.Fatalf("no card for %s", p)

	return ""
}

// thousands writes a count the way the cards do: 10,000.
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}

	return s
}

func TestPlanCardsStateTheLimitsInForce(t *testing.T) {
	for _, p := range Plans {
		l := LimitsFor(p)
		text := card(t, p)

		has := func(line string) bool { return strings.Contains(text, line) }

		// Nothing the code does not keep.
		for _, never := range []string{"instant", "Unlimited instant", "Custom probe regions", "Data exports", "export", "RSS feeds", "90-day history", "1-year history", "and history"} {
			if has(never) {
				t.Errorf("%s card says %q: %s", p, never, text)
			}
		}

		// Pro's card leaves out private checks (TestProCardIsWhatProIsSoldAs)
		// and states its alert services against Free's.
		if p == Pro {
			continue
		}

		if p == Free {
			// The cards above this say "Everything in …" instead.
			if got, want := has("Drift alerts"), l.DriftAlerts; got != want {
				t.Errorf("%s card: drift alerts listed=%v, in the plan=%v", p, got, want)
			}

			slack := false
			for _, k := range l.Channels {
				slack = slack || k == ChannelSlack
			}

			if got := has("Slack, Discord, Google Chat and webhook alerts"); got != slack {
				t.Errorf("%s card: Slack listed=%v, in the plan=%v", p, got, slack)
			}

			if got, want := has("No ads"), !l.Ads; got != want {
				t.Errorf("%s card: no ads listed=%v, in the plan=%v", p, got, want)
			}
		}

		if got, want := has("SLA reports"), l.SLAReports && p == Team; got != want {
			t.Errorf("%s card: SLA reports listed=%v, want %v", p, got, want)
		}

		switch n := l.APICallsPerMonth; {
		case n == 0:
			if has("API") {
				t.Errorf("%s card mentions the API; the plan has none: %s", p, text)
			}
		case n == Unlimited:
			if !has("Unlimited API calls") {
				t.Errorf("%s card: %s", p, text)
			}
		default:
			if want := thousands(n) + " API calls a month"; !has(want) {
				t.Errorf("%s card does not say %q: %s", p, want, text)
			}

			if want := fmt.Sprintf("Data API history from our first reading, up to %d days", l.HistoryDays); !has(want) {
				t.Errorf("%s card does not say %q: %s", p, want, text)
			}
		}

		switch n := l.PrivateProbes; {
		case n == 0:
			if has("of your own calls") {
				t.Errorf("%s card mentions checks of own calls; the plan has none", p)
			}
		case n == Unlimited:
			if !has("Unlimited checks of your own calls") {
				t.Errorf("%s card: %s", p, text)
			}
		default:
			if want := fmt.Sprintf("%d checks of your own calls", n); !has(want) {
				t.Errorf("%s card does not say %q: %s", p, want, text)
			}
		}

		if l.Seats > 1 && !has(fmt.Sprintf("%d seats", l.Seats)) {
			t.Errorf("%s card does not give its %d seats: %s", p, l.Seats, text)
		}

		if l.MaxAlertServices != Unlimited && !has(fmt.Sprintf("Alerts for %d services", l.MaxAlertServices)) {
			t.Errorf("%s card does not give its %d alert services: %s", p, l.MaxAlertServices, text)
		}
	}

	// Change the limits: the cards and the quota line follow.
	saved := limits[Pro]
	t.Cleanup(func() { limits[Pro] = saved })

	changed := saved
	changed.APICallsPerMonth, changed.PrivateProbes, changed.HistoryDays, changed.DriftAlerts = 25_000, 4, 30, false
	limits[Pro] = changed

	text := card(t, Pro)
	for _, want := range []string{"25,000 API calls a month", "Data API history from our first reading, up to 30 days"} {
		if !strings.Contains(text, want) {
			t.Errorf("after the change the Pro card does not say %q: %s", want, text)
		}
	}

	if strings.Contains(text, "Drift alerts") || strings.Contains(text, "private probe") {
		t.Errorf("the Pro card lists what the plan does not sell: %s", text)
	}

	if got, want := QuotaLine(Pro), "25,000 calls a month, history window 30 days"; got != want {
		t.Errorf("QuotaLine(Pro) = %q, want %q", got, want)
	}
}

// The quota /docs/api lists for a plan is the plan's own.
func TestQuotaLine(t *testing.T) {
	for _, p := range Plans {
		l := LimitsFor(p)
		got := QuotaLine(p)

		switch n := l.APICallsPerMonth; {
		case n == 0:
			if got != "no API keys" {
				t.Errorf("QuotaLine(%s) = %q", p, got)
			}
		case n == Unlimited:
			if !strings.HasPrefix(got, "unlimited calls") {
				t.Errorf("QuotaLine(%s) = %q", p, got)
			}
		default:
			if want := fmt.Sprintf("%s calls a month, history window %d days", thousands(n), l.HistoryDays); got != want {
				t.Errorf("QuotaLine(%s) = %q, want %q", p, got, want)
			}
		}

		if regexp.MustCompile(`\d{5,}`).MatchString(got) {
			t.Errorf("QuotaLine(%s) has an ungrouped number: %q", p, got)
		}
	}
}

// A refusal names the channel as people write it.
func TestChannelRefusalNamesTheChannel(t *testing.T) {
	saved := limits[Free]
	t.Cleanup(func() { limits[Free] = saved })

	emailOnly := saved
	emailOnly.Channels = []string{ChannelEmail}
	limits[Free] = emailOnly

	for kind, want := range map[string]string{ChannelSlack: "Slack alerts", ChannelDiscord: "Discord alerts", ChannelWebhook: "webhook alerts"} {
		err := CanUseChannel(Free, kind)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CanUseChannel(free, %s) = %v, want it to say %q", kind, err, want)
		}
	}

	if err := CanUseChannel(Free, "pager"); err == nil || strings.Contains(err.Error(), `"`) {
		t.Errorf("an unknown kind is refused with %v", err)
	}
}

// The dashboard states what the plan holds in the plan's own numbers, each
// with the thing it counts and with thousands grouped.
func TestDashboardStatesProbesAndAPICallsAsThePlanHoldsThem(t *testing.T) {
	plain := regexp.MustCompile(`<[^>]*>`)

	for _, p := range Plans {
		l := LimitsFor(p)

		r := newHandlerRig(t, "https://health.example")
		cookie, s := r.signIn("ada@example.com")
		r.repo.teams[s.TeamID] = teamRow(s.TeamID, string(p))

		page := strings.Join(strings.Fields(plain.ReplaceAllString(r.pages(cookie, "/app/checks", "/app/keys"), " ")), " ")

		// Checks of their own calls: a number with its noun, or nothing on a plan with none.
		probes := "Your plan includes " + quantity(l.PrivateProbes, "check", "checks") + "."
		if got, want := strings.Contains(page, probes), l.PrivateProbes != 0; got != want {
			t.Errorf("%s: %q shown=%v, want %v", p, probes, got, want)
		}

		if regexp.MustCompile(`Your plan includes (\d+|unlimited)\.`).MatchString(page) {
			t.Errorf("%s: a limit is stated without what it counts", p)
		}

		// API calls: grouped, and not shown on a plan without keys.
		quota := "unlimited"
		if l.APICallsPerMonth != Unlimited {
			quota = thousands(l.APICallsPerMonth)
		}

		usage := "Calls this month 0 of " + quota
		if got, want := strings.Contains(page, usage), l.APICallsPerMonth != 0; got != want {
			t.Errorf("%s: %q shown=%v, want %v", p, usage, got, want)
		}

		if strings.Contains(page, "Calls this month 0 of 0") || regexp.MustCompile(`Calls this month 0 of \d{5,}`).MatchString(page) {
			t.Errorf("%s: the API usage line is wrong or ungrouped", p)
		}
	}
}

// The Pro card lists what Pro adds to Free that works today, written from
// the plan's limits, and nothing else, with the checks of your own calls first.
func TestProCardIsWhatProIsSoldAs(t *testing.T) {
	want := []string{
		EverythingInFree,
		"5 checks of your own calls",
		"Alerts for unlimited services (Free: 3)",
		InstantEmailFeature,
		"Drift alerts",
		"10,000 API calls a month",
		"Data API history from our first reading, up to 90 days",
		NoAdsFeature,
	}

	var got []string

	for _, c := range Catalogue() {
		if c.Plan == Pro {
			got = c.Features
		}
	}

	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Pro card = %q\nwant %q", got, want)
	}
}

// A card line whose feature does not work here is left out, never marked
// "coming soon".
func TestCardsLeaveOutWhatIsNotLive(t *testing.T) {
	var pro []string

	for _, c := range Catalogue() {
		if c.Plan == Pro {
			pro = c.Features
		}
	}

	none := Capabilities{}.CardFeatures(pro)
	if len(none) != 0 {
		t.Errorf("with nothing live, the Pro card = %q", none)
	}

	live := Capabilities{Mail: true, SignIn: true, buy: map[Plan]bool{Pro: true}}.CardFeatures(pro)
	if len(live) != len(pro)-1 { // all but "No ads"
		t.Errorf("with alerts and the API live, the Pro card = %q", live)
	}

	for _, f := range append(none, live...) {
		if strings.Contains(f, "coming soon") || f == NoAdsFeature {
			t.Errorf("a card line reads %q", f)
		}
	}
}
