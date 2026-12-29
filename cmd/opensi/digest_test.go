package main

import (
	"math"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/drift"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The slot of the fixture: Monday 5 October 2026, 09:00 UTC. The email covers
// the seven days before it.
var (
	digestTo   = time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	digestFrom = digestTo.AddDate(0, 0, -7)
)

// days builds a service's daily history ending the day before the slot's.
// up[0] is the oldest day; a negative value is a day with no data.
func days(up ...float64) []engine.Day {
	out := make([]engine.Day, 0, len(up))
	first := digestTo.Truncate(24*time.Hour).AddDate(0, 0, -len(up))

	for i, u := range up {
		d := engine.Day{Date: first.AddDate(0, 0, i), Status: status.Operational, Uptime: u, Measured: true}
		if u < 0 {
			d.Status, d.Uptime = status.NoData, 0
		}

		out = append(out, d)
	}

	return out
}

func svc(name string, measured, sample bool, d []engine.Day) *engine.Service {
	return &engine.Service{
		Def: &catalog.Service{Slug: strings.ToLower(name), Name: name}, HasM: measured, Sample: sample,
		Trend: engine.Trend{Days: d},
	}
}

// digestFixture is a week with: three incidents inside it (one measured with
// a lead, one still open, one known from the provider's page), one before it,
// one generated; four measured services with known uptimes, one that is only
// on its official page, one that is sample data.
func digestFixture() *engine.Snapshot {
	openai := svc("OpenAI", true, false, days(1, 1, 0.9, 1, 1, 1, 1, 1, 1))
	groq := svc("Groq", true, false, days(1, 0.93, 0.99, 1, 1, 0.9, 1))
	anthropic := svc("Anthropic", true, false, days(1, 1, 1, 1, 1, 1, 1))
	mistral := svc("Mistral", true, false, days(-1, -1, -1, 0.98, 1, -1, 0.99))
	midjourney := svc("Midjourney", false, false, days(1, 1, 1, 1, 1, 1, 1))
	demo := svc("Demo", true, true, days(0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5))

	// OpenAI has nine days: the first two are before the week, so its mean
	// over the week is (0.9 + 6) / 7. Groq: 0.9743. Mistral has data on three
	// days: 0.99. Midjourney is not measured by us; Demo is generated.
	inc := func(id uint64, s *engine.Service, sev status.Status, start time.Time, lasted, lead time.Duration) *incident.Incident {
		i := &incident.Incident{ID: id, Service: s.Def.Slug, ServiceName: s.Def.Name, Severity: sev, Current: sev, StartedAt: start}
		if lasted > 0 {
			i.ResolvedAt = start.Add(lasted)
		}

		if lead > 0 {
			i.OfficialStartedAt = start.Add(lead)
		}

		return i
	}

	official := inc(4, mistral, status.Partial, digestTo.Add(-70*time.Hour), 2*time.Hour, 0)
	official.Detail.Source, official.Detail.VendorStarted = incident.SourceOfficial, official.StartedAt

	generated := inc(5, demo, status.Major, digestTo.Add(-20*time.Hour), time.Hour, 0)
	generated.Detail.Sample = true

	s := &engine.Snapshot{
		Region:   "bom",
		Services: []*engine.Service{openai, groq, anthropic, mistral, midjourney, demo},
		// Newest first, as the engine keeps them.
		Incidents: []*incident.Incident{
			inc(3, groq, status.Degraded, digestTo.Add(-6*time.Hour), 0, 0),
			generated,
			official,
			inc(2, openai, status.Major, digestTo.Add(-5*24*time.Hour), 42*time.Minute, 6*time.Minute),
			inc(1, openai, status.Major, digestTo.Add(-9*24*time.Hour), time.Hour, 0),
		},
		Fastest: map[string][]engine.Fast{
			"bom": {
				{Service: demo.Def, Model: "Demo 1", P95: 100 * time.Millisecond},
				{Service: groq.Def, Model: "Llama 3.3 70B", P95: 180 * time.Millisecond},
				{Service: anthropic.Def, Model: "Claude Haiku", P95: 410 * time.Millisecond},
				{Service: openai.Def, Model: "GPT-4o mini", P95: 520 * time.Millisecond},
				{Service: mistral.Def, Model: "Mistral Small", P95: 700 * time.Millisecond},
			},
			"fra": {{Service: mistral.Def, Model: "Mistral Small", P95: 90 * time.Millisecond}},
		},
		Drift: []engine.Drift{
			{Service: openai.Def, Model: &engine.Model{Name: "GPT-4o", HasDrift: true, Drift: engine.DriftScore{Score: 81.0400000001, Avg14: 87, Delta: -5.9599999999}}},
			// A score that moved less than the drift threshold is not a finding.
			{Service: groq.Def, Model: &engine.Model{Name: "Llama 3.3 70B", HasDrift: true, Drift: engine.DriftScore{Score: 92.02, Delta: 0.6192857142856951}}},
			{Service: anthropic.Def, Model: &engine.Model{Name: "Claude Haiku", HasDrift: true, Drift: engine.DriftScore{Score: 80.5, Delta: -(drift.Threshold - 0.01)}}},
			{Service: demo.Def, Model: &engine.Model{Name: "Demo 1", Sample: true, HasDrift: true, Drift: engine.DriftScore{Score: 50, Delta: -40}}},
		},
	}

	return s
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// The email's figures are the fixture's: which incidents, how long, which
// lead, whose uptime is lowest and highest, who is fastest. Nothing generated
// and nothing we did not measure is in it.
func TestDigestFactsAreTheEngines(t *testing.T) {
	f := digestFacts(digestFixture(), digestFrom, digestTo, false)

	if !f.From.Equal(digestFrom) || !f.To.Equal(digestTo) || f.Sample {
		t.Fatalf("window %s to %s, sample %v", f.From, f.To, f.Sample)
	}

	// Three incidents started in the week and were not generated; oldest first.
	if len(f.Incidents) != 3 {
		t.Fatalf("%d incidents, want 3: %+v", len(f.Incidents), f.Incidents)
	}

	first, second, third := f.Incidents[0], f.Incidents[1], f.Incidents[2]

	if first.Service != "OpenAI" || first.Severity != status.Major.Label() || first.Lasted != "42 min" || first.LeadMinutes != 6 || first.Open || first.Official ||
		!first.Started.Equal(digestTo.Add(-5*24*time.Hour)) {
		t.Errorf("first incident = %+v", first)
	}

	if second.Service != "Mistral" || !second.Official || second.LeadMinutes != 0 || second.Lasted != "2 h (as posted)" {
		t.Errorf("second incident = %+v; want the one from the provider's page, with no lead", second)
	}

	if third.Service != "Groq" || !third.Open || third.Lasted != "" || third.LeadMinutes != 0 {
		t.Errorf("third incident = %+v; want the open one", third)
	}

	// Four services are measured by us and not generated.
	if f.Services != 4 {
		t.Fatalf("%d measured services, want 4", f.Services)
	}

	groqMean := (1 + 0.93 + 0.99 + 1 + 1 + 0.9 + 1) / 7.0

	if f.Lowest == nil || f.Lowest.Service != "Groq" || !near(f.Lowest.Uptime, groqMean) || f.Lowest.Text != engine.Pct(groqMean) {
		t.Errorf("lowest = %+v, want Groq at %v", f.Lowest, groqMean)
	}

	if f.Highest == nil || f.Highest.Service != "Anthropic" || !near(f.Highest.Uptime, 1) || f.Highest.Text != "100.00%" {
		t.Errorf("highest = %+v, want Anthropic at 1", f.Highest)
	}

	// The ranking of the snapshot's own region, without the generated entry,
	// three long.
	if len(f.Fastest) != 3 || f.Fastest[0].Service != "Groq" || f.Fastest[0].P95 != 180*time.Millisecond || f.Fastest[0].Text != "180 ms" ||
		f.Fastest[1].Service != "Anthropic" || f.Fastest[2].Service != "OpenAI" {
		t.Errorf("fastest = %+v", f.Fastest)
	}

	if len(f.Drift) != 1 || f.Drift[0] != (account.DigestDrift{Service: "OpenAI", Model: "GPT-4o", Score: 81, Delta: -6}) {
		t.Errorf("drift = %+v", f.Drift)
	}

	// The text carries those figures.
	subject, body := account.DigestText(f, "https://health.example")

	for _, want := range []string{"Started this week: 3", "4 services measured", "Lowest: Groq, " + engine.Pct(groqMean), "Highest: Anthropic, 100.00%", "1. Groq, Llama 3.3 70B: 180 ms"} {
		if !strings.Contains(body, want) {
			t.Errorf("the text lacks %q:\n%s", want, body)
		}
	}

	if !strings.Contains(subject, "3 incidents") || strings.Contains(body, "Demo") || strings.Contains(body, "Midjourney") {
		t.Errorf("subject %q; the text must not name generated or unmeasured services:\n%s", subject, body)
	}

	t.Logf("the digest of the fixture:\nSubject: %s\n\n%s", subject, body)
}

// An operator's preview on a simulated instance may show generated data, and
// says so; that text is never mailed (account.Digest.Run refuses it).
func TestDigestFactsPreviewWithSampleData(t *testing.T) {
	f := digestFacts(digestFixture(), digestFrom, digestTo, true)

	if !f.Sample || len(f.Incidents) != 4 || f.Services != 5 || f.Lowest.Service != "Demo" || f.Fastest[0].Service != "Demo" {
		t.Fatalf("preview = sample %v, %d incidents, %d services, lowest %+v", f.Sample, len(f.Incidents), f.Services, f.Lowest)
	}
}

// A week with nothing measured and no incident: no figure is invented.
func TestDigestFactsOfAnEmptyWeek(t *testing.T) {
	for name, s := range map[string]*engine.Snapshot{
		"empty snapshot": {},
		"only old and generated": {
			Services:  []*engine.Service{svc("Demo", true, true, days(0.5, 0.5)), svc("Old", true, false, nil)},
			Incidents: digestFixture().Incidents[4:],
		},
	} {
		f := digestFacts(s, digestFrom, digestTo, false)
		if len(f.Incidents) != 0 || f.Services != 0 || f.Lowest != nil || f.Highest != nil || len(f.Fastest) != 0 || len(f.Drift) != 0 {
			t.Errorf("%s: %+v", name, f)
		}

		if _, body := account.DigestText(f, "https://health.example"); !strings.Contains(body, "Nothing to report this week") {
			t.Errorf("%s: the text does not say there is nothing:\n%s", name, body)
		}
	}

	// One measured service: an uptime, but no "lowest" and "highest".
	one := &engine.Snapshot{Services: []*engine.Service{svc("Groq", true, false, days(1, 1, 1))}}
	if f := digestFacts(one, digestFrom, digestTo, false); f.Services != 1 || f.Lowest != nil || f.Highest != nil {
		t.Errorf("one service: %+v", f)
	} else if _, body := account.DigestText(f, "https://health.example"); !strings.Contains(body, "Uptime over the week: Groq, 100.00% (3 of 7 days with data), measured by our own model calls.\n") {
		t.Errorf("one service: the text does not give its figure:\n%s", body)
	}

	// One or two providers are no ranking.
	one.Region = digestFixture().Region
	one.Fastest = map[string][]engine.Fast{one.Region: digestFixture().Fastest[one.Region][:2]}

	if f := digestFacts(one, digestFrom, digestTo, false); len(f.Fastest) != 0 {
		t.Errorf("a ranking of two: %+v", f.Fastest)
	}
}

// The plan buttons with every capability and with none.
func TestPricingCardsInBothStates(t *testing.T) {
	live := account.Deps{
		ResendAPIKey: "re_1", SessionSecret: "s",
		Billing: account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"},
		Cipher:  testVault(),
	}.Capabilities()

	got := map[string]string{}
	for _, c := range (&accounts{}).plans(live) {
		got[c.Name] = c.CTA + " -> " + c.Href
	}

	// Pro has a price and a live button; Team is not offered at all.
	for name, want := range map[string]string{
		"Free": "Start free -> /signup",
		"Pro":  "Choose Pro -> /app/billing/checkout?plan=pro",
		"Team": "",
	} {
		if got[name] != want {
			t.Errorf("%s button = %q, want %q", name, got[name], want)
		}
	}

	none := account.Deps{}.Capabilities()

	for _, c := range (&accounts{}).plans(none) {
		// A paid plan that cannot be bought shows no price; Free keeps its
		// price, and no card says "No ads".
		if (c.Name == "Free") != (c.Price != "") && !c.Contact {
			t.Errorf("%s card shows the price %q while it cannot be bought", c.Name, c.Price)
		}

		for _, f := range c.Features {
			if f == account.NoAdsFeature {
				t.Errorf("%s card says %q", c.Name, f)
			}

			// Alerts and the weekly digest are not sent yet: they say so.
			if (strings.Contains(f, "alerts") || strings.HasPrefix(f, "Alerts") || strings.HasPrefix(f, account.WeeklyFeature)) && !strings.HasSuffix(f, "(coming soon)") {
				t.Errorf("%s card offers %q as if it were sent", c.Name, f)
			}
		}

		switch {
		case c.Contact:
			if c.CTA == account.ComingSoon || strings.Contains(c.Href, "waitlist") {
				t.Errorf("%s is sold by contact and needs no waitlist: %+v", c.Name, c)
			}
		case c.CTA != account.ComingSoon || !strings.HasPrefix(c.Href, "/waitlist?feature="):
			t.Errorf("%s button = %q -> %q, want the waitlist", c.Name, c.CTA, c.Href)
		}

		if strings.Contains(c.Href, "checkout") || c.Href == "/signup" {
			t.Errorf("%s links to %q, which cannot complete", c.Name, c.Href)
		}

		if c.Name == "Free" {
			if c.Href != "/waitlist?feature=signin" || strings.Contains(strings.Join(c.Features, "|"), account.WeeklyFeature) {
				t.Errorf("Free card = %+v", c)
			}
		}
	}

	// The weekly email is on the card only where it is sent.
	if f := strings.Join((&accounts{}).plans(live)[0].Features, "|"); !strings.Contains(f, account.WeeklyFeature) || strings.Contains(f, "coming soon") {
		t.Errorf("Free features with the weekly email live = %q", f)
	}
}

// everythingLive is the capability set of an instance with mail, an
// unsubscribe secret and both plans on sale: what the tests written before
// capabilities existed took for granted.
var everythingLive = account.Deps{
	ResendAPIKey: "re_1", SessionSecret: "s",
	Billing: account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro", StripePriceTeam: "price_team"},
	Cipher:  testVault(),
}.Capabilities()

// testVault is a cipher for the capability sets that sell Pro, which is
// sold only where the buyer's key can be kept.
func testVault() *account.Cipher {
	c, _ := account.NewCipher(strings.Repeat("ab", 32))

	return c
}

// I42: each uptime figure in the weekly email says how many days of data it
// is the mean of, and an incident read from the provider's page says no more
// than the page did: in the page's own words, of the one model it named, with
// a posted-to-resolved duration marked "(as posted)", and never an incident
// of another product on a shared page (Anthropic's page also covers products
// that are not the Claude API or claude.ai).
func TestI42TheWeeklyEmailSaysHowMuchDataAndNoMore(t *testing.T) {
	anthropic := svc("Anthropic", true, false, days(1, 1, 1, 1, 1, 1, 1))
	mistral := svc("Mistral", true, false, days(-1, -1, -1, 0.98, 1, -1, 0.96))

	start := digestTo.Add(-50 * time.Hour)

	opus := &incident.Incident{ID: 1, Service: "anthropic", ServiceName: "Anthropic", Severity: status.Degraded, Current: status.Degraded,
		StartedAt: start, ResolvedAt: start.Add(40 * time.Minute)}
	opus.Detail.Source, opus.Detail.VendorStarted = incident.SourceOfficial, start
	opus.Detail.OfficialTitle = "Elevated errors on Claude Opus 5.5"
	opus.Detail.Model = "Claude Opus 5.5"

	console := &incident.Incident{ID: 2, Service: "anthropic", ServiceName: "Anthropic", Severity: status.Partial, Current: status.Partial,
		StartedAt: start.Add(time.Hour), ResolvedAt: start.Add(3 * time.Hour)}
	console.Detail.Source = incident.SourceOfficial
	console.Detail.OfficialTitle = "Console unavailable"
	console.Detail.Other = "Anthropic"

	// A long-running regional event is in no week's incidents.
	long := &incident.Incident{ID: 3, Service: "anthropic", ServiceName: "Anthropic", Severity: status.Degraded, StartedAt: start}
	long.Detail.LongRunning, long.Detail.OfficialTitle = true, "Long-running region"

	s := &engine.Snapshot{Services: []*engine.Service{anthropic, mistral}, Incidents: []*incident.Incident{console, opus, long}}

	f := digestFacts(s, digestFrom, digestTo, false)
	if f.Days != 7 {
		t.Errorf("the week has %d days, want 7", f.Days)
	}

	if f.Lowest == nil || f.Lowest.Service != "Mistral" || f.Lowest.Days != 3 || f.Highest == nil || f.Highest.Days != 7 {
		t.Fatalf("lowest %+v, highest %+v", f.Lowest, f.Highest)
	}

	if len(f.Incidents) != 1 {
		t.Errorf("incidents = %+v, want the one of the service's own", f.Incidents)
	}

	subject, body := account.DigestText(f, "https://health.example")

	for _, want := range []string{
		"Lowest: Mistral, " + engine.Pct((0.98+1+0.96)/3) + " (3 of 7 days with data)",
		"Highest: Anthropic, 100.00% (7 days of data)",
		"mean of the days we have data for",
		"- Anthropic (Claude Opus 5.5 only): Its status page reported it: “Elevated errors on Claude Opus 5.5”. We showed it as degraded.",
		"lasted 40 min (as posted).",
		"Started this week: 1\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the text lacks %q:\n%s", want, body)
		}
	}

	for _, bad := range []string{"Console", "partial outage", "major outage"} {
		if strings.Contains(body, bad) {
			t.Errorf("the text says %q, more than the page did:\n%s", bad, body)
		}
	}

	// A figure that covers three days is no headline.
	if subject != "1 incident in 7 days: Anthropic" {
		t.Errorf("subject %q", subject)
	}
}

