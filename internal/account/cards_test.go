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

		// Pro is sold for checks of your own key: its card says that and
		// nothing else (TestProCardIsWhatProIsSoldAs).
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

			if got := has("Slack and webhook alerts"); got != slack {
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

			if want := fmt.Sprintf("%d days of history in the data API", l.HistoryDays); !has(want) {
				t.Errorf("%s card does not say %q: %s", p, want, text)
			}
		}

		switch n := l.PrivateProbes; {
		case n == 0:
			if has("private probe") {
				t.Errorf("%s card mentions private probes; the plan has none", p)
			}
		case n == Unlimited:
			if !has("Unlimited private probes") {
				t.Errorf("%s card: %s", p, text)
			}
		default:
			if want := fmt.Sprintf("%d private probes", n); !has(want) {
				t.Errorf("%s card does not say %q: %s", p, want, text)
			}
		}

		if l.Seats > 1 && !has(fmt.Sprintf("%d seats", l.Seats)) {
			t.Errorf("%s card does not give its %d seats: %s", p, l.Seats, text)
		}

		if l.MaxAlertServices != Unlimited && !has(fmt.Sprintf("Email alerts for %d services", l.MaxAlertServices)) {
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
	if want := "on up to 4 models you use"; !strings.Contains(text, want) {
		t.Errorf("after the change the Pro card does not say %q: %s", want, text)
	}

	if strings.Contains(text, "Drift alerts") || strings.Contains(text, "API calls") || strings.Contains(text, "history") {
		t.Errorf("the Pro card lists an allowance it is not sold for: %s", text)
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
	for kind, want := range map[string]string{ChannelSlack: "Slack alerts", ChannelWebhook: "webhook alerts"} {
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

		out, err := r.req(r.h.Dashboard, exchange(cookie, nil), "")
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}

		page := strings.Join(strings.Fields(plain.ReplaceAllString(html(t, out), " ")), " ")

		// Private probes: a number with its noun, or nothing on a plan with none.
		probes := "Your plan includes " + quantity(l.PrivateProbes, "private probe", "private probes") + "."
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

		usage := "Used 0 of " + quota + " calls this month."
		if got, want := strings.Contains(page, usage), l.APICallsPerMonth != 0; got != want {
			t.Errorf("%s: %q shown=%v, want %v", p, usage, got, want)
		}

		if strings.Contains(page, "Used 0 of 0 calls") || regexp.MustCompile(`of \d{5,} calls`).MatchString(page) {
			t.Errorf("%s: the API usage line is wrong or ungrouped", p)
		}
	}
}

// Pro is sold as checks of your own calls on the models you use, with your
// key kept on your side and an alert when your calls fail, and its card says
// exactly that: no private
// probe count, API quota or history window, which are not what it is sold
// for. The lines follow the plan's limits.
func TestProCardIsWhatProIsSoldAs(t *testing.T) {
	want := []string{
		"Checks your own calls as often as every minute, on up to 5 models you use",
		"Your key stays with you: a script you run sends only status and timing",
		"Email, Slack or webhook alert when your own calls fail",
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

	saved := limits[Pro]
	t.Cleanup(func() { limits[Pro] = saved })

	one := saved
	one.PrivateProbes, one.Channels = 1, []string{ChannelEmail}
	limits[Pro] = one

	if got, want := card(t, Pro), "Checks your own calls as often as every minute, on 1 model you use | Your key stays with you: a script you run sends only status and timing | Email alert when your own calls fail"; got != want {
		t.Errorf("with one model and email only, the Pro card = %q, want %q", got, want)
	}
}

// A line about your own key is marked "coming soon" until private probes
// work on this instance, and the alert line until alerts work too.
func TestOwnKeyLinesSayComingSoonUntilLive(t *testing.T) {
	lines := ownKey(Pro)

	probes := Capabilities{SignIn: true, Vault: true, buy: map[Plan]bool{Pro: true}}
	both := probes
	both.Mail = true

	for _, tc := range []struct {
		name  string
		caps  Capabilities
		marks []bool
	}{
		{"nothing live", Capabilities{}, []bool{true, true, true}},
		{"alerts but no probes", Capabilities{Mail: true, SignIn: true}, []bool{true, true, true}},
		{"probes but no alerts", probes, []bool{false, false, true}},
		{"both", both, []bool{false, false, false}},
	} {
		caps := tc.caps
		if caps.Live(FeatureProbes) == tc.marks[0] {
			t.Fatalf("%s: the test's capabilities are not what it says", tc.name)
		}

		out := caps.CardFeatures(lines)
		for i, soon := range tc.marks {
			if got := strings.HasSuffix(out[i], " (coming soon)"); got != soon {
				t.Errorf("%s: %q marked %v, want %v", tc.name, out[i], got, soon)
			}
		}
	}
}
