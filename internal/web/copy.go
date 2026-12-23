package web

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/drift"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
)

// This file is where a sentence on a page gets its facts. A number, an
// interval or a limit that a page states is read here from the constant or
// the configuration that enforces it, so the two cannot drift apart.

// how says what our own signal for a service is made of. The words on a page
// follow it. A GET of a public website is not one: it is a note on the
// service's own page (engine.Service.WebsiteCheck).
type how int

const (
	howNone     how = iota // nothing of ours: the official page, or no signal
	howCalls               // real model calls, directly or through a gateway
	howEndpoint            // the provider's API answers; no model call is judged
)

// claim is what the hero says the site does.
type claim struct{ Line, Intro string }

// heroClaim is the hero's second line and its paragraph. "Measured, not
// reported" is said only while it is true of the providers on the page: at
// least half of the APIs and gateways with a status are called by us. An
// instance that knows most of them through their own status pages says so,
// and changes its line by itself the day it holds the keys. The paragraph
// says what this instance does in the one sentence that todayLine builds.
// A provider counts as called only as callers counts it (I29), so the line
// never says "Measured" beside a sentence that says no model calls run.
func heroClaim(s *engine.Snapshot, cost *config.Cost, today string) claim {
	known, called := 0, 0
	calls := callers(s, cost)

	for _, v := range s.Services {
		if v.Def.Category != catalog.CatLLM && v.Def.Category != catalog.CatGateway {
			continue
		}

		if v.Status == status.NoData {
			continue
		}

		known++

		if calls[v] {
			called++
		}
	}

	if known > 0 && called*2 >= known {
		return claim{Line: "Measured, not reported.", Intro: heroIs + " " + today}
	}

	return claim{Line: "Every status in one place.", Intro: heroIs + " " + today}
}

// heroIs opens the hero's one paragraph: what a visitor gets here. It is the only
// place in the hero that says "Super Intelligence".
const heroIs = "See in one look which Super Intelligence providers you use have a problem, and what it is."

// heroFallback is the headline of a catalog without one of heroProducts.
const heroFallback = "Is your Super Intelligence provider down?"

// heroProducts are the three products the headline names: the ones a
// first-time visitor knows, in the order people ask about them. A slug here
// may be a service's or a named alias's (ChatGPT is a name of OpenAI).
var heroProducts = []string{"chatgpt", "claude", "cursor"}

// heroQuestion is the headline: "Is ChatGPT, Claude or Cursor down?". asked
// gives the name people ask about a slug by (Catalog.Asked). A catalog that
// lacks one of the three keeps the general question, which names nobody.
func heroQuestion(asked func(slug string) string) string {
	names := make([]string, 0, len(heroProducts))

	for _, slug := range heroProducts {
		name := asked(slug)
		if name == "" {
			return heroFallback
		}

		names = append(names, name)
	}

	return "Is " + joinOr(names) + " down?"
}

// measuredHow is the signal of ours that a service stands on right now:
// tags, source lines, figures and reports all ask here.
func measuredHow(v *engine.Service) how {
	if v.Measured == status.NoData {
		return howNone
	}

	if v.MeasuredVia != "" || (len(v.Models) > 0 && !v.EndpointOnly && !v.NotMonitored) {
		return howCalls
	}

	return howEndpoint
}

// measuredByUs is the one place that decides whether a page may say that a
// service is "measured by us": the M tag, the legend that explains it, the
// "Measured by us" signal and the home page's section of that name all ask
// here. It is true only while model calls of ours ran for the service,
// directly or through a gateway. A check that its API server answers runs no
// model, so it is not a measurement of the service.
func measuredByUs(v *engine.Service) bool { return v != nil && measuredHow(v) == howCalls }

// apiChecked reports whether a service's only figures of ours come from
// checks that its API server answers. The directory tags it A, "API checked
// by us": a check of ours, but not a measurement of its models.
func apiChecked(v *engine.Service) bool { return v != nil && measuredHow(v) == howEndpoint }

// reachOnly reports whether the figures of ours that a service has come only
// from checks that its API server answers: no model call stands behind them.
// Such a figure is not uptime. Pages call it what it is (reachLine) and never
// make it the headline number.
func reachOnly(v *engine.Service) bool { return v != nil && v.Reach }

// fewCalls is said where a figure would stand and the window holds fewer
// calls of ours than one needs (engine.MinFigureCalls). fewChecks is the same
// for a figure of checks that the API server answers.
const (
	fewCalls  = "Too few calls for an uptime figure"
	fewChecks = "Too few checks for a figure"
)

// fewNote says why a figure of ours is missing, or nothing when none is
// missing for want of calls.
func fewNote(v *engine.Service) string {
	if v == nil {
		return ""
	}

	return fewNoteOf(v.Trend, reachOnly(v))
}

// fewModelNote is fewNote for one model: its figures are its own calls.
func fewModelNote(m engine.Model) string { return fewNoteOf(m.Trend, false) }

func fewNoteOf(t engine.Trend, reach bool) string {
	note := fewCalls
	if reach {
		note = fewChecks
	}

	switch {
	case (t.Few24h && !t.Has90d) || (t.FewLong && !t.HasUptime):
		return note
	case t.Few24h:
		return note + " over the last 24 hours"
	}

	return ""
}

