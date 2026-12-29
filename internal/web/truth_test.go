package web

import (
	"fmt"
	"html"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/drift"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The tests in this file hold a sentence on a page to the constant or the
// configuration that enforces it. Each expectation is computed from the code,
// never typed in, so a changed rule fails the page that still states the old
// one.

// squeeze is the visible text of a page with runs of white space collapsed.
func squeeze(body string) string {
	return strings.Join(strings.Fields(visible(body)), " ")
}

func pctOf(f float64) string { return strconv.FormatFloat(f*100, 'f', -1, 64) + "%" }

var goDuration = regexp.MustCompile(`\b\d+(h|m)\d+(m|s)(\d+s)?\b`)

func TestMethodologyStatesTheActiveProfileAndTheRulesInForce(t *testing.T) {
	t.Parallel()

	for _, profile := range []string{"lean", "standard", "full"} {
		t.Run(profile, func(t *testing.T) {
			w, _ := callingSite(t)
			b := w.Config.Get()
			b.Cost.Cost.Profile = profile
			p := b.Cost.Active()

			if p.Liveness.D() == 0 || p.HTTP.D() == 0 {
				t.Fatalf("profile %s is not in the embedded config", profile)
			}

			text := squeeze(do(t, w.static_("methodology"), in{}).body)

			for _, want := range []string{
				"API reachability " + Every(p.Liveness.D()),
				"a small model " + Every(p.Inference.D()),
				"a flagship model " + Every(p.Flagship.D()),
				"official status pages " + Every(p.Official.D()),
				"website checks " + Every(p.HTTP.D()),
				"every " + Span(b.Cost.Adaptive.BurstEvery.D()) + " until " + Span(b.Cost.Adaptive.CalmAfter.D()) + " pass without a new trigger",
				"At " + pctOf(sched.ThrottleAt) + " of the daily budget",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("the page does not say %q", want)
				}
			}

			// The name of the profile is how the instance is configured: a
			// visitor is told the intervals, not the setting behind them.
			for _, never := range []string{"the " + profile + " profile", "This instance"} {
				if strings.Contains(text, never) {
					t.Errorf("the page says %q", never)
				}
			}

			if m := goDuration.FindString(text); m != "" {
				t.Errorf("a Go duration is shown: %q", m)
			}
		})
	}

	w, _ := callingSite(t)
	b := w.Config.Get()
	text := squeeze(do(t, w.static_("methodology"), in{}).body)

	// The 4xx answers that are about our key, as the probe classes them.
	var ours []string

	for code := 400; code < 500; code++ {
		if probe.ClassifyStatus(code).Ours() {
			ours = append(ours, strconv.Itoa(code))
		}
	}

	// The output limits the catalog sets besides the default.
	raised := map[int]bool{}

	for _, m := range b.Catalog.Monitors {
		if m.Mode == catalog.ModeInference && probe.TokenLimit(m) != probe.MaxTokens {
			raised[probe.TokenLimit(m)] = true
		}
	}

	if len(raised) == 0 {
		t.Fatal("the catalog raises no output limit; the page's parenthesis would not be exercised")
	}

	for name, want := range map[string]string{
		"the window and the operational threshold": fmt.Sprintf("at least %s of calls in the last %s succeeded", pctOf(engine.OperationalSuccess), Span(engine.WindowSpan)),
		"the latency rule":                         fmt.Sprintf("at most %g times the 7-day baseline", engine.LatencyFactor),
		"degraded":                                 fmt.Sprintf("%s to %s success", pctOf(engine.DegradedSuccess), pctOf(engine.OperationalSuccess)),
		"wrong replies":                            fmt.Sprintf("more than %s wrong replies", pctOf(engine.BadResponseLimit)),
		"partial":                                  fmt.Sprintf("%s to %s success", pctOf(engine.PartialSuccess), pctOf(engine.DegradedSuccess)),
		"major":                                    fmt.Sprintf("under %s success for %d consecutive windows", pctOf(engine.PartialSuccess), engine.MajorStreak),
		"the two-failed-calls rule":                fmt.Sprintf("at least %d failed calls before its success rate counts", engine.MinFailures),
		"the baseline warm-up":                     fmt.Sprintf("%d calls over %d hours", engine.MinBaselineCalls, engine.MinBaselineHours),
		"what a spike is":                          fmt.Sprintf("at least %d reports in an hour and %g times", engine.SpikeMin, engine.SpikeFactor),
		"when an incident opens":                   fmt.Sprintf("opens after %d consecutive bad windows", incident.OpenAfter),
		"when it resolves":                         "resolves after " + Span(incident.ResolveAfter),
		"the timeout":                              "a " + Span(probe.ProbeTimeout) + " timeout",
		"which checks are not retried":             "A check that runs more often than every " + Span(config.SparseFrom) + " is not retried",
		"the retry ladder (I31)":                   "tried again after " + retryLadder() + ", then waits for its next regular call",
		"requests in flight":                       fmt.Sprintf("At most %d requests are in flight", probe.PerHost),
		"the output limit":                         fmt.Sprintf("at most %d output tokens", probe.MaxTokens),
		"the prompt":                               probe.Prompt,
		"the answers about our own key":            "A " + joinOr(ours) + " answer",
		"the percentile of an hour":                "the 95th percentile of its minutes’ p95 values, weighted by the number of calls",
		"the regions":                              "We measure from " + incident.RegionName(w.Region),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%s: the page does not say %q", name, want)
		}
	}

	for n := range raised {
		if !regexp.MustCompile(`\(` + `[0-9, or]*\b` + Num(n) + `\b[0-9, or]* for models that reason`).MatchString(text) {
			t.Errorf("the page does not say that some models are given %d output tokens", n)
		}
	}

	for _, never := range []string{"count-weighted means", "five-token", "calm", "half an hour", "every minute until", "timeout and is never retried"} {
		if strings.Contains(text, never) {
			t.Errorf("the page still says %q", never)
		}
	}
}

