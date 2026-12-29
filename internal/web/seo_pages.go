package web

import (
	"fmt"
	"html/template"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The pages in this file answer one search each ("openai outage", "groq
// latency", "anthropic uptime september 2026", "openai alternatives") from
// what is already in memory: the snapshot, the history behind it and the
// monthly reports. None of them reads the database, and none exists for a
// service we hold too little about to say something true.

// family is one kind of generated page: its route, its handler and the URLs
// it puts in the sitemap. Removing a row removes all three, and the links to
// it (famOn).
type family struct {
	Name    string
	Pattern string
	Handler func(*Web, *gofr.Context) (any, error)
	Paths   func(*Web, *engine.Snapshot) []string
}

// seoFamilies is every family that is switched on. It is filled in init
// because the handlers ask famOn about it.
var seoFamilies []family

func init() {
	seoFamilies = []family{
		{"outages", "/outages/{slug}", (*Web).outages, (*Web).outagePaths},
		{"latency", "/latency/{slug}", (*Web).latency, (*Web).latencyPaths},
		{"fastest", "/fastest/{category}", (*Web).fastestIn, (*Web).fastestPaths},
		{"uptime", "/uptime/{slug}/{month}", (*Web).uptimeMonth, (*Web).uptimePaths},
		{"alternatives", "/alternatives/{slug}", (*Web).alternatives, (*Web).alternativePaths},
		{"errors", "/errors/{slug}", (*Web).errorsPage, (*Web).errorPaths},
		{"affected-by", "/affected-by/{slug}", (*Web).affectedBy, (*Web).affectedPaths},
	}
}

// Thresholds below which a page would be a thin one.
const (
	// outageMinDays is the history a service needs before "no outage in N
	// days" is a statement about the service rather than about our start.
	outageMinDays = 7
	// uptimeMinDays is the days of data a month that is over needs: with
	// fewer, one bad day is most of the figure. The month in progress says
	// "so far" and needs one (monthDays).
	uptimeMinDays = 7
	// FastestMin is how many services make a ranking.
	FastestMin = 3
	// alternativesMin is how many measured peers make a list of alternatives.
	alternativesMin = 2
)

// RankMinDays is the days of our own data a service needs before it is put
// beside another: in a comparison or a list of alternatives. On less, one
// bad hour decides the ranking. The program sets Deps.CompareMinDays to it.
const RankMinDays = 7

func (w *Web) registerFamilies(app *gofr.App) {
	for _, f := range seoFamilies {
		app.GET(f.Pattern, func(ctx *gofr.Context) (any, error) { return f.Handler(w, ctx) })
	}
}

// famOn reports whether a family is registered. Links to a family are built
// through it, so a family that is switched off is linked from nowhere.
func famOn(name string) bool {
	for _, f := range seoFamilies {
		if f.Name == name {
			return true
		}
	}

	return false
}

// familyPaths is what the families add to the sitemap.
func (w *Web) familyPaths(s *engine.Snapshot) []string {
	var out []string

	for _, f := range seoFamilies {
		out = append(out, f.Paths(w, s)...)
	}

	return out
}

// moved answers a second spelling of a page with a permanent redirect to the
// one that is indexed. GoFr's own redirect is a 302.
func (w *Web) moved(ctx *gofr.Context, to string) (any, error) {
	ex := httpx.From(ctx)
	ex.SetStatus(http.StatusMovedPermanently)
	ex.SetHeader("Location", to)
	ex.SetHeader("Cache-Control", "public, max-age=3600")

	return httpx.HTML([]byte(`<a href="` + template.HTMLEscapeString(to) + `">Moved</a>`)), nil
}

// subject resolves the service a family URL names. An alias is another
// address for the service, never a second copy of its page: main is the slug
// the URL should have used.
func (w *Web) subject(slug string) (v *engine.Service, main string) {
	v = w.Engine.Snapshot().Public().Service(slug)
	if !present(v) {
		return nil, ""
	}

	return v, v.Def.Slug
}

// unknown is the answer for a service with no page. One we do track has none
// while nothing about it could be read yet, as after an outage of our own:
// that passes, so it is a 503, which a search engine takes as "come back",
// and never the claim that we do not track it.
func (w *Web) unknown(slug string) error {
	if v := w.Engine.Snapshot().Service(slug); v != nil {
		// Without a source to read, waiting changes nothing.
		if noSource(v) {
			return httpx.NotFound("There is no such page for " + theName(v.Def.Name) + ": we do not have a status source for it yet.")
		}

		return httpx.Unavailable("We track " + v.Def.Name + ", but we could not read its status just now. Try again in a few minutes.")
	}

	return httpx.NotFound("We don’t track a service called “" + slug + "”.")
}

// FamilyLinks is the family pages that exist for one service. A field is
// empty when there is no such page.
type FamilyLinks struct {
	Outages, Latency, Alternatives, Fastest string
	Errors                                  string
	FastestLabel                            string
	Months                                  []Tab // newest first
}

func (w *Web) familyLinks(s *engine.Snapshot, v *engine.Service, now time.Time) FamilyLinks {
	var l FamilyLinks

	if _, ok := outagesOf(s, v, now); ok && famOn("outages") {
		l.Outages = "/outages/" + v.Def.Slug
	}

	if errorsOf(v) && famOn("errors") {
		l.Errors = "/errors/" + v.Def.Slug
	}

	if len(w.latencyRows(v, now)) > 0 && famOn("latency") {
		l.Latency = "/latency/" + v.Def.Slug
	}

	if _, ok := w.alternativesOf(s, v); ok && famOn("alternatives") {
		l.Alternatives = "/alternatives/" + v.Def.Slug
	}

	if !v.Def.HideComparisons {
		l.Fastest, l.FastestLabel = fastestURL(s, v.Def.Category)
	}

	if famOn("uptime") {
		for _, m := range w.reportMonths(s, now) {
			if rep, row := w.monthRow(s, v, m, now); row != nil {
				label := monthLabel(m)
				if !rep.Complete {
					label = soFar(m)
				}

				l.Months = append(l.Months, Tab{Label: label, URL: "/uptime/" + v.Def.Slug + "/" + m})
			}
		}
	}

	return l
}

// soFar names the month in progress among the others: "December so far".
func soFar(month string) string {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return month
	}

	return t.Format("January") + " so far"
}

func monthLabel(month string) string {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return month
	}

	return t.Format("January 2006")
}