// reachNote is said beside every figure that reachOnly describes.
const reachNote = "This only tests that the server answers. It does not run a model."

// licenceContact is where to ask for a commercial licence of the code. It
// belongs to the licence, not to an instance, so it is not a setting: every
// copy of the site names the same address.
const licenceContact = "aryan@opensi.health"

// licenceURL is the text of the licence the code is under.
const licenceURL = "https://polyformproject.org/licenses/noncommercial/1.0.0/"

// reachTitle names a figure of reachability checks in place of "Uptime".
const reachTitle = "API endpoint answered"

// reachLine is the one figure of a service whose figures come only from
// reachability checks: "API endpoint answered: 100.00% of checks (68 days)",
// over the longest span we hold.
func reachLine(v *engine.Service) string {
	ratio, span := v.Uptime24h, "24 hours"
	if v.Has90d {
		ratio, span = v.Uptime90d, DaySpan(FigureDays(v.Days))
	}

	return reachTitle + ": " + engine.Pct(ratio) + " of checks (" + span + ")"
}

// figureTitle is what a figure of ours for a service is called: "Uptime"
// when model calls stand behind it, "API endpoint answered" otherwise.
func figureTitle(v *engine.Service) string {
	if reachOnly(v) {
		return reachTitle
	}

	return "Uptime"
}

// figureWord is figureTitle as a sentence says it: "uptime", or "API
// reachability" where the figure only shows that the API server answers.
func figureWord(v *engine.Service) string {
	if reachOnly(v) {
		return "API reachability"
	}

	return "uptime"
}

// pairWord is figureWord for two services side by side: "uptime" only when
// both figures are uptime.
func pairWord(a, b *engine.Service) string {
	if reachOnly(a) || reachOnly(b) {
		return "API reachability"
	}

	return "uptime"
}

// noSource reports whether a service has no status because nothing could
// give it one: it has no official status page that we can read, and we do
// not call it. Such a service is "coming soon": it has a page that says so
// and is on no list of statuses. A status that is only missing for now
// reads "no fresh signal".
func noSource(v *engine.Service) bool {
	return v.Status == status.NoData && v.Sourceless()
}

// ComingSoon reports whether a service is one we have no source of a status
// for. The waitlist asks: an address left for such a service waits for the
// day we watch it.
func ComingSoon(v *engine.Service) bool { return v != nil && noSource(v) }

// unreadPage names the status page of a service that has one we do not
// read yet, so that its coming-soon page does not say it has none.
var unreadPage = map[string]string{
	"gemini-api": "Google's Gemini status page",
	"mistral":    "Mistral's status page",
}

// endless says why a service whose feed never says when an incident ends has
// no status from it, or "".
func endless(v *engine.Service) string {
	if o := v.Def.Official; o == nil || !o.NoEnds {
		return ""
	}

	return "We can’t read incidents from " + v.Def.Name + "’s status page: its feed never says when one ends."
}

// noSourceWhy is the one sentence that says why a service has no status.
func noSourceWhy(v *engine.Service) string {
	if why := endless(v); why != "" {
		return why + " We do not call " + v.Def.Name + "."
	}

	if page, ok := unreadPage[v.Def.Slug]; ok {
		return "We don't read " + page + " yet, and we do not call " + v.Def.Name + "."
	}

	return "We do not have a status source for " + v.Def.Name + " yet: it publishes no status page that we can read, and we do not call it."
}

// soonHeading is what the pages of a service with no source say in place of
// a status.
func soonHeading(v *engine.Service) string { return v.Def.Name + " status is coming soon" }

// websiteWord is what a website check found. A website answers or it does
// not: the check is never given a status of the product.
func websiteWord(v *engine.Service) string {
	if v.WebsiteCheck.Bad() {
		return "Not answering"
	}

	return "Answering"
}

// websiteNote is the line of a website check on a service's own page, or
// empty when there is none. It is a note: it says what was loaded and that
// it decides nothing.
func websiteNote(v *engine.Service) string {
	if v.WebsiteCheck == status.NoData {
		return ""
	}

	note := websiteWord(v) + " · we load its public website on a schedule; we do not call the product itself"

	// Beside an official page a failed check must not be read as a
	// contradiction: say whose word the status is.
	if v.Source == engine.SourceOfficial && v.WebsiteCheck.Bad() {
		return note + ". The status of " + v.Def.Name + " is the one its official page reports"
	}

	return note + ". It is a note: it never decides the status"
}

// statusClause finishes "<Name> …": "is operational", "has a partial outage".
func statusClause(s status.Status) string {
	switch s {
	case status.Operational:
		return "is operational"
	case status.Degraded:
		return "is degraded"
	case status.Partial:
		return "has a partial outage"
	case status.Major:
		return "has a major outage"
	}

	return "has no fresh data"
}

// statusNoun finishes "… reports …" and "… show …": "no problem", "a major
// outage".
func statusNoun(s status.Status) string {
	switch s {
	case status.Operational:
		return "no problem"
	case status.Degraded:
		return "degraded service"
	case status.Partial:
		return "a partial outage"
	case status.Major:
		return "a major outage"
	}

	return "no fresh data"
}