// The email shows an incident as its page on the site does: the provider's
// minor mark, an eased one as it is now and at its worst, and a start of ours
// as ours.
func TestTheWeeklyEmailShowsAnIncidentAsTheSiteDoes(t *testing.T) {
	start := digestTo.Add(-50 * time.Hour)
	page := func(id uint64, title string, vendor time.Time, end time.Time) *incident.Incident {
		return &incident.Incident{ID: id, Service: "acme", ServiceName: "Acme", Severity: status.Major, Current: status.Degraded, StartedAt: start, ResolvedAt: end,
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: title, VendorStarted: vendor, Impact: "minor"}}
	}

	s := &engine.Snapshot{Incidents: []*incident.Incident{
		page(3, "Over", start, start.Add(time.Hour)), page(2, "Open,\nno start", time.Time{}, time.Time{}), page(1, "Open", start, time.Time{}),
	}}
	_, body := account.DigestText(digestFacts(s, digestFrom, digestTo, false), "https://health.example")

	for _, want := range []string{
		`“Open”. The provider marks it minor; we show it as degraded now, a major outage at its worst. Started `,
		`“Open, no start”. The provider marks it minor; we show it as degraded now, a major outage at its worst. Started `,
		`“Over”. The provider marks it minor; we showed it as a major outage. Started `,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the text lacks %q:\n%s", want, body)
		}
	}

	if strings.Count(body, "UTC (our first reading of it), still open") != 1 || strings.Count(body, "our first reading") != 1 {
		t.Errorf("one start is ours:\n%s", body)
	}
}

