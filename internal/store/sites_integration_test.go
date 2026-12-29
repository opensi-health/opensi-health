//go:build integration

package store

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

// A submitted website and all that is kept about it, against real MySQL.
func TestITTheLifeOfASubmittedWebsite(t *testing.T) {
	s, db := itStore(t)
	day := at.UTC().Truncate(24 * time.Hour)

	first := Site{Host: "acmebot.ai", CheckHost: "www.acmebot.ai", Source: SiteOwn, Fit: "terms", Terms: "llm, ai agent", State: 1,
		StateSince: at, CreatedAt: at, OpenedOn: day, SweptOn: day}

	id, err := s.CreateSite(itCtx, first)
	if err != nil || id == 0 {
		t.Fatalf("CreateSite = %d, %v", id, err)
	}

	if _, err := s.CreateSite(itCtx, first); err == nil {
		t.Error("one host has two rows")
	}

	v := first
	v.ID, v.State, v.Fails, v.Name, v.ReviewedAt, v.StoppedAt = id, 2, 7, "Acme", at.Add(time.Hour), at.Add(2*time.Hour)
	v.Source, v.StatusURL, v.Format = SiteOfficial, "https://status.acmebot.ai/api/v2/summary.json", "statuspage"

	if err := s.SaveSite(itCtx, v); err != nil {
		t.Fatal(err)
	}

	list, err := s.LoadSites(itCtx)
	if err != nil || len(list) != 1 {
		t.Fatalf("LoadSites = %+v, %v", list, err)
	}

	got := list[0]
	for name, same := range map[string]bool{
		"times": got.StateSince.Equal(v.StateSince) && got.ReviewedAt.Equal(v.ReviewedAt) && got.StoppedAt.Equal(v.StoppedAt) && got.CreatedAt.Equal(v.CreatedAt),
		"days":  got.OpenedOn.UTC().Format(time.DateOnly) == day.Format(time.DateOnly) && got.SweptOn.UTC().Format(time.DateOnly) == day.Format(time.DateOnly),
		"words": got.Host == v.Host && got.CheckHost == v.CheckHost && got.Name == v.Name && got.Terms == v.Terms && got.StatusURL == v.StatusURL && got.Format == v.Format && got.Source == v.Source,
		"state": got.State == 2 && got.Fails == 7,
	} {
		if !same {
			t.Errorf("%s: %+v, want %+v", name, got, v)
		}
	}

	// A day is written again and again while it goes on.
	hours := bytes.Repeat([]byte{12, 11}, 24)
	for _, n := range []int{5, 9} {
		if err := s.SaveSiteDays(itCtx, []SiteDay{
			{SiteID: id, Day: day, Checks: n, Answered: n - 1, MedianMS: 120, Hours: hours},
			{SiteID: id, Day: day.AddDate(0, 0, -1), Checks: 1, NoReading: 1, MedianMS: -1},
		}); err != nil {
			t.Fatal(err)
		}
	}

	days, err := s.SiteDaysOf(itCtx, id, day.AddDate(0, 0, -5))
	if err != nil || len(days) != 2 {
		t.Fatalf("SiteDaysOf = %+v, %v", days, err)
	}

	i := slices.IndexFunc(days, func(d SiteDay) bool { return d.Day.UTC().Equal(day) })
	if i < 0 || days[i].Checks != 9 || days[i].Answered != 8 || days[i].MedianMS != 120 || !bytes.Equal(days[i].Hours, hours) || days[1-i].MedianMS != -1 {
		t.Errorf("days %+v", days)
	}

	outage, err := s.BeginSiteOutage(itCtx, id, at, "http_502")
	if err != nil || outage == 0 {
		t.Fatalf("BeginSiteOutage = %d, %v", outage, err)
	}

	if open, err := s.OpenSiteOutages(itCtx, at.Add(2*time.Hour)); err != nil || len(open) != 1 || open[0].ID != outage || !open[0].EndedAt.IsZero() || open[0].Reason != "http_502" {
		t.Errorf("open: %+v, %v", open, err)
	}

	if err := s.WorsenSiteOutage(itCtx, outage, "partial_outage"); err != nil {
		t.Fatal(err)
	}

	if err := s.EndSiteOutage(itCtx, outage, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if open, _ := s.OpenSiteOutages(itCtx, at.Add(2*time.Hour)); len(open) != 0 {
		t.Errorf("still open: %+v", open)
	}

	if ended, err := s.OpenSiteOutages(itCtx, at.Add(time.Minute)); err != nil || len(ended) != 1 || ended[0].EndedAt.IsZero() {
		t.Errorf("ended lately: %+v, %v", ended, err)
	}

	// What is over is not made worse.
	if err := s.WorsenSiteOutage(itCtx, outage, "major_outage"); err != nil {
		t.Fatal(err)
	}

	if all, err := s.SiteOutagesOf(itCtx, id, at.AddDate(0, 0, -90)); err != nil || len(all) != 1 || !all[0].EndedAt.Equal(at.Add(time.Hour)) || all[0].Reason != "partial_outage" {
		t.Errorf("outages %+v, %v", all, err)
	}

	if ids, err := s.SitesWithOutage(itCtx); err != nil || !ids[id] {
		t.Errorf("SitesWithOutage = %v, %v", ids, err)
	}

	// It goes with its days and its outages.
	if err := s.DeleteSite(itCtx, id); err != nil {
		t.Fatal(err)
	}

	for _, table := range []string{"sites", "site_days", "site_outages"} {
		if n := itCount(t, db, "SELECT COUNT(*) FROM "+table); n != 0 {
			t.Errorf("%s keeps %d rows of it", table, n)
		}
	}

}

func TestITTheListsAPersonKeeps(t *testing.T) {
	s, _ := itStore(t)

	for i, said := range []string{"is", "", "runs"} {
		if err := s.AskSiteReview(itCtx, "tulipshop.com", ReviewFit, said, at.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}

	list, err := s.SiteReviews(itCtx)
	if err != nil || len(list) != 1 || list[0].N != 3 || !list[0].CreatedAt.Equal(at) || !list[0].ClosedAt.IsZero() {
		t.Fatalf("%+v, %v", list, err)
	}

	if err := s.SettleSiteReview(itCtx, "tulipshop.com", ReviewFit, "no", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if list, _ = s.SiteReviews(itCtx); len(list) != 1 || list[0].Verdict != "no" || !list[0].ClosedAt.Equal(at.Add(time.Hour)) {
		t.Errorf("settled: %+v", list)
	}

	if err := s.SettleSiteReview(itCtx, "tulipshop.com", ReviewFit, VerdictLapsed, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if list, _ = s.SiteReviews(itCtx); len(list) != 1 || list[0].Verdict != VerdictLapsed {
		t.Errorf("lapsed: %+v", list)
	}

	// Only the kinds that are named go: a report stays when a question goes.
	for _, why := range []string{ReviewHeld, ReviewReport} {
		if err := s.AskSiteReview(itCtx, "tulipshop.com", why, "", at); err != nil {
			t.Fatal(err)
		}
	}

	for _, step := range []struct {
		whys []string
		left int
	}{{nil, 3}, {[]string{ReviewFit, ReviewHeld}, 1}, {[]string{ReviewReport}, 0}} {
		if err := s.ForgetSiteReviews(itCtx, "tulipshop.com", step.whys...); err != nil {
			t.Fatal(err)
		}

		if list, _ = s.SiteReviews(itCtx); len(list) != step.left || step.left == 1 && list[0].Why != ReviewReport {
			t.Errorf("without %v: %+v", step.whys, list)
		}
	}

	for range 2 {
		if err := s.AddSiteFit(itCtx, "example.ai", at); err != nil {
			t.Fatal(err)
		}
	}

	if fits, err := s.SiteFits(itCtx); err != nil || !slices.Equal(fits, []string{"example.ai"}) {
		t.Errorf("fits %v, %v", fits, err)
	}

	_ = s.RemoveSiteFit(itCtx, "example.ai")

	if fits, _ := s.SiteFits(itCtx); len(fits) != 0 {
		t.Errorf("fits %v", fits)
	}

	// An owner's no is not written over by a robots.txt that says the same.
	for _, how := range []string{OptOutOwner, OptOutRobots} {
		if err := s.AddSiteNo(itCtx, "acmebot.ai", how, at); err != nil {
			t.Fatal(err)
		}
	}

	if nos, err := s.SiteNos(itCtx); err != nil || nos["acmebot.ai"] != OptOutOwner {
		t.Errorf("%v, %v", nos, err)
	}

	if err := s.RemoveSiteNo(itCtx, "acmebot.ai"); err != nil {
		t.Fatal(err)
	}

	if nos, _ := s.SiteNos(itCtx); len(nos) != 0 {
		t.Errorf("%v", nos)
	}

	if err := s.PruneSites(itCtx, at, 90); err != nil {
		t.Errorf("PruneSites: %v", err)
	}
}

// What an owner says of their site, and when they showed that it is theirs,
// comes back as it was written, by either way of writing it.
func TestITWhatAnOwnerSaysOfASiteIsKept(t *testing.T) {
	s, db := itStore(t)

	site := func(host string) Site {
		return Site{Host: host, CheckHost: host, Source: SiteOwn, Fit: "owner", State: 1, StateSince: at, CreatedAt: at, OpenedOn: at}
	}

	// Eight of the longest slugs there are.
	many := []string{}
	for _, c := range "abcdefgh" {
		many = append(many, strings.Repeat(string(c), 60))
	}

	proved := at.Add(-90*time.Minute + 250*time.Millisecond)

	rows := []Site{site("nobody.example"), site("one.example"), site("many.example"), site("name.example")}
	rows[1].OwnerAt, rows[1].Uses = proved, []string{"openai"}
	rows[2].OwnerAt, rows[2].Uses = proved, many
	rows[3].OwnerAt, rows[3].Name = proved, "मेरा ऐप: Café 東京"

	same := func(what string, want []Site) {
		t.Helper()

		got, err := s.LoadSites(itCtx)
		if err != nil || len(got) != len(want) {
			t.Fatalf("%s: %d sites, %v", what, len(got), err)
		}

		for i, w := range want {
			g := got[i]
			if g.Host != w.Host || g.Fit != "owner" || !g.OwnerAt.Equal(w.OwnerAt) || g.OwnerAt.IsZero() != w.OwnerAt.IsZero() || !slices.Equal(g.Uses, w.Uses) || g.Name != w.Name {
				t.Errorf("%s: %+v, want %+v", what, g, w)
			}
		}
	}

	for i := range rows {
		id, err := s.CreateSite(itCtx, rows[i])
		if err != nil {
			t.Fatal(err)
		}

		rows[i].ID = id
	}

	same("made", rows)

	// Said later, said otherwise, and taken back.
	rows[0].OwnerAt, rows[0].Uses, rows[0].Name = at, []string{"pinecone", "openai"}, "Acme"
	rows[1].Uses = []string{"openai", "anthropic"}
	rows[2].Uses = nil
	rows[3].Name = ""

	for _, v := range rows {
		if err := s.SaveSite(itCtx, v); err != nil {
			t.Fatal(err)
		}
	}

	same("saved", rows)

	// No owner is no time, and not a time long ago.
	rows[0].OwnerAt = time.Time{}

	if err := s.SaveSite(itCtx, rows[0]); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, "SELECT COUNT(*) FROM sites WHERE owner_at IS NULL"); n != 1 {
		t.Errorf("%d sites without an owner, want 1", n)
	}

	// A list that does not fit is refused, not cut in the middle of a name.
	rows[1].Uses = append(slices.Clone(many), "one-more-than-eight")
	if err := s.SaveSite(itCtx, rows[1]); err == nil {
		t.Error("a list longer than its column was taken")
	}
}
