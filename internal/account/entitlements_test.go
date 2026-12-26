package account

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var allChannels = []string{ChannelEmail, ChannelSlack, ChannelDiscord, ChannelWebhook}

// TestLimitsTable pins every limit of every plan to the published pricing.
// A change to a plan must change this table too.
func TestLimitsTable(t *testing.T) {
	want := map[Plan]Limits{
		Free: {
			MaxAlertServices: 3, Channels: allChannels, InstantEmail: false, OwnEmails: 4, DriftAlerts: false, PrivateProbes: 0, Services: 20, FastestCheck: 5 * time.Minute, Seats: 1,
			HistoryDays: 7, APICallsPerMonth: 0, SLAReports: false, Ads: true, Exports: false,
		},
		Pro: {
			MaxAlertServices: Unlimited, Channels: allChannels, InstantEmail: true, OwnEmails: 20, DriftAlerts: true, PrivateProbes: 5, Services: 100, FastestCheck: time.Minute, Seats: 1,
			HistoryDays: 90, APICallsPerMonth: 10_000, SLAReports: false, Ads: false, Exports: false,
		},
		Team: {
			MaxAlertServices: Unlimited, Channels: allChannels, InstantEmail: true, OwnEmails: 20, DriftAlerts: true, PrivateProbes: 15, Services: 100, FastestCheck: time.Minute, Seats: 10,
			HistoryDays: 365, APICallsPerMonth: 200_000, SLAReports: true, Ads: false, Exports: false,
		},
		Enterprise: {
			MaxAlertServices: Unlimited, Channels: allChannels, InstantEmail: true, OwnEmails: 20, DriftAlerts: true, PrivateProbes: Unlimited, Services: 100, FastestCheck: time.Minute,
			Seats: Unlimited, HistoryDays: Unlimited, APICallsPerMonth: Unlimited, SLAReports: true, Ads: false,
			Exports: true,
		},
	}

	if len(want) != len(Plans) {
		t.Fatalf("table covers %d plans, there are %d", len(want), len(Plans))
	}

	for _, p := range Plans {
		if got := LimitsFor(p); !reflect.DeepEqual(got, want[p]) {
			t.Errorf("%s:\n got  %+v\n want %+v", p, got, want[p])
		}
	}
}

func TestLimitsForUnknownPlanIsFree(t *testing.T) {
	for _, p := range []Plan{"", "gold", "PRO", "enterprise "} {
		if got := LimitsFor(p); !reflect.DeepEqual(got, LimitsFor(Free)) {
			t.Errorf("LimitsFor(%q) = %+v, want Free's", p, got)
		}
	}
}

func TestLimitsForReturnsACopy(t *testing.T) {
	l := LimitsFor(Free)
	l.Channels[0] = "sms"

	if CanUseChannel(Free, "sms") == nil || CanUseChannel(Free, ChannelEmail) != nil {
		t.Fatal("mutating a returned Limits changed the plan table")
	}
}