func creator(base string) map[string]any {
	return map[string]any{"@type": "Organization", "name": "OpenSI Health", "url": base}
}

func itemList(base, name string, urls, names []string) any {
	items := make([]map[string]any, 0, len(urls))
	for i := range urls {
		items = append(items, map[string]any{"@type": "ListItem", "position": i + 1, "name": names[i], "url": base + urls[i]})
	}

	return map[string]any{"@context": "https://schema.org", "@type": "ItemList", "name": name, "numberOfItems": len(items), "itemListElement": items}
}

// --- outages -----------------------------------------------------------------

// OutageMonth is the incidents of one calendar month.
type OutageMonth struct {
	Label    string
	URL      string // the service's uptime page for that month, if there is one
	Count    int
	Downtime time.Duration
	// Timed counts the incidents Downtime is made of, Already those already
	// open when we started watching, which have no time of ours in it.
	Timed, Already int
	// Older counts the incidents that began in an earlier month and went on
	// into this one, OlderTime the part of them that is in this month. The
	// month's report leaves them out in the same way.
	Older     int
	OlderTime time.Duration
}

// monthsOf counts a service's incidents by the calendar month each began in,
// newest first. Time is cut at the end of the month, so that none holds time
// that is not its own: what is left of an incident goes to the next one.
func monthsOf(list []*incident.Incident, now time.Time) []OutageMonth {
	type spans struct{ own, older []incident.Period }

	byMonth := map[string]*OutageMonth{}
	times := map[string]*spans{}

	at := func(key string) (*OutageMonth, *spans) {
		if byMonth[key] == nil {
			byMonth[key], times[key] = &OutageMonth{Label: monthLabel(key)}, &spans{}
		}

		return byMonth[key], times[key]
	}

	for _, inc := range list {
		began := inc.CountStart().UTC()
		first := time.Date(began.Year(), began.Month(), 1, 0, 0, 0, 0, time.UTC)
		counted := inc.CountedSpans(now)

		m, t := at(first.Format("2006-01"))
		m.Count++

		// Our own span, which one already open has none of.
		if inc.Detail.AlreadyOpen {
			m.Already++
		} else {
			m.Timed++
			t.own = append(t.own, ownSpans(inc, first, now)...)
		}

		for next := first.AddDate(0, 1, 0); !next.After(now); next = next.AddDate(0, 1, 0) {
			if incident.Covered(counted, next, next.AddDate(0, 1, 0)) <= 0 {
				continue
			}

			m, t := at(next.Format("2006-01"))
			m.Older++
			t.older = append(t.older, counted...)
		}
	}

	out := make([]OutageMonth, 0, len(byMonth))

	for _, key := range slices.Backward(sortedKeys(byMonth)) {
		start, _ := time.Parse("2006-01", key)
		m, end := byMonth[key], start.AddDate(0, 1, 0)

		// Time two incidents share is one time.
		m.Downtime = incident.Covered(times[key].own, time.Time{}, end)
		m.OlderTime = incident.Covered(times[key].older, start, end)
		out = append(out, *m)
	}

	return out
}

// OutageLog is everything we hold about one service's incidents.
type OutageLog struct {
	List    []*incident.Incident // newest first
	Days    int                  // days with data, or days we watched
	Watched bool                 // Days are days we watched its official page: we hold no data of ours
	Span    string               // "the last 61 days"
	Months  []OutageMonth        // newest first, only months an incident was in
	Last    *incident.Incident   // the one that goes on, or else the one that began last
	Since   string               // "6 days ago", "Yesterday", "Today", "Ending now", or "" while one goes on
	OpenNow int                  // how many go on and are not recovering
	Longest time.Duration        // the longest one, as the pages show it (I36)
	// LongestLabel says where the longest one's duration comes from, "" for
	// nothing to add (incident.DurationLabel).
	LongestLabel string
	// LongestFrom says that the longest one's duration is counted from the
	// provider's start time (vendorStart), or is "".
	LongestFrom string
	Leads       int // seen before the official status page
}

// outagesOf collects a service's incidents. ok is false when there is neither
// an incident nor enough history to say honestly that there was none.
func outagesOf(s *engine.Snapshot, v *engine.Service, now time.Time) (OutageLog, bool) {
	var o OutageLog

	// A provider with no source has no history of ours to show.
	if !present(v) || noSource(v) {
		return o, false
	}

	known := KnownDays(v.Days)

	for _, d := range known {
		if d.Status != status.NoData {
			o.Days++
		}
	}

	// Nothing measured: the incidents are the provider's own, and the days
	// are the ones its status page shows a bar for.
	watched := 0
	if unmeasured(v) {
		bars := statusDays(v, s.Incidents, sinceFor(s, v), now)
		watched = len(bars)
		o.Days, o.Watched = 0, true

		// A day without any reading was not watched.
		for _, b := range bars {
			if b.Status != status.NoData {
				o.Days++
			}
		}
	}

	switch {
	case len(known) >= 2:
		o.Span = fmt.Sprintf("the last %d days", len(known))
	case len(known) == 1:
		o.Span = "the first day of measurements"
	case o.Days >= 2 && young(sinceFor(s, v), now):
		// An incident may have begun before these days: they are ours, not
		// the days it ran.
		o.Span = fmt.Sprintf("the %d days we have watched it", o.Days)
	case watched >= 2:
		o.Span = fmt.Sprintf("the last %d days", watched)
	case watched == 1:
		o.Span = "the first day we watched"
	case !sinceFor(s, v).IsZero() && young(sinceFor(s, v), now):
		// No status now, and read for less than the days the site keeps.
		o.Span = "the time since " + sinceFor(s, v).UTC().Format("2 Jan 2006")
	default:
		// No status now: the list holds as many days as the site keeps.
		o.Span = fmt.Sprintf("the last %d days", engine.DaySlots)
	}

	for _, inc := range s.Incidents {
		if inc.ServiceID != v.Def.ID {
			continue
		}

		o.List = append(o.List, inc)

		if shown := inc.ShownDuration(now); shown > o.Longest {
			o.Longest, o.LongestFrom, o.LongestLabel = shown, "", inc.DurationLabel()
			if fromVendor(inc) {
				o.LongestFrom, o.LongestLabel = vendorStart(inc), ""
			}
		}

		if LeadMinutes(inc) > 0 {
			o.Leads++
		}
	}

	o.Months = monthsOf(o.List, now)

	for _, inc := range o.List {
		if inc.Open() && !inc.Recovering() {
			o.OpenNow++
		}
	}

	if len(o.List) > 0 {
		o.Last = lastOf(o.List)

		switch {
		case o.Last.Recovering():
			o.Since = "Ending now"
		case !o.Last.Open():
			var ended time.Time
			for _, inc := range o.List {
				if inc.Ended().After(ended) {
					ended = inc.Ended()
				}
			}

			switch days := int(now.Sub(ended).Hours() / 24); {
			case days > 0:
				o.Since = DaySpan(days) + " ago"
			case ended.UTC().Day() != now.UTC().Day():
				o.Since = "Yesterday"
			default:
				o.Since = "Today"
			}
		}
	}

	return o, len(o.List) > 0 || o.Days >= outageMinDays
}