// The email says how bad an incident is as the site does: one read from the
// provider's page in the sentence of its page (Incident.ShownLine), one we
// measured in the word of its record (Incident.SeverityWord), open or over, "at
// its worst" where it was not that bad all along.
func TestTheWeeklyEmailUsesTheSitesWordOfSeverity(t *testing.T) {
	start := digestTo.Add(-50 * time.Hour)
	bad := []status.Status{status.Degraded, status.Partial, status.Major}

	for _, official := range []bool{false, true} {
		for _, open := range []bool{false, true} {
			for _, impact := range []string{"", "minor"} {
				for _, worst := range bad {
					for _, current := range bad {
						if current > worst {
							continue
						}

						inc := &incident.Incident{ID: 1, Service: "acme", ServiceName: "Acme", Severity: worst, Current: current, StartedAt: start}
						if !open {
							inc.ResolvedAt = start.Add(time.Hour)
						}

						if official {
							inc.Detail = incident.Detail{Source: incident.SourceOfficial, VendorStarted: start, Impact: impact}
						}

						f := digestFacts(&engine.Snapshot{Incidents: []*incident.Incident{inc}}, digestFrom, digestTo, false)
						word := strings.ToLower(inc.SeverityWord())
						if !official && current != worst && open {
							word += " at its worst" // it has eased (L1)
						}

						want := "- Acme: " + strings.ToUpper(word[:1]) + word[1:] + ", found by our own checks. "
						if official {
							want = ". " + inc.ShownLine() + " Started "
						}

						if _, body := account.DigestText(f, "https://health.example"); !strings.Contains(body, want) {
							t.Errorf("official %v, open %v, impact %q, worst %v, now %v: the text lacks %q:\n%s",
								official, open, impact, worst, current, want, body)
						}
					}
				}
			}
		}
	}
}

