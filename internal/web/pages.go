package web

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// brand ends a title that says "Super Intelligence" in its own words.
const brand = " · OpenSI Health"

// TitleGuide is the length a title is kept within where the names allow it.
const TitleGuide = 60

// tails are the ways a title names the product, longest first. Each says
// "Super Intelligence" once and names OpenSI; none says "AI" or "SI".
var tails = []string{
	" · OpenSI Super Intelligence health check",
	" · OpenSI Super Intelligence health",
	" · OpenSI Super Intelligence",
}

// titled builds a page title: what the searcher typed first, then the
// product. The queries are the same words from longest to shortest; the first
// that fits TitleGuide with any tail is used, with the longest tail that still
// fits. A name too long for that takes shortTail.
func titled(queries ...string) string {
	for _, q := range queries {
		for _, tail := range tails {
			if utf8.RuneCountInString(q)+utf8.RuneCountInString(tail) <= TitleGuide {
				return q + tail
			}
		}
	}

	// No query fits with the term. A title that a search result cuts loses
	// its end, so the words people typed are kept whole and the product is
	// named by its short name: the page itself, and its description, still
	// say the term (the owner's decision, 2026-10-09).
	for _, q := range queries {
		if utf8.RuneCountInString(q)+utf8.RuneCountInString(shortTail) <= TitleGuide {
			return q + shortTail
		}
	}

	return queries[len(queries)-1] + shortTail
}

// shortTail names the product in a title too long for any of tails.
const shortTail = " · OpenSI Health"

// QA is one question of an FAQ block.
type QA struct{ Q, A string }

func faqLD(qs []QA) any {
	items := make([]map[string]any, 0, len(qs))
	for _, q := range qs {
		items = append(items, map[string]any{
			"@type": "Question", "name": q.Q,
			"acceptedAnswer": map[string]any{"@type": "Answer", "text": q.A},
		})
	}

	return map[string]any{"@context": "https://schema.org", "@type": "FAQPage", "mainEntity": items}
}

// Tab is one option of a segmented control, rendered as a link so that it
// works without JavaScript.
type Tab struct {
	Label, URL string
	On         bool
}

// Hero is the status card at the top of the home page.
type Hero struct {
	Title, Sub  string
	Status      status.Status
	IncidentURL string
	// Down is each provider with a problem, the worst first; More is how
	// many of them the page counts instead of naming.
	Down []tile
}

// TitleURL is where the title leads when it names the one provider that is
// down: its open incident, or its page.
func (h Hero) TitleURL() string {
	if len(h.Down) != 1 {
		return ""
	}

	if h.IncidentURL != "" {
		return h.IncidentURL
	}

	return "/status/" + h.Down[0].V.Def.Slug
}

// heroNamed is how many providers with a problem the hero names. More
// would push the search box off a phone's first screen, and the board right
// below lists what is down.
const heroNamed = 2

// Shown is the part of Down the hero lists: at most heroNamed, and nothing
// when one provider is down, which the title already names.
func (h Hero) Shown() []tile {
	if len(h.Down) < 2 {
		return nil
	}

	if len(h.Down) > heroNamed {
		return h.Down[:heroNamed]
	}

	return h.Down
}

// More is how many providers with a problem the hero counts instead of naming.
func (h Hero) More() int { return len(h.Down) - len(h.Shown()) }

func (w *Web) hero(s *engine.Snapshot, now time.Time) Hero {
	t := s.Totals

	h := Hero{Status: status.Operational}

	if s.MonitoringDegraded {
		return Hero{
			Title: "Monitoring degraded", Status: status.Degraded,
			Sub: "Our own checks are running late, so what you see below may be stale. This is our problem, not the providers’.",
		}
	}

	if t.Monitored == 0 {
		return Hero{Title: "Waiting for the first checks", Status: status.NoData, Sub: "The first results appear within a few minutes of start-up."}
	}

	// The count is of provider tiles, the board's own unit: one for each
	// service with a status.
	tiles := boardOf(s, now, nil)
	sub := fmt.Sprintf("%d of %s with no problem", len(tiles)-problems(tiles), Count(len(tiles), "provider", "providers"))
	if problems(tiles) == 0 {
		// The title says that none has a problem: the line says how many.
		sub = Count(len(tiles), "provider", "providers") + " listed"
	}

	unread := unreadLine(s)
	if unread != "" {
		sub += " · " + unread
	}

	h.Sub = sub

	// Long-running regional events are counted apart, never as a problem.
	// While one is open, what is said of every provider is that none has a
	// wide one.
	long, wide := "", ""
	if n := len(longEvents(s)); n > 0 {
		wide = "wide "
		long = " · " + Count(n, "long-running regional event", "long-running regional events")
	}

	switch {
	// "No provider reports a problem" is a word about every provider, so it
	// is said only when every status page was read.
	case t.Bad() == 0 && unread != "":
		h.Title = "No " + wide + "problem in what we could read"
	case t.Bad() == 0:
		h.Title = "No provider reports a " + wide + "problem"
	case t.Bad()*4 <= t.Monitored:
		h.Title = "Most providers have no problem"
	default:
		h.Title = "Several providers have a problem"
	}

	// What is down, by name: it is the answer a visitor came for.
	if title, down := heroDown(s, now); len(down) > 0 {
		h.Title, h.Down = title, down

		// The title names what is down: the line under it does not say it
		// again, only how long when it is one open incident.
		if v := t.Worst; len(down) == 1 && v != nil && v.Open != nil {
			h.Sub += " · " + heroSince(v.Open, now)
		}
	}

	h.Sub += long

	// The worst service gives the card its colour and its incident link.
	// The line does not name it: the title or the list above already does.
	if v := t.Worst; v != nil {
		h.Status = v.Status

		if v.Open != nil {
			h.IncidentURL = fmt.Sprintf("/incidents/%d", v.Open.ID)
		}
	}

	return h
}

// heroSince says how long the one open incident of the hero has run, or,
// for one already open, since when by the provider's word.
func heroSince(inc *incident.Incident, now time.Time) string {
	at, known := inc.Began()

	switch {
	case !known:
		return alreadyOpenNote
	case inc.Detail.AlreadyOpen:
		return "open since " + listDay(at, now)
	}

	return "open for " + incident.Human(inc.ShownDuration(now))
}

// homeQuestions leaves out the question about a part of the site that is not
// on show (drift before any model has a score), and answers the one about
// private probes for what this instance can do: while they are coming soon
// the answer does not say "yes".
func homeQuestions(s *engine.Snapshot, cost *config.Cost, today string, drift bool) []QA {
	all := homeFAQ(s, cost, today)
	out := make([]QA, 0, len(all))

	for i, q := range all {
		if i == 2 && !drift {
			continue
		}

		out = append(out, q)
	}

	return out
}

func (w *Web) regionTabs(s *engine.Snapshot, picked, base string) (string, []Tab) {
	if len(s.Regions) == 0 {
		return w.Region, nil
	}

	region := s.Regions[0]

	for _, r := range s.Regions {
		if r == picked {
			region = r
		}
	}

	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}

	var tabs []Tab

	for _, r := range s.Regions {
		tabs = append(tabs, Tab{Label: incident.RegionName(r), URL: base + sep + "region=" + r, On: r == region})
	}

	return region, tabs
}

// chosen is the URL of the current tab, or base while that is the first tab:
// the first is what the page shows with nothing in the URL. It is what the
// live region refetches, so a refresh keeps the tab a visitor chose.
func chosen(tabs []Tab, base string) string {
	for i, t := range tabs {
		if t.On && i > 0 {
			return t.URL
		}
	}

	return base
}

func leads(s *engine.Snapshot, n int) []*incident.Incident {
	var out []*incident.Incident

	for _, inc := range s.Incidents {
		if LeadMinutes(inc) > 0 {
			out = append(out, inc)
		}

		if len(out) == n {
			break
		}
	}

	return out
}

// boardNotes says, for each service with an incident in the last 24 hours,
// what a tile adds under the status: an open incident, or how long ago the
// latest one ended. An open incident wins over one that ended. An incident
// that is recovering says so: its tile's status is already operational.
func boardNotes(all []*incident.Incident, now time.Time) map[string]string {
	notes, ended := map[string]string{}, map[string]time.Time{}
	open := map[string]bool{}

	for _, inc := range all {
		switch {
		case inc.Recovering():
			open[inc.Service], notes[inc.Service] = true, "Recovering"
		case inc.Open():
			open[inc.Service], notes[inc.Service] = true, "Incident ongoing"
		case open[inc.Service] || inc.ResolvedAt.After(now) || now.Sub(inc.ResolvedAt) > 24*time.Hour:
		case inc.ResolvedAt.After(ended[inc.Service]):
			ended[inc.Service], notes[inc.Service] = inc.ResolvedAt, "Incident "+Ago(inc.ResolvedAt, now)
		}
	}

	return notes
}

// quickCheck is one chip under the search box: the "is it down" page of a
// slug, under the name people ask about it by.
type quickCheck struct{ Slug, Name string }

// quickChecks is the short row under the search box: the names people ask
// about most, in that order, kept to those with a status to show. A slug may
// be a named alias (ChatGPT). A provider gets one chip, under the first of
// its names in the list.
func quickChecks(s *engine.Snapshot, n int) []quickCheck {
	out := make([]quickCheck, 0, n)
	seen := map[string]bool{}

	for _, slug := range []string{"chatgpt", "claude", "openai", "gemini", "github-copilot", "cursor", "anthropic", "perplexity"} {
		v := s.Service(slug)
		if !present(v) || v.Status == status.NoData || seen[v.Def.Slug] || len(out) == n {
			continue
		}

		seen[v.Def.Slug] = true
		out = append(out, quickCheck{slug, s.Catalog().Asked(slug)})
	}

	return out
}

// homeIncidents is the short list the home page names: at most five, open
// incidents first, each group in the order the snapshot holds them.
func homeIncidents(all []incidentRow) []incidentRow {
	out := make([]incidentRow, 0, 5)

	for _, open := range []bool{true, false} {
		for _, row := range all {
			// An open long-running event has a section of its own on the board.
			if row.I.Open() == open && len(out) < 5 && !(open && row.I.Detail.LongRunning) {
				out = append(out, row)
			}
		}
	}

	return out
}

// watchedSince is the first day the snapshot holds anything for: the first
// day with data of any service, or the start of its earliest incident. It is
// zero when the snapshot holds nothing.
func watchedSince(s *engine.Snapshot) time.Time {
	var first time.Time

	for _, v := range s.Services {
		if days := KnownDays(v.Days); len(days) > 0 && (first.IsZero() || days[0].Date.Before(first)) {
			first = days[0].Date
		}
	}

	for _, inc := range s.Incidents {
		if first.IsZero() || inc.StartedAt.Before(first) {
			first = inc.StartedAt
		}
	}

	return first
}