// sourceLine is the few words under a service's name that say where its
// headline status comes from.
func sourceLine(v *engine.Service) string {
	switch {
	case v.Source == engine.SourceOfficial:
		return "from the official status page"
	case v.Source != engine.SourceMeasured && unmonitored(v):
		return "its status page doesn’t monitor the parts it lists"
	case v.Source != engine.SourceMeasured:
		return "no fresh signal"
	}

	if measuredHow(v) == howEndpoint {
		return "from our checks that its API server answers"
	}

	// Its figures are the endpoint checks: its model calls, made now and
	// then, are not uptime (I44).
	if reachOnly(v) && v.MeasuredVia == "" {
		return "from our checks that its API server answers" + andCalls(v)
	}

	if d := dailyCalls(v); d != "" {
		return "measured with " + d
	}

	if v.MeasuredVia != "" {
		return "measured with real calls through " + v.MeasuredVia
	}

	return "measured with real calls"
}

// namedFrom is the one sentence on the "is it down" page of a named alias
// that says whose status the page shows, and where it comes from: "ChatGPT
// is OpenAI’s app. This is OpenAI’s status, from its official status page."
func namedFrom(n *catalog.Named, v *engine.Service) string {
	owner := v.Def.Name
	lead := n.Name + " is " + owner + "’s app. "

	// A product the provider's name holds is not "its app" in so many words.
	switch {
	case strings.EqualFold(owner, n.Name), strings.EqualFold(owner, n.Name+" app"):
		lead, owner = "", theName(owner)
	case strings.Contains(strings.ToLower(owner), strings.ToLower(n.Name)):
		lead = n.Name + " is part of " + owner + ". "
	}

	from := ""

	switch {
	case v.Source == engine.SourceOfficial:
		from = ", from its official status page"
	case v.Source != engine.SourceMeasured:
	case measuredHow(v) == howEndpoint:
		from = ", from our checks of its API endpoint"
	case reachOnly(v) && v.MeasuredVia == "":
		from = ", from our checks of its API endpoint" + andCalls(v)
	case dailyCalls(v) != "":
		from = ", from our " + dailyCalls(v)
	case v.MeasuredVia != "":
		from = ", from our real calls to its API through " + v.MeasuredVia
	default:
		from = ", from our real calls to its API"
	}

	if e := v.Def.Excludes(); e != nil && e.Called && v.Source == engine.SourceMeasured {
		from = strings.Replace(from, "its API", theName(e.Name), 1)
	}

	return lead + "This is " + owner + "’s status" + from + "."
}

// andCalls adds the model calls that run beside the endpoint checks.
func andCalls(v *engine.Service) string {
	if d := callsPhrase(v); d != "" {
		return ", and " + d
	}

	return ""
}

// checkedBy lists, for one service, the signals its pages are built from.
func checkedBy(v *engine.Service) string {
	var parts []string

	switch measuredHow(v) {
	case howCalls:
		calls := "our own real API calls"

		// Few calls are said with how often they run, beside the checks the
		// figures are made of.
		if reachOnly(v) && v.MeasuredVia == "" {
			parts = append(parts, "our own checks that its API server answers")

			if d := callsPhrase(v); d != "" {
				calls = "our own " + strings.TrimPrefix(d, "one ")
			} else {
				calls = ""
			}
		} else if d := dailyCalls(v); d != "" {
			calls = "our own " + strings.TrimPrefix(d, "one ")
		}

		if calls != "" {
			parts = append(parts, calls)
		}
	case howEndpoint:
		parts = append(parts, "our own checks that its API server answers")
	}

	if v.HasO {
		parts = append(parts, v.Def.OfficialOwner()+"’s official status page")
	}

	// Problem reports are a signal beside these, and never set a status: they
	// are named only where there is nothing else.
	if len(parts) == 0 {
		parts = []string{"problem reports from visitors"}
	}

	return joinAnd(parts)
}

func joinAnd(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	case 2:
		return xs[0] + " and " + xs[1]
	}

	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

// Cadence says what is checked how often on the active profile: "API
// reachability every 60 s, model calls every 5 to 15 min". Only the
// reachability check runs every minute; a page that says "probed every 60 s"
// claims that of the model calls too.
func Cadence(p config.Profile) string {
	return "API reachability " + Every(p.Liveness.D()) + ", model calls " + callsEvery(p)
}

// asCalled is the profile with the intervals at which models really are
// called. An operator's own rates and the daily budget decide which models are
// called and how often, and a page must not claim the profile's schedule for
// calls that do not run. An interval of 0 means no such model is called. With
// no model called at all the profile stands: it is then a plan, and the pages
// say so.
func asCalled(s *engine.Snapshot, p config.Profile) config.Profile {
	var small, flagship time.Duration

	for _, v := range s.Services {
		for _, m := range v.Models {
			if !realCall(m) {
				continue
			}

			at, every := &small, statedEvery(m, p)
			if m.Monitor.Tier == catalog.TierFlagship {
				at = &flagship
			}

			if *at == 0 || every < *at {
				*at = every
			}
		}
	}

	if small > 0 || flagship > 0 {
		p.Inference, p.Flagship = catalog.Duration(small), catalog.Duration(flagship)
	}

	return p
}

