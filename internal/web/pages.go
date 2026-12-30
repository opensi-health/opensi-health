package web

import (
	"fmt"
	"regexp"
	"slices"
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

// Hero is what the site says of now: the answer in a few words, the count
// under it, and the status that colours them.
type Hero struct {
	Title, Sub string
	Status     status.Status
}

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
	sub := fmt.Sprintf("%d of %s with no problem", len(tiles)-problems(tiles), Count(len(tiles), "service", "services"))
	if problems(tiles) == 0 {
		// The title says that none has a problem: the line says how many.
		sub = Count(len(tiles), "service", "services") + " listed"
	}

	unread := unreadLine(s)
	if unread != "" {
		sub += " · " + unread
	}

	h.Sub = sub

	// Long-running regional events are no problem of now: the incident list
	// names them.
	// While one is open, what is said of every provider is that none has a
	// wide one.
	wide := ""
	if len(longEvents(s)) > 0 {
		wide = "wide "
	}

	switch {
	// "No service reports a problem" is a word about every provider, so it
	// is said only when every status page was read.
	case t.Bad() == 0 && unread != "":
		h.Title = "No " + wide + "problem in what we could read"
	case t.Bad() == 0:
		h.Title = "No service reports a " + wide + "problem"
	case t.Bad()*4 <= t.Monitored:
		h.Title = "Most services have no problem"
	default:
		h.Title = "Several services have a problem"
	}

	// What is down, by name: it is the answer a visitor came for.
	if title, down := heroDown(s, now); len(down) > 0 {
		h.Title = title

		// The title names what is down: the line under it does not say it
		// again, only how long when it is one open incident.
		if v := t.Worst; len(down) == 1 && v != nil && v.Open != nil {
			h.Sub += " · " + heroSince(v.Open, now)
		}
	}

	// The worst service gives the answer its colour. The line does not name
	// it: the title already does.
	if v := t.Worst; v != nil {
		h.Status = v.Status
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

// byShownStart puts the rows in the order of the starts they show, newest
// first. The snapshot orders one that was already open by our own reading.
func byShownStart(rows []incidentRow) []incidentRow {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].I.LongSince().After(rows[j].I.LongSince()) })

	return rows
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

// unconfirmed reports whether the service shows a problem that is no incident
// yet: one opens on the second reading that shows it. Until then no part of
// the page may say that there is no problem.
func unconfirmed(v *engine.Service) bool { return v.Status.Bad() && v.Open == nil }

const unconfirmedNote = "A problem shows now. It is listed here once a second reading confirms it."

// emptyNote is what is said where a service's list of incidents is empty, on
// its page and in the page's text. It claims that there were none only where
// we could have seen one, and no problem shows now.
func emptyNote(s *engine.Snapshot, v *engine.Service, now time.Time) string {
	switch {
	case Blind(v):
		return BlindNote(v)
	case unconfirmed(v):
		return unconfirmedNote
	}

	return otherIncidents(noIncidents(sinceFor(s, v), now), len(longOf(s, v)) > 0)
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

// gridProviders is every API and gateway a card can stand for: one we
// measure, or one with a problem now. Trouble comes first, then the
// catalog's order.
func gridProviders(s *engine.Snapshot) []*engine.Service {
	var providers []*engine.Service

	// A card needs figures to fill it: only providers we measure get one.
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

	sort.SliceStable(providers, func(i, j int) bool { return providers[i].Status > providers[j].Status })

	return providers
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
	case v.Measured != status.NoData && len(v.Models) > 0 && besideChecks(v):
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
		official = "Reports a problem. We show it as " + v.Official.Shown()
		if v.PageTitle() != "" {
			official = strings.TrimRight(v.OfficialMsg, ". ")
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

	if name, ok := strings.CutSuffix(slug, ".md"); ok {
		return w.statusText(ctx, name)
	}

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
		p.about(v)

		if hasText(p.S, v) {
			p.Markdown = p.Canonical + ".md"
		}

		// The title promises a figure only where the page has one.
		about := "incidents"
		if v.HasUptime || v.Has90d || reachOnly(v) {
			about = figureWord(v)
		}

		p.Title = titled(v.Def.Name+" status and "+about, v.Def.Name+" status")
		p.Desc = statusDesc(v, p.Now)
		p.ShareDesc = statusShareDesc(v, p.S.MonitoringDegraded)
		p.share(v.Def.Slug, shareAlt(v), v.Status)
		p.Nav, p.Live, p.LiveURL = "status", true, "/status/"+v.Def.Slug
		if !Blind(v) {
			p.Service = v.Def.Slug
		}
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)}, Crumb{v.Def.Name, ""})

		if noSource(v) {
			p.Title = titled(soonHeading(v), v.Def.Name+" status: coming soon")

			return w.soon(p, v, soonHeading(v), "", v.Def.ShortName(), "/status/"+v.Def.Slug)
		}

		w.statusOf(p, v, rng)

		return "status", p, nil
	})
}

// statusOf fills the page of a service from the snapshot p holds.
func (w *Web) statusOf(p *Page, v *engine.Service, rng string) {
	asked := rng != "" // a range someone chose, so the part with the chart is open
	rng, tabs := w.rangeTabs(rng, "/status/"+v.Def.Slug, v.Series)
	m, o, c := signalText(v, p.Now)

	// What the endpoint checks do not test is said once: beside their
	// figure, or else in the line of the signal.
	verdict := verdictOf(v)
	verdict.Text = strings.TrimSuffix(verdict.Text, " "+reachNote)

	if reachOnly(v) && (v.HasUptime || v.Has90d) {
		m = strings.TrimSuffix(m, " · "+reachNote)
	}

	p.D = map[string]any{
		"V": v, "Range": rng, "Asked": asked, "RangeTabs": tabs, "Chart": TTFTChart(v.Series[rng], p.Now), "Hover": TTFTHover(v.Series[rng], p.Now),
		"RangeStart": rangeStart(v.Series[rng], p.Now),
		"Measured":   m, "Official": strings.TrimSuffix(o, "."), "Crowd": c,
		"Website":  websiteNote(v),
		"Links":    w.familyLinks(p.S, v, p.Now),
		"Under":    underTitle(v, sourceLine(v)),
		"Verdict":  verdict,
		"FAQ":      w.statusFAQ(p, v),
		"Tower":    towerOf(p.S, v, p.Now),
		"Answer":   answerOf(v),
		"CrowdOn":  w.Config.Get().Cost.Flags.Crowd,
		"FailShow": engine.FailureShow,
		"Recent":   recentOf(p.S, v),
	}

	// An empty incident list covers the time we have watched this
	// service, and so does its history card.
	p.D.(map[string]any)["NoIncidents"] = emptyNote(p.S, v, p.Now)

	if Blind(v) {
		// The box under the heading gives the reason, once.
		p.D.(map[string]any)["Blind"], p.D.(map[string]any)["Under"] = blindWhy(v), underTitle(v, "its page gives no status")
	}
	if v.Open != nil {
		p.D.(map[string]any)["Row"], p.D.(map[string]any)["Since"] = downRowOf(tileOf(v, p.Now, ""), p.Now), sinceOf(v, p.Now)
	}
	d := p.D.(map[string]any)

	says := verdict.Text
	if says == "" {
		says = pageSentence(v)
	}

	why, _ := d["Blind"].(string)
	lines := sourced(v, append([]string{says, why}, d["Under"].([]string)...))
	d["Says"], d["Why"], d["From"] = lines[0], lines[1], lines[2:]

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
}