func TestParsePlan(t *testing.T) {
	cases := map[string]Plan{
		"free": Free, "pro": Pro, "team": Team, "enterprise": Enterprise,
		"": Free, "Pro": Free, "admin": Free, " pro": Free,
	}

	for in, want := range cases {
		if got := ParsePlan(in); got != want {
			t.Errorf("ParsePlan(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCanAddAlert(t *testing.T) {
	cases := []struct {
		plan    Plan
		current int
		ok      bool
	}{
		{Free, 0, true}, {Free, 1, true},
		{Free, 2, true},  // the third alert fits
		{Free, 3, false}, // the fourth does not
		{Free, 4, false}, {Free, 100, false},
		{Pro, 0, true}, {Pro, 3, true}, {Pro, 10_000, true},
		{Team, 3, true}, {Team, 10_000, true},
		{Enterprise, 3, true}, {Enterprise, 1_000_000, true},
		{"unknown", 2, true}, {"unknown", 3, false},
	}

	for _, c := range cases {
		err := CanAddAlert(c.plan, c.current)
		if (err == nil) != c.ok {
			t.Errorf("CanAddAlert(%s, %d) = %v, want ok=%v", c.plan, c.current, err, c.ok)
		}

		if err != nil {
			var r Refusal
			if !errors.As(err, &r) || r.StatusCode() != 403 || !strings.Contains(r.Message, "Pro has no limit") {
				t.Errorf("CanAddAlert(%s, %d): refusal %#v should be a 403 that says where the limit ends", c.plan, c.current, err)
			}
		}
	}
}

func TestAlertActive(t *testing.T) {
	cases := []struct {
		plan     Plan
		position int
		active   bool
	}{
		{Free, 1, true}, {Free, 3, true}, {Free, 4, false}, {Free, 50, false},
		{Pro, 4, true}, {Team, 500, true}, {Enterprise, 5000, true},
	}

	for _, c := range cases {
		if got := AlertActive(c.plan, c.position); got != c.active {
			t.Errorf("AlertActive(%s, %d) = %v, want %v", c.plan, c.position, got, c.active)
		}
	}
}

func TestCanUseChannel(t *testing.T) {
	allowed := map[Plan]map[string]bool{
		Free:       {ChannelEmail: true, ChannelSlack: true, ChannelDiscord: true, ChannelWebhook: true},
		Pro:        {ChannelEmail: true, ChannelSlack: true, ChannelDiscord: true, ChannelWebhook: true},
		Team:       {ChannelEmail: true, ChannelSlack: true, ChannelDiscord: true, ChannelWebhook: true},
		Enterprise: {ChannelEmail: true, ChannelSlack: true, ChannelDiscord: true, ChannelWebhook: true},
	}

	for _, p := range Plans {
		for _, kind := range append(allChannels, "sms", "") {
			err := CanUseChannel(p, kind)
			if (err == nil) != allowed[p][kind] {
				t.Errorf("CanUseChannel(%s, %q) = %v, want allowed=%v", p, kind, err, allowed[p][kind])
			}
		}
	}
}

func TestBooleanEntitlements(t *testing.T) {
	type row struct{ drift, sla, ads, exports, keys, selfServe bool }

	want := map[Plan]row{
		Free:       {drift: false, sla: false, ads: true, exports: false, keys: false, selfServe: false},
		Pro:        {drift: true, sla: false, ads: false, exports: false, keys: true, selfServe: true},
		Team:       {drift: true, sla: true, ads: false, exports: false, keys: true, selfServe: true},
		Enterprise: {drift: true, sla: true, ads: false, exports: true, keys: true, selfServe: false},
	}

	for _, p := range Plans {
		got := row{
			drift: CanUseDriftAlerts(p) == nil, sla: HasSLAReports(p), ads: ShowAds(p), exports: CanExport(p),
			keys: CanCreateAPIKey(p) == nil, selfServe: SelfServe(p),
		}

		if got != want[p] {
			t.Errorf("%s: got %+v, want %+v", p, got, want[p])
		}
	}
}

func TestCanAddPrivateProbe(t *testing.T) {
	cases := []struct {
		plan    Plan
		current int
		ok      bool
	}{
		{Free, 0, false},
		{Pro, 0, true}, {Pro, 4, true}, {Pro, 5, false}, {Pro, 6, false},
		{Team, 14, true}, {Team, 15, false},
		{Enterprise, 15, true}, {Enterprise, 10_000, true},
	}

	for _, c := range cases {
		if err := CanAddPrivateProbe(c.plan, c.current); (err == nil) != c.ok {
			t.Errorf("CanAddPrivateProbe(%s, %d) = %v, want ok=%v", c.plan, c.current, err, c.ok)
		}
	}
}

func TestPrivateProbeActive(t *testing.T) {
	cases := []struct {
		plan     Plan
		position int
		active   bool
	}{
		{Free, 1, false}, // a downgrade to Free stops every private probe
		{Pro, 1, true}, {Pro, 5, true}, {Pro, 6, false},
		{Team, 15, true}, {Team, 16, false},
		{Enterprise, 1000, true},
	}

	for _, c := range cases {
		if got := PrivateProbeActive(c.plan, c.position); got != c.active {
			t.Errorf("PrivateProbeActive(%s, %d) = %v, want %v", c.plan, c.position, got, c.active)
		}
	}
}

func TestCanAddSeat(t *testing.T) {
	cases := []struct {
		plan    Plan
		current int
		ok      bool
	}{
		{Free, 0, true}, {Free, 1, false},
		{Pro, 1, false},
		{Team, 1, true}, {Team, 9, true}, {Team, 10, false},
		{Enterprise, 10, true}, {Enterprise, 5000, true},
	}

	for _, c := range cases {
		if err := CanAddSeat(c.plan, c.current); (err == nil) != c.ok {
			t.Errorf("CanAddSeat(%s, %d) = %v, want ok=%v", c.plan, c.current, err, c.ok)
		}
	}
}

func TestHistoryWindow(t *testing.T) {
	day := 24 * time.Hour

	cases := []struct {
		plan    Plan
		window  time.Duration
		bounded bool
	}{
		{Free, 7 * day, true}, {Pro, 90 * day, true}, {Team, 365 * day, true}, {Enterprise, 0, false},
	}

	for _, c := range cases {
		w, b := HistoryWindow(c.plan)
		if w != c.window || b != c.bounded {
			t.Errorf("HistoryWindow(%s) = %v, %v; want %v, %v", c.plan, w, b, c.window, c.bounded)
		}
	}
}

func TestAPIQuota(t *testing.T) {
	cases := []struct {
		plan    Plan
		calls   int64
		bounded bool
	}{
		{Free, 0, true}, {Pro, 10_000, true}, {Team, 200_000, true}, {Enterprise, 0, false},
	}

	for _, c := range cases {
		n, b := APIQuota(c.plan)
		if n != c.calls || b != c.bounded {
			t.Errorf("APIQuota(%s) = %d, %v; want %d, %v", c.plan, n, b, c.calls, c.bounded)
		}
	}

	allowed := []struct {
		plan Plan
		used int64
		ok   bool
	}{
		{Free, 0, false},
		{Pro, 9_999, true}, {Pro, 10_000, false},
		{Team, 199_999, true}, {Team, 200_000, false},
		{Enterprise, 1 << 40, true},
	}

	for _, c := range allowed {
		if got := APICallAllowed(c.plan, c.used); got != c.ok {
			t.Errorf("APICallAllowed(%s, %d) = %v, want %v", c.plan, c.used, got, c.ok)
		}
	}
}

func TestCatalogue(t *testing.T) {
	cards := Catalogue()
	if len(cards) != len(Plans) {
		t.Fatalf("%d cards for %d plans", len(cards), len(Plans))
	}

	want := []struct {
		plan     Plan
		usd, inr string
		contact  bool
		feature  string
	}{
		{Free, "$0", "₹0", false, "Email alerts once a day, in one mail"},
		{Pro, "$9", "₹749", false, "Alerts for unlimited services (Free: 3)"},
		{Team, "$99", "₹4,999", false, "10 seats"},
		{Enterprise, "", "", true, "Unlimited seats"},
	}

	for i, w := range want {
		c := cards[i]
		if c.Plan != w.plan || c.PriceUSD != w.usd || c.PriceINR != w.inr || c.Contact != w.contact || c.Name != Name(w.plan) {
			t.Errorf("card %d = %+v, want %+v", i, c, w)
		}

		if !strings.Contains(strings.Join(c.Features, "|"), w.feature) {
			t.Errorf("%s card lacks %q: %v", c.Plan, w.feature, c.Features)
		}

		// Pro is the plan sold by the year too, for 27% less than twelve
		// months.
		if year := map[Plan]string{Pro: "$79"}[c.Plan]; c.PerYear != year {
			t.Errorf("%s card PerYear = %q, want %q", c.Plan, c.PerYear, year)
		}

		if save := map[Plan]string{Pro: "Save 27%"}[c.Plan]; c.Save() != save {
			t.Errorf("%s card Save() = %q, want %q", c.Plan, c.Save(), save)
		}
	}
}

func TestUpgrades(t *testing.T) {
	names := func(p Plan) string {
		var out []string
		for _, c := range Upgrades(p) {
			out = append(out, string(c.Plan))
		}

		return strings.Join(out, ",")
	}

	// Team is not offered: nobody is upgraded to it.
	for plan, want := range map[Plan]string{Free: "pro", Pro: "", Team: "", Enterprise: "", "bogus": "pro"} {
		if got := names(plan); got != want {
			t.Errorf("Upgrades(%s) = %q, want %q", plan, got, want)
		}
	}
}