// beganIn says in which months a service's incidents began: "2 began in
// December 2026, 1 in November 2026". One already open when we started
// watching is not said to have begun in the month we first read it.
func beganIn(months []OutageMonth) string {
	var parts []string

	already := 0

	for _, m := range months {
		already += m.Already

		if n := m.Count - m.Already; n > 0 {
			began := "began "
			if len(parts) > 0 {
				began = ""
			}

			parts = append(parts, fmt.Sprintf("%d %sin %s", n, began, m.Label))
		}
	}

	if already > 0 {
		parts = append(parts, fmt.Sprintf("%d %s already open when we started watching", already, plural(already, "was", "were")))
	}

	return strings.Join(parts, ", ")
}

// beganOn says when an incident began, after its subject: " began on 24 Dec
// 2026".
func beganOn(inc *incident.Incident) string {
	if at, known := inc.Began(); known {
		return " began on " + at.UTC().Format(fullDay)
	}

	return " was " + alreadyOpenNote + " on " + inc.StartedAt.UTC().Format(fullDay)
}

// lastOf is the last incident of a service: one that goes on, else one that
// is recovering, else the one whose shown start is the newest.
func lastOf(list []*incident.Incident) *incident.Incident {
	rank := func(inc *incident.Incident) int {
		switch {
		case inc.Recovering():
			return 1
		case inc.Open():
			return 2
		}

		return 0
	}

	last := list[0]
	for _, inc := range list[1:] {
		if a, b := rank(inc), rank(last); a > b || a == b && inc.LongSince().After(last.LongSince()) {
			last = inc
		}
	}

	// Of those over the same time as that one, the worst is named.
	worse := func(inc *incident.Incident) status.Status {
		if inc.Minor() {
			return status.Operational
		}

		return inc.Level()
	}
	over := func(a, b *incident.Incident) bool { return b.Open() || a.LongSince().Before(b.Ended()) }
	worst := last

	for _, inc := range list {
		if rank(inc) == rank(last) && worse(inc) > worse(worst) && over(inc, last) && over(last, inc) {
			worst = inc
		}
	}

	return worst
}

func (w *Web) outagePaths(s *engine.Snapshot) []string {
	var out []string

	for _, v := range s.Services {
		if o, ok := outagesOf(s, v, w.Now().UTC()); ok {
			out = append(out, "/outages/"+v.Def.Slug)
			out = append(out, laterPages("/outages/"+v.Def.Slug, len(o.List))...)
		}
	}

	return out
}