// statedEvery is the interval a page states for one model's calls: the
// model's own, else its tier's on the profile.
func statedEvery(m *engine.Model, p config.Profile) time.Duration {
	if m.Monitor.Every > 0 {
		return m.Monitor.Every
	}

	if m.Monitor.Tier == catalog.TierFlagship {
		return p.Flagship.D()
	}

	return p.Inference.D()
}

// realCall reports whether a model's latest result is a call of ours that
// really ran: it has a status, its key is here, the operator has not
// switched it off, and the simulator did not make it up. Sample data stands
// in for calls on a preview; it is not a call.
func realCall(m *engine.Model) bool {
	return m != nil && m.Monitor != nil && !m.Sample && !m.NotMonitored && m.Status != status.NoData && !m.Monitor.Off()
}

// budgetHolds reports whether the daily budget holds a whole day of the real
// calls at the intervals the pages state for them (statedEvery), each at the
// most it can cost (sched.Ceiling). A model reached directly and through a
// gateway is one model, counted once. While it does not hold, the scheduler
// stops these calls part way through the day, so "every 5 min" would be
// false: the pages then say that no model calls run (I29).
func budgetHolds(s *engine.Snapshot, cost *config.Cost) bool {
	p := cost.Active()
	seen := map[uint32]bool{}
	day, any := 0.0, false

	for _, v := range s.Services {
		for _, m := range v.Models {
			if !realCall(m) || seen[m.Monitor.ID] {
				continue
			}

			seen[m.Monitor.ID] = true
			any = true

			every := statedEvery(m, p)
			if every <= 0 {
				return false
			}

			perDay := math.Ceil(float64(24*time.Hour) / float64(every))
			day += sched.Ceiling(m.Monitor, cost) * perDay
		}
	}

	return any && cost.Cost.DailyBudgetUSD > 0 && day <= cost.Cost.DailyBudgetUSD*(1+1e-9)
}

// callers is the providers a page may say we call (I29): measured by us
// (measuredByUs), with a model whose latest result is a real call
// (realCall), while the daily budget holds a day of all those calls
// (budgetHolds). It is empty otherwise. Every sentence that says model calls
// run asks here: todayLine, checksNow, the home page's first answer, the
// hero's line, /llms.txt and the methodology's schedule.
func callers(s *engine.Snapshot, cost *config.Cost) map[*engine.Service]bool {
	out := map[*engine.Service]bool{}

	if s == nil || cost == nil || !budgetHolds(s, cost) {
		return out
	}

	for _, v := range s.Services {
		if !measuredByUs(v) {
			continue
		}

		for _, m := range v.Models {
			if realCall(m) {
				out[v] = true

				break
			}
		}
	}

	return out
}

// callsEvery is how often models are called on a profile: "every 5 to 15
// min", from the small model's interval to the flagship's.
func callsEvery(p config.Profile) string {
	lo, hi := p.Inference.D(), p.Flagship.D()
	if lo == 0 || hi == 0 {
		return Every(lo + hi) // only one of the two is called
	}

	if hi < lo {
		lo, hi = hi, lo
	}

	calls := Every(lo)

	if hi != lo {
		a, b := Span(lo), Span(hi)

		// "5 to 15 min" when both are in one unit, "60 s to 3 min" otherwise.
		if ua, ub := a[strings.LastIndexByte(a, ' '):], b[strings.LastIndexByte(b, ' '):]; ua == ub {
			a = strings.TrimSuffix(a, ua)
		}

		calls = "every " + a + " to " + b
	}

	return calls
}

// checksNow is the line under the hero: the checks this instance runs right
// now, how often, and from where. It names a check only while a service on
// the page stands on it, so a site that calls no model does not say "model
// calls". With no check of ours at all it names what it does read: the
// official status pages.
func checksNow(s *engine.Snapshot, cost *config.Cost, region string) string {
	p := cost.Active()
	called := callers(s, cost)

	var reach, calls bool

	for _, v := range s.Services {
		switch measuredHow(v) {
		case howCalls:
			calls = calls || called[v]

			// A provider called through a gateway has no check of its own
			// API; one called directly is reached every minute as well.
			for _, m := range v.Def.Monitors {
				reach = reach || m.Mode == catalog.ModeLiveness
			}
		case howEndpoint:
			reach = true
		}
	}

	var parts []string

	if reach {
		parts = append(parts, "API reachability "+Every(p.Liveness.D()))
	}

	if calls {
		parts = append(parts, "model calls "+callsEvery(asCalled(s, p)))
	}

	if len(parts) == 0 {
		parts = append(parts, "Official status pages "+Every(p.Official.D()))
	}

	regions := s.Regions
	if len(regions) == 0 {
		regions = []string{region}
	}

	names := make([]string, 0, len(regions))
	for _, r := range regions {
		names = append(names, incident.RegionName(r))
	}

	from := "one region"
	if len(names) > 1 {
		from = strconv.Itoa(len(names)) + " regions"
	}

	return strings.Join(parts, ", ") + " from " + from + " (" + joinAnd(names) + ")"
}