// serviceClause says how a service is and by whose word.
func serviceClause(v *engine.Service) string {
	// It names only the sources this service has: "independent checks" is
	// said of a service we call, and of no other.
	// Services that share a status page would share the clause: the line
	// opens with the service it is about, unless the clause names it.
	clause := capital(readingClause(v, v.Def.Name))
	if pageSays(v) && v.Def.OfficialOwner() != v.Def.Name && !v.Def.OfficialPartOnly() {
		clause = v.Def.Name + ": " + clause
	}

	if pageSays(v) && v.Status.Bad() {
		clause += ". We show it as " + v.Status.Shown()
	}

	return clause
}

// statusShareDesc is what a chat shows under a shared link to a service: how it
// is, and what the page has.
func statusShareDesc(v *engine.Service, late bool) string {
	if noSource(v) {
		return soonHeading(v) + "."
	}

	if late {
		return checksLate
	}

	if Blind(v) {
		return serviceClause(v) + ". So we can’t tell from it whether there is a problem."
	}

	if v.Status.Bad() {
		return serviceClause(v) + ". Get an alert when that changes."
	}

	return serviceClause(v) + ". See its past incidents, and get an alert when it breaks."
}

func statusDesc(v *engine.Service, now time.Time) string {
	var b strings.Builder

	// Nothing of the usual line is true of a provider with no source.
	if noSource(v) {
		return soonHeading(v) + ": a Super Intelligence (AI) service with no status page that we can read, and we do not call it yet."
	}

	// The term comes before the figures: a long line is cut to fit a search
	// result, and the cut must not take the term.
	clause := serviceClause(v)

	if Blind(v) {
		return clause + ". So we can’t tell from it whether there is a problem."
	}

	// A figure of checks that the API server answers is not uptime.
	if v.HasUptime && !reachOnly(v) {
		fmt.Fprintf(&b, "%s. Live Super Intelligence (AI) status from independent checks.", clause)
	} else {
		// The clause has named the page already: the shorter tail loses no
		// source.
		b.WriteString(fitDesc(
			fmt.Sprintf("%s. Live Super Intelligence (AI) status from %s, with its incidents and history.", clause, checkedBy(v)),
			clause+". Live Super Intelligence (AI) status and incidents.",
			v.Def.Name+": live Super Intelligence (AI) status from "+checkedBy(v)+"."))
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

		// Its page has no speed figure to promise.
		if rarely(m) {
			queries = queries[1:]
		}

		p.Title = titled(queries...)
		p.Desc = modelDesc(v, m, name)
		p.Nav, p.Live, p.LiveURL = "status", true, base
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)},
			Crumb{v.Def.CallsName(), "/status/" + v.Def.Slug}, Crumb{name, ""})

		rng, tabs := w.rangeTabs(rng, base, m.Series)

		d := map[string]any{
			"V": v, "M": m, "Name": name, "Range": rng, "RangeTabs": tabs, "Chart": TTFTChart(m.Series[rng], p.Now), "Hover": TTFTHover(m.Series[rng], p.Now),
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
		} else if c, ok := d["Chart"].(Chart); ok && m.Monitor != nil {
			// Too few answered calls: there is no figure, and the chart
			// says why.
			c.Few = true
			d["Chart"], d["Hover"] = c, TTFTHoverFew(m.Series[rng], p.Now)
		}

		p.D = d

		return "model", p, nil
	})
}

// rarely reports whether a model is called too rarely to ever have the calls
// in 24 hours that a speed figure needs.
func rarely(m *engine.Model) bool {
	return m.Every > 0 && 24*time.Hour/m.Every < engine.MinSpeedCalls
}

// oneCall is how such a model is called: "one call every 24 h".
func oneCall(m *engine.Model) string { return "one call " + Every(m.Every) }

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

	// A model called this rarely never has a speed figure or an uptime of a day.
	if rarely(m) && !m.HasDrift {
		return fmt.Sprintf("Live Super Intelligence (AI) status of %s%s, from %s.", name, on, oneCall(m))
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
		a = capital(theName(name)) + " is reported on " + owner + "’s official status page: " + page + "."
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

// whyNot answers "why is it not working?": what is reported now comes first,
// and what to look at on one's own side after it.
func whyNot(v *engine.Service, name string, monitoringDegraded bool) string {
	steps := strings.Join(isDownSteps(v, false), " ")
	if monitoringDegraded || !v.Status.Bad() {
		return steps
	}

	said := capital(readingClause(v, name)) + "."
	if pageSays(v) {
		said += " " + pageAdds(v)
	}

	return strings.TrimSuffix(said, ".") + ". If yours is another problem: " + steps
}

// statusFAQ is the questions block of a status page, and its structured
// data. The questions are the ones people type about a service ("is it
// down", "not working", "status page"); each answer is the live reading.
func (w *Web) statusFAQ(p *Page, v *engine.Service) []QA {
	name := v.Def.Name
	asked := theName(name)

	faq := []QA{
		{"Is " + asked + " down right now?", answerFor(v, name, p.S.MonitoringDegraded) + ". " + answerDetail(v, p.Now, p.S.MonitoringDegraded)},
		{"Why is " + asked + " not working?", whyNot(v, name, p.S.MonitoringDegraded)},
		{"How does OpenSI Health check " + asked + "?", howChecked(v)},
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
		// Of a service that nothing gives a status the question has no answer.
		if !present(v) || noSource(v) || Blind(v) || (cat != "" && v.Def.Category != cat) {
			continue
		}

		out = append(out, Crumb{"Is " + theName(v.Def.DownName()) + " down?", "/is-" + v.Def.Slug + "-down"})

		for _, n := range v.Def.Also {
			out = append(out, Crumb{"Is " + n.Name + " down?", "/is-" + n.Slug + "-down"})
		}
	}

	return out
}

// descMax is how much of a description a search result shows.
const descMax = 160

// fitDesc is the first of the descriptions, longest first, that a search
// result shows whole, or the last of them.
func fitDesc(ds ...string) string {
	for _, d := range ds {
		if utf8.RuneCountInString(d) <= descMax {
			return d
		}
	}

	return ds[len(ds)-1]
}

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
	if strings.HasPrefix(name, "the ") {
		return name
	}

	if strings.HasSuffix(name, " API") || strings.HasSuffix(name, " app") {
		return "the " + name
	}

	return name
}