func (w *Web) outages(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")

	v, main := w.subject(slug)
	if v == nil {
		return w.fail(ctx, w.unknown(slug))
	}

	if _, ok := outagesOf(w.Engine.Snapshot().Public(), v, w.Now().UTC()); ok && main != slug {
		return w.moved(ctx, "/outages/"+main)
	}

	page := pageOf(ctx)

	return w.public(ctx, "outages|"+slug+"|"+strconv.Itoa(page), func() (string, *Page, error) {
		path := "/outages/" + main
		p := w.page("", "", pageURL(path, page))

		v := p.S.Service(main)

		o, ok := outagesOf(p.S, v, p.Now)
		if !ok && noSource(v) {
			return "", nil, w.unknown(slug)
		}

		if !ok {
			return "", nil, httpx.NotFound("We have not watched " + v.Def.Name + " for long enough to show an outage history.")
		}

		p.NoIndex = len(o.List) == 0

		name, short := v.Def.Name, v.Def.ShortName()
		n := len(o.List)

		links := w.familyLinks(p.S, v, p.Now)
		month := map[string]string{}

		for _, m := range links.Months {
			month[m.Label] = m.URL
		}

		for i := range o.Months {
			o.Months[i].URL = month[o.Months[i].Label]
		}

		p.Title = titled(name+" outages and incident history", name+" outage history", name+" outages")
		p.share(v.Def.Slug, shareAlt(v), v.Status)
		p.Nav, p.Live, p.LiveURL = "incidents", true, path
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)}, Crumb{name, "/status/" + v.Def.Slug}, Crumb{"Outages", ""})

		answer := Answer(v, p.S.MonitoringDegraded)
		detail := answerDetail(v, p.Now, p.S.MonitoringDegraded)

		var lede, lastA, countA string

		long := len(longOf(p.S, v)) > 0

		closing, tail := followed(v)

		// shorter stands where the longer tail would be cut.
		const shorter = "Super Intelligence (AI) incident history."

		// Only a check of ours can see an outage before the page says it.
		badAndFirst := " and how bad it got."
		if measuredHow(v) != howNone {
			badAndFirst = ", how bad it got, and whether we saw it before the official status page."
		}

		if n > 0 {
			last := o.Last
			when := last.LongSince().UTC().Format("2 Jan 2006")

			// One that goes on may have begun before the newest.
			newest := slices.MaxFunc(o.List, func(a, b *incident.Incident) int { return a.LongSince().Compare(b.LongSince()) })

			lastOn := "the last" + beganOn(newest)
			if n == 1 {
				lastOn = "it" + beganOn(newest)
			}

			head := fmt.Sprintf("%s outages: %d %s recorded in %s; %s.", name, n, plural(n, "incident", "incidents"), o.Span, lastOn)
			p.Desc = fitDesc(head+" "+tail+" and incident history.", head+" "+shorter)
			lede = fmt.Sprintf("Every %s outage and slowdown we recorded in %s: when it started, how long it lasted%s %s",
				name, o.Span, badAndFirst, closing)

			severity := strings.ToLower(last.LevelWord())
			if last.Minor() {
				severity = "an incident the provider marks minor"
			}

			switch {
			case last.Recovering():
				lastA = "It" + beganOn(last) + " and seems to be over: " + quietSince(last, p.Now) + "."
			case apartStart(last) && last.Open():
				// The sentence has said "now" once.
				lastA = fmt.Sprintf("It is happening now: %s. %s.", strings.TrimSuffix(severity, " now"), longSince(last))
			case apartStart(last):
				lastA = fmt.Sprintf("%s: %s. It ended on %s.", longSince(last), severity, last.Ended().UTC().Format(stampLayout))
			case last.Open() && !last.Minor() && !last.OneLevel():
				lastA = fmt.Sprintf("It is happening now: an incident since %s, %s so far. %s", when, incident.Human(last.ShownDuration(p.Now)), last.ShownLine())
			case last.Open():
				lastA = fmt.Sprintf("It is happening now: %s since %s, %s so far.", severity, when, incident.Human(last.ShownDuration(p.Now)))
			case !last.Minor() && !last.OneLevel():
				lastA = fmt.Sprintf("On %s: an incident of %s, %s at its worst.", when, last.DurationText(p.Now), last.Severity.Shown())
			default:
				lastA = fmt.Sprintf("On %s: %s for %s.", when, severity, last.DurationText(p.Now))
			}

			countA = fmt.Sprintf("In %s we recorded %d %s: %s.", o.Span, n, plural(n, "incident", "incidents"), beganIn(o.Months))
		} else if o.Watched {
			// Nothing of ours to cite: the days are days of its own page.
			head := fmt.Sprintf("%s outages: none in the %s we have watched it.", name, DaySpan(o.Days))
			p.Desc = fitDesc(head+" "+tail+" and incident history.", head+" "+shorter)
			page := "the official status page of " + name
			if owner := v.Def.OfficialOwner(); owner != v.Def.Name {
				page = owner + "’s official status page for " + name
			}

			lede = fmt.Sprintf("No incident in the %s we have watched %s. When one starts it is listed here with its length and how bad it got. %s",
				DaySpan(o.Days), page, closing)
			lastA = fmt.Sprintf("Its official status page has reported none in the %s we have watched it.", DaySpan(o.Days))
			countA = fmt.Sprintf("None in the %s of history we hold.", DaySpan(o.Days))
		} else {
			head := fmt.Sprintf("%s outages: none in the %s we have data for.", name, DaySpan(o.Days))
			p.Desc = fitDesc(head+" "+tail+" and incident history.", head+" "+shorter)
			lede = fmt.Sprintf("No incident in the %s we have data for %s. When one starts it is listed here with its length%s %s",
				DaySpan(o.Days), name, badAndFirst, closing)
			lastA = fmt.Sprintf("We have recorded none in the %s we have data for %s.", DaySpan(o.Days), name)
			countA = fmt.Sprintf("None in the %s of history we hold.", DaySpan(o.Days))
		}

		if n == 0 {
			// There was no other incident where a long-running event is
			// listed (I47).
			p.Desc, lede = otherIncidents(p.Desc, long), otherIncidents(lede, long)
			lastA, countA = otherIncidents(lastA, long), otherIncidents(countA, long)
		}

		faq := []QA{
			{"When was the last " + name + " outage?", lastA},
			{"How many " + name + " outages have there been?", countA},
			{"Is " + theName(short) + " down today?", answer + ". " + detail},
		}
		p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)))

		// The figures above the list count every incident; the list shows a page.
		shown, pager, ok := paged(o.List, page, path)
		if !ok {
			return "", nil, httpx.NotFound("The outage history has no such page.")
		}

		if page > 1 {
			p.Title = titled(fmt.Sprintf("%s outages, page %d", name, page))
			p.LiveURL = pageURL(path, page)
		}

		p.D = map[string]any{
			"Shown": shown, "Pager": pager, "Long": longEventsOf(v),
			"V": v, "Log": o, "Lede": lede, "FAQ": faq, "Short": short, "Answer": answer, "Detail": detail, "Links": links,
			"OpenAfter": incident.OpenAfter, "ResolveAfter": Span(incident.ResolveAfter),
		}

		return "outages", p, nil
	})
}

// --- latency -----------------------------------------------------------------

// LatencyRow is one model's speed over the last 24 hours.
type LatencyRow struct {
	M        *engine.Model
	Name     string
	P50, P95 time.Duration // time to first token
	T50, T95 time.Duration // total response time
	// Calls is how many of our calls the figures are made of, and Good how
	// many of them answered: the page says so, so that a model called once
	// a day is not read as one called all day.
	Calls, Good int
}

// bucketQuantile is a weighted nearest-rank quantile of one field across
// rollup buckets, the way the history itself merges minutes into hours: the
// p95 of a day is the 95th percentile of its hours' p95s, weighted by calls.
func bucketQuantile(bs []engine.Bucket, q float64, field, weight func(engine.Bucket) uint32) time.Duration {
	type wv struct{ v, w uint32 }

	var (
		vals  []wv
		total uint64
	)

	for _, b := range bs {
		if v, n := field(b), weight(b); v > 0 && n > 0 {
			vals = append(vals, wv{v, n})
			total += uint64(n)
		}
	}

	if total == 0 {
		return 0
	}

	sort.Slice(vals, func(i, j int) bool { return vals[i].v < vals[j].v })

	target := uint64(math.Ceil(q * float64(total)))

	var seen uint64

	for _, x := range vals {
		seen += uint64(x.w)
		if seen >= target {
			return time.Duration(x.v) * time.Millisecond
		}
	}

	return time.Duration(vals[len(vals)-1].v) * time.Millisecond
}