// The methodology says what is checked how often on the active
// profile: only the reachability check runs every minute.
func TestHomeSaysWhatIsCheckedHowOften(t *testing.T) {
	t.Parallel()

	for _, profile := range []string{"lean", "full"} {
		w, _ := callingSite(t)
		b := w.Config.Get()
		b.Cost.Cost.Profile = profile
		p := b.Cost.Active()

		text := squeeze(do(t, w.static_("methodology"), in{}).body)
		want := Cadence(p) + duringProblem(time.Minute) + " from one region (" + incident.RegionName(w.Region) + ")"

		if !strings.Contains(text, want) {
			t.Errorf("%s: the methodology does not say %q", profile, want)
		}

		// No status stands on a website check, so the line does not name it.
		if strings.Contains(checksNow(w.Engine.Snapshot().Public(), b.Cost, w.Region), "website checks") {
			t.Errorf("%s: the line names website checks among the checks a status stands on", profile)
		}

		if !strings.Contains(want, Every(p.Liveness.D())) || !strings.Contains(want, Span(p.Flagship.D())) {
			t.Errorf("%s: %q leaves an interval out", profile, want)
		}

		if strings.Contains(text, "Probed every") {
			t.Errorf("%s: the page still says every check runs at one interval", profile)
		}
	}

	for want, p := range map[string][3]time.Duration{
		"API reachability every 60 s, model calls every 5 to 15 min":   {time.Minute, 5 * time.Minute, 15 * time.Minute},
		"API reachability every 30 s, model calls every 60 s to 3 min": {30 * time.Second, time.Minute, 3 * time.Minute},
		"API reachability every 60 s, model calls every 5 min":         {time.Minute, 5 * time.Minute, 5 * time.Minute},
	} {
		w, _ := callingSite(t)
		c := w.Config.Get().Cost.Active()
		c.Liveness, c.Inference, c.Flagship = catalog.Duration(p[0]), catalog.Duration(p[1]), catalog.Duration(p[2])

		if got := Cadence(c); got != want {
			t.Errorf("Cadence = %q, want %q", got, want)
		}
	}
}

// The limit on problem reports is stated where a visitor and an API client
// read it, in the limiter's own numbers.
func TestTheReportLimitIsStatedAsTheLimiterEnforcesIt(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	limit := fmt.Sprintf("%s per service every %s", Count(w.reportLimit.Max(), "report", "reports"), Span(w.reportLimit.Window()))
	public := fmt.Sprintf("%d requests %s", w.apiLimit.Max(), per(w.apiLimit.Window()))

	docs := squeeze(do(t, w.static_("docs_api"), in{}).body)
	for _, want := range []string{limit, public} {
		if !strings.Contains(docs, want) {
			t.Errorf("/docs/api does not say %q", want)
		}
	}

	privacy := squeeze(do(t, w.static_("privacy"), in{}).body)
	for _, want := range []string{
		"held in memory for " + Span(w.reportLimit.Window()),
		"a count per service per " + Span(engine.CrowdBucket),
	} {
		if !strings.Contains(privacy, want) {
			t.Errorf("/privacy does not say %q", want)
		}
	}

	// And the limiter really is that one: the allowed number passes, the next
	// is refused.
	for i := 0; i <= w.reportLimit.Max(); i++ {
		_, code, _ := call(t, w.reportProblem, map[string]string{"slug": "openai"}, "")
		if want := i < w.reportLimit.Max(); (code < 400) != want {
			t.Errorf("report %d: status %d", i+1, code)
		}
	}
}