func answerDetail(v *engine.Service, now time.Time, monitoringDegraded bool) string {
	if monitoringDegraded {
		return "Our own monitoring is running late, so we would rather not guess. Check the official status page below."
	}

	said := liveDetail(v, now) + longSentence(v)

	// A page that is not for exactly this service says so beside the answer.
	if covers := coversBeside(v, readingClause(v, v.Def.Name)); covers != "" && v.HasO && v.Official != status.NoData {
		said += " " + strings.TrimSpace(covers)
	}

	return said
}

// pageAdds is PageReport after an answer that has just said that the page
// reports a problem (readingClause): it does not say so again.
func pageAdds(v *engine.Service) string {
	report := v.PageReport()
	if !pageSays(v) {
		return report
	}

	what, shown, _ := strings.Cut(strings.TrimPrefix(report, pageName(v)+" status page reports "), ". We show it as ")
	if what == "a problem" {
		return "We show it as " + shown
	}

	return "It lists " + what + ". We show it as " + shown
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

// serverSilent follows a name: "The OpenRouter server does not answer our
// checks". verdictAfter looks for it.
const serverSilent = " server does not answer our checks"

// serverFails reports whether it is the check of the API server that fails
// now: no model of the service that we call is in trouble.
func serverFails(v *engine.Service) bool {
	return !slices.ContainsFunc(v.Models, func(m *engine.Model) bool { return realCall(m) && m.Status.Bad() })
}

// liveDetail is what the readings of right now say.
func liveDetail(v *engine.Service, now time.Time) string {
	what := calledName(v)

	last := ""
	if !v.LastCheck.IsZero() {
		last = " Last check " + Ago(readAt(v), now) + "."
	}

	// An answer that is the page's word says when we last read the page.
	read := ""
	if v.HasO && v.Official != status.NoData && !v.OfficialAt.IsZero() {
		read = " We last read the page " + Ago(v.OfficialAt, now) + "."
	}

	if v.Source == engine.SourceMeasured && pageSays(v) && read != "" {
		last += " We last read the status page " + Ago(v.OfficialAt, now) + "."
	}

	// What our own signal is: only model calls are "real calls".
	ours := "Our real calls to " + theName(what)
	if measuredHow(v) == howEndpoint {
		ours = "Our endpoint checks of " + theName(what)
	}

	// An answer that only says the page reports a problem is followed by the
	// page's own title and by what we show it as.
	if v.Source == engine.SourceMeasured && v.Status.Bad() && pageSays(v) {
		last += " " + v.PageReport()
	}

	// A call a day, or to one model of several, is not "real calls" to it.
	daily := measuredHow(v) == howCalls && loneCalls(v) != ""
	if daily {
		ours = "Our own checks of " + theName(what)
	}

	// The one model we call is named, and said to be the only one.
	if m := loneModel(v); m != "" && !serverFails(v) {
		ours, last = "Our calls to "+m, " It is the only "+v.Def.Name+" model "+v.WeCall()+"."+last
	}

	switch {
	case v.Source == engine.SourceMeasured && v.Measured.Bad() && reachOnly(v) && serverFails(v):
		// What fails now comes before a day's figure that may read 99%.
		return "The " + what + serverSilent + " right now. " + reachOnlyTests + last
	case v.Source == engine.SourceMeasured && v.Measured.Bad() && reachOnly(v):
		return fmt.Sprintf("%s show %s right now.%s", ours, statusNoun(v.Measured), last)
	case v.Source == engine.SourceMeasured && v.HasUptime && reachOnly(v):
		if loneModel(v) != "" && lastCalls(v) && v.Status == status.Operational {
			return fmt.Sprintf("The %s server answered %s of our checks in the last 24 hours. %s got an answer.%s",
				what, engine.Pct(v.Uptime24h), lastCall(v), last)
		}

		// Not uptime: the server answered, and no model was run.
		return fmt.Sprintf("The %s server answered %s of our checks in the last 24 hours. %s%s", what, engine.Pct(v.Uptime24h), reachOnlyTests, last)
	case v.Source == engine.SourceMeasured && v.HasUptime && v.MeasuredVia != "":
		return fmt.Sprintf("%s through %s succeeded %s of the time in the last 24 hours.%s",
			ours, v.MeasuredVia, engine.Pct(v.Uptime24h), last)
	case v.Source == engine.SourceMeasured && v.HasUptime:
		return fmt.Sprintf("%s succeeded %s of the time in the last 24 hours.%s", ours, engine.Pct(v.Uptime24h), last)
	case v.Source == engine.SourceMeasured && daily && lastCalls(v) && v.Status == status.Operational:
		return lastCall(v) + " got an answer, and its API server answers our checks." + last
	case v.Source == engine.SourceMeasured:
		return fmt.Sprintf("%s show %s right now.%s", ours, statusNoun(v.Measured), last)
	case v.Source == engine.SourceOfficial && v.Official == status.Operational:
		// The answer has said what the page reports. Only a long-running
		// event leaves something to add.
		if v.LongRunning != nil && !stillListed(v) {
			return fmt.Sprintf("The official %s status page reports no other incident.%s%s", v.Def.OfficialOwner(), noCalls(v), read)
		}

		if calls := noCalls(v); calls != "" && read != "" {
			// The sentence before this one names the page.
			return "We last read it " + Ago(v.OfficialAt, now) + ", and we " + strings.TrimPrefix(calls, " We ")
		}

		return strings.TrimSpace(noCalls(v) + read)
	case v.Source == engine.SourceOfficial:
		return pageAdds(v) + noCalls(v) + read
	}

	if noSource(v) {
		return noSourceWhy(v)
	}

	if unmonitored(v) {
		return "So we can’t tell from it whether " + theName(v.Def.Name) + " works. " + blindHope(v) + " We last read it " + Ago(v.OfficialAt, now) + "."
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

// verdictAfter is verdictOf under the answer of an "is it down" page. The
// answer has said that the page reports no problem, and the detail may have
// said what the endpoint checks do not test: neither is said again.
func verdictAfter(v *engine.Service, detail string) Verdict {
	verdict := verdictOf(v)
	tested := strings.Contains(detail, reachOnlyTests)

	if strings.Contains(detail, serverSilent) {
		verdict.Text = strings.TrimPrefix(verdict.Text, "Its API server does not answer our checks. ")
	}

	switch {
	case !tested && verdict.Agree && measuredByUs(v) && loneCalls(v) != "" && lastCalls(v) && v.Status == status.Operational && !stillListed(v):
		verdict.Text = "" // the detail has said both
	case !tested && verdict.Agree && !measuredByUs(v) && v.Status == status.Operational && !stillListed(v):
		verdict.Text = "Its API server answers our checks. " + reachNote
	case !tested:
	case verdict.Agree && !stillListed(v):
		verdict.Text = "" // the answer and the detail have said both
	default:
		verdict.Text = strings.TrimSuffix(verdict.Text, " "+reachNote)
	}

	return verdict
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

		p.about(v)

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

		asked := theName(name)

		p.Title = titled("Is "+asked+" down right now?", "Is "+asked+" down?")
		ask := "Is " + asked + " down or not working? A live Super Intelligence (AI) answer from "
		p.Desc = fitDesc(ask+checkedBy(v)+".", ask+"our own checks and "+pageName(v)+" official status page.", ask+"our own checks and the official status page.")
		if Blind(v) {
			p.Desc = fmt.Sprintf("Is %s down or not working? %s status page doesn’t monitor the parts it lists, so we can’t tell from it.", asked, capital(pageName(v)))
		}

		p.ShareDesc = statusShareDesc(v, p.S.MonitoringDegraded)
		p.share(own, "The status of "+asked+", on OpenSI Health.", v.Status)
		p.Nav, p.Live, p.LiveURL = "status", true, "/is-"+own+"-down"
		if !Blind(v) {
			p.Service = v.Def.Slug
		}

		// The page keeps its question and gives "coming soon" as the answer.
		if noSource(v) {
			p.Desc = fmt.Sprintf("Is %s down? %s: a Super Intelligence (AI) service with no status page that we can read, and we do not call it yet.", asked, answer)
			p.JSONLD = append(p.JSONLD, JSONLD(faqLD([]QA{{"Is " + asked + " down right now?", answer + ". " + detail}})))
			p.crumbs(Crumb{"Super Intelligence services", "/tools"}, Crumb{"Is " + asked + " down?", ""})

			return w.soon(p, v, "Is "+asked+" down right now?", answer, name, "/is-"+own+"-down")
		}

		faq := []QA{
			{"Is " + asked + " down right now?", answer + ". " + detail},
			{"How does OpenSI Health check " + asked + "?", howChecked(v)},
			{"What should I do if " + asked + " isn’t working for me?", strings.Join(isDownSteps(v, named != nil), " ")},
		}
		p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)))
		p.crumbs(Crumb{"Super Intelligence services", "/tools"}, Crumb{v.Def.Name, "/status/" + v.Def.Slug}, Crumb{"Is " + asked + " down?", ""})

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

				// The API server answers: what fails is the one model we call.
				if m := loneModel(v); m != "" && !serverFails(v) {
					mSub = "Our calls to " + m + " failing"
					if v.Measured == status.Degraded {
						mSub = "Our calls to " + m + " slow or failing"
					}
				}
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
				oHead, oSub = "Reports a problem", "We show it as "+v.Official.Shown()+". "+oSub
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

		if v.Measured.Bad() && measuredHow(v) == howEndpoint {
			mHead = "Not answering"
		}

		// A website check is a card of its own, named as what it is: a note,
		// not a measurement of the product.
		wHead := ""
		if v.WebsiteCheck != status.NoData {
			wHead = websiteWord(v)
		}

		verdict := verdictAfter(v, detail)

		p.D = map[string]any{
			"V": v, "Name": asked, "Short": name, "Own": own, "From": from, "Answer": answer, "Detail": detail, "Reported": reported, "Undone": undone,
			"Bars": ReportBars(v.Crowd.Hourly), "MeasuredHead": mHead, "WebsiteHead": wHead, "MeasuredSub": mSub, "MeasuredLine": m,
			"OfficialHead": oHead, "OfficialSub": oSub, "OfficialLine": o,
			"CrowdHead": crowdLevel, "CrowdSub": fmt.Sprintf("%d %s in the last hour", v.Crowd.LastHour, plural(v.Crowd.LastHour, "report", "reports")),
			"FAQ": faq, "CrowdOn": w.Config.Get().Cost.Flags.Crowd, "Steps": isDownSteps(v, named != nil),
			"Verdict":    verdict,
			"Blind":      Blind(v),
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

	// An offer explains itself where it is asked about, too.
	for _, pl := range plans {
		if pl.Offer == "" && pl.YearOffer == "" {
			continue
		}

		var a []string
		if pl.Offer != "" {
			a = append(a, "Pro is "+pl.Price+" a month: "+pl.Offer)
		}

		if pl.YearOffer != "" {
			a = append(a, "Paid by the year it is "+pl.YearPrice+": "+pl.YearOffer)
		}

		out = append(out[:2:2], append([]QA{{"How does the offer work?", strings.Join(a, " ") + " Offers do not add up."}}, out[2:]...)...)
	}

	// The trial, cancelling, refunds, tax and paying from India are
	// questions about a plan that can be bought.
	if !p.Can("plan_pro") && !p.Can("plan_team") {
		out = out[:len(out)-len(pricingPaidFAQ)]
	}

	return out
}

var pricingFAQ = []QA{
	{"Is the public status site really free?", "Yes. Live status, history, badges, the RSS feed and the weekly email are free and stay free."},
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
//
// agentsUpdated is the day the terms say where agents can open an account by
// themselves: the part about it shows from the day AGENT_SIGNUP is set.
const (
	legalUpdated   = "26 December 2026"
	privacyUpdated = "30 December 2026"
	agentsUpdated  = "27 December 2026"
	// appointmentsPrivacy is when it first told of appointment alerts, which it
	// does only where they are on.
	appointmentsPrivacy = "30 December 2026"
	// chatPrivacy is when it first told of the visitor chat, which it does only
	// where there is one.
	chatPrivacy = "31 December 2026"
)

// laterDay is the later of two such days.
func laterDay(a, b string) string {
	const day = "2 January 2006"

	x, _ := time.Parse(day, a)
	if y, _ := time.Parse(day, b); y.After(x) {
		return b
	}

	return a
}

// pricingDesc is the pricing page's description, so it never says Pro
// can be bought before it can.
func pricingDesc(p *Page) string {
	drift := ""
	if p.S != nil && len(p.S.Drift) > 0 {
		drift = " and drift alerts"
	}

	if !p.Can("plan_pro") {
		return "Super Intelligence (AI) status is free. OpenSI Pro, with alerts as they happen for every service we track" + drift + ", is coming soon."
	}

	return fmt.Sprintf("Super Intelligence (AI) status is free. Pro adds alerts as they happen for every service we track%s, with a %d-day free trial.", drift, account.TrialDays)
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

// An error message has a code of the 400s or 500s, or a word of failure. The
// name of a model may have either: "llama 405b" is no code, and a word alone
// is only a guess, so the search still says when it found nothing.
var (
	errorCode = regexp.MustCompile(`(?i)(^|[^0-9a-z.-])[45][0-9]{2}([^0-9a-z-]|$)`)
	errorWord = regexp.MustCompile(`(?i)\b(errors?|limit(s|ed)?|quota|overloaded|unauthorized|forbidden|timeouts?|timed out|exception|invalid|failed|exceeded|econn[a-z]+|etimedout)\b`)
)

// errorLike reports whether a search looks like an error message, which
// another page reads.
func errorLike(q string) bool {
	// Providers write their codes as one word: rate_limit_exceeded.
	return errorCode.MatchString(q) || errorWord.MatchString(strings.ReplaceAll(q, "_", " "))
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
		matches, unmatched []*engine.Service // with a status source, and without
		guessed            bool
	)

	if q != "" {
		exact, found, guess := matchServices(w.Engine.Snapshot().Public(), q)
		if exact != nil {
			w.searched(ctx, exact)

			// One that nothing gives a status is answered here, in a line
			// that says so and leads to its page.
			if !noSource(exact) {
				return response.Redirect{URL: "/status/" + exact.Def.Slug}, nil
			}
		}

		guessed = guess

		for _, v := range found {
			if noSource(v) {
				unmatched = append(unmatched, v)
			} else {
				matches = append(matches, v)
			}
		}

		// The address of an app that somebody added leads to its page.
		if exact == nil && w.SitesOn() && strings.Contains(q, ".") {
			if host, ok := w.Sites.Find(q); ok {
				return response.Redirect{URL: "/site/" + host}, nil
			}
		}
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
		heading, title := "Every service we track, on one live board", "Super Intelligence status directory"+brand
		// The first words are the owner's; the rest says which signal covers what.
		pub, cost := w.Engine.Snapshot().Public(), w.Config.Get().Cost
		lede := "Live status for every Super Intelligence service we track: model APIs, gateways, and the apps and tools you use every day. "
		if names := bigOnes(pub); names != "" {
			lede += "Other big services, such as " + names + ", are in a group of their own. "
		}

		lede += w.whatWeDo(pub) + mutePages(pub, "")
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
			var own bool

			lede, own = categoryLead(pub, cost, cat)

			from := "official status pages"
			if own {
				from += " and our own checks"
			}

			desc = cat.Plural() + ": live Super Intelligence (AI) status and incidents for each one, from " + from + "."
		}

		p := w.page(title, desc, path)
		p.Plain = cat == catalog.CatOther
		p.Nav, p.OwnSearch, p.Live, p.LiveURL = "tools", true, true, path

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
				if n := len(longEventsOf(v)); n > 1 {
					notes[v.Def.Slug] = strconv.Itoa(n) + " long-running regional events"
				}
			}
		}

		tiles := troubleFirst(tilesOf(items, p.Now, notes))
		if cat == "" {
			tiles = subjectFirst(tiles)
		}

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
			down   []tile
			groups []toolGroup
			pg     *pager
		)

		if cat == "" {
			// What has a problem stands first, once: not in its category too.
			i := slices.IndexFunc(tiles, func(t tile) bool { return !t.Status.Bad() })
			if i < 0 {
				i = len(tiles)
			}

			down, groups = tiles[:i], groupTools(tiles[i:])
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

				holds := joinAnd(names)
				if len(tiles) > len(names) {
					holds = strings.Join(names, ", ") + " and more"
				}

				p.Desc = clipDesc(fmt.Sprintf("Live Super Intelligence (AI) status of %s, page %d of %d: %s.",
					inSentence(cat.Plural()), page, pg.Pages, holds))
				p.Canonical += "?page=" + strconv.Itoa(page)
				p.LiveURL += "?page=" + strconv.Itoa(page)
			}
		}

		p.crumbs(Crumb{"Super Intelligence services", "/tools"})
		// The services with no status source are not listed. The filter of the
		// whole directory still says of each that we have none.
		var unsourced []*engine.Service

		for _, v := range p.S.Services {
			if cat == "" && noSource(v) {
				unsourced = append(unsourced, v)
			}
		}

		p.D = map[string]any{
			"Unsourced": unsourced, "Unmatched": unmatched,
			"Tabs": tabs, "Items": tiles, "Down": down, "Groups": groups, "Pager": pg, "Total": len(listed(p.S)),
			"Heading": heading, "Lede": lede, "Cat": cat, "Suggested": suggested,
			"AnyM": anyM, "AnyA": anyA, "AnyO": anyO, "AnyR": anyR, "Query": q,
			"Matches": tilesOf(matches, p.Now, nil), "Guessed": guessed, "ErrorLike": errorLike(q), "ErrorCode": errorCode.MatchString(q),
			"Checks": downChecks(p.S, cat, q),
		}

		// The list has no row for a service whose page could not be read and of
		// which nothing else is known: the page names them.
		if cat == "" {
			p.D.(map[string]any)["Waiting"] = waitingLine(p.S)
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

// nearestMax is the longest search, in bytes without spaces and punctuation,
// that is compared with the names: no name of ours is near it.
const nearestMax = 128

// NearName is the name of ours that one we do not know most nearly spells, or
// "". It is for offering, never for answering.
func NearName(s *engine.Snapshot, asked string) string {
	v, name := nearestName(s, asked)
	if v == nil || !Listed(v) {
		return ""
	}

	// A product's name is only a word to search by.
	if name == v.Def.Product {
		return v.Def.Name
	}

	return name
}

// nearest is the service whose name a search most nearly spells: the same
// letters once spaces and punctuation are gone, or a small typing slip away.
func nearest(s *engine.Snapshot, q string) *engine.Service {
	v, _ := nearestName(s, q)

	return v
}

// nearestName is that service, with the name of it that was nearly spelled.
func nearestName(s *engine.Snapshot, q string) (*engine.Service, string) {
	q = plainName(q)
	if len(q) < 3 || len(q) > nearestMax {
		return nil, ""
	}

	var (
		best *engine.Service
		as   string
	)

	bestD := slips(len([]rune(q))) + 1

	for _, v := range s.Services {
		for _, name := range searchNames(v.Def) {
			plain := plainName(name)
			if plain == "" {
				continue
			}

			if d := editDistance(q, plain); d < bestD {
				best, as, bestD = v, name, d
			}
		}
	}

	return best, as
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

	filter := filterOf(httpx.From(ctx).Query, w.Engine.Snapshot().Public(), w.Now())

	return w.public(ctx, "incidents|"+strconv.Itoa(page)+"|"+filter.address(1), func() (string, *Page, error) {
		here := filter.address(page)
		p := w.page(titled("Outages and incidents"), "", here)
		p.Nav, p.Live, p.LiveURL = "incidents", true, here

		if page > 1 {
			p.Title = titled(fmt.Sprintf("Outages and incidents, page %d", page))
		}

		since := watchedSince(p.S)
		period := incidentsPeriod(since, p.Now)
		rows := byShownStart(incidentRows(p.S))
		subject := "Super Intelligence"
		if bigOnes(p.S) != "" {
			subject = "Super Intelligence and other"
		}

		p.Desc = incidentsLead(strings.Replace(subject, "Intelligence", "Intelligence (AI)", 1), period, rows)

		// A narrowed list is a view of the list, not a page of its own.
		if filter.Any() {
			p.NoIndex, p.Canonical = true, w.BaseURL+"/incidents"
		}

		var open, long, past []listRow

		for _, row := range w.listRows(p.S, filter, p.Now) {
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
			heading = "Recorded since " + since.UTC().Format("2 Jan 2006")
		}

		// What we noticed first is said of the services the list shows.
		early := p.S
		if filter.Any() {
			early = onlyListed(p.S, open, long, past)
		}

		// Open incidents are few and are on every page; the past ones are cut.
		past, pager, ok := paged(past, page, "/incidents")
		if pager != nil && filter.Any() {
			if page > 1 {
				pager.Prev = filter.address(page - 1)
			}

			if page < pager.Pages {
				pager.Next = filter.address(page + 1)
			}
		}

		if !ok {
			return "", nil, httpx.NotFound("The incident list has no such page.")
		}

		w.nameAlso(p.S, open)
		w.nameAlso(p.S, past)

		p.crumbs(Crumb{"Incidents", "/incidents"})
		// What we noticed first is said once, on the first page.
		var noticed any
		if page == 1 {
			noticed = leads(early, 3)
		}

		p.D = map[string]any{"Long": long, "LongRule": longRule, "Leads": noticed, "Pager": pager, "Open": open, "Days": byDay(past, p.Now), "Filter": filterForm(p.S, filter), "Lead": incidentsLead(subject, period, rows), "Since": heading,
			"Unread": incidentsUnread(p.S, since, p.Now), "Report": w.Config.Get().Cost.Flags.Crowd}

		return "incidents", p, nil
	})
}

// onlyListed is the snapshot with no incident but those of the rows.
func onlyListed(s *engine.Snapshot, lists ...[]listRow) *engine.Snapshot {
	listed := map[*incident.Incident]bool{}

	for _, rows := range lists {
		for _, row := range rows {
			listed[row.I] = true
		}
	}

	only := *s
	only.Incidents = nil

	for _, inc := range s.Incidents {
		if listed[inc] {
			only.Incidents = append(only.Incidents, inc)
		}
	}

	return &only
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
	if strings.HasPrefix(period, "since ") {
		// The provider's own dates may be from before we watched.
		s = subject + " outages and slowdowns on official status pages that we have recorded " + period + ". Newest first."
		period = "recorded " + period
	}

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
		"I": inc, "Title": incident.Title(inc), "Server": inc.ServerCheck(), "ReachNote": reachNote, "Chart": SuccessChart(inc, now), "Lead": LeadMinutes(inc), "LeadNote": LeadNote(inc),
		"Duration": shownDuration(inc, now), "FromVendor": fromVendor(inc), "Started": strings.Split(startedLine(inc), " · "), "Ended": endedLine(inc), "MinSuccess": fmt.Sprintf("%.0f%%", inc.Detail.MinSuccess*100),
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
		names := strings.Join(inc.Detail.Parts, ", ")
		if n := inc.Detail.MoreParts; n > 0 {
			names += " and at least " + strconv.Itoa(n) + " more"
		}

		return names
	}

	return inc.Detail.Model
}