// latencyRow reads a model's last 24 hours from the in-memory history. ok is
// false when the model has no first-token measurement in them.
func (w *Web) latencyRow(m *engine.Model, now time.Time) (LatencyRow, bool) {
	h := w.Engine.History()
	if h == nil || m == nil || m.Monitor == nil {
		return LatencyRow{}, false
	}

	bs := h.Span(m.Monitor.ID, engine.Grain1h, now.Add(-24*time.Hour), now.Add(time.Hour))

	good := func(b engine.Bucket) uint32 { return b.OK }
	all := func(b engine.Bucket) uint32 { return b.N }

	r := LatencyRow{
		M: m, Name: m.Name,
		P50: bucketQuantile(bs, 0.50, func(b engine.Bucket) uint32 { return b.P50 }, good),
		P95: bucketQuantile(bs, 0.95, func(b engine.Bucket) uint32 { return b.P95 }, good),
		T50: bucketQuantile(bs, 0.50, func(b engine.Bucket) uint32 { return b.T50 }, all),
		T95: bucketQuantile(bs, 0.95, func(b engine.Bucket) uint32 { return b.T95 }, all),
	}

	for _, b := range bs {
		r.Calls += int(b.N)
		r.Good += int(b.OK)
	}

	if m.Via != "" {
		r.Name += " via " + m.Via
	}

	// Below the minimum sample no page shows a speed figure (MinSpeedCalls).
	return r, r.P50 > 0 && r.P95 > 0 && r.Good >= engine.MinSpeedCalls
}

func (w *Web) latencyRows(v *engine.Service, now time.Time) []LatencyRow {
	if !present(v) {
		return nil
	}

	var out []LatencyRow

	for _, m := range v.Models {
		if r, ok := w.latencyRow(m, now); ok {
			out = append(out, r)
		}
	}

	return out
}

// categoryMedian is the median p95 first token of the services of v's
// category that may be compared, v among them. ok is false for a provider
// that forbids comparisons and for a category too small to have a middle.
func categoryMedian(s *engine.Snapshot, v *engine.Service) (median time.Duration, n int, ok bool) {
	if v.Def.HideComparisons || v.P95Hour <= 0 {
		return 0, 0, false
	}

	var all []time.Duration

	for _, o := range s.Services {
		if o.Def.Category == v.Def.Category && !o.Def.HideComparisons && o.P95Hour > 0 {
			all = append(all, o.P95Hour)
		}
	}

	if len(all) < FastestMin {
		return 0, len(all), false
	}

	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })

	median = all[len(all)/2]
	if len(all)%2 == 0 {
		median = (all[len(all)/2-1] + all[len(all)/2]) / 2
	}

	return median, len(all), true
}

// against words one figure beside another: "12% faster than", "8% slower
// than", "level with".
func against(a, b time.Duration) string {
	if a <= 0 || b <= 0 {
		return ""
	}

	switch pct := int(math.Round((float64(a) - float64(b)) / float64(b) * 100)); {
	case pct < 0:
		return fmt.Sprintf("%d%% faster than", -pct)
	case pct > 0:
		return fmt.Sprintf("%d%% slower than", pct)
	}

	return "level with"
}

// RangeChart is the first-token chart of one range.
type RangeChart struct {
	Label      string // "Last 24 hours"
	Short      string // "24 hours", where the choice is among a few
	Chart      Chart
	Hover      string
	RangeStart string
}

var rangeLabels = map[string]string{engine.Range24h: "Last 24 hours", engine.Range7d: "Last 7 days", engine.Range30d: "Last 30 days"}

func rangeCharts(series map[string][]engine.Pt, now time.Time) []RangeChart {
	var out []RangeChart

	for _, r := range engine.Ranges {
		if c := TTFTChart(series[r], now); c.Has && len(series[r]) >= 2 {
			out = append(out, RangeChart{Label: rangeLabels[r], Short: strings.TrimPrefix(rangeLabels[r], "Last "), Chart: c, Hover: TTFTHover(series[r], now), RangeStart: rangeStart(series[r], now)})
		}
	}

	return out
}

// apiName is the name with "API" after it, once.
func apiName(name string) string {
	if strings.HasSuffix(name, " API") {
		return name
	}

	return name + " API"
}

func (w *Web) latencyPaths(s *engine.Snapshot) []string {
	var out []string

	for _, v := range s.Services {
		if len(w.latencyRows(v, w.Now().UTC())) > 0 {
			out = append(out, "/latency/"+v.Def.Slug)
		}
	}

	return out
}

func (w *Web) latency(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")

	v, main := w.subject(slug)
	if v == nil {
		return w.fail(ctx, w.unknown(slug))
	}

	if main != slug && len(w.latencyRows(v, w.Now().UTC())) > 0 {
		return w.moved(ctx, "/latency/"+main)
	}

	return w.public(ctx, "latency|"+slug, func() (string, *Page, error) {
		path := "/latency/" + main
		p := w.page("", "", path)

		v := p.S.Service(main)

		rows := w.latencyRows(v, p.Now)
		if len(rows) == 0 {
			return "", nil, httpx.NotFound("We have no first-token measurements for " + v.Def.Name + ".")
		}

		name := v.Def.CallsName()

		fastest := rows[0]
		for _, r := range rows {
			if r.P95 < fastest.P95 {
				fastest = r
			}
		}

		// The headline figure is the service's last hour; a service whose
		// last hour is empty is described by its fastest model's day.
		lead, window := v.P95Hour, "over the last hour"
		if lead <= 0 {
			lead, window = fastest.P95, "over the last 24 hours"
		}

		p.Title = titled(name+" latency and performance", name+" latency")
		p.Desc = fmt.Sprintf("%s latency: p95 time to first token %s %s, across %d %s. Super Intelligence (AI) speed from real calls.",
			apiName(name), MS(lead), window, len(rows), plural(len(rows), "model", "models"))
		p.share(v.Def.Slug, shareAlt(v), v.Status)
		p.Nav, p.Live, p.LiveURL = "status", true, path
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)}, Crumb{name, "/status/" + v.Def.Slug}, Crumb{"Latency", ""})
		p.JSONLD = append(p.JSONLD, JSONLD(map[string]any{
			"@context": "https://schema.org", "@type": "Dataset",
			"name":        apiName(name) + " latency",
			"description": p.Desc, "url": p.Canonical, "creator": creator(w.BaseURL),
			"variableMeasured":     []string{"time to first token (p50)", "time to first token (p95)", "total response time (p50)", "total response time (p95)"},
			"measurementTechnique": "Real streaming API calls on a fixed schedule",
			"isAccessibleForFree":  true,
		}))

		d := map[string]any{
			"V": v, "Heading": apiName(name) + " latency and performance", "Rows": rows, "Fastest": fastest,
			"Charts": rangeCharts(v.Series, p.Now), "Links": w.familyLinks(p.S, v, p.Now),
		}

		if med, n, ok := categoryMedian(p.S, v); ok {
			d["Median"], d["MedianN"], d["Against"] = med, n, against(v.P95Hour, med)
		}

		p.D = d

		return "latency", p, nil
	})
}