// The privacy page states the cookies and the retention the program was
// given, and whether analytics is on.
func TestPrivacyStatesWhatIsKept(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.Visitor = VisitorFacts{SessionCookie: "opensi_session", SessionDays: 30, OAuthCookie: "opensi_oauth", OAuthMinutes: 10, RawDays: 14}

	text := squeeze(do(t, w.static_("privacy"), in{}).body)

	for _, want := range []string{
		"opensi_session", "lasts 30 days", "opensi_oauth", "for 10 minutes",
		"kept for 14 days",
		"not the address it came from",
		"Product analytics: off on this site",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("/privacy does not say %q", want)
		}
	}

	if strings.Contains(text, "never written to disk") {
		t.Error("/privacy still makes the claim in words nothing checks")
	}

	// Another deployment, other numbers: the page follows.
	w, _ = site(t)
	w.Visitor = VisitorFacts{SessionCookie: "s", SessionDays: 7, OAuthCookie: "o", OAuthMinutes: 5, RawDays: 3}
	w.PostHogKey, w.PostHogHost, w.PostHogAssets = "phc_test", "https://eu.i.posthog.com", "https://eu-assets.i.posthog.com"

	text = squeeze(do(t, w.static_("privacy"), in{}).body)

	for _, want := range []string{"lasts 7 days", "for 5 minutes", "kept for 3 days", "Product analytics: we use PostHog"} {
		if !strings.Contains(text, want) {
			t.Errorf("/privacy does not follow the settings: no %q", want)
		}
	}

	if strings.Contains(text, "Product analytics: off") || strings.Contains(text, "No third-party font or advertising script is loaded") {
		t.Error("/privacy says no third-party script is loaded while the analytics library is")
	}
}

// /docs/api lists each plan's quota, not its first selling point.
func TestDocsListEachPlansQuota(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.Plans = []Plan{
		{Name: "Free", Features: []string{"Public status site"}, Quota: "no API keys"},
		{Name: "Pro", Features: []string{"Alerts for unlimited services"}, Quota: "10,000 calls a month, history window 90 days"},
		{Name: "Enterprise", Features: []string{"Everything in Team"}, Quota: "unlimited calls", Contact: true},
	}

	text := squeeze(do(t, w.static_("docs_api"), in{}).body)

	for _, p := range w.Plans {
		if want := p.Name + ": " + p.Quota; !strings.Contains(text, want) {
			t.Errorf("/docs/api does not say %q", want)
		}

		if strings.Contains(text, p.Name+": "+p.Features[0]) {
			t.Errorf("/docs/api prints the first feature of %s as its quota", p.Name)
		}
	}

	// Before a key can be made there is no quota to state.
	soon := squeeze(with(t, w, capsMail, w.static_("docs_api"), nil))
	mustHave(t, "/docs/api, no keys", soon, "will be shown here when keys open")
	mustLack(t, "/docs/api, no keys", soon, "10,000 calls a month", "90 days</li>")

	if strings.Contains(text, "/services/anthropic") {
		t.Error("the example names a provider that is not the subject")
	}
}

// A check of a public website is never called a real call, and it never
// changes a word of the answer: with an official page the answer is the
// page's, and with nothing else there is no answer.
func TestAWebsiteCheckIsNotCalledARealCall(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	snap := w.Engine.Snapshot().Public()
	page, alone := websiteOnly(t, w)

	for _, slug := range append(append([]string{}, page...), alone...) {
		v := snap.Service(slug)
		if v == nil || v.WebsiteCheck == status.NoData || len(v.Def.HTTP) == 0 || len(v.Models) != 0 {
			t.Fatalf("%s is not a service we only load the website of: %+v", slug, v)
		}

		for path, h := range map[string]out{
			"/is-" + slug + "-down": do(t, w.isDown, in{path: map[string]string{"slug": slug}}),
			"/status/" + slug:       do(t, w.status, in{path: map[string]string{"slug": slug}}),
		} {
			if h.code != 200 {
				t.Fatalf("%s: %d", path, h.code)
			}

			// The whole document: the description and the FAQ data too.
			for _, never := range []string{"real calls", "real API calls", "Measured by us", "website is up"} {
				if strings.Contains(h.body, never) {
					t.Errorf("%s says %q of a website check", path, never)
				}
			}

			if v.Status == status.NoData && strings.Contains(h.body, " is working") {
				t.Errorf("%s says a service with no status is working", path)
			}

			// Where all we load is its status page, that is no website check.
			if got := strings.Contains(squeeze(h.body), "Website check"); got == pageLoaded(v) {
				t.Errorf("%s shows the website check as a note: %v", path, got)
			}
		}
	}

	// With nothing else there is no answer, whatever the website does.
	v := *snap.Service(alone[0])

	if v.HasO || v.HasM || v.Status != status.NoData {
		t.Fatalf("%s has a source of a status: %+v", v.Def.Slug, v)
	}

	for _, site := range []status.Status{status.Operational, status.Major} {
		v.WebsiteCheck = site

		if got := Answer(&v, false); got != v.Def.Name+" status is coming soon" {
			t.Errorf("website check %s, nothing else: %q", site.Slug(), got)
		}

		detail := answerDetail(&v, now, false)
		if want := "We do not have a status source for " + v.Def.Name + " yet: it publishes no status page that we can read, and we do not call it."; detail != want {
			t.Errorf("website check %s, nothing else: detail %q, want %q", site.Slug(), detail, want)
		}
	}

	// A service with an official page stands on the page, as the engine
	// fuses it: the website check passing or failing changes no word of
	// the answer.
	v = *snap.Service(page[0])

	if !v.HasO || v.Source != engine.SourceOfficial {
		t.Fatalf("%s does not stand on its official page: %q", v.Def.Slug, v.Source)
	}

	for _, tc := range []struct {
		site, official status.Status
		want           string
	}{
		{status.Operational, status.Operational, "xAI’s status page reports no problem with Cursor"},
		{status.Operational, status.Degraded, "Partly: xAI’s status page reports a problem with Cursor"},
		{status.Operational, status.Partial, "Partly: xAI’s status page reports a problem with Cursor"},
		{status.Operational, status.Major, "Yes, xAI’s status page reports a problem with Cursor"},
		{status.Major, status.Operational, "xAI’s status page reports no problem with Cursor"},
		{status.Major, status.Major, "Yes, xAI’s status page reports a problem with Cursor"},
	} {
		v.WebsiteCheck, v.Status, v.Official = tc.site, tc.official, tc.official

		if measuredHow(&v) != howNone {
			t.Fatalf("website check %s, official %s: the fixture stands on a signal of ours", tc.site.Slug(), tc.official.Slug())
		}

		if got := Answer(&v, false); got != tc.want {
			t.Errorf("website check %s, official %s: %q, want %q", tc.site.Slug(), tc.official.Slug(), got, tc.want)
		}

		detail := answerDetail(&v, now, false)
		if strings.Contains(detail, "real calls") || strings.Contains(detail, "website") {
			t.Errorf("website check %s, official %s: detail %q", tc.site.Slug(), tc.official.Slug(), detail)
		}

		want := "We show it as " + tc.official.Shown() + "."
		if tc.official == status.Operational {
			want = "We last read it "
		}

		if !strings.HasPrefix(detail, want) {
			t.Errorf("official %s is not what the detail opens with: %q", tc.official.Slug(), detail)
		}
	}

	// A provider we call keeps the words that are true of it.
	openai := snap.Service("openai")
	if measuredHow(openai) != howCalls || !strings.Contains(answerDetail(openai, now, false), "Our real calls to ") {
		t.Errorf("openai: how=%d detail=%q", measuredHow(openai), answerDetail(openai, now, false))
	}
}