// calledCount is how many providers this instance calls itself, as callers
// counts them (I29). The methodology uses it to say when the probe schedule
// it describes does not run yet.
func calledCount(s *engine.Snapshot, cost *config.Cost) int { return len(callers(s, cost)) }

// todayLine is the one sentence that says what this instance does today. The
// home page's hero, its first question, /tools, /methodology, /about and
// /llms.txt all say it, and none of them says it any other way:
//
//	Today we read N providers’ official status pages and count user reports. For
//	Anthropic and OpenRouter we also check every 60 s that the API server
//	answers. We don’t run model calls yet.
//
// Every part is counted, never written in: the providers whose official
// status page we read (each provider once, as the pages list them), the
// providers whose own reachability check holds its key here, its interval
// from the profile, and the model calls from what runs (calledCount, the
// mechanism of I12). When calls run, the last sentence says which and how
// often. User reports are named only while they are counted.
func todayLine(s *engine.Snapshot, cost *config.Cost) string {
	p, crowd := cost.Active(), cost.Flags.Crowd
	calls := callers(s, cost)
	official := 0

	var reached, called []string

	for _, v := range s.Services {
		// Counted by provider, as the pages show them: two providers that
		// read parts of one page (Cloudflare's) are two.
		if v.Def.Official != nil && !v.Def.Official.NoEnds {
			official++
		}

		if v.Reached {
			reached = append(reached, v.Def.Name)
		}

		if calls[v] {
			called = append(called, v.Def.Name)
		}
	}

	var b strings.Builder

	if official == 1 {
		b.WriteString("Today we read 1 provider’s official status page")
	} else {
		b.WriteString("Today we read " + Count(official, "provider", "providers") + "’ official status pages")
	}

	if crowd {
		b.WriteString(" and count user reports")
	}

	b.WriteString(".")

	if len(reached) > 0 {
		b.WriteString(" For " + namedOrCounted(reached) + " we also check " + Every(p.Liveness.D()) + " that the API server answers.")
	}

	if len(called) == 0 {
		b.WriteString(" We don’t run model calls yet.")
	} else {
		what := "the models of " + namedOrCounted(called)
		if one := calledModels(s, calls); len(one) == 1 {
			what = one[0]
		}

		b.WriteString(" We call " + what + " " + callsEvery(asCalled(s, p)) + ".")
	}

	return b.String()
}

// calledModels names each model that the called providers really call, once
// even when a gateway serves it too: "Anthropic’s Claude Haiku 5.5". When it
// is one model, the sentence names it, not "the models of" its provider
// (I32): the shipped budget pays for one model, and the others are not
// called.
func calledModels(s *engine.Snapshot, calls map[*engine.Service]bool) []string {
	seen := map[uint32]bool{}

	var out []string

	for _, v := range s.Services {
		if !calls[v] {
			continue
		}

		for _, m := range v.Models {
			if !realCall(m) || seen[m.Monitor.ID] {
				continue
			}

			name := m.Monitor.Name
			if name == "" {
				name = m.Monitor.Target
			}

			seen[m.Monitor.ID] = true
			out = append(out, v.Def.Name+"’s "+name)
		}
	}

	return out
}

// Facts is every number the methodology, privacy and API pages state, read
// from the code that enforces it.
type Facts struct {
	// Probes.
	Timeout     string // "30 s"
	MaxTokens   int
	RaisedLimit string // "16 or 256": the catalog's other output limits, or ""
	PerHost     int
	Prompt      string
	Expect      string
	SparseFrom  string // "60 min": model checks this far apart are retried
	Retries     string // "5 min, 15 min and 60 min": sched.RetryAfter

	// Status rules.
	Window        string // "5 min"
	Operational   string // "98%"
	Degraded      string
	Partial       string
	BadReplies    string // "2%"
	LatencyFactor string // "2"
	MajorStreak   int
	MinFailures   int
	OursCodes     string // "401, 402, 403 or 429"

	// Baseline and reports.
	BaselineCalls int
	BaselineHours int
	SpikeMin      int
	SpikeFactor   string
	CrowdBucket   string // "5 min"

	// Incidents.
	OpenAfter    int
	ResolveAfter string // "10 min"

	// How often.
	Burst      string // "60 s", or "" when adaptive bursts are off
	Quiet      string // "30 min"
	ThrottleAt string // "80%"
	Regions    string // "Mumbai", "Mumbai, Frankfurt and Virginia"

	// Drift.
	DriftTasks     int
	DriftThreshold string // "3"

	// Limits a visitor meets.
	ReportMax    int
	ReportWindow string // "10 min"
	APIPublicMax int
	APIPublicPer string // "60 s"
	// LongestLimit is the longest any limiter of the site keeps an address
	// in memory.
	LongestLimit string

	// What is kept.
	RawDays    int // 0 when not known to the site
	Visitor    VisitorFacts
	FailedShow int
	// PageCounts is set while this instance counts page opens and searches.
	PageCounts bool
}