// --- fastest in a category ---------------------------------------------------

// fastestKinds is how a ranking names the services of a category. LLM APIs
// are not here: their ranking is /fastest-llm-api.
var fastestKinds = map[catalog.Category]string{
	catalog.CatGateway:   "LLM gateway",
	catalog.CatInference: "inference API",
	catalog.CatCoding:    "coding tool",
	catalog.CatApp:       "app",
	catalog.CatMedia:     "voice, image and video API",
	catalog.CatAgents:    "agent and context tool",
	catalog.CatInfra:     "cloud and data service",
}

// fastIn is the ranking of one region narrowed to one category, or nil when
// fewer than FastestMin services are in it.
func fastIn(s *engine.Snapshot, region string, cat catalog.Category) []engine.Fast {
	var out []engine.Fast

	for _, f := range s.Fastest[region] {
		if f.Service.Category == cat && !f.Service.HideComparisons {
			out = append(out, f)
		}
	}

	if len(out) < FastestMin {
		return nil
	}

	return out
}

// fastRegions is the regions that have a ranking for the category.
func fastRegions(s *engine.Snapshot, cat catalog.Category) []string {
	var out []string

	for _, r := range s.Regions {
		if fastIn(s, r, cat) != nil {
			out = append(out, r)
		}
	}

	return out
}

// FastestReady reports whether a region has enough providers for the ranking
// of LLM APIs. The page, its links and the weekly email all ask here.
func FastestReady(s *engine.Snapshot) bool {
	for _, list := range s.Fastest {
		if len(list) >= FastestMin {
			return true
		}
	}

	return false
}

// fastestURL is the ranking a service of the category appears in, if any.
func fastestURL(s *engine.Snapshot, cat catalog.Category) (url, label string) {
	if cat == catalog.CatLLM {
		if FastestReady(s) {
			return "/fastest-llm-api", "Fastest LLM API right now"
		}

		return "", ""
	}

	if famOn("fastest") && fastestKinds[cat] != "" && len(fastRegions(s, cat)) > 0 {
		return "/fastest/" + string(cat), "Fastest " + fastestKinds[cat] + " right now"
	}

	return "", ""
}

// otherRankings is the rankings beside the one being shown.
func otherRankings(s *engine.Snapshot, shown catalog.Category) []Tab {
	var out []Tab

	for _, c := range catalog.Categories {
		if c == shown {
			continue
		}

		if url, label := fastestURL(s, c); url != "" {
			out = append(out, Tab{Label: label, URL: url})
		}
	}

	return out
}

func (w *Web) fastestPaths(s *engine.Snapshot) []string {
	var out []string

	for _, c := range catalog.Categories {
		if c != catalog.CatLLM && fastestKinds[c] != "" && len(fastRegions(s, c)) > 0 {
			out = append(out, "/fastest/"+string(c))
		}
	}

	return out
}

func (w *Web) fastestIn(ctx *gofr.Context) (any, error) {
	cat := catalog.Category(ctx.PathParam("category"))
	picked := httpx.From(ctx).Query.Get("region")

	// LLM APIs have their ranking already; this is not a second one.
	if cat == catalog.CatLLM {
		return w.moved(ctx, "/fastest-llm-api")
	}

	return w.public(ctx, "fastest|"+string(cat)+"|"+picked, func() (string, *Page, error) {
		path := "/fastest/" + string(cat)
		kind := fastestKinds[cat]

		p := w.page("", "", path)

		regions := fastRegions(p.S, cat)
		if kind == "" || len(regions) == 0 {
			return "", nil, httpx.NotFound("There is no speed ranking for that category right now.")
		}

		region := regions[0]

		for _, r := range regions {
			if r == picked {
				region = r
			}
		}

		// Tabs only for the regions that have this ranking, and only when
		// there is more than one.
		var tabs []Tab

		if len(regions) > 1 {
			for _, r := range regions {
				tabs = append(tabs, Tab{Label: incident.RegionName(r), URL: path + "?region=" + r, On: r == region})
			}
		}

		fast := fastIn(p.S, region, cat)
		heading := "Fastest " + kind + " right now"

		p.Title = titled(heading, "Fastest "+kind)
		p.Desc = fmt.Sprintf("Which %s answers fastest right now? A live Super Intelligence (AI) ranking of %d services by p95 time to first token over the last 15 minutes.", kind, len(fast))
		p.Nav, p.Live, p.LiveURL = "status", true, chosen(tabs, path)
		p.crumbs(Crumb{"Fastest LLM API", "/fastest-llm-api"}, Crumb{cat.Plural(), ""})

		urls, names := make([]string, 0, len(fast)), make([]string, 0, len(fast))
		for _, f := range fast {
			urls, names = append(urls, "/status/"+f.Service.Slug), append(names, f.Service.CallsName())
		}

		p.JSONLD = append(p.JSONLD, JSONLD(itemList(w.BaseURL, heading, urls, names)))
		p.D = map[string]any{
			"Region": region, "RegionTabs": tabs, "Fastest": fast, "FastTop": fast[len(fast)-1].P95 * 11 / 10,
			"Heading": heading, "Others": otherRankings(p.S, cat),
		}

		return "fastest", p, nil
	})
}

// --- uptime by month ---------------------------------------------------------

// reportMonths is the months that have a report, newest first.
func (w *Web) reportMonths(s *engine.Snapshot, now time.Time) []string {
	if w.Reports == nil {
		return nil
	}

	return w.Reports.Months(s, now)
}

// monthDays is the days of data a service needs in a month for the month to
// have its page. A month that is over needs uptimeMinDays. The month in
// progress has its page from the first day of data, for every service with a
// source of ours, and the page says that the month is not over.
func monthDays(rep *Report) int {
	if rep.Complete {
		return uptimeMinDays
	}

	return 1
}