// The description of a status page is a sentence for every status.
func TestStatusDescriptionIsGrammatical(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	v := *w.Engine.Snapshot().Public().Service("openai")

	for st, want := range map[status.Status]string{
		status.Operational: "OpenAI is working.", status.Degraded: "OpenAI is degraded.",
		status.Partial: "OpenAI has a partial outage.", status.Major: "OpenAI is down.",
		status.NoData: "We couldn’t read OpenAI’s status page.",
	} {
		v.Status, v.Measured, v.Source = st, st, engine.SourceMeasured

		if got := statusDesc(&v, time.Now()); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %q, want it to start %q", st.Slug(), got, want)
		}
	}
}

// A model's title and description name its gateway once, and claim quality
// drift only where there is a score.
func TestModelPagesNameTheirGatewayOnce(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	seen, drifted := 0, 0

	for _, v := range w.Engine.Snapshot().Public().Services {
		for _, m := range v.Models {
			res := do(t, w.model, in{path: map[string]string{"slug": v.Def.Slug, "model": m.Slug}})
			if res.code != 200 {
				continue
			}

			seen++

			title := meta(res.body, `<title>([^<]*)</title>`)
			desc := meta(res.body, `<meta name="description" content="([^"]*)">`)

			if m.Via != "" {
				for _, twice := range []string{"via " + m.Via + " (" + m.Via + ")", "via " + m.Via + " on " + m.Via} {
					if strings.Contains(title, twice) || strings.Contains(desc, twice) {
						t.Errorf("%s/%s names the gateway twice: %q / %q", v.Def.Slug, m.Slug, title, desc)
					}
				}
			}

			if strings.Contains(desc, "quality drift") != m.HasDrift {
				t.Errorf("%s/%s: drift claimed=%v, has a score=%v: %q", v.Def.Slug, m.Slug, strings.Contains(desc, "quality drift"), m.HasDrift, desc)
			}

			if m.HasDrift {
				drifted++
			}
		}
	}

	if seen < 10 || drifted == 0 {
		t.Fatalf("%d model pages, %d with a drift score", seen, drifted)
	}
}

