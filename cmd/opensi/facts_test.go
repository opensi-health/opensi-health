package main

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// What /docs/api lists as a plan's quota is the plan's own.
func TestPricingCardsCarryThePlansQuota(t *testing.T) {
	cards := (&accounts{}).plans(everythingLive)

	for i, c := range offered() {
		if got, want := cards[i].Quota, account.QuotaLine(c.Plan); got != want || got == "" {
			t.Errorf("%s card: quota %q, want %q", c.Name, got, want)
		}
	}
}

// What the privacy page says about cookies and retention is what the account
// package and the retention setting enforce.
func TestVisitorFactsAreTheConstantsInForce(t *testing.T) {
	k := account.Kept()
	f := visitorFacts(21, true, true, true)

	// Without Google sign-in the page is given no cookie of it to name.
	if g := visitorFacts(21, false, false, false); g.ConnectCookie != "" || g.ConnectMinutes != 0 || g.OAuthCookie != "" || g.GitHubCookie != "" || f.GitHubCookie == "" || g.OAuthMinutes != 0 || g.SessionCookie != f.SessionCookie || g.RawDays != 21 {
		t.Errorf("without Google sign-in the facts are %+v", g)
	}

	if f.GitHubLinkCookie != k.GitHubLinkCookie || f.GitHubLinkCookie == "" || f.GitHubWaitCookie != k.GitHubWaitCookie || f.GitHubWaitCookie == "" {
		t.Errorf("GitHub's other cookies = %q, %q", f.GitHubLinkCookie, f.GitHubWaitCookie)
	}

	if f.SessionCookie != account.SessionCookie || f.SessionCookie == "" || f.OAuthCookie != k.OAuthCookie || f.OAuthCookie == "" {
		t.Errorf("cookies = %q, %q", f.SessionCookie, f.OAuthCookie)
	}

	if time.Duration(f.SessionDays)*24*time.Hour != account.SessionTTL {
		t.Errorf("the page would say %d days; a session lasts %s", f.SessionDays, account.SessionTTL)
	}

	if time.Duration(f.OAuthMinutes)*time.Minute != k.OAuthTTL || time.Duration(f.LinkMinutes)*time.Minute != account.MagicLinkTTL {
		t.Errorf("the page would say %d and %d minutes; the code keeps %s and %s", f.OAuthMinutes, f.LinkMinutes, k.OAuthTTL, account.MagicLinkTTL)
	}

	if f.ConnectCookie == "" || time.Duration(f.ConnectMinutes)*time.Minute != k.ConnectTTL {
		t.Errorf("the page would name %q for %d minutes; the code keeps it %s", f.ConnectCookie, f.ConnectMinutes, k.ConnectTTL)
	}

	if f.HalfCookie == "" || f.WatchCookie == "" || time.Duration(f.WatchMinutes)*time.Minute != k.WatchTTL || time.Duration(f.AppDays)*24*time.Hour != k.AppTTL {
		t.Errorf("sign-in code %q, typed address %q for %d minutes, apps for %d days", f.HalfCookie, f.WatchCookie, f.WatchMinutes, f.AppDays)
	}

	if f.RawDays != 21 || f.LongestLimit != k.LongestLimit || f.LongestLimit < account.MagicLinkTTL {
		t.Errorf("retention %d days, longest limit %s", f.RawDays, f.LongestLimit)
	}
}

// One day is "1 day" in the SLA table.
func TestSLARowsWordOneDay(t *testing.T) {
	snap := &engine.Snapshot{Services: []*engine.Service{{
		Def: &catalog.Service{Slug: "new", Name: "New"}, HasM: true,
		Trend: engine.Trend{Days: []engine.Day{{Status: status.Operational, Uptime: 1, Measured: true}}},
	}}}

	rows := slaRows(snap, "")
	if len(rows) != 1 || rows[0].Window != "Last 1 day" {
		t.Fatalf("rows = %+v", rows)
	}
}