// An incident that began before the week and was open in it is listed, apart
// from those that started in the week, from its true start.
func TestTheWeeklyEmailListsWhatBeganEarlierAndWasStillOpen(t *testing.T) {
	inc := func(id uint64, name string, start, end time.Time) *incident.Incident {
		return &incident.Incident{ID: id, Service: strings.ToLower(name), ServiceName: name, Severity: status.Major, Current: status.Major, StartedAt: start, ResolvedAt: end}
	}
	open := inc(1, "Open", digestFrom.Add(-48*time.Hour), time.Time{})
	ended := inc(2, "Ended", digestFrom.Add(-time.Hour), digestFrom.Add(time.Hour))
	over := inc(3, "Over", digestFrom.Add(-48*time.Hour), digestFrom.Add(-time.Hour))
	later := inc(4, "Later", digestTo.Add(time.Minute), time.Time{})
	recent := inc(5, "Recent", digestFrom.Add(time.Hour), time.Time{})
	recent.Current, recent.Detail.RecoveringSince = status.Operational, digestTo.Add(-time.Minute)
	already := inc(6, "Already", digestFrom.Add(time.Hour), time.Time{})
	already.Detail = incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: digestFrom.AddDate(0, 0, -30)}

	const newHead, oldHead = "Started this week: ", "Began earlier: "

	for _, c := range []struct {
		name, subject string
		incs          []*incident.Incident
		want, bad     []string
	}{
		{"none", "Nothing to report in the last 7 days", []*incident.Incident{over, later}, []string{"Nothing to report"}, []string{"- Open", "- Over", "- Later"}},
		{"new", "1 incident in 7 days: Recent", []*incident.Incident{recent},
			[]string{newHead + "1\n- Recent", "recovering when this was written."}, []string{oldHead, "still open"}},
		{"older", "3 incidents that began earlier: Ended, Open, Already", []*incident.Incident{already, open, ended},
			[]string{newHead + "none that counts against a service.", oldHead + "3\n", "- Ended: Major outage, found by our own checks. Started 28 Sep, 08:00 UTC, lasted 2 h.",
				"- Open: Major outage, found by our own checks. Started 26 Sep, 09:00 UTC, still open when this was written.", "- Already: Its status page reported it"}, []string{"Nothing to report"}},
		{"both", "1 incident in 7 days, and 1 that began earlier", []*incident.Incident{recent, open},
			[]string{newHead + "1\n- Recent", oldHead + "1\n- Open"}, nil},
	} {
		f := digestFacts(&engine.Snapshot{Incidents: c.incs}, digestFrom, digestTo, false)
		subject, body := account.DigestText(f, "https://health.example")

		if subject != c.subject {
			t.Errorf("%s: subject %q, want %q", c.name, subject, c.subject)
		}

		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: the text lacks %q:\n%s", c.name, w, body)
			}
		}

		for _, w := range c.bad {
			if strings.Contains(body, w) {
				t.Errorf("%s: the text says %q:\n%s", c.name, w, body)
			}
		}

		page := account.DigestHTML(f, "https://health.example", "https://health.example/u")
		if strings.Contains(body, oldHead) != strings.Contains(page, "Began earlier (") {
			t.Errorf("%s: the two parts differ on what began earlier:\n%s", c.name, page)
		}
	}

	// One whose start nobody gave, first seen inside the week.
	unknown := inc(7, "Unknown", digestFrom.Add(time.Hour), time.Time{})
	unknown.Detail = incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true}
	subject, body := account.DigestText(digestFacts(&engine.Snapshot{Incidents: []*incident.Incident{unknown}}, digestFrom, digestTo, false), "https://health.example")

	if subject != "1 incident already open: Unknown" || !strings.Contains(body, "Began earlier, or before we started watching: 1\n- Unknown") {
		t.Errorf("subject %q\n%s", subject, body)
	}
}