// An incident we learned of from the provider's page shows what was known:
// no success rate, no chart, and it is not called measured.
func TestAnIncidentFromTheOfficialPageClaimsNoMeasurement(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	start := now.Add(-40 * time.Minute)

	m := incident.NewManager()
	o := incident.Observation{ServiceID: 7, Service: "chatgpt", Name: "ChatGPT", Status: status.Major, Fresh: true, Source: "official", OfficialBad: true}

	var inc incident.Incident

	for i := 0; i < 12; i++ {
		for _, ev := range m.Observe(o, start.Add(time.Duration(i)*time.Minute)) {
			inc = ev.Incident
		}
	}

	if open, ok := m.Open(7); ok {
		inc = open
	}

	if inc.ID == 0 || !inc.FromOfficial() || len(inc.Detail.Series) < 2 {
		t.Fatalf("the incident did not open from the official page: %+v", inc)
	}

	if c := SuccessChart(&inc, now); c.Has {
		t.Errorf("a success-rate chart is drawn from the official page's status: %+v", c)
	}

	if h := SuccessHover(&inc); h != "" {
		t.Errorf("a hover percentage is offered: %s", h)
	}

	p := w.page("t", incidentDesc(inc.ServiceName, &inc, now), "/incidents/1")
	p.D = incidentData(&inc, now, "https://opensi.health/incidents/1")

	body, err := w.html("incident", p)
	if err != nil {
		t.Fatal(err)
	}

	text := squeeze(string(body))

	for _, never := range []string{"Success rate", "Lowest success rate", "measured by OpenSI Health", "5-minute windows", "—", "0/h", "20%"} {
		if strings.Contains(text, never) {
			t.Errorf("the page says %q", never)
		}
	}

	for _, want := range []string{"official status page", "From the official page", "recorded by OpenSI Health from the official status page"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the page does not say %q", want)
		}
	}

	// A measured incident keeps its chart and its figures.
	var measured *incident.Incident

	for _, i := range w.Engine.Snapshot().Incidents {
		if i.Service == "anthropic" {
			measured = i
		}
	}

	if measured == nil || measured.FromOfficial() {
		t.Fatalf("no measured incident in the fixture: %+v", measured)
	}

	p = w.page("t", incidentDesc(measured.ServiceName, measured, now), "/incidents/2")
	p.D = incidentData(measured, now, "x")

	body, err = w.html("incident", p)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"Success rate during the incident", "Lowest success rate", "measured by OpenSI Health", fmt.Sprintf("showed a problem on %d readings in a row", incident.OpenAfter)} {
		if !strings.Contains(string(body), want) {
			t.Errorf("a measured incident lost %q", want)
		}
	}

	if strings.Contains(squeeze(string(body)), "—") {
		t.Error("a measured incident shows a dash for a figure it does not have")
	}
}

// The drift page and the drift answer state the task count and the threshold
// the drift runner uses.
func TestDriftCopyStatesTheRunnersNumbers(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	matureDrift(t, w, now)

	tasks := fmt.Sprintf("the same %d graded tasks", len(drift.EvalSet))
	moves := fmt.Sprintf("%g points or more", drift.Threshold)

	for path, body := range map[string]string{"/drift": do(t, w.drift, in{}).body, "/methodology": do(t, w.static_("methodology"), in{}).body} {
		text := squeeze(body)
		mustHave(t, path, text, tasks, moves)
		mustLack(t, path, text, "answer style", "answers change shape", "before your users do")
	}

	// The home page leads to it from its menu, and claims nothing of it.
	home := do(t, w.home, in{}).body
	mustHave(t, "home", home, `href="/drift"`)
	mustLack(t, "home", squeeze(home), "graded tasks", "answer style", "answers change shape")
}

// Pages that state a count of failed checks state the cap the engine keeps.
func TestTheFailedCheckListSaysItIsCapped(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, v := range w.Engine.Snapshot().Public().Services {
		if len(v.Failures) == 0 {
			continue
		}

		text := squeeze(do(t, w.status, in{path: map[string]string{"slug": v.Def.Slug}}).body)

		if strings.Contains(text, "Every check of ours that failed") {
			t.Errorf("%s: the list is called complete", v.Def.Slug)
		}

		if want := fmt.Sprintf("up to %d", engine.FailureShow); !strings.Contains(text, want) {
			t.Errorf("%s: the page does not say %q", v.Def.Slug, want)
		}

		return
	}

	t.Fatal("no service in the fixture has a failed check")
}

// The page families added for search follow the same rules: an incident list
// is not called measured where the provider's page is the source, the rule it
// quotes is the one in force, and a count of one is singular.
func TestFamilyPagesClaimOnlyWhatIsKnown(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	snap := w.Engine.Snapshot().Public()
	seen := map[string]int{}

	for _, path := range w.SitemapPaths(snap) {
		var kind string

		for _, k := range []string{"/outages/", "/alternatives/", "/uptime/", "/latency/"} {
			if strings.HasPrefix(path, k) {
				kind = k
			}
		}

		if kind == "" {
			continue
		}

		body := page(t, w, path)
		text := squeeze(body)
		v := snap.Service(strings.Split(strings.TrimPrefix(path, kind), "/")[0])
		seen[kind]++

		for _, never := range []string{"five-minute windows", "incident we measured", "incidents we measured", " 1 days", " 1 other LLM APIs", "1 alternatives", "the first day of measurements"} {
			if strings.Contains(body, never) {
				t.Errorf("%s says %q", path, never)
			}
		}

		if v == nil {
			t.Fatalf("%s: no service", path)
		}

		// "measured" and "real calls" are for services we call.
		if how := measuredHow(v); how != howCalls && how != howEndpoint {
			for _, never := range []string{"measured independently", "Independent Super Intelligence (AI) measurements", "real calls", "same calls"} {
				if strings.Contains(body, never) {
					t.Errorf("%s says %q of a service we do not call (how=%d)", path, never, how)
				}
			}
		}

		if kind == "/outages/" && strings.Contains(text, "Incidents by month") {
			want := fmt.Sprintf("when our own checks show a problem on %d readings in a row", incident.OpenAfter)
			if !strings.Contains(text, want) || !strings.Contains(text, "closes after "+Span(incident.ResolveAfter)) {
				t.Errorf("%s does not state the incident rule in force (%q)", path, want)
			}
		}
	}

	for _, k := range []string{"/outages/", "/alternatives/", "/uptime/", "/latency/"} {
		if seen[k] == 0 {
			t.Errorf("no %s page in the fixture", k)
		}
	}
}