// affectedShown is how many names the incident page's tile shows before it
// folds the rest: a list of long names would fill a phone for screens.
const affectedShown = 8

// foldAffected is affectedParts for the tile: the names it shows, what opens
// the rest of them, and the rest, both "" where all are shown.
func foldAffected(inc *incident.Incident) (shown, fold, rest string) {
	parts := inc.Detail.Parts
	if len(parts) <= affectedShown {
		return affectedParts(inc), "", ""
	}

	more, least := len(parts)-affectedShown+inc.Detail.MoreParts, ""
	rest = strings.Join(parts[affectedShown:], ", ")

	if n := inc.Detail.MoreParts; n > 0 {
		least = "at least "
		rest += " and at least " + strconv.Itoa(n) + " more"
	}

	return strings.Join(parts[:affectedShown], ", "), "and " + least + strconv.Itoa(more) + " more", rest
}

// shownDuration is the Duration tile of an incident's page, "" when its
// start is not known.
func shownDuration(inc *incident.Incident, now time.Time) string {
	if !inc.HasDuration() {
		return ""
	}

	return inc.DurationWords(now)
}

// incidentShown is how an incident from a status page is shown.
func incidentShown(inc *incident.Incident) string {
	shown := " Shown as " + inc.Current.Shown() + "."

	switch {
	case inc.LevelUnknown():
		shown = " Shown as " + inc.Severity.Shown() + " at its worst."
	case inc.Detail.LongRunning:
		shown = " Not counted as down."
	case !inc.Open():
		shown = " It is over."
	}

	return shown
}