// A simulated instance has nothing real to say: it is marked as sample, so
// that nothing is mailed, and not reported as a quiet week.
func TestAWeekOfSampleDataOnlyIsNotAQuietWeek(t *testing.T) {
	generated := &incident.Incident{ID: 1, Service: "demo", ServiceName: "Demo", Severity: status.Major, StartedAt: digestTo.Add(-time.Hour)}
	generated.Detail.Sample = true

	for name, s := range map[string]*engine.Snapshot{
		"with incidents": {Sample: true, Services: []*engine.Service{svc("Demo", true, true, days(1, 1))}, Incidents: []*incident.Incident{generated}},
		"quiet":          {Sample: true, Services: []*engine.Service{svc("Demo", true, true, days(1, 1))}},
	} {
		if f := digestFacts(s, digestFrom, digestTo, false); !f.Sample {
			t.Errorf("%s: not marked as sample: %+v", name, f)
		}
	}
}

// The sentence of the email is the one of the incident's summary on the site,
// and one we measured carries the level its summary names.
func TestTheWeeklyEmailSaysTheSummarysSentence(t *testing.T) {
	start := digestTo.Add(-50 * time.Hour)
	sentence := regexp.MustCompile(`(The provider marks it minor; we show(?:ed)?|We show(?:ed)?) it as [^.]*\.`)

	for _, c := range []struct {
		name           string
		current        status.Status
		impact         string
		over, measured bool
		want           string
	}{
		{name: "unchanged", current: status.Major, want: "We show it as a major outage."},
		{name: "eased", current: status.Degraded, want: "We show it as degraded now, a major outage at its worst."},
		{name: "minor", current: status.Major, impact: "minor", want: "The provider marks it minor; we show it as a major outage."},
		{name: "minor and eased", current: status.Degraded, impact: "minor",
			want: "The provider marks it minor; we show it as degraded now, a major outage at its worst."},
		{name: "closed", current: status.Operational, over: true, want: "We showed it as a major outage."},
		{name: "measured", current: status.Degraded, measured: true},
	} {
		inc := &incident.Incident{ID: 1, Service: "acme", ServiceName: "Acme", Severity: status.Major, Current: c.current, StartedAt: start}
		if c.over {
			inc.ResolvedAt = start.Add(time.Hour)
		}

		if !c.measured {
			inc.Detail = incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors", VendorStarted: start, Impact: c.impact, MinSuccess: 1}
		} else {
			inc.Detail.MinSuccess = 1
		}

		summary := incident.Summarise(inc, digestTo)
		_, body := account.DigestText(digestFacts(&engine.Snapshot{Incidents: []*incident.Incident{inc}}, digestFrom, digestTo, false), "https://health.example")

		if c.measured {
			if !strings.Contains(summary, "had a problem, a major outage at its worst") || !strings.Contains(body, "- Acme: Major outage at its worst, found by our own checks. ") || sentence.MatchString(body) {
				t.Errorf("%s: summary %q\n%s", c.name, summary, body)
			}

			continue
		}

		if got, site := sentence.FindString(body), sentence.FindString(summary); got != c.want || site != c.want {
			t.Errorf("%s: the email says %q, the site %q, want %q", c.name, got, site, c.want)
		}
	}
}

// Long-running regional events, however many are open, are listed by none of
// the email's incidents and counted by none.
func TestSeveralLongRunningEventsAreNotTheWeeksIncidents(t *testing.T) {
	long := func(id uint64, title string) *incident.Incident {
		i := &incident.Incident{ID: id, Service: "acme", ServiceName: "Acme", Severity: status.Degraded, Current: status.Degraded, StartedAt: digestFrom.Add(time.Hour)}
		i.Detail = incident.Detail{Source: incident.SourceOfficial, LongRunning: true, OfficialTitle: title}

		return i
	}

	events := []*incident.Incident{long(1, "Region one"), long(2, "Region two")}
	s := &engine.Snapshot{Services: []*engine.Service{svc("Acme", true, false, days(1, 1, 1))}, LongRunning: events}
	_, body := account.DigestText(digestFacts(s, digestFrom, digestTo, false), "https://health.example")

	if strings.Contains(body, "Region") || !strings.Contains(body, "Incidents: none recorded in these seven days that counts against a service.") {
		t.Errorf("%s", body)
	}
}