// capsAll is an instance with every entry point live: dev mode turns each on.
var capsAll = account.Deps{Dev: true}.Capabilities()

// The privacy page describes what this instance offers right now. A sentence
// about payments, Google sign-in, the dashboard's buttons, private probes,
// API keys or the newsletter is on the page only while that works here.
func TestPrivacyDescribesOnlyWhatThisInstanceOffers(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.Visitor = VisitorFacts{SessionCookie: "opensi_session", SessionDays: 30, RawDays: 14}

	// The page's words with its inline tags taken out and nothing put in
	// their place, so that a comma after a <code> stays against its word.
	text := func(caps Capabilities) string {
		body := with(t, w, caps, w.static_("privacy"), nil)
		body = body[strings.Index(body, "<main"):strings.Index(body, "</main>")]

		return strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(body, ""))), " ")
	}

	// Each sentence, the capability it describes, and the sets it is shown
	// under. A set not named must not show it.
	type sentence struct {
		says string
		on   map[string]bool
	}

	// "paid" is a payment provider without the vault: plans, API keys and
	// checks the customer runs, but no stored keys.
	paid := account.Deps{
		ResendAPIKey: "re_1", SessionSecret: "s",
		Billing: account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro", StripePriceTeam: "price_team"},
	}.Capabilities()
	sets := map[string]Capabilities{"nothing": capsNone, "Google only": capsGoogle, "mail": capsMail, "paid": paid, "everything": capsAll}

	for _, s := range []sentence{
		{"Payments are handled by Stripe or Razorpay.", map[string]bool{"paid": true, "everything": true}},
		{"your plan and subscription status", map[string]bool{"paid": true, "everything": true}},
		{"Accounts:", map[string]bool{"Google only": true, "mail": true, "paid": true, "everything": true}},
		{"Your team:", map[string]bool{"Google only": true, "mail": true, "paid": true, "everything": true}},
		{"has a Remove button", map[string]bool{"Google only": true, "mail": true, "paid": true, "everything": true}},
		{"on your dashboard", map[string]bool{"Google only": true, "mail": true, "paid": true, "everything": true}},
		{"choose “Delete account”", map[string]bool{"Google only": true, "mail": true, "paid": true, "everything": true}},
		{"sign-in links", map[string]bool{"Google only": true, "mail": true, "paid": true, "everything": true}},
		{"every API key a Revoke button", map[string]bool{"paid": true, "everything": true}},
		{"API keys you add", map[string]bool{"paid": true, "everything": true}},
		{"the number of API calls per month", map[string]bool{"paid": true, "everything": true}},
		{"private probe", map[string]bool{"paid": true, "everything": true}},
		{"Checks you run", map[string]bool{"paid": true, "everything": true}},
		{"the report has no field for them", map[string]bool{"paid": true, "everything": true}},
		{"Your own API keys", map[string]bool{"everything": true}},
		{"never writes it to a log, an alert or a page", map[string]bool{"everything": true}},
		{"we suggest a separate key for OpenSI Health", map[string]bool{"everything": true}},
		{"Newsletter:", map[string]bool{"mail": true, "paid": true, "everything": true}},
		{"every newsletter email has an unsubscribe link", map[string]bool{"mail": true, "paid": true, "everything": true}},
	} {
		shown := 0

		for name, caps := range sets {
			got := strings.Contains(text(caps), s.says)
			if got {
				shown++
			}

			if got != s.on[name] {
				t.Errorf("%s: the page says %q: %v, want %v", name, s.says, got, s.on[name])
			}
		}

		if shown == 0 || shown == len(sets) {
			t.Errorf("%q is shown under %d of %d sets: the test proves no condition", s.says, shown, len(sets))
		}
	}

	// Google sign-in is named where it is configured: the program then
	// gives the page its cookie.
	w.Visitor.OAuthCookie, w.Visitor.OAuthMinutes = "opensi_oauth", 10

	google := text(capsGoogle)
	for _, want := range []string{"your name and Google account number if you sign in with Google", "Signing in with Google sets a second cookie, opensi_oauth, for 10 minutes."} {
		if !strings.Contains(google, want) {
			t.Errorf("with Google sign-in the page does not say %q", want)
		}
	}

	w.Visitor.OAuthCookie, w.Visitor.OAuthMinutes = "", 0

	// GitHub's two other cookies are named with what they hold.
	w.Visitor.GitHubCookie, w.Visitor.GitHubLinkCookie, w.Visitor.GitHubWaitCookie = "gh_state", "gh_link", "gh_wait"
	w.Visitor.OAuthMinutes, w.Visitor.LinkMinutes = 10, 15

	github := text(capsMail)
	for _, want := range []string{
		"Linking GitHub from your account sets a cookie, gh_link, for 10 minutes: a signed code",
		"a cookie, gh_wait, keeps for 15 minutes the GitHub account number, the email address",
	} {
		if !strings.Contains(github, want) {
			t.Errorf("with GitHub sign-in the page does not say %q", want)
		}
	}

	w.Visitor.GitHubCookie, w.Visitor.GitHubLinkCookie, w.Visitor.GitHubWaitCookie = "", "", ""
	w.Visitor.OAuthMinutes, w.Visitor.LinkMinutes = 0, 0

	if without := text(capsMail); strings.Contains(without, "Google") || !strings.Contains(without, "Accounts: your email address.") {
		t.Errorf("without Google sign-in the page names Google, or does not say what an account holds")
	}

	// Whatever is connected, the page says what it always keeps, and never
	// leaves a list or a sentence half built.
	for name, caps := range sets {
		body := text(caps)

		for _, want := range []string{"Problem reports:", "Suggestions:", "Waitlist:", "Contribution offers:", "Product analytics:", "We do not sell personal data.", "no contact address is published on this site yet"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page does not say %q", name, want)
			}
		}

		for _, broken := range []string{" ,", " .", ", and has", "every and", ": ."} {
			if strings.Contains(body, broken) {
				t.Errorf("%s: a sentence is left half built around %q: %.160q", name, broken, body[max(strings.Index(body, broken)-80, 0):])
			}
		}
	}

	w.Caps = testCaps
}