// incidentShareDesc is what a chat shows under a shared link to an incident:
// the title above it has said what the provider calls it.
func incidentShareDesc(name string, inc *incident.Incident, now time.Time) string {
	if inc.FromOfficial() && inc.Detail.OfficialTitle != "" {
		return name + " incident, from the official status page." + incidentShown(inc) + " See what was posted and when."
	}

	return Summary(inc, now)
}

// incidentDesc says what an incident is, as of now, and where it comes from.
// One from a status page goes by the page's own title for it.
func incidentDesc(name string, inc *incident.Incident, now time.Time) string {
	if title := inc.Detail.OfficialTitle; inc.FromOfficial() && title != "" {
		shown := incidentShown(inc)
		what := name + " incident: “" + strings.TrimSuffix(title, ".") + "”."

		return fitDesc(
			what+shown+" Super Intelligence (AI) status, recorded by OpenSI Health from the official status page.",
			what+shown+" Super Intelligence (AI) status by OpenSI Health.",
			what+" Super Intelligence (AI) status by OpenSI Health.",
			name+" incident."+shown+" Super Intelligence (AI) status by OpenSI Health, from the official status page.")
	}

	if inc.FromOfficial() {
		return "Super Intelligence (AI) incident, recorded by OpenSI Health from the official status page: " + Summary(inc, now)
	}

	if inc.ServerCheck() {
		return "Super Intelligence (AI) incident, found by OpenSI Health’s own checks: " + Summary(inc, now)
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
	if id, ok := incidentID(raw); ok {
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
		id, ok := incidentID(raw)
		if !ok {
			return "", nil, httpx.NotFound("There is no incident with that number.")
		}

		p := w.page("", "", "/incidents/"+raw)

		inc := p.S.Incident(id)
		if inc == nil {
			return "", nil, httpx.NotFound("There is no incident with that number.")
		}

		p.about(p.S.Service(inc.Service))

		name, title := shownIncident(p.S, inc)
		own := title

		// A provider's incident goes by the provider's own title. One that has
		// run for weeks keeps our sentence about it.
		if inc.FromOfficial() && inc.Detail.OfficialTitle != "" && !inc.Detail.LongRunning {
			title = inc.Detail.OfficialTitle
		}

		// The title's date is the incident's start, as far as we can say.
		at, known := inc.Began()
		on := ""

		if !known {
			at, on = inc.StartedAt, "already open "
		}

		// A shorter one leaves out the year, unless it is not this one.
		short := fmt.Sprintf("%s, %s%s", title, on, at.UTC().Format("2 Jan"))
		if at.UTC().Year() != p.Now.UTC().Year() {
			short = fmt.Sprintf("%s, %s%s", own, on, at.UTC().Format("2 Jan 2006"))
		}

		p.Title = titled(fmt.Sprintf("%s, %s%s", title, on, at.UTC().Format("2 Jan 2006")), short)
		p.Desc = incidentDesc(name, inc, p.Now)
		p.ShareDesc = incidentShareDesc(name, inc, p.Now)
		if p.S.MonitoringDegraded && inc.Open() {
			p.ShareDesc = checksLate
		}

		p.Nav = "incidents"
		p.Live, p.LiveURL = inc.Open(), "/incidents/"+raw
		shown := inc.Level()
		if !inc.Open() {
			shown = status.Operational
		}

		p.share("incident-"+raw, name+": "+title+". An incident, on OpenSI Health.", shown)
		p.crumbs(Crumb{"Incidents", "/incidents"}, Crumb{name, "/status/" + inc.Service}, Crumb{title, ""})

		d := incidentData(inc, p.Now, w.BaseURL+"/incidents/"+raw)
		d["Path"] = "/incidents/" + raw
		d["Title"], d["Name"] = title, name
		d["Parts"], d["PartsFold"], d["PartsRest"] = foldAffected(inc)
		d["Vendor"], d["Also"] = w.vendorOf(p.S, inc), w.affectsAlso(p.S, inc)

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
		p.Title = titled(fmt.Sprintf("%s vs %s: %s and speed", comparedName(va), comparedName(vb), word), comparedName(va)+" vs "+comparedName(vb))
		// "The same probes" is true only of two services we call.
		probes := ""
		if measuredByUs(va) && measuredByUs(vb) {
			probes = ", from the same independent probes"
		}

		head := comparedName(va) + " vs " + comparedName(vb) + ": live Super Intelligence (AI) status, "
		p.Desc = fitDesc(head+uptime+", first-token latency and incidents"+probes+".",
			head+uptime+", first-token latency and incidents.", head+word+", speed and incidents.")
		p.Nav, p.Live, p.LiveURL = "tools", true, "/compare/"+va.Def.Slug+"-vs-"+vb.Def.Slug
		p.crumbs(Crumb{"Super Intelligence services", "/tools"}, Crumb{comparedName(va) + " vs " + comparedName(vb), ""})

		// What the page of another product posted is not of what we call. Then
		// both sides count only what our own checks saw, so they compare.
		apart := compared(va) != va || compared(vb) != vb

		count := func(v *engine.Service) int {
			n := 0

			for _, inc := range p.S.Incidents {
				if inc.ServiceID == v.Def.ID && !(apart && inc.FromOfficial()) {
					n++
				}
			}

			return n
		}

		// "Compare it with going direct" is true of a gateway beside a
		// provider, not of any two kinds of service.
		gateway := (va.Def.Category == catalog.CatGateway) != (vb.Def.Category == catalog.CatGateway)

		p.D = map[string]any{
			"A": compared(va), "B": compared(vb), "IncA": count(va), "IncB": count(vb), "Gateway": gateway, "History": historySpan(since, p.Now),
			// A report names the app, which is then not what is compared, and a
			// day's colour is of its incidents too. Both sides have the same lines.
			"CrowdOn": w.Config.Get().Cost.Flags.Crowd && !apart, "NoStrip": apart,
			// The same request is only sent where we call both.
			"BothCalled": measuredHow(va) == howCalls && measuredHow(vb) == howCalls,
		}

		return "compare", p, nil
	})
}