// VisitorFacts is what the privacy page says about cookies and retention. It
// is filled by the program from the account package's own constants, because
// this package does not import it.
type VisitorFacts struct {
	SessionCookie string
	SessionDays   int
	OAuthCookie   string
	OAuthMinutes  int
	// RawDays is RETENTION_DAYS: how long single probe results are kept.
	RawDays int
	// LinkMinutes is how long a sign-in link works.
	LinkMinutes int
	// LongestLimit is the longest window of the account package's own
	// per-address limits (sign-in links, newsletter sign-ups).
	LongestLimit time.Duration
}

func percentOf(f float64) string { return strconv.FormatFloat(f*100, 'f', -1, 64) + "%" }

// facts gathers the numbers for the pages that state them.
func (w *Web) facts(b *config.Bundle, s *engine.Snapshot) Facts {
	f := Facts{
		Timeout: Span(probe.ProbeTimeout), MaxTokens: probe.MaxTokens, PerHost: probe.PerHost,
		Prompt: probe.Prompt, Expect: probe.Expect,
		Window: Span(engine.WindowSpan), Operational: percentOf(engine.OperationalSuccess),
		Degraded: percentOf(engine.DegradedSuccess), Partial: percentOf(engine.PartialSuccess),
		BadReplies: percentOf(engine.BadResponseLimit), LatencyFactor: strconv.FormatFloat(engine.LatencyFactor, 'f', -1, 64),
		MajorStreak: engine.MajorStreak, MinFailures: engine.MinFailures,
		BaselineCalls: engine.MinBaselineCalls, BaselineHours: engine.MinBaselineHours,
		SpikeMin: engine.SpikeMin, SpikeFactor: strconv.FormatFloat(engine.SpikeFactor, 'f', -1, 64),
		CrowdBucket: Span(engine.CrowdBucket),
		OpenAfter:   incident.OpenAfter, ResolveAfter: Span(incident.ResolveAfter),
		ThrottleAt: percentOf(sched.ThrottleAt),
		DriftTasks: len(drift.EvalSet), DriftThreshold: strconv.FormatFloat(drift.Threshold, 'f', -1, 64),
		ReportMax: w.reportLimit.Max(), ReportWindow: Span(w.reportLimit.Window()),
		APIPublicMax: w.apiLimit.Max(), APIPublicPer: Span(w.apiLimit.Window()),
		Visitor: w.Visitor, RawDays: w.Visitor.RawDays, FailedShow: engine.FailureShow,
		PageCounts: w.Interest != nil,
		SparseFrom: Span(config.SparseFrom), Retries: retryLadder(),
	}

	longest := w.Visitor.LongestLimit
	for _, l := range []*httpx.Limiter{w.reportLimit, w.suggestLimit, w.contributeLimit, w.apiLimit} {
		if l.Window() > longest {
			longest = l.Window()
		}
	}

	f.LongestLimit = Span(longest)

	if b.Cost.Adaptive.Enabled {
		f.Burst, f.Quiet = Span(b.Cost.Adaptive.BurstEvery.D()), Span(b.Cost.Adaptive.CalmAfter.D())
	}

	// The 4xx answers that are about our key, not about the provider.
	var ours []string

	for code := 400; code < 500; code++ {
		if c := probe.ClassifyStatus(code); c.Ours() {
			ours = append(ours, strconv.Itoa(code))
		}
	}

	f.OursCodes = joinOr(ours)

	// The output limits the catalog raises for models that reason first.
	raised := map[int]bool{}

	for _, m := range b.Catalog.Monitors {
		if m.Mode == catalog.ModeInference && probe.TokenLimit(m) != probe.MaxTokens {
			raised[probe.TokenLimit(m)] = true
		}
	}

	limits := make([]int, 0, len(raised))
	for n := range raised {
		limits = append(limits, n)
	}

	sort.Ints(limits)

	words := make([]string, 0, len(limits))
	for _, n := range limits {
		words = append(words, Num(n))
	}

	f.RaisedLimit = joinOr(words)

	regions := s.Regions
	if len(regions) == 0 {
		regions = []string{w.Region}
	}

	names := make([]string, 0, len(regions))
	for _, r := range regions {
		names = append(names, incident.RegionName(r))
	}

	f.Regions = joinAnd(names)

	return f
}

// retryLadder is the wait before each retry of a check that runs an hour or
// more apart, read from the scheduler: "5 min, 15 min and 60 min".
func retryLadder() string {
	var xs []string
	for _, d := range sched.RetryAfter {
		xs = append(xs, Span(d))
	}

	return joinAnd(xs)
}

func joinOr(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}

	return strings.Join(xs[:len(xs)-1], ", ") + " or " + xs[len(xs)-1]
}

// homeFAQ is the questions under the home page. The first answer says what this
// instance does today, so it never claims a call that does not run. The drift
// answer states the threshold the drift runner uses.
func homeFAQ(s *engine.Snapshot, cost *config.Cost, today string) []QA {
	how := today
	if calledCount(s, cost) > 0 {
		how += " Each call is a tiny real request on a schedule: we measure whether the model answers, how fast the first word arrives, and whether the answer is correct."
	}

	return []QA{
		{"How do you know a provider is down?", how + " We also count how many people report problems, and we always tell you which signal a status comes from."},
		{"Is OpenSI Health affiliated with any provider?", "No. We are independent. Where we make our own calls the numbers are ours; where we cannot, we show the provider’s own status page and say so."},
		{"What is quality drift?", fmt.Sprintf("Models sometimes change without notice. We run the same %d graded tasks on a schedule and flag a model whose score moves %s points or more from the average of its earlier runs.", len(drift.EvalSet), strconv.FormatFloat(drift.Threshold, 'f', -1, 64))},
	}
}