// FirstRead is the first reading we hold of any service, or zero.
func FirstRead(s *engine.Snapshot) time.Time {
	var first time.Time

	for _, v := range s.Services {
		if !v.Since.IsZero() && (first.IsZero() || v.Since.Before(first)) {
			first = v.Since
		}
	}

	return first
}

// young reports whether a history that starts at since is shorter than the
// 90 days the site keeps. Until it is not, no sentence may say "90 days".
func young(since, now time.Time) bool {
	return !since.IsZero() && now.Sub(since) < 89*24*time.Hour
}

// noIncidents is what an empty incident list says: since when, while that is
// less than the 90 days it will later cover.
func noIncidents(since, now time.Time) string {
	if since.IsZero() {
		return "No incidents since we started watching."
	}

	if young(since, now) {
		return "No incidents since we started watching on " + since.UTC().Format("2 Jan 2006") + "."
	}

	return "No incidents in the last 90 days."
}

// historySpan labels a figure with the time it covers: "since 6 Oct 2026"
// while the history is shorter than the 90 days the site keeps, "90 days"
// after.
func historySpan(since, now time.Time) string {
	if young(since, now) {
		return "since " + since.UTC().Format("2 Jan 2006")
	}

	return "90 days"
}

// incidentsPeriod names the time the incident list covers, to end "outages
// and slowdowns …".
func incidentsPeriod(since, now time.Time) string {
	if young(since, now) {
		return "since " + since.UTC().Format("2 Jan 2006")
	}

	return "of the last 90 days"
}

func (w *Web) home(ctx *gofr.Context) (any, error) {
	q := httpx.From(ctx).Query
	region, via, subscribed := q.Get("region"), q.Get("via"), q.Get("subscribed") != ""

	return w.public(ctx, "home|"+region+"|"+via+"|"+strconv.FormatBool(subscribed), func() (string, *Page, error) {
		p := w.page("Is it down? Live Super Intelligence health check · OpenSI",
			"", "/")
		s := p.S
		b := w.Config.Get()

		// The title asks what the headline asks. The general headline says
		// the term itself, so its title keeps the words it had.
		question := heroQuestion(b.Catalog.Asked)
		if question != heroFallback {
			p.Title = titled(question)
		}

		// The board shows what is down now and, under it, the providers
		// people look at most. It counts every service with a status,
		// whatever the status stands on; the directory shows them all. One
		// tile per provider: a provider and its app are one service.
		board := w.board(s, p.Now)

		// The description counts what the board counts.
		hero := w.hero(s, p.Now)
		p.Desc = fmt.Sprintf("Live status of %d artificial intelligence (AI) providers by OpenSI (Open Super Intelligence). %s: %s.",
			board.All, hero.Title, hero.Sub)
		p.Nav, p.Live, p.LiveURL = "status", true, "/"

		var providers []*engine.Service

		// A card needs figures to fill it: only providers we measure get one.
		// A provider known through its official page alone is on /tools, and
		// comes here only while that page reports trouble.
		for _, v := range s.Services {
			if v.Def.Category != catalog.CatLLM && v.Def.Category != catalog.CatGateway {
				continue
			}

			// Only model calls of ours make a card "measured by us": a
			// check that the API server answers does not (measuredByUs).
			measured := measuredByUs(v) && v.Source == engine.SourceMeasured && (v.HasUptime || v.P95Hour > 0)
			if measured || (v.Status.Bad() && (measuredByUs(v) || v.Official.Bad())) {
				providers = append(providers, v)
			}
		}

		// Trouble first, then catalog order.
		sort.SliceStable(providers, func(i, j int) bool { return providers[i].Status > providers[j].Status })

		// A provider with no measurement of ours is known through its
		// official page alone. It is kept apart: it was neither called
		// directly nor through a gateway.
		providers, reported := measuredApart(providers)

		route, routeTabs, direct := routes(providers, via)
		p.LiveURL = chosen(routeTabs, "/")

		// Each control keeps the other's choice: the region tabs start from
		// the chosen gateway's URL, and the gateway tabs carry a chosen region.
		region, tabs := w.regionTabs(s, region, p.LiveURL)
		if chosen(tabs, "") != "" {
			for i := range routeTabs {
				routeTabs[i].URL += "&region=" + region
			}
		}

		fast := s.Fastest[region]
		if len(fast) > 5 {
			fast = fast[:5]
		}

		var top time.Duration
		if len(fast) > 0 {
			top = fast[len(fast)-1].P95 * 5 / 4
		}

		var drift []engine.Drift
		if driftReady(s) {
			drift = s.Drift
		}

		if len(drift) > 3 {
			drift = drift[:3]
		}

		// The README example uses the first API in the catalog.
		badge := ""
		for _, v := range s.Services {
			if v.Def.Category == catalog.CatLLM {
				badge = v.Def.Slug
				break
			}
		}

		today := w.whatWeDo(s)
		faq := homeQuestions(s, b.Cost, today, len(drift) > 0)

		p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)), JSONLD(map[string]any{
			"@context": "https://schema.org", "@type": "WebSite", "name": "OpenSI Health", "url": w.BaseURL + "/",
			"alternateName": []string{"OpenSI", "Open Super Intelligence", "OpenSI Health"},
			"description":   "Independent, live status of Super Intelligence (SI) services, which most people call artificial intelligence (AI): from official status pages and our own checks, each labelled, with user reports counted beside them.",
		}))

		d := map[string]any{
			"Hero": hero, "Route": route, "RouteTabs": routeTabs, "Direct": direct, "Reported": reported, "Region": region, "RegionTabs": tabs, "Fastest": fast, "FastTop": top,
			"Leads": leads(s, 3), "Drift": drift, "Badge": s.Service(badge), "FAQ": faq,
			"Cadence": checksNow(s, b.Cost, w.Region), "Subscribed": subscribed, "DriftCadence": b.Cost.Active().Drift,
			"Grid": gridShown(route, direct, reported),
			"F":    w.facts(b, s), "Board": board, "Recent": homeIncidents(incidentRows(s)), "Claim": heroClaim(s, b.Cost, today),
			"Quick": quickChecks(s, 5), "Question": question, "Chips": heroChips(s, p.Now),
			"Strip": impactStrip(s),
			// One light for each service the board counts.
			"Wall": groupTools(troubleFirst(boardOf(s, p.Now, nil))),
		}

		// "Report a problem" is asked for in the hero, in a section of its
		// own and on every card, and only while reports are counted: a
		// button that answers 404 is worse than none.
		if b.Cost.Flags.Crowd {
			if ask := reportAsks(s, route, append(append([]*engine.Service(nil), direct...), reported...)); ask != nil {
				d["Report"] = ask
			}
		}

		p.D = d

		return "home", p, nil
	})
}

// plansNow is the plans as the page may offer them today: the history line
// is dated from our first reading, and drift alerts are on a card only once
// a model has a drift score.
func plansNow(s *engine.Snapshot, plans []Plan) []Plan {
	out := append([]Plan(nil), plans...)
	for i := range out {
		out[i].Features = account.WithHistorySince(out[i].Features, FirstRead(s), s.At)

		if len(s.Drift) == 0 {
			out[i].Features = account.WithoutDriftAlerts(out[i].Features)
		}
	}

	return out
}

// selfServe is the plans a visitor can buy on the page.
func selfServe(ps []Plan) []Plan {
	var out []Plan

	for _, p := range ps {
		if !p.Contact {
			out = append(out, p)
		}
	}

	return out
}

// onSale is the self-serve plans that are not waiting for their launch: the
// free plan, and any paid plan whose button is not the waitlist's.
func onSale(ps []Plan) []Plan {
	var out []Plan

	for _, p := range selfServe(ps) {
		if !strings.HasPrefix(p.Href, "/waitlist?feature=plan_") {
			out = append(out, p)
		}
	}

	return out
}

// priced gives each paid card that hides its price (its checkout is not open)
// the price of the plan it names, from account.Catalogue, where prices are
// defined. The button stays as it is, and so does the trial line: a card
// that cannot be bought promises no trial.
func priced(ps []Plan) []Plan {
	prices := map[string]account.Card{}
	for _, c := range account.Catalogue() {
		prices[c.Name] = c
	}

	out := make([]Plan, 0, len(ps))

	for _, p := range ps {
		c, ok := prices[p.Name]
		if ok && c.Plan != account.Free && c.Plan != sold {
			continue // not offered: only the free plan and the sold one show
		}

		if ok && c.Plan == sold && p.Price == "" && c.PriceUSD != "" {
			p.Price, p.Suffix = c.PriceUSD, " /mo"
			if c.PerYear != "" {
				p.YearPrice, p.YearSuffix, p.Save = c.PerYear, " /yr", c.Save()
			}
		}

		out = append(out, p)
	}

	return out
}

// contactPlan is the plan sold by conversation, if there is one.
func contactPlan(ps []Plan) *Plan {
	for i := range ps {
		if ps[i].Contact {
			return &ps[i]
		}
	}

	return nil
}

// present reports whether a service has enough signal to deserve a page. A
// page is only generated when real data or a real official signal exists.
func present(v *engine.Service) bool { return v.Present() }

// rangeTabs offers only the ranges that have a chart to draw (two points or
// more). A range that was asked for and has none falls back to the first that
// does, and a single range gets no tabs at all.
func (w *Web) rangeTabs(picked, base string, series map[string][]engine.Pt) (string, []Tab) {
	var have []string

	for _, r := range engine.Ranges {
		if len(series[r]) >= 2 {
			have = append(have, r)
		}
	}

	if len(have) == 0 {
		return engine.Range24h, nil
	}

	rng := have[0]

	for _, r := range have {
		if r == picked {
			rng = r
		}
	}

	if len(have) == 1 {
		return rng, nil
	}

	labels := map[string]string{engine.Range24h: "24 hours", engine.Range7d: "7 days", engine.Range30d: "30 days"}

	var tabs []Tab

	for _, r := range have {
		tabs = append(tabs, Tab{Label: labels[r], URL: base + "?range=" + r, On: r == rng})
	}

	return rng, tabs
}