func (w *Web) fastest(ctx *gofr.Context) (any, error) {
	q := httpx.From(ctx).Query
	region, via := q.Get("region"), q.Get("via")

	return w.public(ctx, "fastest|"+region+"|"+via, func() (string, *Page, error) {
		p := w.page(titled("Fastest LLM API right now"),
			"Which LLM API answers fastest right now? A live Super Intelligence (AI) ranking by p95 time to first token over the last 15 minutes, from real calls.",
			"/fastest-llm-api")
		p.Nav, p.Live, p.LiveURL = "fastest", true, "/fastest-llm-api"

		// The providers we measure, as cards. One known through its official
		// page alone was called neither directly nor through a gateway.
		providers, _ := measuredApart(gridProviders(p.S))
		route, routeTabs, direct := routes(providers, via)
		here := chosen(routeTabs, "/fastest-llm-api")

		// A card of our own calls is of what they reach, as its place in the
		// ranking is. The reports of visitors are of the product of the page,
		// so such a card neither shows nor asks for them.
		noReports := map[string]bool{}

		ours := func(cards []*engine.Service) {
			for i, v := range cards {
				cards[i] = compared(v)
				noReports[v.Def.Slug] = cards[i] != v
			}
		}

		ours(direct)

		if route != nil {
			ours(route.Items)
		}

		// Each control keeps the other's choice: the region tabs start from
		// the chosen gateway's URL, and the gateway tabs carry a chosen region.
		// Tabs only for the regions that have this ranking.
		ranked := &engine.Snapshot{}
		for _, r := range p.S.Regions {
			if len(p.S.Fastest[r]) >= FastestMin {
				ranked.Regions = append(ranked.Regions, r)
			}
		}

		region, tabs := w.regionTabs(ranked, region, here)
		p.LiveURL = chosen(tabs, here)

		if chosen(tabs, "") != "" {
			for i := range routeTabs {
				routeTabs[i].URL += "&region=" + region
			}
		}

		// One or two services are no ranking.
		fast := p.S.Fastest[region]
		if len(fast) < FastestMin {
			fast = nil
		}

		// Neither a ranking nor cards, no page: nothing links here until there
		// is one to show.
		if len(fast) == 0 && !gridShown(route, direct) {
			return "", nil, httpx.NotFound("There is no speed ranking right now: it needs our own calls to at least " + strconv.Itoa(FastestMin) + " services.")
		}

		// The cards stand without a ranking where every call goes through a
		// gateway, or the last one was more than 15 minutes ago.
		p.NoIndex = len(fast) == 0

		var top time.Duration
		if len(fast) > 0 {
			top = fast[len(fast)-1].P95 * 11 / 10
		}

		heading := "Fastest LLM API right now"
		if p.NoIndex {
			heading = "Measured by us"
			p.Title, p.Desc = titled(heading), "Status, uptime and time to first token of the Super Intelligence (AI) providers we call ourselves."
		}

		p.crumbs(Crumb{"Fastest LLM API", "/fastest-llm-api"})
		p.D = map[string]any{
			"Region": region, "RegionTabs": tabs, "Fastest": fast, "FastTop": top,
			"Heading": heading, "Others": otherRankings(p.S, catalog.CatLLM),
			"Route": route, "RouteTabs": routeTabs, "Direct": direct, "NoReports": noReports, "Grid": gridShown(route, direct), "Report": w.Config.Get().Cost.Flags.Crowd,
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
			"Tasks":   w.facts(w.Config.Get(), p.S).DriftTasks, "Threshold": w.facts(w.Config.Get(), p.S).DriftThreshold,
		}

		return "drift", p, nil
	})
}