// isDownSteps is what to try when a service does not work for a visitor. An
// app has no API key to check. app says the page asks about a provider's
// app (a named alias), whatever the category of the provider's service.
func isDownSteps(v *engine.Service, app bool) []string {
	// A service whose own page is an app's ("Gemini app") is advised as one.
	app = app || v.Def.CallsName() != v.Def.Name

	if !app && platform(v) {
		return platformSteps(v)
	}

	if app || v.Def.Category.App() {
		return []string{
			"Check your own connection, sign-in and plan first: sign out and in again, or try another browser or device.",
			"Look at the official status page for a notice about your region or your plan.",
		}
	}

	return []string{
		"Check your own API key, billing and rate limits; a 401 or 429 usually means the problem is on your side.",
		"Try a different model from the same provider, or route through a gateway as a fallback.",
		"Look at your region: if only some regions fail, a retry from another region may work.",
	}
}

// platform reports whether a service is a cloud, data or developer platform
// or tool, which runs no model a visitor picks: advice about models does not
// fit it.
func platform(v *engine.Service) bool {
	c := v.Def.Category

	return v.Def.Platform || c == catalog.CatInfra || c == catalog.CatAgents
}

// platformSteps is isDownSteps for a platform. The agents tools do not all
// let a customer pick a region, so their second step names none.
func platformSteps(v *engine.Service) []string {
	first := "Check your own account, credentials, quotas and limits first; a 401, 403 or 429 usually means the problem is on your side."

	if v.Def.Category == catalog.CatAgents {
		return []string{
			first,
			"Look at the error message and your own logs: they often say which request or setting was refused.",
			"Look at the official status page for the product you use.",
		}
	}

	region := "Look at your region: when the official status page names one, use another region you are set up in, or wait."

	var named []string

	if t := v.OfficialTitle; v.Official.Bad() && namesRegion(v.Def, t) {
		named = append(named, "The official status page names a region now: “"+t+"”.")
	}

	if regions := longRegionsOf(v); regions != "" {
		events := openLong(v)

		s := "A long-running event is open in " + regions
		if len(events) > 1 {
			s = "Long-running events are open in " + regions
		}

		var titles []string

		for _, e := range events {
			if t := eventTitle(v, e); t != "" {
				titles = append(titles, "“"+t+"”")
			}
		}

		if len(titles) > 0 {
			s += ": " + joinAnd(titles)
		}

		named = append(named, s+".")
	}

	if len(named) > 0 {
		region = strings.Join(named, " ") + " If you use a region named there, use another one you are set up in, or wait."
	}

	return []string{first, region, "Look at the official status page for the product and region you use."}
}

// namesRegion reports whether an incident title says where the incident is.
// Only AWS's and Google Cloud's titles are built to: "Amazon EC2 in
// us-east-1: …" and "… (Compute Engine in us-central1)". AWS files what is
// everywhere under "Global".
func namesRegion(s *catalog.Service, title string) bool {
	if s.Official == nil || (s.Official.Format != "awshealth" && s.Official.Format != "gcloud") {
		return false
	}

	t := strings.ToLower(title)

	// The places come after the service's name in an AWS title, and in the
	// brackets at the end of a Google Cloud one: a headline of its own can
	// hold an "in" that names no place.
	if s.Official.Format == "gcloud" {
		t = lastBrackets(t)
	} else {
		t, _, _ = strings.Cut(t, ":")
	}

	return strings.Contains(t, " in ") && !strings.Contains(t, " in global") && !strings.Contains(t, " in multi-region")
}

// lastBrackets is what the brackets that close a title hold, "" when it ends
// with none. A place can have brackets of its own: "Iowa (us-central1)".
func lastBrackets(title string) string {
	if !strings.HasSuffix(title, ")") {
		return ""
	}

	for i, depth := len(title)-1, 0; i >= 0; i-- {
		switch title[i] {
		case ')':
			depth++
		case '(':
			if depth--; depth == 0 {
				return title[i:]
			}
		}
	}

	return ""
}

// longSentence says each open long-running event after an answer's detail,
// by its own title and start.
func longSentence(v *engine.Service) string {
	var events []string

	for _, e := range openLong(v) {
		s := ""
		if t := eventTitle(v, e); t != "" {
			s = "“" + t + "”"
		}

		if at, known := e.Began(); known {
			if s != "" {
				s += ", "
			}

			s += "since " + at.UTC().Format("2 Jan 2006")
		}

		events = append(events, s)
	}

	switch {
	case len(events) == 0:
		return ""
	case len(events) > 1:
		return " Long-running events are still open: " + strings.Join(events, "; ") + "."
	case events[0] == "":
		return " A long-running event is still open."
	case strings.HasPrefix(events[0], "since "):
		return " A long-running event is still open, " + events[0] + "."
	}

	return " A long-running event is still open: " + events[0] + "."
}