func signalText(v *engine.Service, now time.Time) (measured, official, crowd string) {
	switch {
	case v.Measured != status.NoData && v.MeasuredVia != "":
		measured = fmt.Sprintf("%s · measured through %s", v.Measured.Label(), v.MeasuredVia)
	case v.Measured != status.NoData && len(v.Models) > 0 && reachOnly(v):
		measured = v.Measured.Label() + " · API endpoint checks" + andCalls(v)
	case v.Measured != status.NoData && len(v.Models) > 0:
		measured = fmt.Sprintf("%s · %d %s, real calls", v.Measured.Label(), v.LiveModels, plural(v.LiveModels, "model", "models"))
	case v.Measured != status.NoData:
		// A check that the API server answers says whether it answers, not
		// whether the service works.
		measured = "Answering · " + reachNote
		if v.Measured.Bad() {
			measured = "Not answering · " + reachNote
		}
	case v.NotMonitored:
		measured = "We do not call this service yet"
	default:
		measured = "Not measured for this service"
	}

	switch {
	case !v.HasO:
		official = "No official status feed"
	case endless(v) != "":
		official = endless(v)
	case unmonitored(v):
		official = "Doesn’t monitor the parts it lists"
	case v.Official == status.NoData:
		official = "Not reachable right now"
	case v.Maintenance && v.OfficialMsg != "":
		official = "Scheduled maintenance: " + v.OfficialMsg
	case v.Maintenance:
		official = "Scheduled maintenance"
	case stillListed(v):
		official = "Shows no problem now, and still lists an incident as open"
	case v.Official.Bad():
		official = v.PageReport()
		if v.PageTitle() != "" {
			official = v.OfficialMsg
		}
	case v.OfficialMsg != "":
		official = v.OfficialMsg
	case v.Official == status.Operational:
		official = "Reports no problem"
	default:
		official = v.Official.Label()
	}

	level := "Normal"
	if v.Crowd.Spike {
		level = "Users reporting problems"
	}

	crowd = fmt.Sprintf("%s · %d in the last hour", level, v.Crowd.LastHour)

	return measured, official, crowd
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}

	return many
}

func (w *Web) status(ctx *gofr.Context) (any, error) {
	slug, rng := ctx.PathParam("slug"), httpx.From(ctx).Query.Get("range")

	w.opened(ctx, slug)

	return w.public(ctx, "status|"+slug+"|"+rng, func() (string, *Page, error) {
		p := w.page("", "", "/status/"+slug)

		v := p.S.Service(slug)
		if !present(v) {
			return "", nil, w.unknown(slug)
		}

		// An alias renders the same page; the canonical URL points at the slug.
		p.Canonical = w.BaseURL + "/status/" + v.Def.Slug
		p.NoIndex = !statusIndexed(p.S, v)
		p.Title = titled(v.Def.Name+" status and "+figureWord(v), v.Def.Name+" status")
		p.Desc = statusDesc(v, p.Now)
		p.OG = w.BaseURL + "/og/" + v.Def.Slug + ".png"
		p.Nav, p.Live, p.LiveURL = "status", true, "/status/"+v.Def.Slug
		p.Service = v.Def.Slug
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)}, Crumb{v.Def.Name, ""})

		if noSource(v) {
			p.Title = titled(soonHeading(v), v.Def.Name+" status")

			return w.soon(p, v, soonHeading(v), "", v.Def.ShortName(), "/status/"+v.Def.Slug)
		}

		rng, tabs := w.rangeTabs(rng, "/status/"+v.Def.Slug, v.Series)
		m, o, c := signalText(v, p.Now)

		p.D = map[string]any{
			"V": v, "Range": rng, "RangeTabs": tabs, "Chart": TTFTChart(v.Series[rng]), "Hover": TTFTHover(v.Series[rng]),
			"RangeStart": rangeStart(v.Series[rng], p.Now),
			"Measured":   m, "Official": o, "Crowd": c,
			"Website":  websiteNote(v),
			"Links":    w.familyLinks(p.S, v, p.Now),
			"Source":   sourceLine(v),
			"Verdict":  verdictOf(v),
			"FAQ":      w.statusFAQ(p, v),
			"Hours":    hoursOf(p.S, v, p.Now),
			"CrowdOn":  w.Config.Get().Cost.Flags.Crowd,
			"FailShow": engine.FailureShow,
			"Recent":   recentOf(p.S, v),
		}

		// An empty incident list covers the time we have watched this
		// service, and so does its history card.
		p.D.(map[string]any)["NoIncidents"] = otherIncidents(noIncidents(sinceFor(p.S, v), p.Now), len(longOf(p.S, v)) > 0)
		if Blind(v) {
			p.D.(map[string]any)["NoIncidents"] = BlindNote(v)
		}
		p.D.(map[string]any)["Long"] = longEventsOf(v)
		p.D.(map[string]any)["RunsOn"] = runsOn(p.S, v)
		p.D.(map[string]any)["History"] = historyOf(p.S, v, p.Now)

		// A related service gets a comparison link only when both have
		// figures of ours, spelt the way the sitemap spells it.
		versus := map[string]string{}

		for _, r := range v.Related {
			if o := p.S.Service(r.Slug); w.ranked(v) && w.ranked(o) {
				versus[r.Slug] = compareURL(p.S, v, o)
			}
		}

		p.D.(map[string]any)["Versus"] = versus
		p.D.(map[string]any)["Related"] = w.relatedOf(p.S, v, p.Now)

		return "status", p, nil
	})
}

func statusDesc(v *engine.Service, now time.Time) string {
	var b strings.Builder

	// Nothing of the usual line is true of a provider with no source.
	if noSource(v) {
		return soonHeading(v) + ": a Super Intelligence (AI) service with no status page that we can read, and we do not call it yet."
	}

	// The term comes before the figures: a long line is cut to fit a search
	// result, and the cut must not take the term.
	// It names only the sources this service has: "independent checks" is
	// said of a service we call, and of no other.
	// Services that share a status page would share the clause: the line
	// opens with the service it is about.
	clause := capital(readingClause(v, v.Def.Name))
	if pageSays(v) && v.Def.OfficialOwner() != v.Def.Name {
		clause = v.Def.Name + ": " + clause
	}

	if pageSays(v) && v.Status.Bad() {
		clause += ". We show it as " + v.Status.Label()
	}

	if Blind(v) {
		return clause + ". So we can’t tell from it whether there is a problem."
	}

	// A figure of checks that the API server answers is not uptime.
	if v.HasUptime && !reachOnly(v) {
		fmt.Fprintf(&b, "%s. Live Super Intelligence (AI) status from independent checks.", clause)
	} else {
		fmt.Fprintf(&b, "%s. Live Super Intelligence (AI) status from %s, with its incidents and history.", clause, checkedBy(v))
	}

	if v.HasUptime && !reachOnly(v) {
		fmt.Fprintf(&b, " Uptime %s over the last 24 hours", engine.Pct(v.Uptime24h))

		if v.P95Hour > 0 {
			fmt.Fprintf(&b, ", p95 first token %s", MS(v.P95Hour))
		}

		b.WriteString(".")
	}

	return b.String()
}

func (w *Web) model(ctx *gofr.Context) (any, error) {
	slug, model, rng := ctx.PathParam("slug"), ctx.PathParam("model"), httpx.From(ctx).Query.Get("range")

	return w.public(ctx, "model|"+slug+"|"+model+"|"+rng, func() (string, *Page, error) {
		p := w.page("", "", "/status/"+slug+"/"+model)

		v := p.S.Service(slug)
		if !present(v) {
			return "", nil, w.unknown(slug)
		}

		m := v.Model(model)
		if m == nil || (m.Status == status.NoData && !m.Called24h()) {
			return "", nil, httpx.NotFound("We have no data for that model of " + v.Def.Name + ".")
		}

		base := "/status/" + v.Def.Slug + "/" + m.Slug
		p.Canonical = w.BaseURL + base

		name := m.Name
		if m.Via != "" {
			name += " via " + m.Via
		}

		// A model reached through a gateway is told apart by the gateway's
		// name, so the provider's can go when the title runs long.
		queries := []string{fmt.Sprintf("%s (%s) status and speed", name, v.Def.CallsName()), fmt.Sprintf("%s (%s) status", name, v.Def.CallsName())}
		// A model of the provider itself keeps the provider's name however
		// long the title runs: the same model is also sold by others (Claude
		// on Bedrock), and two pages must not share a title.
		if m.Via != "" {
			queries = append(queries, name+" status")
		}

		p.Title = titled(queries...)
		p.Desc = modelDesc(v, m, name)
		p.Nav, p.Live, p.LiveURL = "status", true, base
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)},
			Crumb{v.Def.CallsName(), "/status/" + v.Def.Slug}, Crumb{name, ""})

		rng, tabs := w.rangeTabs(rng, base, m.Series)

		d := map[string]any{
			"V": v, "M": m, "Name": name, "Range": rng, "RangeTabs": tabs, "Chart": TTFTChart(m.Series[rng]), "Hover": TTFTHover(m.Series[rng]),
			"RangeStart": rangeStart(m.Series[rng], p.Now),
			"DriftSpark": Spark(m.Drift.Trend, "success"),
			"DriftTasks": w.facts(w.Config.Get(), p.S).DriftTasks,
			"Links":      w.familyLinks(p.S, v, p.Now),
			// A model called rarely on purpose is tried again after a failed
			// call; the header says so, as the methodology does.
			"Retried": m.Monitor != nil && w.Config.Get().Sparse(m.Monitor),
			"Retries": retryLadder(),
		}

		// The model's own speed, where the model's data already is.
		if r, ok := w.latencyRow(m, p.Now); ok {
			d["Speed"] = r
		} else if m.Monitor != nil {
			// Too few answered calls: the section says so, as the
			// provider's page does, and shows no figure.
			d["SpeedShort"] = r
			d["SpeedMin"] = engine.MinSpeedCalls

			if c, ok := d["Chart"].(Chart); ok {
				c.Few = true
				d["Chart"], d["Hover"] = c, TTFTHoverFew(m.Series[rng])
			}
		}

		p.D = d

		return "model", p, nil
	})
}

// modelDesc is the description of a model page. It names the provider once
// (a model reached through a gateway already carries the gateway's name) and
// claims quality drift only for a model that has a score.
func modelDesc(v *engine.Service, m *engine.Model, name string) string {
	what := "status, uptime, speed and first-token latency"
	if m.HasDrift {
		what = "status, uptime, speed, first-token latency and quality drift"
	}

	on := " on " + v.Def.CallsName()
	if m.Via != "" && strings.EqualFold(m.Via, v.Def.Name) {
		on = ""
	}

	return fmt.Sprintf("Live Super Intelligence (AI) %s for %s%s, from calls made %s.", what, name, on, Every(m.Every))
}

// Answer is the big line of an "is X down" page.
func Answer(v *engine.Service, monitoringDegraded bool) string {
	return answerFor(v, v.Def.ShortName(), monitoringDegraded)
}

// answerFor is Answer under another name of the service: the page of a named
// alias says the provider's status of the alias ("No, ChatGPT is working").
func answerFor(v *engine.Service, name string, monitoringDegraded bool) string {
	if monitoringDegraded {
		return "We can’t tell right now"
	}

	// No source is not "we cannot tell right now": nothing is late.
	if noSource(v) {
		return soonHeading(v)
	}

	// An answer that is our own word, or the page's, takes "yes", "partly" or
	// "no". One that only says what we could not read takes none.
	clause := readingClause(v, name)

	switch {
	case v.Status == status.Operational && working(v):
		return "No, " + clause
	case v.Status == status.Major:
		return "Yes, " + clause
	case v.Status.Bad():
		return "Partly: " + clause
	}

	return capital(clause)
}