// uptimeCounted is the page that says how each company counts uptime.
const uptimeCounted = "how-uptime-is-counted"

func (w *Web) static_(name string) gofr.Handler {
	// Name (the heading and the breadcrumb), title, the line under the
	// heading, and the description. The last is for search engines and is the
	// only one of the four that says "AI".
	titles := map[string][4]string{
		"methodology": {
			"How we check services", "Methodology · How OpenSI checks Super Intelligence services",
			"Exactly what we send to each service, how often, what counts as an outage, and what we do not claim.",
			"Exactly what we send to each Super Intelligence (AI) service, how often, what counts as an outage, and what we do not claim.",
		},
		uptimeCounted: {
			"How uptime is counted, and why two figures don’t compare", titled("How Claude and OpenAI count uptime", "How uptime is counted"),
			"Uptime can mean the share of requests that worked, or the time without a posted incident. The same week can give two different numbers.",
			"Why two uptime figures don’t compare: what Anthropic changed, and what OpenAI’s figure covers. From a live Super Intelligence (AI) status site.",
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
			"What this status site collects (very little), how long it keeps it, and who else handles it. We never write your IP address to our database.",
			"What our Super Intelligence (AI) status site collects, how long it keeps it, and who else handles it. We never write your IP address to our database.",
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
		// An offer for some people shows only through its link. The page's
		// copy is kept under the offer's code, so nobody else gets to see it.
		key, code, gone, yearly := "static|"+name, "", false, false

		if name == "pricing" {
			if raw := httpx.From(ctx).Query.Get("offer"); raw != "" {
				if code = account.CleanOfferCode(raw); w.quote(ctx, code).Known {
					key += "|" + code
				} else {
					key, code, gone = key+"|gone", "", true
				}
			}

			// The page opens on the monthly price, unless the link names the
			// year.
			if yearly = httpx.From(ctx).Query.Get("period") == "year"; yearly {
				key += "|year"
			}
		}

		return w.public(ctx, key, func() (string, *Page, error) {
			t := titles[name]
			p := w.page(t[1], t[3], path)
			p.Nav = name

			switch {
			case name == "pricing":
				p.Desc = pricingDesc(p)
			case name == "refund" && !p.Selling:
				p.Desc = "Nothing is sold on OpenSI Health, the independent Super Intelligence (AI) status site, so there is nothing to cancel or refund."
			}
			p.crumbs(Crumb{t[0], path})

			b := w.Config.Get()
			quote := w.quote(ctx, code)
			plans := withQuote(w.withChat(plansNow(p.S, w.Plans)), quote, code, w.Provider)
			faq := pricingQuestions(p, plans)

			p.D = map[string]any{
				"Plans": selfServe(plans), "AllPlans": plans, "Enterprise": contactPlan(plans), "Profile": asCalled(p.S, b.Cost.Active()), "ProfileName": b.Cost.Cost.Profile, "Heading": t[0], "Lead": t[2],
				"FAQ": faq, "F": w.facts(b, p.S), "Analytics": w.PostHogKey != "", "SiteAnalytics": w.ahrefsKey() != "", "GoogleAnalytics": w.googleTagID() != "", "Consent": w.setsCookies(), "AnalyticsProxied": w.PostHogProxy != "", "Crowd": b.Cost.Flags.Crowd,
				"HostedBy": w.HostedBy, "MailVia": w.MailVia, "LettersMailed": w.IssueMailbox != "", "Writes": w.ContactEmail != "" && p.Can(account.FeatureWeeklyEmail), "Updated": legalUpdated,
				"Today": w.whatWeDo(p.S), "Calls": calledCount(p.S, b.Cost), "Reached": reachedAny(p.S),
				"Sold": soldPlans(quote), "OfferTerms": quote.OfferTerms, "OfferGone": gone, "TrialDays": account.TrialDays,
			}

			switch d := p.D.(map[string]any); name {
			case "privacy":
				d["Updated"] = privacyUpdated // later than agentsUpdated
				if p.Appointments {
					d["Updated"] = laterDay(d["Updated"].(string), appointmentsPrivacy)
				}

				if p.ChatRules != nil {
					d["Updated"] = laterDay(d["Updated"].(string), chatPrivacy)
				}
			case "terms":
				if p.AgentSignup {
					d["Updated"] = agentsUpdated
				}
			case "docs_api":
				// The badge of the first API in the catalog is the example.
				for _, v := range p.S.Services {
					if v.Def.Category == catalog.CatLLM {
						d["Badge"] = v

						break
					}
				}
			case "methodology", "about":
				asked := commonQuestions(p.S, b.Cost, w.whatWeDo(p.S))[name]
				d["Asked"], d["What"], d["Cadence"] = asked, whatHere, checksNow(p.S, b.Cost, w.Region)
				p.JSONLD = append(p.JSONLD, JSONLD(faqLD(asked)))
			}

			// Where nothing is sold the refund page says so, and a search
			// engine is not offered a policy for nothing.
			if name == "refund" && !p.Selling {
				p.NoIndex = true
			}

			if name == "pricing" && (code != "" || gone) {
				p.NoIndex = true
			}

			if name == "pricing" {
				p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)))
				p.D.(map[string]any)["FreeAlerts"] = account.LimitsFor(account.Free).MaxAlertServices
				p.D.(map[string]any)["Yearly"] = yearly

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
				d["Sample"] = w.statusSample()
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
		tabs = append(tabs, Tab{Label: g.Name, URL: "/fastest-llm-api?via=" + g.Slug, On: g == route})
	}

	return route, tabs, direct
}

// gridMin is how many provider cards make the grid under the ranking. With
// fewer the section is left out: one or two cards under "Measured by us"
// read as all we have.
const gridMin = 3

// gridShown reports whether the ranking has its grid of provider cards: the
// picked gateway's and the ones called directly.
func gridShown(route *Route, direct []*engine.Service) bool {
	n := len(direct)
	if route != nil {
		n += len(route.Items)
	}

	return n >= gridMin
}

// hasGrid is gridShown for the page as it first opens.
func hasGrid(s *engine.Snapshot) bool {
	providers, _ := measuredApart(gridProviders(s))
	route, _, direct := routes(providers, "")

	return gridShown(route, direct)
}

// ReportsNote is the count shown beside a report control. With no reports
// there is nothing to say and nothing is shown.
func ReportsNote(n int) string {
	if n <= 0 {
		return ""
	}

	return fmt.Sprintf("%d %s in the last hour", n, plural(n, "report", "reports"))
}