// monthRow is a service's row of a month's report: the same figures the site
// report shows. The row is nil when the month is not a month, has no report,
// or holds fewer than monthDays days of data for the service.
func (w *Web) monthRow(s *engine.Snapshot, v *engine.Service, month string, now time.Time) (*Report, *ReportRow) {
	if w.Reports == nil || !present(v) {
		return nil, nil
	}

	if t, err := time.Parse("2006-01", month); err != nil || t.Format("2006-01") != month {
		return nil, nil
	}

	rep := w.Reports.Get(s, month, now)
	if rep == nil {
		return nil, nil
	}

	for i := range rep.Rows {
		if rep.Rows[i].Slug == v.Def.Slug && rep.Rows[i].Days >= monthDays(rep) && !rep.Rows[i].Few {
			return rep, &rep.Rows[i]
		}
	}

	return rep, nil
}

// monthlyLinks maps the services of a report to their page for that month.
func (w *Web) monthlyLinks(s *engine.Snapshot, rep *Report) map[string]string {
	out := map[string]string{}

	if rep == nil || !famOn("uptime") {
		return out
	}

	for _, row := range rep.Rows {
		if v := s.Service(row.Slug); row.Days >= monthDays(rep) && !row.Few && present(v) && v.Def.Slug == row.Slug {
			out[row.Slug] = "/uptime/" + row.Slug + "/" + rep.Month
		}
	}

	return out
}

func (w *Web) uptimePaths(s *engine.Snapshot) []string {
	var out []string

	now := w.Now().UTC()

	for _, m := range w.reportMonths(s, now) {
		links := w.monthlyLinks(s, w.Reports.Get(s, m, now))

		for _, slug := range sortedKeys(links) {
			out = append(out, links[slug])
		}
	}

	return out
}

// problemDays is the days of a month with a problem, the lowest first: a day
// on which a check of ours failed, or whose status is not operational. The
// second kind can read 100.00%, so the list is not one of days below it.
func problemDays(days []engine.Day) []engine.Day {
	var low []engine.Day

	for _, d := range days {
		if d.Uptime < 1 || d.Failed > 0 || d.Status.Bad() {
			low = append(low, d)
		}
	}

	sort.SliceStable(low, func(i, j int) bool { return low[i].Uptime < low[j].Uptime })

	return low
}

// onAverage opens a sentence on a month's figure, which is the mean of its
// days and not the share of all checks: "on an average day the server".
func onAverage(days int, who string) string {
	if days < 2 {
		return who
	}

	return "on an average day " + who
}

func (w *Web) uptimeMonth(ctx *gofr.Context) (any, error) {
	slug, month := ctx.PathParam("slug"), ctx.PathParam("month")

	v, main := w.subject(slug)
	if v == nil {
		return w.fail(ctx, w.unknown(slug))
	}

	if _, row := w.monthRow(w.Engine.Snapshot().Public(), v, month, w.Now().UTC()); row != nil && main != slug {
		return w.moved(ctx, "/uptime/"+main+"/"+month)
	}

	return w.public(ctx, "uptime|"+slug+"|"+month, func() (string, *Page, error) {
		path := "/uptime/" + main + "/" + month
		p := w.page("", "", path)

		v := p.S.Service(main)

		rep, row := w.monthRow(p.S, v, month, p.Now)
		if row == nil && noSource(v) {
			return "", nil, w.unknown(slug)
		}

		if row == nil {
			return "", nil, httpx.NotFound("We do not have enough days of data for " + v.Def.Name + " in that month.")
		}

		p.NoIndex = !rep.hasFigure(main)

		start, _ := time.Parse("2006-01", month)
		end := start.AddDate(0, 1, 0)
		name, label := v.Def.Name, rep.Label()
		if !rep.Complete {
			label += " so far"
		}

		var days []engine.Day

		for _, d := range v.Days {
			if d.Date.Before(start) || !d.Date.Before(end) || !d.Measured {
				continue
			}

			days = append(days, d)
		}

		low := problemDays(days)

		var incs []*incident.Incident

		for _, inc := range p.S.Incidents {
			if at := inc.CountStart(); inc.ServiceID == v.Def.ID && !at.Before(start) && at.Before(end) {
				incs = append(incs, inc)
			}
		}

		incidents := "no incidents"
		if row.Incidents > 0 {
			incidents = fmt.Sprintf("%d %s", row.Incidents, plural(row.Incidents, "incident", "incidents"))
		} else if row.Minor > 0 {
			incidents = Count(row.Minor, "minor incident", "minor incidents")
		}

		links := w.familyLinks(p.S, v, p.Now)

		var others []Tab

		for _, m := range links.Months {
			m.On = m.URL == path
			others = append(others, m)
		}

		closing, tail := followed(v)

		// A month of checks that the API server answers is not uptime: the
		// page says what was checked, and that no model was run.
		what, variable, who := "uptime", "uptime", name
		if row.Reach || row.Source == "Our checks" {
			what, variable = "API endpoint checks", "API endpoint answered"
			who = "the " + name + " API server"
			p.Title = titled(name+" API endpoint checks, "+label, name+" API endpoint, "+label, name+" API endpoint, "+start.Format("Jan 2006"))
			p.Desc = fmt.Sprintf("%s API endpoint in %s: %s answered %s of our checks over %s, %s. %s",
				name, label, onAverage(row.Days, "the server"), engine.Pct(row.Uptime), DaySpan(row.Days), incidents, reachNote)
		} else {
			p.Title = titled(name+" uptime report, "+label, name+" uptime, "+label, name+" uptime, "+start.Format("Jan 2006"))
			p.Desc = fmt.Sprintf("%s uptime in %s: %s over %s, %s. %s, day by day.",
				name, label, engine.Pct(row.Uptime), DaySpan(row.Days), incidents, tail)
		}

		// The page says this too; a search result has no room for it.
		about := p.Desc
		if row.Unread >= time.Minute {
			about += " No readings for " + incident.Human(row.Unread) + " of the month." + unreadSince(rep.UnreadSince)
		}

		p.share(v.Def.Slug, shareAlt(v), v.Status)
		p.Nav = "reports"
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)}, Crumb{name, "/status/" + v.Def.Slug}, Crumb{strings.ToUpper(what[:1]) + what[1:] + ", " + label, ""})
		p.JSONLD = append(p.JSONLD, JSONLD(map[string]any{
			"@context": "https://schema.org", "@type": "Dataset",
			"name":        name + " " + what + ", " + label,
			"description": about, "url": p.Canonical, "temporalCoverage": month, "creator": creator(w.BaseURL),
			"variableMeasured":    []string{variable, "incident count", "downtime"},
			"isAccessibleForFree": true,
		}))

		p.D = map[string]any{
			"V": v, "R": rep, "Row": row, "Label": label, "Month": rep.Label(), "Days": days, "Low": low, "Incidents": incs,
			"Months": others, "Links": links, "ReportURL": "/reports/" + month, "Closing": closing,
			"Reach": what != "uptime", "Who": capital(onAverage(row.Days, who)),
		}

		return "uptime", p, nil
	})
}