// officialPageQA says where the official page is. A page that is another
// owner's is never called the service's own, and our checks are named only
// beside a service that has them.
func officialPageQA(v *engine.Service, page string) QA {
	name, owner := v.Def.Name, v.Def.OfficialOwner()

	q, a := "Where is the official "+name+" status page?", "The official "+name+" status page is "+page+"."
	if owner != name {
		q = "Where is the official status page for " + theName(name) + "?"
		a = name + " is reported on " + owner + "’s official status page: " + page + "."
	}

	switch why := endless(v); {
	case why != "":
		a += " " + why
	case measuredHow(v) != howNone:
		a += " We read it and show what it reports beside our own checks, so you can see when the two do not agree."
	default:
		a += " We read it and show what it reports."
	}

	return QA{q, a}
}

// statusFAQ is the questions block of a status page, and its structured
// data. The questions are the ones people type about a service ("is it
// down", "not working", "status page"); each answer is the live reading.
func (w *Web) statusFAQ(p *Page, v *engine.Service) []QA {
	name := v.Def.Name
	asked := theName(name)

	faq := []QA{
		{"Is " + asked + " down right now?", answerFor(v, name, p.S.MonitoringDegraded) + ". " + answerDetail(v, p.Now, p.S.MonitoringDegraded)},
		{"Why is " + asked + " not working?", strings.Join(isDownSteps(v, false), " ")},
		{"How does OpenSI Health check " + asked + "?", "We label each signal we show: " + checkedBy(v) + "." + reportsAside},
	}

	if page := v.Def.OfficialPage(); page != "" {
		faq = append(faq, officialPageQA(v, page))
	}

	p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)))

	return faq
}

// downChecks is the list of "Is it down?" pages for the directory: one for
// each service of the category and one for each of its named products
// (ChatGPT, Claude). Each such page is a search of its own, and this list is
// how a visitor, and a crawler, reaches it. A search of the directory shows
// none.
func downChecks(s *engine.Snapshot, cat catalog.Category, q string) []Crumb {
	if q != "" {
		return nil
	}

	var out []Crumb

	for _, v := range s.Services {
		if !present(v) || (cat != "" && v.Def.Category != cat) {
			continue
		}

		out = append(out, Crumb{"Is " + v.Def.DownName() + " down?", "/is-" + v.Def.Slug + "-down"})

		for _, n := range v.Def.Also {
			out = append(out, Crumb{"Is " + n.Name + " down?", "/is-" + n.Slug + "-down"})
		}
	}

	return out
}

// descMax is how much of a description a search result shows.
const descMax = 160

// clipDesc makes a description fit a search result. A long one ends at the
// last whole sentence that fits, when that keeps most of it; if not, at the
// last whole word, with an ellipsis.
func clipDesc(d string) string {
	r := []rune(d)
	if len(r) <= descMax {
		return d
	}

	head := string(r[:descMax])
	if i := strings.LastIndex(head, ". "); i >= 0 && utf8.RuneCountInString(head[:i+1]) >= 100 {
		return head[:i+1]
	}

	head = string(r[:descMax-1])
	if i := strings.LastIndex(head, " "); i > 0 {
		head = head[:i]
	}

	return strings.TrimRight(head, " ,;:.") + "…"
}

// theName is a service's name as a sentence takes it: "the OpenAI API is
// working", "Is the OpenAI API down". A name that ends in "API" takes an
// article; a product's name ("ChatGPT") does not.
func theName(name string) string {
	if strings.HasSuffix(name, " API") || strings.HasSuffix(name, " app") {
		return "the " + name
	}

	return name
}

func answerDetail(v *engine.Service, now time.Time, monitoringDegraded bool) string {
	if monitoringDegraded {
		return "Our own monitoring is running late, so we would rather not guess. Check the official status page below."
	}

	return liveDetail(v, now) + longSentence(v)
}

// noCalls says that a service's status rests on its official page alone. With
// a reading of our own it says nothing: the sentence under it says what our
// checks saw, and the two must not disagree.
func noCalls(v *engine.Service) string {
	if v.Measured != status.NoData {
		return ""
	}

	return " We don’t make our own calls to this service."
}

// liveDetail is what the readings of right now say.
func liveDetail(v *engine.Service, now time.Time) string {
	what := v.Def.Product
	if what == "" {
		what = v.Def.Name
	}

	// Our calls reach the API. The product line of a provider with an app
	// names the app too, and we do not call the app.
	if len(v.Def.Also) > 0 {
		what = v.Def.ShortName()
	}

	if e := v.Def.Excludes(); e != nil && e.Called {
		what = e.Name
	}

	last := ""
	if !v.LastCheck.IsZero() {
		last = " Last check " + Ago(readAt(v), now) + "."
	}

	// An answer that is the page's word says when we last read the page.
	read := ""
	if v.HasO && v.Official != status.NoData && !v.OfficialAt.IsZero() {
		read = " We last read it " + Ago(v.OfficialAt, now) + "."
	}

	if v.Source == engine.SourceMeasured && pageSays(v) && read != "" {
		last += " We last read the status page " + Ago(v.OfficialAt, now) + "."
	}

	// What our own signal is: only model calls are "real calls".
	ours := "Our real calls to " + what
	if measuredHow(v) == howEndpoint {
		ours = "Our endpoint checks of " + what
	}

	// An answer that only says the page reports a problem is followed by the
	// page's own title and by what we show it as.
	if v.Source == engine.SourceMeasured && v.Status.Bad() && pageSays(v) {
		last += " " + v.PageReport()
	}

	if d := dailyCalls(v); d != "" && measuredHow(v) == howCalls {
		ours = "Our " + strings.TrimPrefix(d, "one ") + " to " + what
	}

	switch {
	case v.Source == engine.SourceMeasured && v.HasUptime && reachOnly(v):
		// Not uptime: the server answered, and no model was run.
		return fmt.Sprintf("The %s server answered %s of our checks in the last 24 hours. That check tests that the server answers, not that a model runs.%s", what, engine.Pct(v.Uptime24h), last)
	case v.Source == engine.SourceMeasured && v.HasUptime && v.MeasuredVia != "":
		return fmt.Sprintf("%s through %s succeeded %s of the time in the last 24 hours.%s",
			ours, v.MeasuredVia, engine.Pct(v.Uptime24h), last)
	case v.Source == engine.SourceMeasured && v.HasUptime:
		return fmt.Sprintf("%s succeeded %s of the time in the last 24 hours.%s", ours, engine.Pct(v.Uptime24h), last)
	case v.Source == engine.SourceMeasured:
		return fmt.Sprintf("%s show %s right now.%s", ours, statusNoun(v.Measured), last)
	case v.Source == engine.SourceOfficial && v.Official == status.Operational:
		says := "reports no incidents"

		switch {
		case stillListed(v):
			says = stillOpen
		case v.LongRunning != nil:
			says = "reports no other incident"
		}

		return fmt.Sprintf("The official %s status page %s.%s%s", v.Def.OfficialOwner(), says, noCalls(v), read)
	case v.Source == engine.SourceOfficial:
		return v.PageReport() + noCalls(v) + read
	}

	if noSource(v) {
		return noSourceWhy(v)
	}

	if unmonitored(v) {
		return "We read " + pageName(v) + " status page, and it doesn’t monitor the parts it lists. So we can’t tell from it whether " + theName(v.Def.Name) + " has a problem. We last read it " + Ago(v.OfficialAt, now) + "."
	}

	return "We have no fresh signal for " + v.Def.Name + " at the moment."
}

// soon fills the page of a provider that is coming soon: one with no source
// of a status. heading is its h1; answer, when set, is the line under a
// heading that is a question. The page shows no status, so it is not
// refreshed like one.
func (w *Web) soon(p *Page, v *engine.Service, heading, answer, short, path string) (string, *Page, error) {
	// There is no status to find here yet, so no search engine is asked to list
	// it. The page comes back to the index with the first status.
	p.NoIndex = true
	p.Live, p.LiveURL = false, ""
	p.D = map[string]any{
		"V": v, "Heading": heading, "Answer": answer, "Why": noSourceWhy(v), "Website": websiteNote(v), "Short": short, "Path": path,
		"RunsOn": runsOn(p.S, v),
	}

	return "soon", p, nil
}