// With analytics on, the privacy page says that page use is recorded, that
// typed text is masked, and what a recording is tied to. With analytics off
// it says none of it.
func TestPrivacySaysWhatIsRecorded(t *testing.T) {
	t.Parallel()

	off, _ := site(t)

	const records = "Page use (clicks, scrolls and page views) is recorded anonymously to help us fix what confuses people."

	if got := squeeze(do(t, off.static_("privacy"), in{}).body); strings.Contains(got, "recorded anonymously") || strings.Contains(got, "masked in the recording") {
		t.Errorf("with analytics off the page describes a recording")
	}

	on := withPostHog(t, off, "https://eu.i.posthog.com", "https://eu-assets.i.posthog.com")

	for name, tc := range map[string]struct {
		caps Capabilities
		want string
		lack string
	}{
		"sign-in live": {capsMail, "A recording is tied to the browser’s random identifier, and for a signed-in visitor to the account number, never to the email address.", ""},
		"nothing":      {capsNone, "A recording is tied to the browser’s random identifier, never to an email address.", "signed-in"},
	} {
		got := squeeze(with(t, on, tc.caps, on.static_("privacy"), nil))

		for _, want := range []string{records, "Typed text is masked in the recording.", tc.want} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: with analytics on the page does not say %q", name, want)
			}
		}

		if tc.lack != "" && strings.Contains(got, tc.lack) {
			t.Errorf("%s: the page says %q although nobody can sign in", name, tc.lack)
		}
	}

	// The page says "masked" because the script asks for it.
	js := do(t, on.asset, in{path: map[string]string{"path": "pulse.js"}}).body
	if !regexp.MustCompile(`session_recording:\s*\{\s*maskAllInputs:\s*true\s*\}`).MatchString(js) {
		t.Errorf("pulse.js does not ask PostHog to mask every input")
	}
}

