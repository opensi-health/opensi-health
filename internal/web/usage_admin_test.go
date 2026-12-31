package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/usage"
)

// usageSite is a site whose Usage page shows u to an operator.
func usageSite(t *testing.T, u *store.Usage) (*Web, time.Time) {
	t.Helper()

	w, now := site(t)
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }
	w.Usage = func(context.Context, int) (store.Usage, error) { return *u, nil }

	return w, now
}

// fullUsage is a month in which everything was used a little.
func fullUsage(w *Web, now time.Time) *store.Usage {
	day := now.UTC().Truncate(24 * time.Hour)
	u := &store.Usage{From: day.AddDate(0, 0, -6), Counts: map[string]store.UsageCount{}, Left: 3,
		Accounts: store.Pair{Now: 12, Before: 5}, AlertTeams: store.Pair{Now: 4, Before: 4}, Paying: 1, Sold: store.Pair{Now: 1},
		Places: map[string]store.Pair{"email": {Now: 3, Before: 1}}, Apps: store.Pair{Now: 1}, AppsOn: 2,
		Alerted: store.Then{Of: 4, Got: 2},
		Weeks:   []store.UsageWeek{{From: day.AddDate(0, 0, -13), Active: 8, Back: 3}},
		Own: store.UsageOwn{Services: 5, Accounts: 2, Down: 1, Added: store.Pair{Now: 2}, AddedBy: store.Pair{Now: 1}, WithUses: 3, UsesByTeam: 3,
			Every: map[time.Duration]int{time.Minute: 2, 5 * time.Minute: 3}, OtherUses: 1,
			Uses: []store.UsageUse{{Service: w.Config.Get().Catalog.Service("openai").ID, Accounts: 3}}}}

	for _, k := range usage.Keys() {
		u.Counts[k] = store.UsageCount{Since: day.AddDate(0, -2, 0)}
	}

	put := func(k string, now, before int) {
		c := u.Counts[k]
		c.Now, c.Before = now, before
		u.Counts[k] = c
	}
	put(usage.VisitKey, 1200, 900)
	put("service", 300, 280)
	put("city", 9, 12)
	put("api", 2, 2)
	put("api.n", 80, 10)

	for i, n := range []int{1200, 300, 30, 12, 9} {
		put(usage.StepKey("alerts", i+1), n, 0)
	}

	put(usage.StepKey("ai", 1), 3, 0)
	put(usage.StepKey("ai", 2), 1, 0)

	return u
}

// words is the text of a page, in one line.
func words(page string) string {
	return strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(page, " "))), " ")
}

func TestUsageSaysWhatWasUsed(t *testing.T) {
	t.Parallel()

	var u *store.Usage

	w, now := usageSite(t, new(store.Usage))
	u = fullUsage(w, now)
	w.Usage = func(_ context.Context, days int) (store.Usage, error) {
		if days != 30 {
			t.Errorf("asked for %d days, want 30", days)
		}

		return *u, nil
	}

	r := do(t, w.adminUsage, in{query: map[string]string{"days": "30"}})
	got := words(r.body)

	for _, want := range []string{
		"in the last 30 days",
		"Visits by people 1,200 900 before", "New accounts 12 5 before", "Accounts that set an alert 4 4 before", "Own services added 2 0 before", "Paying accounts 1 +1 in this time",
		"A service’s page 300 visits +20", "The city on the home page 9 visits −3", "The API 80 answers 2 programs same", "Alerts by email 3 accounts +2", "SI apps connected 2 have one now 1 person +1",
		"Nobody used: The list of services · Search ·", "Alerts in Slack",
		"Looked at a service Most stop before this 300 25%", "Opened alerts 30 10%", "Signed in, or picked a chat 12 40%", "Saved an alert 9 of 12", "Got a first alert 2 of 4 accounts that set one",
		"Connect an SI app Few so far", "Buy a plan Looked at the prices",
		"3 of 8 people who used their account in the week from",
		"Watched now 5, by 2 accounts", "2 every minute, 3 every 5 min", "OpenAI (3) and 1 other",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	// The most stop before they look at a service: that step has the mark,
	// and a way of few has none.
	if n := strings.Count(got, "Most stop before this"); n != 1 || !strings.Contains(got, "Looked at a service Most stop") {
		t.Errorf("%d marks: %s", n, got)
	}

	if t.Failed() {
		t.Log(got)
	}
}

func TestUsageBeforeAnythingWasCounted(t *testing.T) {
	t.Parallel()

	w, now := usageSite(t, new(store.Usage))
	got := words(do(t, w.adminUsage, in{}).body)

	for _, want := range []string{"in the last 7 days", "Visits by people 0 New accounts 0 0 before", "not counted yet", "Nothing was used in these days.", "Nobody started on this in these days.", "Nobody has added a website"} {
		if !strings.Contains(got, want) {
			t.Errorf("the empty page lacks %q in\n%s", want, got)
		}
	}

	// Two days in, the page says so and compares no visits.
	u := fullUsage(w, now)
	for k, c := range u.Counts {
		c.Since = now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
		u.Counts[k] = c
	}

	w.Usage = func(context.Context, int) (store.Usage, error) { return *u, nil }

	got = words(do(t, w.adminUsage, in{}).body)
	if !strings.Contains(got, "so here they are of 2 days") || strings.Contains(got, "1,200 900 before") || strings.Contains(got, "300 visits +20") {
		t.Errorf("a count of two days: %s", got)
	}

	w.Usage = func(context.Context, int) (store.Usage, error) { return store.Usage{}, errors.New("away") }
	if r := do(t, w.adminUsage, in{}); r.ex.Status() != http.StatusServiceUnavailable || !strings.Contains(r.body, "could not be read") {
		t.Errorf("without a database: %d", r.code)
	}
}

func TestUsageIsForOperators(t *testing.T) {
	t.Parallel()

	w, _ := usageSite(t, new(store.Usage))
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true} }

	if r := do(t, w.adminUsage, in{}); r.code != http.StatusNotFound {
		t.Errorf("a customer gets %d", r.code)
	}
}

// The privacy page tells of the counts where they are made, and only there.
func TestPrivacyTellsOfTheCounts(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	if body := do(t, w.static_("privacy"), in{}).body; strings.Contains(body, `id="usage"`) {
		t.Error("/privacy tells of counts this site doesn't make")
	}

	w, _ = usageSite(t, new(store.Usage))
	w.Viewer = nil

	mustHave(t, "/privacy", do(t, w.static_("privacy"), in{}).body, `id="usage"`, "for 400 days", "never written down", "No cookie is set for this")
}

// The days on which a service was checked are kept for 90: a period of 90 has
// none before it to stand beside.
func TestMyServicesComparesOnlyWithDaysThatAreKept(t *testing.T) {
	t.Parallel()

	w, now := usageSite(t, new(store.Usage))
	u := fullUsage(w, now)
	u.OwnTeams = store.Pair{Now: 3, Before: 1}
	w.Usage = func(context.Context, int) (store.Usage, error) { return *u, nil }

	for days, want := range map[string]string{"30": "My services 3 accounts +2", "90": "My services 3 accounts "} {
		got := words(do(t, w.adminUsage, in{query: map[string]string{"days": days}}).body)
		if !strings.Contains(got, want) || days == "90" && strings.Contains(got, "My services 3 accounts +2") {
			t.Errorf("%s days: want %q in\n%s", days, want, got)
		}
	}
}