func (w *Web) isDown(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")
	reported := httpx.From(ctx).Query.Get("reported") != ""

	undone := httpx.From(ctx).Query.Get("undone") != ""

	w.opened(ctx, slug)

	return w.public(ctx, "isdown|"+slug+"|"+strconv.FormatBool(reported)+strconv.FormatBool(undone), func() (string, *Page, error) {
		p := w.page("", "", "/is-"+slug+"-down")

		v := p.S.Service(slug)
		if !present(v) {
			return "", nil, w.unknown(slug)
		}

		// own is the slug this page is indexed under. A plain alias is
		// another address of the service's page. A named alias (ChatGPT)
		// is a search of its own: its page is its own canonical, under its
		// own name, and shows the provider's one status.
		named := p.S.Catalog().Named(slug)

		// Another address of a service whose page leaves a product out, and
		// that does not ask about that product, is the page of what is covered.
		if e := v.Def.Excludes(); e != nil && named == nil && slug != v.Def.Slug && v.Def.Unseen(slug) == nil {
			named = p.S.Catalog().Named(e.See)
		}

		if named != nil {
			slug = named.Slug
		}

		view, unseen := askedView(v, slug)
		v = view

		name, own, from := v.Def.ShortName(), v.Def.Slug, ""

		switch {
		case named != nil:
			name, own, from = named.Name, named.Slug, namedFrom(named, v)
		case unseen != nil:
			name = unseen.Name
		}

		if unseen != nil {
			return w.unseen(p, v, unseen, name, own)
		}

		answer := answerFor(v, name, p.S.MonitoringDegraded)
		detail := answerDetail(v, p.Now, p.S.MonitoringDegraded)

		p.Canonical = w.BaseURL + "/is-" + own + "-down"
		if named == nil {
			// The status page gives the same answer, with more under it.
			p.Canonical = w.BaseURL + "/status/" + v.Def.Slug
			p.NoIndex = !statusIndexed(p.S, v)
		}

		p.Title = titled("Is "+name+" down right now?", "Is "+name+" down?")
		p.Desc = fmt.Sprintf("Is %s down or not working? A live Super Intelligence (AI) answer from %s.", name, checkedBy(v))
		if Blind(v) {
			p.Desc = fmt.Sprintf("Is %s down or not working? %s status page doesn’t monitor the parts it lists, so we can’t tell from it.", name, capital(pageName(v)))
		}

		p.OG = w.BaseURL + "/og/" + v.Def.Slug + ".png"
		p.Nav, p.Live, p.LiveURL = "status", true, "/is-"+own+"-down"
		p.Service = v.Def.Slug

		// The title and the description are what a searcher types. What
		// the page itself says is a sentence, so the name takes its article.
		asked := theName(name)

		// The page keeps its question and gives "coming soon" as the answer.
		if noSource(v) {
			p.Desc = fmt.Sprintf("Is %s down? %s: a Super Intelligence (AI) service with no status page that we can read, and we do not call it yet.", name, answer)
			p.JSONLD = append(p.JSONLD, JSONLD(faqLD([]QA{{"Is " + asked + " down right now?", answer + ". " + detail}})))
			p.crumbs(Crumb{"Super Intelligence services", "/tools"}, Crumb{"Is " + name + " down?", ""})

			return w.soon(p, v, "Is "+asked+" down right now?", answer, name, "/is-"+own+"-down")
		}

		faq := []QA{
			{"Is " + asked + " down right now?", answer + ". " + detail},
			{"How does OpenSI Health check " + asked + "?", "We label each signal we show: " + checkedBy(v) + "." + reportsAside},
			{"What should I do if " + asked + " isn’t working for me?", strings.Join(isDownSteps(v, named != nil), " ")},
		}
		p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)))
		p.crumbs(Crumb{"Super Intelligence services", "/tools"}, Crumb{v.Def.Name, "/status/" + v.Def.Slug}, Crumb{"Is " + name + " down?", ""})

		m, o, _ := signalText(v, p.Now)

		crowdLevel := "Normal"
		if v.Crowd.Spike {
			crowdLevel = "Users reporting problems"
		}

		mSub := "No direct measurements"
		if v.Measured != status.NoData && v.P95Hour > 0 {
			mSub = "p95 first token " + MS(v.P95Hour)
		} else if v.Measured != status.NoData {
			mSub = "Endpoint checks passing"

			if v.Measured.Bad() {
				mSub = "Endpoint checks failing"
			}
		}

		oHead, oSub := "No status page", "Nothing to read"

		if v.HasO {
			oSub = "Checked " + Ago(v.OfficialAt, p.Now)

			switch {
			case unmonitored(v):
				oHead, oSub = "Gives no status", "It doesn’t monitor the parts it lists. "+oSub
			case v.Official == status.NoData:
				oHead, oSub = "Not reachable", "We could not read the page"
			case stillListed(v):
				oHead, oSub = "No problem shown now", "Still lists an incident as open. "+oSub
			case v.Official == status.Operational && v.LongRunning != nil:
				oHead, oSub = "Long-running event open", "No other open incidents. "+oSub
			case v.Official == status.Operational:
				oHead = "No open incidents"
			default:
				oHead, oSub = "Reports a problem", "We show it as "+v.Official.Label()+". "+oSub
			}
		}

		mHead := v.Measured.Label()
		if v.Measured == status.NoData {
			mHead = "Not measured"
			if v.NotMonitored {
				mHead = "Not monitored"
			}
		}

		// A check that the API server answers is not a status of the product.
		if v.Measured == status.Operational && measuredHow(v) == howEndpoint {
			mHead = "Answering"
		}

		// A website check is a card of its own, named as what it is: a note,
		// not a measurement of the product.
		wHead := ""
		if v.WebsiteCheck != status.NoData {
			wHead = websiteWord(v)
		}

		p.D = map[string]any{
			"V": v, "Name": asked, "Short": name, "Own": own, "From": from, "Answer": answer, "Detail": detail, "Reported": reported, "Undone": undone,
			"Bars": ReportBars(v.Crowd.Hourly), "MeasuredHead": mHead, "WebsiteHead": wHead, "MeasuredSub": mSub, "MeasuredLine": m,
			"OfficialHead": oHead, "OfficialSub": oSub, "OfficialLine": o,
			"CrowdHead": crowdLevel, "CrowdSub": fmt.Sprintf("%d %s in the last hour", v.Crowd.LastHour, plural(v.Crowd.LastHour, "report", "reports")),
			"FAQ": faq, "CrowdOn": w.Config.Get().Cost.Flags.Crowd, "Steps": isDownSteps(v, named != nil),
			"Verdict":    verdictOf(v),
			"CrowdLabel": fmt.Sprintf("%s in the last hour; peak of %d per hour in the last 24 hours", Count(v.Crowd.LastHour, "report", "reports"), v.Crowd.Peak),
			"Links":      w.familyLinks(p.S, v, p.Now),
			"RunsOn":     runsOn(p.S, v),
		}

		return "isdown", p, nil
	})
}

// pricingQuestions is the FAQ of the pricing page. The first answer names
// the weekly email only where it is sent; otherwise it says what the site
// says everywhere else about it. What Pro holds is said from the Pro card
// itself, so the answer never lists more than the card.
func pricingQuestions(p *Page, plans []Plan) []QA {
	out := append(append([]QA(nil), pricingFAQ...), pricingPaidFAQ...)
	out[1].A = proAnswer(p, plans)

	if !p.Can("weekly_email") {
		out[0].A = strings.TrimSpace("Yes. Live status, history, badges and the RSS feed are free and stay free. " + p.WeeklyPromise())
	}

	// The trial, cancelling, refunds, tax and paying from India are
	// questions about a plan that can be bought.
	if !p.Can("plan_pro") && !p.Can("plan_team") {
		out = out[:len(out)-len(pricingPaidFAQ)]
	}

	return out
}

var pricingFAQ = []QA{
	{"Is the public dashboard really free?", "Yes. Live status, history, badges, the RSS feed and the weekly digest are free and stay free."},
	{"What is in Pro?", ""},
}

// proAnswer is the answer to "What is in Pro?": the lines of the Pro card
// as this instance shows them, so it says no more than the card does.
func proAnswer(p *Page, plans []Plan) string {
	for _, pl := range plans {
		if pl.Name != account.Name(account.Pro) || len(pl.Features) == 0 {
			continue
		}

		lines := pl.Features
		if lines[0] == account.EverythingInFree {
			lines = lines[1:]
		}

		a := account.EverythingInFree + ": " + strings.Join(lines, "; ") + "."
		if p.Can("plan_pro") {
			a += fmt.Sprintf(" It starts with a %d-day free trial.", account.TrialDays)
		}

		return a
	}

	return "Pro is coming soon. Join the waitlist and we’ll tell you when it opens."
}

// legalUpdated is when the terms last changed, and privacyUpdated when the
// privacy page did. Change each with its page.
const (
	legalUpdated   = "18 December 2026"
	privacyUpdated = "24 December 2026"
)

// pricingDesc is the pricing page's description, so it never says Pro
// can be bought before it can.
func pricingDesc(p *Page) string {
	drift := ""
	if p.S != nil && len(p.S.Drift) > 0 {
		drift = ", drift alerts"
	}

	if !p.Can("plan_pro") {
		return "Super Intelligence (AI) status is free. OpenSI Pro, with alerts as they happen for every service we track" + drift + " and the data API, is coming soon."
	}

	return fmt.Sprintf("Super Intelligence (AI) status is free. Pro adds alerts as they happen for every service we track%s and the data API, with a %d-day free trial.", drift, account.TrialDays)
}

// pricingPaidFAQ is asked only where a plan can be bought. Its answers
// match the refund policy, which says the same at more length.
var pricingPaidFAQ = []QA{
	{"Is there a free trial?", fmt.Sprintf("Yes. Pro starts with a %d-day free trial, paid monthly or yearly. You are charged when the trial ends, and not at all if you cancel before then.", account.TrialDays)},
	{"Can I cancel any time?", "Yes. " + account.CancelWords},
	{"Can I get a refund?", "Yes, in full if you ask within 7 days of your first payment. A month or year that has started is otherwise not refunded, except for a fault on our side or a charge in error. The refund policy has the details."},
	{"Do prices include tax?", "Prices are in US dollars before tax. Dodo Payments, our merchant of record, adds sales tax, VAT or GST where it applies and shows the total before you pay."},
	{"How does pricing work in India?", "Indian buyers pay in rupees, plus GST. Checkout shows the total in rupees before you pay."},
}

// searchNames is every name a search may spell a service by: its own, and
// those of the products people know it by.
func searchNames(d *catalog.Service) []string {
	names := []string{d.Name, d.ShortName()}

	for _, n := range d.Also {
		names = append(names, n.Name)
	}

	return append(names, d.Product)
}

// find resolves what a visitor typed into the search box to a service.
func find(s *engine.Snapshot, q string) *engine.Service {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil
	}

	if v := s.Service(strings.ReplaceAll(q, " ", "-")); v != nil {
		return v
	}

	var prefix, contains *engine.Service

	for _, v := range s.Services {
		for _, name := range searchNames(v.Def) {
			name = strings.ToLower(name)

			switch {
			case name == q:
				return v
			case prefix == nil && name != "" && strings.HasPrefix(name, q):
				prefix = v
			case contains == nil && name != "" && strings.Contains(name, q):
				contains = v
			}
		}

		for _, m := range v.Models {
			if contains == nil && m.Via == "" && strings.Contains(strings.ToLower(m.Name), q) {
				contains = v
			}
		}
	}

	if prefix != nil {
		return prefix
	}

	if contains != nil {
		return contains
	}

	return nearest(s, q)
}