// exceptRegions is where a service with a long-running event does not all
// work: its regions, or "a few regions" when they are not known or too
// many to name in a headline.
func exceptRegions(r string) string {
	if r == "" || len(r) > 40 || strings.Contains(r, " more region") {
		return "except in a few regions"
	}

	return "except in " + r
}

// multiDay reports whether an incident's timeline crosses midnight UTC, in
// which case a clock time alone does not say when a line was written.
func multiDay(inc *incident.Incident, now time.Time) bool {
	end := inc.ResolvedAt
	if inc.Open() {
		end = now
	}

	a, b := inc.CountStart().UTC(), end.UTC()

	return a.YearDay() != b.YearDay() || a.Year() != b.Year()
}

// followed says what a service's pages are built on, as a closing sentence
// and as the tail of a description. Only a service we call is "measured".
func followed(v *engine.Service) (sentence, tail string) {
	switch measuredHow(v) {
	case howCalls:
		return "A Super Intelligence service, measured independently.", "Independent Super Intelligence (AI) measurements"
	case howEndpoint:
		return "A Super Intelligence service whose API server we check answers. We do not run a model on it.", "Super Intelligence (AI) status and checks that its API server answers"
	}

	return "A Super Intelligence service we do not call: this comes from its official status page.", "Super Intelligence (AI) status from its official status page"
}

// Verdict is the one sentence that says what a provider's own page and our
// own checks each say, when both have a reading. Agree is false when one of
// them reports a problem and the other does not.
type Verdict struct {
	Text  string
	Agree bool
}

// verdictOf compares the two readings of a service. The headline is the worse
// of the two (engine.Fuse), so on its own it would hide which of them reports
// the problem. This sentence says it. With one reading there is nothing to
// compare and the text is empty.
func verdictOf(v *engine.Service) Verdict {
	if v == nil || v.Def == nil || v.Measured == status.NoData || v.Official == status.NoData {
		return Verdict{}
	}

	page := "The official " + v.Def.OfficialOwner() + " status page"

	// A check that the API server answers runs no model: it can agree that
	// the server is up, never that the service works.
	if !measuredByUs(v) {
		switch ours, theirs := v.Measured.Bad(), v.Official.Bad(); {
		case ours && theirs:
			return Verdict{Text: page + " reports a problem, and its API server does not answer our checks.", Agree: true}
		case theirs:
			return Verdict{Text: page + " reports a problem. Its API server still answers our checks, which run no model."}
		case ours && stillListed(v):
			return Verdict{Text: "Its API server does not answer our checks. " + page + " " + stillOpen + "."}
		case ours:
			return Verdict{Text: "Its API server does not answer our checks. " + page + " reports no problem."}
		case stillListed(v):
			return Verdict{Text: page + " " + stillOpen + ". Its API server answers our checks. " + reachNote, Agree: true}
		}

		return Verdict{Text: page + " reports no problem, and its API server answers our checks. " + reachNote, Agree: true}
	}

	switch ours, theirs := v.Measured.Bad(), v.Official.Bad(); {
	case ours && theirs:
		return Verdict{Text: page + " and our own checks agree: there is a problem.", Agree: true}
	case theirs:
		return Verdict{Text: page + " reports a problem. Our own checks are answered normally."}
	case ours && stillListed(v):
		return Verdict{Text: "Our own checks find a problem. " + page + " " + stillOpen + "."}
	case ours:
		return Verdict{Text: "Our own checks find a problem. " + page + " reports none."}
	case stillListed(v):
		return Verdict{Text: page + " " + stillOpen + ". Our own checks find no problem.", Agree: true}
	}

	return Verdict{Text: page + " and our own checks agree: no problem.", Agree: true}
}

// namedOrCounted names a few providers ("Anthropic and OpenRouter") and
// counts more ("19 providers"), so that the sentence stays one sentence.
func namedOrCounted(names []string) string {
	if len(names) <= 3 {
		return joinAnd(names)
	}

	return Count(len(names), "provider", "providers")
}

// whatWeDo is todayLine for this instance: its profile, and whether it
// counts user reports.
func (w *Web) whatWeDo(s *engine.Snapshot) string {
	b := w.Config.Get()

	return todayLine(s, b.Cost)
}

// reachedAny reports whether this instance checks any provider's API server
// itself (engine.Service.Reached).
func reachedAny(s *engine.Snapshot) bool {
	for _, v := range s.Services {
		if v.Reached {
			return true
		}
	}

	return false
}

// Drift is put forward (the home page's section, the sitemap) only once it
// compares enough: driftModels models with driftWeeks weeks of runs each. A
// leaderboard of one model, or of two days, ranks nothing.
const (
	driftModels = 5
	driftWeeks  = 4
)

// driftReady reports whether the drift leaderboard compares enough models
// over enough weeks to be put forward.
func driftReady(s *engine.Snapshot) bool {
	n := 0

	for _, d := range s.Drift {
		if !d.First.IsZero() && d.At.Sub(d.First) >= driftWeeks*7*24*time.Hour {
			n++
		}
	}

	return n >= driftModels
}