// --- alternatives ------------------------------------------------------------

// AltRow is one alternative to a service, with what we measured for both.
type AltRow struct {
	V       *engine.Service
	Uptime  float64
	Span    string // what the uptime figure covers: "61 days", "24 hours"
	Line    string // where its figure is of other days than the subject's
	Compare string // the side-by-side page
}

// longUptime is the longest uptime figure we hold for a service and the span
// it covers.
func longUptime(v *engine.Service) (float64, string) {
	if v.Has90d {
		return v.Uptime90d, DaySpan(FigureDays(v.Days))
	}

	return v.Uptime24h, "24 hours"
}

// measured reports whether a service has figures of ours that may be set
// beside another's. A figure of checks that the API server answers is not
// uptime (reachOnly), so it is set beside nothing.
func measured(v *engine.Service) bool {
	return present(v) && v.HasM && v.HasUptime && !reachOnly(v) && !v.Def.HideComparisons
}

// ranked reports whether a service may be put beside another on this
// instance: it has figures of ours, and CompareMinDays days of them.
func (w *Web) ranked(v *engine.Service) bool {
	// A gateway's answer is not the one of the product's own address.
	if e := v.Def.Excludes(); e != nil && e.Called && v.MeasuredVia != "" {
		return false
	}

	return measured(v) && FigureDays(v.Days) >= w.CompareMinDays
}

// compared is a service as it stands beside another: by our calls. Where the
// official page is of another product than the one we call (the Gemini app,
// not the Gemini API), it is the one we call, with nothing of that page.
func compared(v *engine.Service) *engine.Service {
	if e := v.Def.Excludes(); e != nil && e.Called {
		return byCalls(v, e)
	}

	return v
}

// comparedName is what compared calls it.
func comparedName(v *engine.Service) string { return compared(v).Def.Name }

// compareURL spells a comparison the way the sitemap does: in catalog order.
func compareURL(s *engine.Snapshot, a, b *engine.Service) string {
	for _, v := range s.Services {
		switch v.Def.Slug {
		case a.Def.Slug:
			return "/compare/" + a.Def.Slug + "-vs-" + b.Def.Slug
		case b.Def.Slug:
			return "/compare/" + b.Def.Slug + "-vs-" + a.Def.Slug
		}
	}

	return ""
}

// alternativesOf ranks the other services of v's category that may be
// ranked, by uptime, then by speed. ok is false when v may not be ranked
// (see ranked) or has too few peers that may.
func (w *Web) alternativesOf(s *engine.Snapshot, v *engine.Service) ([]AltRow, bool) {
	if !w.ranked(v) {
		return nil, false
	}

	_, ownSpan := longUptime(v)

	var out []AltRow

	for _, o := range s.Services {
		if o.Def.Slug == v.Def.Slug || o.Def.Category != v.Def.Category || !w.ranked(o) {
			continue
		}

		up, span := longUptime(o)
		r := AltRow{V: compared(o), Uptime: up, Span: span, Compare: compareURL(s, v, o)}

		// The figures say it all, except where they are of other days than v's.
		if span != ownSpan {
			r.Line = fmt.Sprintf("Its figure covers %s; that of %s covers %s.", span, comparedName(v), ownSpan)
		}

		out = append(out, r)
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]

		switch {
		case a.Uptime != b.Uptime:
			return a.Uptime > b.Uptime
		case (a.V.P95Hour > 0) != (b.V.P95Hour > 0):
			return a.V.P95Hour > 0
		}

		return a.V.P95Hour < b.V.P95Hour
	})

	return out, len(out) >= alternativesMin
}

func (w *Web) alternativePaths(s *engine.Snapshot) []string {
	var out []string

	for _, v := range s.Services {
		if _, ok := w.alternativesOf(s, v); ok {
			out = append(out, "/alternatives/"+v.Def.Slug)
		}
	}

	return out
}

func (w *Web) alternatives(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")

	v, main := w.subject(slug)
	if v == nil {
		return w.fail(ctx, w.unknown(slug))
	}

	if _, ok := w.alternativesOf(w.Engine.Snapshot().Public(), v); ok && main != slug {
		return w.moved(ctx, "/alternatives/"+main)
	}

	return w.public(ctx, "alternatives|"+slug, func() (string, *Page, error) {
		path := "/alternatives/" + main
		p := w.page("", "", path)

		v := p.S.Service(main)

		rows, ok := w.alternativesOf(p.S, v)
		if !ok {
			return "", nil, httpx.NotFound("We have no measured alternatives to " + v.Def.Name + " to show.")
		}

		name := comparedName(v)
		own, span := longUptime(v)

		p.Title = titled(name+" alternatives by "+figureWord(v)+" and speed", name+" alternatives")
		p.Desc = fmt.Sprintf("%s to %s, ranked by the %s and speed of our own checks. Independent Super Intelligence (AI) data, not vendor claims.",
			Count(len(rows), "alternative", "alternatives"), theName(name), figureWord(v))
		// The picture of a service has the status of its official page, which
		// may be of another product than the one ranked here.
		if compared(v) == v {
			p.share(v.Def.Slug, shareAlt(v), v.Status)
		}

		p.Nav, p.Live, p.LiveURL = "tools", true, path
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)}, Crumb{name, "/status/" + v.Def.Slug}, Crumb{"Alternatives", ""})

		urls, names := make([]string, 0, len(rows)), make([]string, 0, len(rows))
		for _, r := range rows {
			urls, names = append(urls, "/status/"+r.V.Def.Slug), append(names, comparedName(r.V))
		}

		p.JSONLD = append(p.JSONLD, JSONLD(itemList(w.BaseURL, name+" alternatives", urls, names)))
		p.D = map[string]any{
			"V": compared(v), "Page": v, "Rows": rows, "Own": own, "Span": span, "Links": w.familyLinks(p.S, v, p.Now),
		}

		return "alternatives", p, nil
	})
}