func (w *Web) tools(ctx *gofr.Context) (any, error) {
	cat := catalog.Category(ctx.PathParam("category"))

	// The home page search box lands here: a name or an alias goes straight
	// to the service. Anything else lists what matches, or says that nothing
	// does, in the visitor's own words.
	q := strings.TrimSpace(httpx.From(ctx).Query.Get("q"))
	if searchQuery(q) == "" {
		q = ""
	}

	var (
		matches []*engine.Service
		guessed bool
	)

	if q != "" {
		exact, found, guess := matchServices(w.Engine.Snapshot().Public(), q)
		if exact != nil {
			w.searched(ctx, exact)

			return response.Redirect{URL: "/status/" + exact.Def.Slug}, nil
		}

		matches, guessed = found, guess
	}

	if r := []rune(q); len(r) > searchShown {
		q = string(r[:searchShown])
	}

	suggested := httpx.From(ctx).Query.Get("suggested") != ""

	// A category is cut into pages; the whole directory is not.
	page := 1
	if cat != "" {
		page = pageOf(ctx)
	}

	build := func() (string, *Page, error) {
		path := "/tools"
		// The board lists every service. It does not measure every one, and
		// the heading does not say so.
		heading, title := "Every Super Intelligence service we track, on one live board", "Super Intelligence status directory"+brand
		// The first words are the owner's; the rest says which signal covers what.
		lede := "Live status for every Super Intelligence service we track: model APIs, gateways, and the apps and tools you use every day. " + w.whatWeDo(w.Engine.Snapshot().Public())
		desc := "Live Super Intelligence (AI) status of APIs, gateways, inference platforms and apps, from official status pages and our own checks."

		if cat != "" {
			known := false

			for _, c := range catalog.Categories {
				known = known || c == cat
			}

			if !known {
				return "", nil, httpx.NotFound("There is no category called “" + string(cat) + "”.")
			}

			path += "/" + string(cat)
			heading = cat.Plural() + ": live status"
			title = titled(heading, cat.Plural()+" status")
			lede = cat.Plural() + " we track, each with the signals we have for it: our own checks and the official status page, with user reports beside them."
			desc = cat.Plural() + ": live Super Intelligence (AI) status, uptime and incidents for each one, from our own checks and official status pages."
		}

		p := w.page(title, desc, path)
		p.Nav, p.Live, p.LiveURL = "tools", true, path

		// A category gets a tab only when it has a service to list.
		filled := map[catalog.Category]int{}
		for _, v := range listed(p.S) {
			filled[v.Def.Category]++
		}

		tabs := []countedTab{{Tab{Label: "All", URL: "/tools", On: cat == ""}, len(listed(p.S))}}

		for _, c := range catalog.Categories {
			if n := filled[c]; n > 0 {
				tabs = append(tabs, countedTab{Tab{Label: c.Plural(), URL: "/tools/" + string(c), On: c == cat}, n})
			}
		}

		var (
			items                  []*engine.Service
			anyM, anyA, anyO, anyR bool
		)

		for _, v := range listed(p.S) {
			if cat == "" || v.Def.Category == cat {
				items = append(items, v)
			}
		}

		// The legend explains a tag only when a tile on the page carries
		// it.
		// A tile says of a long-running regional event, which is not part
		// of its status.
		notes := map[string]string{}

		for _, v := range items {
			if v.LongRunning != nil {
				notes[v.Def.Slug] = "Long-running regional event"
			}
		}

		tiles := troubleFirst(tilesOf(items, p.Now, notes))
		for _, t := range tiles {
			v := t.V

			anyM = anyM || measuredByUs(v)
			anyA = anyA || apiChecked(v)
			anyO = anyO || v.Official != status.NoData
			anyR = anyR || v.Crowd.Peak > 0
		}

		// The whole directory is one section per category with every
		// service in it, so that its filter answers as the visitor types; a
		// category is a page of its own, cut into pages.
		var (
			groups []toolGroup
			pg     *pager
		)

		if cat == "" {
			groups = groupTools(tiles)
		} else {
			var ok bool

			if tiles, pg, ok = tilePage(tiles, page, path); !ok {
				return "", nil, httpx.NotFound("There is no page " + strconv.Itoa(page) + " of " + cat.Plural() + ".")
			}

			if page > 1 {
				p.Title = titled(heading+", page "+strconv.Itoa(page), cat.Plural()+" status, page "+strconv.Itoa(page))
				// A later page is a page of its own: it says which services it holds.
				var names []string
				for _, tl := range tiles[:min(3, len(tiles))] {
					names = append(names, tl.V.Def.FullName())
				}

				p.Desc = clipDesc(fmt.Sprintf("Live Super Intelligence (AI) status of %s, page %d of %d: %s and more.",
					inSentence(cat.Plural()), page, pg.Pages, strings.Join(names, ", ")))
				p.Canonical += "?page=" + strconv.Itoa(page)
				p.LiveURL += "?page=" + strconv.Itoa(page)
			}
		}

		p.crumbs(Crumb{"Super Intelligence services", "/tools"})
		var soon []*engine.Service

		for _, v := range p.S.Services {
			if noSource(v) && (cat == "" || v.Def.Category == cat) {
				soon = append(soon, v)
			}
		}

		p.D = map[string]any{
			"Soon": soon,
			"Tabs": tabs, "Items": tiles, "Groups": groups, "Pager": pg, "Total": len(listed(p.S)),
			"Heading": heading, "Lede": lede, "Cat": cat, "Suggested": suggested,
			"AnyM": anyM, "AnyA": anyA, "AnyO": anyO, "AnyR": anyR, "Query": q,
			"Matches": tilesOf(matches, p.Now, nil), "Guessed": guessed,
			"Checks": downChecks(p.S, cat, q),
		}

		return "tools", p, nil
	}

	// A search that found nothing repeats the visitor's words: that page is
	// theirs alone, so it is neither cached nor indexed.
	if q != "" {
		name, p, err := build()
		if err != nil {
			return w.fail(ctx, err)
		}

		if w.Viewer != nil {
			p.Viewer = w.Viewer(ctx)
		}

		return w.private(ctx, name, p)
	}

	return w.public(ctx, "tools|"+string(cat)+"|"+strconv.Itoa(page)+"|"+strconv.FormatBool(suggested), build)
}

// searchShown is how much of a search that found nothing is repeated back.
const searchShown = 80

// plainName is the letters and digits of a name, in lower case: "Open-AI"
// and "open ai" are both "openai".
func plainName(s string) string {
	var b strings.Builder

	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}

	return b.String()
}

// slips is how many typing slips a search of n letters is forgiven: none for
// a short word, where one letter makes another product's name (I99).
func slips(n int) int {
	switch {
	case n >= 7:
		return 2
	case n >= 5:
		return 1
	}

	return 0
}

// editDistance is the number of single-letter insertions, deletions and
// substitutions between two short words.
func editDistance(a, b string) int {
	x, y := []rune(a), []rune(b)
	prev := make([]int, len(y)+1)

	for j := range prev {
		prev[j] = j
	}

	for i := 1; i <= len(x); i++ {
		cur := make([]int, len(y)+1)
		cur[0] = i

		for j := 1; j <= len(y); j++ {
			cost := 1
			if x[i-1] == y[j-1] {
				cost = 0
			}

			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}

		prev = cur
	}

	return prev[len(y)]
}

// nearest is the service whose name a search most nearly spells: the same
// letters once spaces and punctuation are gone, or a small typing slip away.
func nearest(s *engine.Snapshot, q string) *engine.Service {
	q = plainName(q)
	if len(q) < 3 {
		return nil
	}

	var best *engine.Service

	bestD := slips(len([]rune(q))) + 1

	for _, v := range s.Services {
		for _, name := range searchNames(v.Def) {
			name = plainName(name)
			if name == "" {
				continue
			}

			if d := editDistance(q, name); d < bestD {
				best, bestD = v, d
			}
		}
	}

	return best
}

// ListPage is how many rows a long list shows on one page.
const ListPage = 20

// Pager is the links under one page of a long list. Prev leads to newer
// rows, Next to older ones; each is empty at its end of the list.
type Pager struct {
	Page, Pages int
	Prev, Next  string
}

// pageOf reads ?page= of a request: 1 when it is absent, 0 when it is not a
// page number.
func pageOf(ctx *gofr.Context) int {
	raw := httpx.From(ctx).Query.Get("page")
	if raw == "" {
		return 1
	}

	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || strconv.Itoa(n) != raw {
		return 0
	}

	return n
}

// pageURL is the address of one page of a list: the first page is the list
// itself, with no parameter, so it has one address.
func pageURL(base string, page int) string {
	if page <= 1 {
		return base
	}

	return base + "?page=" + strconv.Itoa(page)
}

// laterPages is the addresses of the pages of a list after the first, for
// the sitemap: each is a page of its own (its own canonical address), and a
// page that can be indexed belongs in the sitemap.
func laterPages(base string, rows int) []string {
	var out []string

	for page := 2; (page-1)*ListPage < rows; page++ {
		out = append(out, pageURL(base, page))
	}

	return out
}

// paged cuts one page out of rows. ok is false for a page the list does not
// have. The pager is nil when everything fits one page.
func paged[T any](rows []T, page int, base string) (shown []T, pg *Pager, ok bool) {
	pages := (len(rows) + ListPage - 1) / ListPage
	if pages < 1 {
		pages = 1
	}

	if page < 1 || page > pages {
		return nil, nil, false
	}

	from := (page - 1) * ListPage
	shown = rows[from:min(from+ListPage, len(rows))]

	if pages == 1 {
		return shown, nil, true
	}

	pg = &Pager{Page: page, Pages: pages}
	if page > 1 {
		pg.Prev = pageURL(base, page-1)
	}

	if page < pages {
		pg.Next = pageURL(base, page+1)
	}

	return shown, pg, true
}

func (w *Web) incidents(ctx *gofr.Context) (any, error) {
	page := pageOf(ctx)

	return w.public(ctx, "incidents|"+strconv.Itoa(page), func() (string, *Page, error) {
		here := pageURL("/incidents", page)
		p := w.page(titled("Outages and incidents"), "", here)
		p.Nav, p.Live, p.LiveURL = "incidents", true, here

		if page > 1 {
			p.Title = titled(fmt.Sprintf("Outages and incidents, page %d", page))
		}

		since := watchedSince(p.S)
		period := incidentsPeriod(since, p.Now)
		rows := incidentRows(p.S)
		p.Desc = incidentsLead("Super Intelligence (AI)", period, rows)

		var open, long, past []incidentRow

		for _, row := range rows {
			if row.I.Open() && row.I.Detail.LongRunning {
				long = append(long, row)
			} else if row.I.Open() {
				open = append(open, row)
			} else {
				past = append(past, row)
			}
		}

		heading := "Last 90 days"
		if young(since, p.Now) {
			heading = "Since " + since.UTC().Format("2 Jan 2006")
		}

		// Open incidents are few and are on every page; the past ones are cut.
		past, pager, ok := paged(past, page, "/incidents")
		if !ok {
			return "", nil, httpx.NotFound("The incident list has no such page.")
		}

		p.crumbs(Crumb{"Incidents", "/incidents"})
		p.D = map[string]any{"Long": long, "Pager": pager, "Open": open, "Past": past, "Days": byDay(past, p.Now), "Lead": incidentsLead("Super Intelligence", period, rows), "Since": heading,
			"Unread": incidentsUnread(p.S, since, p.Now)}

		return "incidents", p, nil
	})
}

// incidentsUnread is what the incident list says of the time we read nothing,
// over the days it covers: the last 90, or since we started watching.
func incidentsUnread(s *engine.Snapshot, since, now time.Time) string {
	from := now.Add(-engine.DaySlots * 24 * time.Hour)
	if since.After(from) {
		from = since
	}

	total := incident.Covered(s.Unread, from, now)
	if total < time.Minute {
		return ""
	}

	var days []string

	for d := from.UTC().Truncate(24 * time.Hour); d.Before(now); d = d.Add(24 * time.Hour) {
		if incident.Covered(s.Unread, latest(d, from), earliest(d.Add(24*time.Hour), now)) > 0 {
			days = append(days, d.Format("2 Jan"))
		}
	}

	on := ""

	switch n := len(days); {
	case n == 1:
		on = " on " + days[0]
	case n <= 3:
		on = " on " + strings.Join(days[:n-1], ", ") + " and " + days[n-1]
	default:
		on = fmt.Sprintf(" on %d days, the latest %s", n, days[n-1])
	}

	note := "We had no readings of any service for " + incident.Human(total) + on +
		", so an incident in that time may be missing from this list."

	if s.UnreadSince.After(from) {
		note += unreadSince(s.UnreadSince.UTC().Format("2006-01-02"))
	}

	return note
}