// The methodology opens with what this instance does today, counted from
// the snapshot, and describes a signal only while the instance has it.
func TestMethodologySaysWhatThisInstanceDoesToday(t *testing.T) {
	t.Parallel()

	w, _ := callingSite(t)
	s := w.Engine.Snapshot().Public()

	called, pages := 0, map[string]bool{}

	for _, v := range s.Services {
		if measuredByUs(v) {
			called++
		}

		// Counted by provider: each service with an official source we use.
		if v.Def.Official != nil && !v.Def.Official.NoEnds {
			pages[v.Def.Slug] = true
		}
	}

	if called < 2 || len(pages) < 2 {
		t.Fatalf("the fixture calls %d providers and reads %d pages; the test needs several of both", called, len(pages))
	}

	p := w.Config.Get().Cost.Active()
	want := fmt.Sprintf("Today we read the official status pages of %d services and count user reports.", len(pages))

	got := todayLine(s, w.Config.Get().Cost)
	if !strings.HasPrefix(got, want) || !strings.Contains(got, " We call the models of ") || strings.Contains(got, "No model calls run") {
		t.Errorf("the line is %q, want it to open with %q and say which models are called", got, want)
	}

	text := squeeze(do(t, w.static_("methodology"), in{}).body)
	if !strings.Contains(text, got) || strings.Index(text, got) > strings.Index(text, "Three signals, always labelled") {
		t.Errorf("the methodology does not open with %q", got)
	}

	// Other snapshots, other counts, in grammatical words.
	one := &engine.Snapshot{Services: []*engine.Service{svc("groq", "Groq", "GroqCloud API", catalog.CatLLM, status.Operational)}}
	one.Services[0].Def.Official = s.Service("openai").Def.Official

	if got := todayLine(one, w.Config.Get().Cost); got != "Today we read 1 service’s official status page and count user reports. No model calls run right now." {
		t.Errorf("with nothing called the line is %q", got)
	}

	// A page that monitors none of its parts gives no status: neither it nor
	// its provider is counted, so the line and the count of providers agree.
	mute := svc("smithery", "Smithery", "Smithery", catalog.CatInfra, status.NoData)
	mute.Def.Official, mute.HasO, mute.Unmonitored = one.Services[0].Def.Official, true, true

	if got := todayLine(&engine.Snapshot{Services: append([]*engine.Service{mute}, one.Services...)}, w.Config.Get().Cost); !strings.HasPrefix(got, "Today we read 1 service’s official status page and") {
		t.Errorf("beside a page that gives no status the line is %q", got)
	}

	one.Services[0].Reached = true

	if got := todayLine(one, noCrowd(w.Config.Get().Cost)); got != "Today we read 1 service’s official status page. For Groq we also check "+Every(p.Liveness.D())+" that the API server answers. No model calls run right now." {
		t.Errorf("with one API server checked and no reports the line is %q", got)
	}

	one.Services[0].Measured, one.Services[0].MeasuredVia = status.Operational, "OpenRouter"
	one.Services[0].Models = []*engine.Model{{Monitor: &catalog.Monitor{ID: 1, Target: "llama", Tier: catalog.TierCheap}, Status: status.Operational, Via: "OpenRouter"}}

	if got := todayLine(one, w.Config.Get().Cost); !strings.HasSuffix(got, " We call Groq’s llama "+callsEvery(asCalled(one, p))+".") {
		t.Errorf("with one model called the line is %q", got)
	}

	// Two models of one provider: the sentence names the provider.
	one.Services[0].Models = append(one.Services[0].Models, &engine.Model{Monitor: &catalog.Monitor{ID: 2, Target: "mixtral", Tier: catalog.TierCheap}, Status: status.Operational, Via: "OpenRouter"})

	if got := todayLine(one, w.Config.Get().Cost); !strings.HasSuffix(got, " We call the models of Groq "+callsEvery(asCalled(one, p))+".") {
		t.Errorf("with one provider's two models called the line is %q", got)
	}

	// User reports are a signal only while they are counted.
	b := *w.Config.Get()
	cost := *b.Cost
	cost.Flags.Crowd = false
	b.Cost = &cost
	w.Config = config.Static(&b)
	forget(w)

	quiet := squeeze(do(t, w.static_("methodology"), in{}).body)
	if strings.Contains(quiet, "User reports:") || strings.Contains(quiet, "Three signals") || !strings.Contains(quiet, "Two signals, always labelled") {
		t.Errorf("with reports switched off the methodology still describes them as a signal")
	}
}

// The privacy page says that page opens and searches are counted, in the
// list of what is collected, while this instance counts them. An instance
// without the counter does not say it.
func TestPrivacySaysThatPageOpensAreCounted(t *testing.T) {
	t.Parallel()

	const sentence = "We count how often each service’s page is opened and searched for, so that the home page can show the most watched first. The count holds no information about who opened it."

	w, now := site(t)
	if w.Interest == nil {
		t.Fatal("the fixture has no page counter")
	}

	text := squeeze(do(t, w.static_("privacy"), in{}).body)

	collected := text
	if from, to := strings.Index(text, "What we collect"), strings.Index(text, "What we do not do"); from >= 0 && to > from {
		collected = text[from:to]
	} else {
		t.Fatal("/privacy has no list of what is collected")
	}

	if !strings.Contains(collected, sentence) {
		t.Errorf("/privacy does not say, in what is collected: %q", sentence)
	}

	// The sentence is true: an open leaves a number for the provider and
	// nothing of the request that made it.
	const ip, cookie = "198.51.100.77", "opensi_session=s3cr3t-session"

	do(t, w.status, in{path: map[string]string{"slug": "openai"}, ip: ip, header: map[string]string{"User-Agent": browser, "Cookie": cookie}})

	rows := w.Interest.Drain(now)
	if len(rows) != 1 || rows[0].Opens != 1 || rows[0].Service != w.Engine.Snapshot().Public().Service("openai").Def.ID {
		t.Fatalf("one open was counted as %+v", rows)
	}

	if held := fmt.Sprintf("%+v %+v", rows, w.Interest); strings.Contains(held, ip) || strings.Contains(held, "s3cr3t") || strings.Contains(held, "Mozilla") {
		t.Errorf("the counter holds something of the visitor: %s", held)
	}

	// The row that is written is a day, a service and two numbers.
	if got := reflect.TypeOf(rows[0]).NumField(); got != 3 {
		t.Errorf("a row of the counter has %d fields, want a day, a service and the counts", got)
	}

	if got := reflect.TypeOf(engine.InterestCount{}).NumField(); got != 2 {
		t.Errorf("the counts have %d fields, want opens and searches", got)
	}

	// Without the counter nothing is counted, and the page does not say so.
	bare, _ := site(t)
	bare.Interest = nil

	if got := squeeze(do(t, bare.static_("privacy"), in{}).body); strings.Contains(got, "We count how often") {
		t.Error("/privacy says page opens are counted on an instance that does not count them")
	}
}