// incidentsLead says what the incident list holds, from what is in it: an
// official status page is named as the source of every incident, our own
// checks only when one of the incidents is ours, and lead time only when an
// incident has one. It takes the name of the subject (the description, for a
// search engine, adds the word people search by) and the time the list
// covers.
func incidentsLead(subject, period string, rows []incidentRow) string {
	measured, lead := false, false

	for _, row := range rows {
		measured = measured || !row.I.FromOfficial()
		lead = lead || LeadMinutes(row.I) > 0
	}

	if period == "of the last 90 days" {
		period = "in the last 90 days"
	}

	s := subject + " outages and slowdowns posted on official status pages " + period + ". Newest first."
	if measured {
		s = subject + " outages and slowdowns " + period + ", from official status pages and from our own checks. Newest first."
	}

	if lead {
		s += " Lead time is how much earlier our checks saw the problem than the official page."
	}

	return s
}

// incidentData is what the incident page shows. An incident opened from the
// provider's status page has no measurement of ours: no success rate, no
// chart, and it is not called measured. Its duration is the window of impact
// the provider stated, or else the page says under it that it runs from
// posted to resolved (I36).
func incidentData(inc *incident.Incident, now time.Time, share string) map[string]any {
	d := map[string]any{
		"I": inc, "Title": incident.Title(inc), "Chart": SuccessChart(inc, now), "Lead": LeadMinutes(inc), "LeadNote": LeadNote(inc),
		"Duration": shownDuration(inc, now), "FromVendor": fromVendor(inc), "Started": startedLine(inc), "MinSuccess": fmt.Sprintf("%.0f%%", inc.Detail.MinSuccess*100),
		"HasSuccess": !inc.FromOfficial() && len(inc.Detail.Series) > 0 && inc.Detail.MinSuccess < 1,
		"Share":      share, "Official": inc.FromOfficial(), "MultiDay": multiDay(inc, now),
	}

	if n := inc.Detail.PeakReports; n > 0 {
		d["PeakReports"] = Num(n) + " per hour"
	}

	return d
}

// affectedParts is the parts of a provider's product that its incident
// names, or the one model it is about, or "".
func affectedParts(inc *incident.Incident) string {
	if len(inc.Detail.Parts) > 0 {
		return strings.Join(inc.Detail.Parts, ", ")
	}

	return inc.Detail.Model
}

// shownDuration is the Duration tile of an incident's page, "" when its
// start is not known.
func shownDuration(inc *incident.Incident, now time.Time) string {
	if !inc.HasDuration() {
		return ""
	}

	return inc.DurationWords(now)
}

// incidentDesc ends an incident's summary, as of now, with where it comes from.
func incidentDesc(inc *incident.Incident, now time.Time) string {
	if inc.FromOfficial() {
		return "Super Intelligence (AI) incident, recorded by OpenSI Health from the official status page: " + Summary(inc, now)
	}

	// The term comes first: a long summary is cut to fit a search result.
	return "Super Intelligence (AI) incident, measured by OpenSI Health: " + Summary(inc, now)
}

func (w *Web) incident(ctx *gofr.Context) (any, error) {
	raw := ctx.PathParam("id")

	// An incident we no longer hold, from an old link, a shared post or a
	// search result: its ID ends with its service's, so the visitor is sent
	// to that service's outages, or its status page, while one service the
	// site shows ends that way.
	if id, err := strconv.ParseUint(raw, 10, 64); err == nil {
		if s := w.Engine.Snapshot().Public(); s.Incident(id) == nil {
			if v := incidentService(s, id); v != nil {
				if _, ok := outagesOf(s, v, w.Now().UTC()); ok {
					return w.moved(ctx, "/outages/"+v.Def.Slug)
				}

				return w.moved(ctx, "/status/"+v.Def.Slug)
			}
		}
	}

	return w.public(ctx, "incident|"+raw, func() (string, *Page, error) {
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return "", nil, httpx.NotFound("There is no incident with that number.")
		}

		p := w.page("", "", "/incidents/"+raw)

		inc := p.S.Incident(id)
		if inc == nil {
			return "", nil, httpx.NotFound("There is no incident with that number.")
		}

		name, title := shownIncident(p.S, inc)
		// A provider's incident goes by the provider's own title. One that
		// was already open, or has run for weeks, keeps our sentence about it.
		if inc.FromOfficial() && inc.Detail.OfficialTitle != "" && !apartStart(inc) {
			title = inc.Detail.OfficialTitle
		}

		// The title's date is the incident's start, as far as we can say.
		at, known := inc.Began()
		on := ""

		if !known {
			at, on = inc.StartedAt, "already open "
		}

		p.Title = titled(fmt.Sprintf("%s, %s%s", title, on, at.UTC().Format("2 Jan 2006")),
			fmt.Sprintf("%s, %s%s", title, on, at.UTC().Format("2 Jan")))
		p.Desc = incidentDesc(inc, p.Now)
		p.Nav = "incidents"
		p.Live, p.LiveURL = inc.Open(), "/incidents/"+raw
		p.OG = w.BaseURL + "/og/" + inc.Service + ".png"
		p.crumbs(Crumb{"Incidents", "/incidents"}, Crumb{name, "/status/" + inc.Service}, Crumb{title, ""})

		d := incidentData(inc, p.Now, w.BaseURL+"/incidents/"+raw)
		d["Path"] = "/incidents/" + raw
		d["Title"], d["Name"] = title, name
		d["Parts"] = affectedParts(inc)

		// The page is about one service: its alerts form and the header's
		// "Get alerts" carry it, while the service is one the site shows.
		if v := p.S.Service(inc.Service); present(v) {
			d["V"], p.Service = v, v.Def.Slug
		}

		p.D = d

		return "incident", p, nil
	})
}

// inSentence is a label as it reads mid-sentence: "Agent and context tools"
// becomes "agent and context tools", while "LLM APIs" keeps its capitals.
func inSentence(label string) string {
	r := []rune(label)
	if len(r) < 2 || unicode.IsUpper(r[1]) {
		return label
	}

	return string(unicode.ToLower(r[0])) + string(r[1:])
}

// incidentService is the one service the site shows whose ID ends as an
// incident ID does (incident.ID keeps the last five digits of the service's),
// or nil when none or more than one does.
func incidentService(s *engine.Snapshot, id uint64) *engine.Service {
	var found *engine.Service

	for _, v := range s.Services {
		if !present(v) || uint64(v.Def.ID%100000) != id%100000 {
			continue
		}

		if found != nil {
			return nil
		}

		found = v
	}

	return found
}

func (w *Web) compare(ctx *gofr.Context) (any, error) {
	a, b := ctx.PathParam("a"), ctx.PathParam("b")

	return w.public(ctx, "compare|"+a+"|"+b, func() (string, *Page, error) {
		p := w.page("", "", "/compare/"+a+"-vs-"+b)

		va, vb := p.S.Service(a), p.S.Service(b)
		if !present(va) || !present(vb) || va == vb {
			return "", nil, httpx.NotFound("We can’t compare those two services.")
		}

		// A provider whose terms forbid published benchmarks is never put
		// side by side with another.
		if va.Def.HideComparisons || vb.Def.HideComparisons {
			return "", nil, httpx.NotFound("One of those services does not allow published comparisons.")
		}

		// A comparison sets our figures beside our figures. A service we hold
		// no measured uptime for has nothing to set beside the other.
		if !measured(va) || !measured(vb) {
			return "", nil, httpx.NotFound("We don’t have measured figures for both of those services yet.")
		}

		// A few days of figures rank nothing: the page waits for more.
		if !w.ranked(va) || !w.ranked(vb) {
			return "", nil, httpx.NotFound("We don’t have enough days of figures for both of those services yet.")
		}

		// The page covers the history we hold, and says since when while
		// that is less than the 90 days it will later cover.
		since := watchedSince(p.S)

		for _, v := range []*engine.Service{va, vb} {
			if days := KnownDays(v.Days); len(days) > 0 && days[0].Date.Before(since) {
				since = days[0].Date
			}
		}

		word := pairWord(va, vb)
		uptime := "24-hour and 90-day " + word
		if young(since, p.Now) {
			uptime = word + " over 24 hours and " + historySpan(since, p.Now)
		}

		p.Canonical = w.BaseURL + "/compare/" + va.Def.Slug + "-vs-" + vb.Def.Slug
		p.Title = titled(fmt.Sprintf("%s vs %s: %s and speed", va.Def.Name, vb.Def.Name, word), va.Def.Name+" vs "+vb.Def.Name)
		// "The same probes" is true only of two services we call.
		probes := ""
		if measuredByUs(va) && measuredByUs(vb) {
			probes = ", from the same independent probes"
		}

		p.Desc = fmt.Sprintf("%s vs %s: live Super Intelligence (AI) status, %s, first-token latency and incidents%s.",
			va.Def.Name, vb.Def.Name, uptime, probes)
		p.Nav, p.Live, p.LiveURL = "tools", true, "/compare/"+va.Def.Slug+"-vs-"+vb.Def.Slug
		p.crumbs(Crumb{"Super Intelligence services", "/tools"}, Crumb{va.Def.Name + " vs " + vb.Def.Name, ""})

		count := func(v *engine.Service) int {
			n := 0

			for _, inc := range p.S.Incidents {
				if inc.ServiceID == v.Def.ID {
					n++
				}
			}

			return n
		}

		// "Compare it with going direct" is true of a gateway beside a
		// provider, not of any two kinds of service.
		gateway := (va.Def.Category == catalog.CatGateway) != (vb.Def.Category == catalog.CatGateway)

		p.D = map[string]any{
			"A": va, "B": vb, "IncA": count(va), "IncB": count(vb), "Gateway": gateway, "History": historySpan(since, p.Now),
			"CrowdOn": w.Config.Get().Cost.Flags.Crowd,
			// The same request is only sent where we call both.
			"BothCalled": measuredHow(va) == howCalls && measuredHow(vb) == howCalls,
		}

		return "compare", p, nil
	})
}

func (w *Web) fastest(ctx *gofr.Context) (any, error) {
	region := httpx.From(ctx).Query.Get("region")

	return w.public(ctx, "fastest|"+region, func() (string, *Page, error) {
		p := w.page(titled("Fastest LLM API right now"),
			"Which LLM API answers fastest right now? A live Super Intelligence (AI) ranking by p95 time to first token over the last 15 minutes, from the same tiny request to each provider we call.",
			"/fastest-llm-api")
		p.Nav, p.Live, p.LiveURL = "status", true, "/fastest-llm-api"

		region, tabs := w.regionTabs(p.S, region, "/fastest-llm-api")
		p.LiveURL = chosen(tabs, "/fastest-llm-api")
		fast := p.S.Fastest[region]

		// No ranking, no page: speed is only known from a provider's own
		// API, and nothing links here until there is one to show.
		if len(fast) == 0 {
			return "", nil, httpx.NotFound("There is no speed ranking right now.")
		}

		var top time.Duration
		if len(fast) > 0 {
			top = fast[len(fast)-1].P95 * 11 / 10
		}

		p.crumbs(Crumb{"Fastest LLM API", "/fastest-llm-api"})
		p.D = map[string]any{
			"Region": region, "RegionTabs": tabs, "Fastest": fast, "FastTop": top,
			"Heading": "Fastest LLM API right now", "Others": otherRankings(p.S, catalog.CatLLM),
		}

		return "fastest", p, nil
	})
}

func (w *Web) drift(ctx *gofr.Context) (any, error) {
	return w.public(ctx, "drift", func() (string, *Page, error) {
		if s := w.Engine.Snapshot().Public(); len(s.Drift) == 0 {
			p := w.page(titled("Drift scores"), "There are no drift scores to show yet.", "/drift")
			p.NoIndex, p.D = true, map[string]any{"None": true}

			return "drift", p, nil
		}

		p := w.page(titled("LLM quality drift leaderboard"),
			"Did your model quietly change? The same graded tasks, run on a schedule against each Super Intelligence (AI) model, with the change against its 14-day average.",
			"/drift")
		p.Nav = "drift"

		rows := append([]engine.Drift(nil), p.S.Drift...)
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Score > rows[j].Score })

		p.crumbs(Crumb{"Drift", "/drift"})
		p.D = map[string]any{
			"Rows": rows, "Movers": p.S.Drift, "On": w.Config.Get().Cost.Flags.Drift,
			"Cadence": w.Config.Get().Cost.Active().Drift,
			"Tasks":   w.facts(w.Config.Get(), p.S).DriftTasks,
		}

		return "drift", p, nil
	})
}

func (w *Web) static_(name string) gofr.Handler {
	// Name (the heading and the breadcrumb), title, the line under the
	// heading, and the description. The last is for search engines and is the
	// only one of the four that says "AI".
	titles := map[string][4]string{
		"methodology": {
			"Methodology: how we check Super Intelligence services", "Methodology · How OpenSI checks Super Intelligence services",
			"Exactly what we send to each service, how often, what counts as an outage, and what we do not claim.",
			"Exactly what we send to each Super Intelligence (AI) service, how often, what counts as an outage, and what we do not claim.",
		},
		// The description comes from pricingDesc, which knows whether Pro
		// runs here. The page shows no line under its heading.
		"pricing": {"Pricing", titled("Pricing"), "", ""},
		"about": {
			"About OpenSI Health", "About OpenSI Health: independent Super Intelligence status",
			"An independent status site for Super Intelligence services. We label each status with where it came from.",
			"An independent status site for artificial intelligence (AI) services. We label each status with where it came from. OpenSI stands for Open Super Intelligence.",
		},
		"privacy": {
			"Privacy", titled("Privacy"),
			"What this status site collects (very little), how long it keeps it, and who else sees your IP address: we never write it to our database.",
			"What our Super Intelligence (AI) status site collects, how long it keeps it, and which services receive your IP address. We never write it to our database.",
		},
		"terms": {
			"Terms", titled("Terms"),
			"The terms of using OpenSI Health, the independent Super Intelligence status site.",
			"The terms of using OpenSI Health, the independent Super Intelligence (AI) status site: what the service is, what it is not, and what we ask of you.",
		},
		"refund": {
			"Refunds and cancellation", titled("Refunds and cancellation"),
			"How to cancel a purchase, and when you get your money back.",
			"The refund and cancellation policy of OpenSI Health, the independent Super Intelligence (AI) status site: how to cancel, and when you get your money back.",
		},
		"docs_api": {
			"Data API", titled("Data API"),
			"Status as JSON and over MCP, with no key.",
			"Live status of Super Intelligence (AI) services as JSON and over MCP, free with no key: a request to copy and the setup for Claude Code, Cursor and VS Code.",
		},
	}

	path := "/" + strings.ReplaceAll(name, "_", "/")

	return func(ctx *gofr.Context) (any, error) {
		return w.public(ctx, "static|"+name, func() (string, *Page, error) {
			t := titles[name]
			p := w.page(t[1], t[3], path)
			p.Nav = name

			if name == "pricing" {
				p.Desc = pricingDesc(p)
			}
			p.crumbs(Crumb{t[0], path})

			b := w.Config.Get()
			plans := plansNow(p.S, w.Plans)
			faq := pricingQuestions(p, plans)

			p.D = map[string]any{
				"Plans": selfServe(plans), "AllPlans": plans, "Enterprise": contactPlan(plans), "Profile": asCalled(p.S, b.Cost.Active()), "ProfileName": b.Cost.Cost.Profile, "Heading": t[0], "Lead": t[2],
				"FAQ": faq, "F": w.facts(b, p.S), "Analytics": w.PostHogKey != "", "SiteAnalytics": w.ahrefsKey() != "", "GoogleAnalytics": w.googleTagID() != "", "Consent": w.setsCookies(), "AnalyticsProxied": w.PostHogProxy != "", "Crowd": b.Cost.Flags.Crowd,
				"HostedBy": w.HostedBy, "MailVia": w.MailVia, "Updated": legalUpdated,
				"Today": w.whatWeDo(p.S), "Calls": calledCount(p.S, b.Cost), "Reached": reachedAny(p.S),
				"Sold": soldPlans(), "TrialDays": account.TrialDays,
			}

			if name == "privacy" {
				p.D.(map[string]any)["Updated"] = privacyUpdated
			}

			// Where nothing is sold the refund page says so, and a search
			// engine is not offered a policy for nothing.
			if name == "refund" && !p.Selling {
				p.NoIndex = true
			}

			if name == "pricing" {
				p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)))
				p.D.(map[string]any)["FreeAlerts"] = account.LimitsFor(account.Free).MaxAlertServices

				// A paid plan that cannot be bought is no card: a card with
				// no price and a waitlist button reads like a plan on sale.
				// Until one can be bought, one line says paid plans are
				// coming, and the plan sold by conversation waits with them.
				//
				// Where the plans are sold but checkout is not open yet (the
				// payment provider checks the published prices before it
				// takes a payment), the cards show their prices, the buttons
				// still lead to the waitlist, and one line says so.
				if soon := !p.Can(account.FeaturePlanPro) && !p.Can(account.FeaturePlanTeam); soon {
					d := p.D.(map[string]any)
					if p.Selling {
						d["Plans"], d["Enterprise"], d["CheckoutSoon"] = priced(selfServe(plans)), (*Plan)(nil), true
					} else {
						d["Plans"], d["Enterprise"], d["PaidSoon"] = onSale(plans), (*Plan)(nil), true
					}
				}
			}

			if name == "docs_api" {
				d := p.D.(map[string]any)
				d["Curl"], d["MCPURL"], d["Setups"] = statusCurl(w.BaseURL), w.BaseURL+MCPPath, mcpSetups(w.BaseURL)
				d["Sample"], d["SampleOf"] = w.statusSample()
			}

			return name, p, nil
		})
	}
}

// rangeStart labels the left edge of a chart with the age of its first
// point, so a chart drawn from twenty minutes of data does not claim a day.
func rangeStart(pts []engine.Pt, now time.Time) string {
	if len(pts) == 0 {
		return ""
	}

	return Ago(pts[0].At, now)
}

// Route is the providers measured through one gateway, the gateway itself
// first.
type Route struct {
	Name, Slug string
	Items      []*engine.Service
}

// measuredApart splits the providers of the home grid into those we measure
// and those known only through their official status page. The second kind
// has a card only while that page reports trouble, and it must not sit under
// a heading that says we measured it.
func measuredApart(providers []*engine.Service) (measured, reported []*engine.Service) {
	for _, v := range providers {
		if !measuredByUs(v) {
			reported = append(reported, v)
		} else {
			measured = append(measured, v)
		}
	}

	return measured, reported
}

// routes splits the home grid by how each provider was measured: one group
// per gateway, and the providers we call directly. A number that includes a
// gateway is not comparable with one that does not, so they are not mixed.
// The picked gateway is shown; with two or more there are tabs to switch.
func routes(providers []*engine.Service, picked string) (*Route, []Tab, []*engine.Service) {
	var (
		groups []*Route
		direct []*engine.Service
	)

	group := func(name string) *Route {
		for _, g := range groups {
			if g.Name == name {
				return g
			}
		}

		g := &Route{Name: name}
		groups = append(groups, g)

		return g
	}

	for _, v := range providers {
		switch {
		case v.MeasuredVia != "":
			g := group(v.MeasuredVia)
			g.Items = append(g.Items, v)
		case v.Def.Category == catalog.CatGateway:
			// The gateway leads its own group.
			g := group(v.Def.Name)
			g.Slug = v.Def.Slug
			g.Items = append([]*engine.Service{v}, g.Items...)
		default:
			direct = append(direct, v)
		}
	}

	if len(groups) == 0 {
		return nil, nil, direct
	}

	for _, g := range groups {
		if g.Slug == "" {
			g.Slug = strings.ToLower(strings.ReplaceAll(g.Name, " ", "-"))
		}
	}

	route := groups[0]

	for _, g := range groups {
		if g.Slug == picked {
			route = g
		}
	}

	if len(groups) == 1 {
		return route, nil, direct
	}

	tabs := make([]Tab, 0, len(groups))
	for _, g := range groups {
		tabs = append(tabs, Tab{Label: g.Name, URL: "/?via=" + g.Slug, On: g == route})
	}

	return route, tabs, direct
}

// homeGridMin is how many provider cards make the home page's grid. With
// fewer the section is left out: the board above already shows them, and a
// grid of one or two cards under "Measured by us" reads as all we have.
const homeGridMin = 3

// gridShown reports whether the home page has its grid of provider cards:
// the picked gateway's, the ones called directly and the ones reported.
func gridShown(route *Route, direct, reported []*engine.Service) bool {
	n := len(direct) + len(reported)
	if route != nil {
		n += len(route.Items)
	}

	return n >= homeGridMin
}

// reportAsk is the services the home page asks for a problem report about:
// the first ones as buttons, the rest behind "More services".
type reportAsk struct{ First, More []*engine.Service }

// reportAsksShown is how many services get a button before the disclosure.
const reportAsksShown = 12

// reportAsks lists the three services the headline names, then those on the
// home grid in the grid's own order (the gateway section, then the providers
// called directly). It is nil when there is none, so that nothing on the page
// points at an empty section.
func reportAsks(s *engine.Snapshot, route *Route, direct []*engine.Service) *reportAsk {
	var all []*engine.Service

	seen := map[*engine.Service]bool{}
	add := func(vs ...*engine.Service) {
		for _, v := range vs {
			if !seen[v] {
				seen[v] = true
				all = append(all, v)
			}
		}
	}

	for _, slug := range [...]string{"chatgpt", "claude", "cursor"} {
		if v := s.Service(slug); v != nil && v.Present() {
			add(v)
		}
	}

	if route != nil {
		add(route.Items...)
	}

	add(direct...)

	if len(all) == 0 {
		return nil
	}

	if len(all) <= reportAsksShown {
		return &reportAsk{First: all}
	}

	return &reportAsk{First: all[:reportAsksShown], More: all[reportAsksShown:]}
}

// ReportsNote is the count shown beside a report control. With no reports
// there is nothing to say and nothing is shown.
func ReportsNote(n int) string {
	if n <= 0 {
		return ""
	}

	return fmt.Sprintf("%d %s in the last hour", n, plural(n, "report", "reports"))
}
