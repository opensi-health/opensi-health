package web

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// seoSite is site with a history behind it: 60 days of daily and 30 days of
// hourly rollups for every monitor that ran (Cohere is left with its two
// hours), three resolved incidents for OpenAI, and still no database.
func seoSite(t *testing.T) (*Web, time.Time) {
	t.Helper()

	return seoSiteFrom(t, fixture{})
}

// seoSiteFrom is seoSite on a changed fixture.
func seoSiteFrom(t *testing.T, f fixture) (*Web, time.Time) {
	t.Helper()

	w, now := siteFrom(t, f)
	cat := w.Config.Get().Catalog
	h := w.Engine.History()
	today := now.Truncate(24 * time.Hour)
	hour := now.Truncate(time.Hour)

	for _, m := range cat.Monitors {
		if m.Service == "cohere" {
			continue
		}

		recent := h.Span(m.ID, engine.Grain1h, now.Add(-3*time.Hour), now.Add(time.Hour))
		if len(recent) == 0 {
			continue
		}

		last := recent[len(recent)-1]

		for d := 1; d <= 60; d++ {
			b := engine.Bucket{At: today.AddDate(0, 0, -d), N: 288, OK: 288, P50: last.P50, P95: last.P95, T50: last.T50, T95: last.T95, T99: last.T99}
			if m.Service == "openai" && b.At.Equal(time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC)) {
				b.OK = 259
			}

			h.Load(m.ID, engine.Grain1d, b)
		}

		for i := 3; i <= 30*24; i++ {
			swing := uint32(i % 7 * 9)
			h.Load(m.ID, engine.Grain1h, engine.Bucket{
				At: hour.Add(-time.Duration(i) * time.Hour), N: 12, OK: 12,
				P50: last.P50 + swing, P95: last.P95 + 2*swing, T50: last.T50 + swing, T95: last.T95 + 2*swing, T99: last.T99 + 2*swing,
			})
		}
	}

	var list []incident.Incident
	for _, inc := range w.Engine.Snapshot().Incidents {
		list = append(list, *inc)
	}

	openai := cat.Service("openai")
	past := func(id uint64, start time.Time, d time.Duration, sev status.Status, lead time.Duration) incident.Incident {
		inc := incident.Incident{
			ID: id, ServiceID: openai.ID, Service: openai.Slug, ServiceName: openai.Name, Severity: sev, Current: status.Operational,
			StartedAt: start, ResolvedAt: start.Add(d), Summary: "Elevated errors on the API.",
		}
		if lead > 0 {
			inc.OfficialStartedAt = start.Add(lead)
		}

		return inc
	}

	list = append(list,
		past(9001, time.Date(2026, 9, 12, 8, 0, 0, 0, time.UTC), 95*time.Minute, status.Major, 12*time.Minute),
		past(9002, time.Date(2026, 9, 27, 21, 10, 0, 0, time.UTC), 20*time.Minute, status.Degraded, 0),
		past(9003, time.Date(2026, 8, 19, 3, 0, 0, 0, time.UTC), 45*time.Minute, status.Partial, 0),
	)

	w.Engine.LoadIncidents(list)
	w.Engine.Build(now)

	return w, now
}

// rebuild takes a new snapshot after the catalog was changed under the site,
// and forgets the pages rendered from the old one.
func rebuild(w *Web, now time.Time) {
	w.Engine.Invalidate()
	w.Engine.Build(now)

	w.mu.Lock()
	w.cache = map[string]cached{}
	w.mu.Unlock()
}

// hide marks a provider as one whose terms forbid published comparisons.
func hide(w *Web, now time.Time, slug string) {
	w.Config.Get().Catalog.Service(slug).HideComparisons = true
	rebuild(w, now)
}

// fetch renders a site path through the handler Register gives it.
func fetch(t *testing.T, w *Web, path string) out {
	t.Helper()

	h, params := route(w, path)
	if h == nil {
		t.Fatalf("%s: no route", path)
	}

	return do(t, h, in{path: params})
}

// page is fetch for a page that must be there.
func page(t *testing.T, w *Web, path string) string {
	t.Helper()

	res := fetch(t, w, path)
	if res.code != 200 {
		t.Fatalf("%s answers %d: %.200s", path, res.code, visible(res.body))
	}

	if s := leaks(res.body); s != "" {
		t.Errorf("%s shows %q", path, s)
	}

	return res.body
}

// gone asserts the styled 404: never a 500, never an empty shell.
func gone(t *testing.T, w *Web, path string) {
	t.Helper()

	res := fetch(t, w, path)
	if res.code != 404 || !strings.Contains(res.body, "That page isn’t here") || !strings.Contains(res.body, `content="noindex"`) {
		t.Errorf("%s: %d, want the styled 404: %.120s", path, res.code, visible(res.body))
	}
}

func h1(body string) string {
	return strings.Join(strings.Fields(visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`))), " ")
}

// ld is the JSON-LD documents of a page by @type; one that does not parse
// fails the test.
func ld(t *testing.T, path, body string) map[string]map[string]any {
	t.Helper()

	docs := map[string]map[string]any{}

	for _, m := range regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`).FindAllStringSubmatch(body, -1) {
		var doc map[string]any
		if err := json.Unmarshal([]byte(m[1]), &doc); err != nil {
			t.Fatalf("%s: JSON-LD does not parse: %v: %.80s", path, err, m[1])
		}

		kind, _ := doc["@type"].(string)
		docs[kind] = doc
	}

	return docs
}

func hrefs(body string) map[string]bool {
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`href="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		out[m[1]] = true
	}

	return out
}

func familyPaths(w *Web, prefix string) []string {
	var out []string

	for _, p := range w.SitemapPaths(w.Engine.Snapshot().Public()) {
		if strings.HasPrefix(p, prefix) {
			out = append(out, p)
		}
	}

	return out
}

var figure = regexp.MustCompile(`\b[1-9][0-9,]* ms\b|\b[0-9]+\.[0-9]{2}%`)

func TestOutagesPage(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	body := page(t, w, "/outages/openai")
	text := strings.Join(strings.Fields(visible(body)), " ")

	if got := h1(body); got != "OpenAI outages" {
		t.Errorf("h1 = %q", got)
	}

	for _, want := range []string{
		"3 incidents", "6 days", "1 h 35 min", "12 min before official", "12 Sep", "27 Sep 2026", "19 Aug",
		"September 2026", "August 2026", "Major outage", "Is the OpenAI API down today?",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("/outages/openai does not say %q", want)
		}
	}

	links := hrefs(body)
	for _, want := range []string{"/incidents/9001", "/incidents/9002", "/incidents/9003", "/status/openai", "/is-openai-down", "/uptime/openai/2026-09", "/incidents"} {
		if !links[want] {
			t.Errorf("/outages/openai does not link to %s", want)
		}
	}

	docs := ld(t, "/outages/openai", body)
	if docs["BreadcrumbList"] == nil || docs["FAQPage"] == nil {
		t.Errorf("JSON-LD types: %v", sortedKeys(docs))
	}

	if qs, _ := docs["FAQPage"]["mainEntity"].([]any); len(qs) != 3 {
		t.Errorf("the FAQ has %d questions, want 3", len(qs))
	}

	// A service with a history and no incident says so, with the span it is
	// true for, and never shows a count of zero.
	body = page(t, w, "/outages/groq")
	text = strings.Join(strings.Fields(visible(body)), " ")

	if !regexp.MustCompile(`No incidents? in the 61 days`).MatchString(text) {
		t.Errorf("/outages/groq does not say there was none in 61 days: %.300s", text)
	}

	if regexp.MustCompile(`\b0 incidents\b`).MatchString(text) {
		t.Errorf("/outages/groq shows a zero")
	}

	// Two hours of data and no incident: nothing honest to say.
	gone(t, w, "/outages/cohere")
	gone(t, w, "/outages/nope")

	// The incident alone is enough: Anthropic has one in the plain fixture.
	plain, _ := site(t)
	if !strings.Contains(page(t, plain, "/outages/anthropic"), "1 incident") {
		t.Errorf("/outages/anthropic does not count its incident")
	}

	gone(t, plain, "/outages/openai")
}

func TestLatencyPage(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)

	body := page(t, w, "/latency/openai")
	text := strings.Join(strings.Fields(visible(body)), " ")

	if got := h1(body); got != "OpenAI API latency and performance" {
		t.Errorf("h1 = %q", got)
	}

	for _, want := range []string{"speed", "response time", "Time to first token", "Total response time", "p50", "p95", "GPT-6 Luna", "GPT-6 Astra", "via OpenRouter", "Last 24 hours", "Last 7 days", "Last 30 days", "Median of the 16 LLM APIs"} {
		if !strings.Contains(text, want) {
			t.Errorf("/latency/openai does not say %q", want)
		}
	}

	// One row per probed model, four figures each, none of them zero.
	rows := regexp.MustCompile(`(?s)<tr data-model="[^"]*">(.*?)</tr>`).FindAllStringSubmatch(body, -1)
	if len(rows) != len(w.Engine.Snapshot().Public().Service("openai").Models) {
		t.Fatalf("%d model rows, want %d", len(rows), len(w.Engine.Snapshot().Public().Service("openai").Models))
	}

	for _, r := range rows {
		if n := len(regexp.MustCompile(`\b[1-9][0-9,]* ms\b`).FindAllString(visible(r[1]), -1)); n != 4 {
			t.Errorf("a model row has %d figures, want 4: %s", n, strings.Join(strings.Fields(visible(r[1])), " "))
		}
	}

	if n := strings.Count(body, `data-chart="`); n != 3 {
		t.Errorf("%d charts, want one for each of the three ranges", n)
	}

	if strings.Contains(body, "<script>") && strings.Count(body, "<script>") != strings.Count(page(t, w, "/about"), "<script>") {
		t.Errorf("the latency page carries an inline script of its own")
	}

	docs := ld(t, "/latency/openai", body)
	if docs["BreadcrumbList"] == nil || docs["Dataset"] == nil {
		t.Errorf("JSON-LD types: %v", sortedKeys(docs))
	}

	links := hrefs(body)
	for _, want := range []string{"/status/openai", "/fastest-llm-api", "/alternatives/openai", "/methodology", "/status/openai/" + w.Engine.Snapshot().Public().Service("openai").Models[0].Slug} {
		if !links[want] {
			t.Errorf("/latency/openai does not link to %s", want)
		}
	}

	// No first-token measurements, no page: a gateway read from its status
	// page, a service checked by endpoint only.
	gone(t, w, "/latency/cloudflare-ai-gateway")
	gone(t, w, "/latency/cursor")
	gone(t, w, "/latency/nope")

	// A provider that forbids published comparisons keeps its own figures and
	// is set beside nobody.
	hide(w, now, "openai")

	if body := page(t, w, "/latency/openai"); strings.Contains(body, "Median of") || hrefs(body)["/alternatives/openai"] {
		t.Errorf("a provider with HideComparisons is compared on its latency page")
	}

	if strings.Contains(page(t, w, "/latency/groq"), "Median of the 16") {
		t.Errorf("the category median still counts a provider with HideComparisons")
	}
}

func TestFastestInACategory(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)

	// The catalog measures one gateway and one inference platform by first
	// token: no ranking of one.
	gone(t, w, "/fastest/inference")
	gone(t, w, "/fastest/gateway")
	gone(t, w, "/fastest/nope")

	if got := familyPaths(w, "/fastest/"); len(got) != 0 {
		t.Errorf("the sitemap lists %v", got)
	}

	if hrefs(page(t, w, "/fastest-llm-api"))["/fastest/inference"] {
		t.Errorf("/fastest-llm-api links to a ranking that does not exist")
	}

	// LLM APIs have their page already; this is not a second one.
	if res := fetch(t, w, "/fastest/llm-api"); res.ex.ResponseHeader("Location") != "/fastest-llm-api" {
		t.Errorf("/fastest/llm-api: Location %q", res.ex.ResponseHeader("Location"))
	}

	c := w.Config.Get().Catalog
	for _, slug := range []string{"groq", "cerebras", "fireworks"} {
		c.Service(slug).Category = catalog.CatInference
	}

	rebuild(w, now)

	body := page(t, w, "/fastest/inference")
	if got := h1(body); got != "Fastest inference API right now" {
		t.Errorf("h1 = %q", got)
	}

	text := visible(body)
	order := []int{strings.Index(text, "Cerebras"), strings.Index(text, "Groq"), strings.Index(text, "Fireworks AI"), strings.Index(text, "Hugging Face")}

	for i, at := range order {
		if at < 0 || (i > 0 && at < order[i-1] && i < 2) {
			t.Errorf("the ranking is missing a service or is out of order: %v", order)
		}
	}

	if strings.Contains(text, "OpenAI") || strings.Contains(text, "Anthropic") {
		t.Errorf("/fastest/inference lists a service of another category")
	}

	if n := len(regexp.MustCompile(`\b[1-9][0-9,]* ms\b`).FindAllString(text, -1)); n != 4 {
		t.Errorf("%d figures in the ranking, want 4", n)
	}

	docs := ld(t, "/fastest/inference", body)
	if docs["BreadcrumbList"] == nil || docs["ItemList"] == nil {
		t.Errorf("JSON-LD types: %v", sortedKeys(docs))
	}

	// One region measured: no region tabs.
	if strings.Contains(body, `aria-label="Region"`) {
		t.Errorf("region tabs with one region")
	}

	if got := familyPaths(w, "/fastest/"); len(got) != 1 || got[0] != "/fastest/inference" {
		t.Errorf("the sitemap lists %v", got)
	}

	if !hrefs(page(t, w, "/fastest-llm-api"))["/fastest/inference"] || !hrefs(body)["/fastest-llm-api"] {
		t.Errorf("/fastest-llm-api and /fastest/inference do not link to each other")
	}

	// A provider that forbids comparisons leaves the ranking; three remain.
	hide(w, now, "groq")

	if strings.Contains(visible(page(t, w, "/fastest/inference")), "Groq") {
		t.Errorf("a provider with HideComparisons is ranked")
	}

	hide(w, now, "cerebras")
	gone(t, w, "/fastest/inference")
}

func TestUptimeMonthPage(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)
	s := w.Engine.Snapshot().Public()

	body := page(t, w, "/uptime/openai/2026-09")
	text := strings.Join(strings.Fields(visible(body)), " ")

	if got := h1(body); got != "OpenAI uptime, September 2026" {
		t.Errorf("h1 = %q", got)
	}

	// The figures are the site report's own.
	var row *ReportRow

	rep := w.Reports.Get(s, "2026-09", now)
	for i := range rep.Rows {
		if rep.Rows[i].Slug == "openai" {
			row = &rep.Rows[i]
		}
	}

	if row == nil || row.Days != 30 || row.Uptime >= 1 || row.Incidents != 2 {
		t.Fatalf("the fixture's September row for OpenAI is %+v", row)
	}

	for _, want := range []string{engine.Pct(row.Uptime), "30 days", "2 incidents", "1 h 55 min", "12 Sep", "Major outage", "12 min before official"} {
		if !strings.Contains(text, want) {
			t.Errorf("/uptime/openai/2026-09 does not say %q", want)
		}
	}

	if n := strings.Count(body, `data-day="2026-09-`); n != 30 {
		t.Errorf("%d day bars, want 30", n)
	}

	links := hrefs(body)
	for _, want := range []string{"/status/openai", "/reports/2026-09", "/uptime/openai/2026-08", "/incidents/9001", "/incidents/9002", "/outages/openai"} {
		if !links[want] {
			t.Errorf("/uptime/openai/2026-09 does not link to %s", want)
		}
	}

	// The month in progress is linked with the others; August's incident is
	// not September's.
	if links["/incidents/9003"] || !links["/uptime/openai/2026-10"] {
		t.Errorf("the September page links to August's incident, or not to the month in progress")
	}

	docs := ld(t, "/uptime/openai/2026-09", body)
	if docs["BreadcrumbList"] == nil || docs["Dataset"] == nil || docs["Dataset"]["temporalCoverage"] != "2026-09" {
		t.Errorf("JSON-LD: %v", docs["Dataset"])
	}

	// A month with no incident says so in words.
	if text := visible(page(t, w, "/uptime/groq/2026-09")); !strings.Contains(text, "No incidents") || regexp.MustCompile(`\b0 incidents\b`).MatchString(text) {
		t.Errorf("/uptime/groq/2026-09 does not say there were no incidents")
	}

	// Four days of October are October so far (see
	// TestTheCurrentMonthHasAPageForEveryMeasuredService); two hours of
	// Cohere in a month that is over, and months that are not months, are
	// not a page.
	for _, path := range []string{"/uptime/cohere/2026-09", "/uptime/openai/2026-13", "/uptime/openai/september", "/uptime/openai/2026-9", "/uptime/nope/2026-09", "/uptime/openai/2025-01"} {
		gone(t, w, path)
	}
}

func TestAlternativesPage(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)

	body := page(t, w, "/alternatives/openai")
	text := strings.Join(strings.Fields(visible(body)), " ")

	if got := h1(body); got != "OpenAI alternatives" {
		t.Errorf("h1 = %q", got)
	}

	rows := regexp.MustCompile(`(?s)<li data-alt="([^"]*)">(.*?)</li>`).FindAllStringSubmatch(body, -1)
	if len(rows) != 15 {
		t.Fatalf("%d alternatives, want the 15 other measured LLM APIs", len(rows))
	}

	// What they are measured against stands above them, once.
	if !regexp.MustCompile(`OpenAI, for reference Operational Uptime · [0-9]+ days? [0-9]+\.[0-9]{2}%`).MatchString(text) {
		t.Errorf("OpenAI's own figure is not above the list: %.400q", text)
	}

	links := hrefs(body)
	last := 2.0

	for _, r := range rows {
		slug, row := r[1], strings.Join(strings.Fields(visible(r[2])), " ")

		v := w.Engine.Snapshot().Public().Service(slug)
		if v == nil || v.Def.Category != catalog.CatLLM || slug == "openai" {
			t.Errorf("%s is listed as an alternative to OpenAI", slug)

			continue
		}

		if !regexp.MustCompile(`[0-9]+\.[0-9]{2}% uptime`).MatchString(row) || v.P95Hour > 0 && !regexp.MustCompile(`[0-9] m?s p95 first token`).MatchString(row) {
			t.Errorf("%s: its figures are not there, each with its name: %q", slug, row)
		}

		if !links["/status/"+slug] || !(links["/compare/openai-vs-"+slug] || links["/compare/"+slug+"-vs-openai"]) {
			t.Errorf("%s: no link to its status page or to the comparison", slug)
		}

		up, _ := longUptime(v)
		if up > last {
			t.Errorf("%s (%v) is ranked below a service with lower uptime (%v)", slug, up, last)
		}

		last = up
	}

	// Every comparison link is one the sitemap lists: no second spelling.
	listed := map[string]bool{}
	for _, p := range familyPaths(w, "/compare/") {
		listed[p] = true
	}

	for l := range links {
		if strings.HasPrefix(l, "/compare/") && !listed[l] {
			t.Errorf("/alternatives/openai links to %s, which the sitemap does not list", l)
		}
	}

	for _, want := range []string{"our measurements", "not claims"} {
		if !strings.Contains(text, want) {
			t.Errorf("/alternatives/openai does not say %q", want)
		}
	}

	docs := ld(t, "/alternatives/openai", body)
	if docs["BreadcrumbList"] == nil || docs["ItemList"] == nil {
		t.Errorf("JSON-LD types: %v", sortedKeys(docs))
	}

	// Not measured by us, or too few measured peers: no page.
	gone(t, w, "/alternatives/github-copilot")
	gone(t, w, "/alternatives/openrouter")
	gone(t, w, "/alternatives/nope")

	hide(w, now, "mistral")
	gone(t, w, "/alternatives/mistral")

	body = page(t, w, "/alternatives/openai")
	if strings.Contains(body, "Mistral") || strings.Contains(body, `data-alt="mistral"`) {
		t.Errorf("a provider with HideComparisons is offered as an alternative")
	}

	for _, p := range familyPaths(w, "/alternatives/") {
		if p == "/alternatives/mistral" {
			t.Errorf("the sitemap lists %s", p)
		}
	}

	if hrefs(page(t, w, "/status/mistral"))["/alternatives/mistral"] {
		t.Errorf("/status/mistral links to an alternatives page that does not exist")
	}
}

// Every page of every family: a title by the title rule, a description by the
// two-term rule, a heading, its own canonical URL, share tags, JSON-LD that
// parses, and none of the first four shared with another page.
func TestEveryFamilyPageHasItsOwnHead(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	names := thirdParty(w)

	want := map[string]string{"/outages/": "FAQPage", "/latency/": "Dataset", "/uptime/": "Dataset", "/alternatives/": "ItemList"}
	seen := map[string]map[string]string{"title": {}, "description": {}, "h1": {}, "canonical": {}}
	count := map[string]int{}
	official := 0

	for _, path := range w.pagePaths(w.Engine.Snapshot().Public()) {
		prefix := ""

		for p := range want {
			if strings.HasPrefix(path, p) {
				prefix = p
			}
		}

		if prefix == "" {
			continue
		}

		count[prefix]++

		body := page(t, w, path)
		head := map[string]string{
			"title":       meta(body, `<title>([^<]*)</title>`),
			"description": meta(body, `<meta name="description" content="([^"]*)">`),
			"h1":          h1(body),
			"canonical":   meta(body, `<link rel="canonical" href="([^"]*)">`),
		}

		// A page that is not offered to a search engine states no canonical.
		if strings.Contains(body, `name="robots" content="noindex"`) {
			head["canonical"] = "https://opensi.health" + path
		}

		for k, v := range head {
			if v == "" {
				t.Errorf("%s: no %s", path, k)
			}

			if other, ok := seen[k][v]; ok {
				t.Errorf("%s and %s share the %s %q", path, other, k, v)
			}

			seen[k][v] = path
		}

		title, desc := head["title"], head["description"]

		if !titleNamesTheProduct(title) || !strings.Contains(title, "OpenSI") {
			t.Errorf("%s: title %q", path, title)
		}

		if own := ownWords(title, names); wordAI.MatchString(own) || bareSI.MatchString(own) {
			t.Errorf("%s: the title uses AI or SI as a word of ours: %q", path, title)
		}

		if !wordAI.MatchString(desc) || wording.Count(desc) == 0 || utf8.RuneCountInString(desc) > 160 {
			t.Errorf("%s: description of %d characters: %q", path, utf8.RuneCountInString(desc), desc)
		}

		if len(wordAI.FindAllString(ownWords(desc, names), -1)) != 1 {
			t.Errorf("%s: the description says AI more than once: %q", path, desc)
		}

		if head["canonical"] != "https://opensi.health"+path {
			t.Errorf("%s: canonical %q", path, head["canonical"])
		}

		for name, pattern := range map[string]string{
			"og:title": `<meta property="og:title" content="([^"]*)">`, "twitter:title": `<meta name="twitter:title" content="([^"]*)">`,
		} {
			if got := meta(body, pattern); got == "" || !strings.HasPrefix(title, got+" · OpenSI") {
				t.Errorf("%s: %s is %q", path, name, got)
			}
		}

		if got := meta(body, `<meta property="og:url" content="([^"]*)">`); got != head["canonical"] {
			t.Errorf("%s: og:url is %q", path, got)
		}

		if !strings.Contains(body, `<meta name="twitter:card" content="summary_large_image">`) || meta(body, `<meta property="og:image" content="([^"]*)">`) == "" {
			t.Errorf("%s: no share card", path)
		}

		docs := ld(t, path, body)
		if docs["BreadcrumbList"] == nil || docs[want[prefix]] == nil {
			t.Errorf("%s: JSON-LD types %v, want BreadcrumbList and %s", path, sortedKeys(docs), want[prefix])
		}

		// A page has a measured figure, except the outage history of a
		// provider we know through its official page: that one has none.
		if v := w.Engine.Snapshot().Public().Service(path[strings.LastIndex(path, "/")+1:]); prefix == "/outages/" && present(v) && unmeasured(v) {
			official++

			if f := figure.FindString(visible(body)); f != "" {
				t.Errorf("%s: shows the figure %q for a provider we do not measure", path, f)
			}
		} else if !figure.MatchString(visible(body)) {
			t.Errorf("%s: no measured figure on the page", path)
		}

		// Another provider's name stays out of the head of a page that is
		// not about it.
		if !strings.Contains(path, "openai") && strings.Contains(title+desc+head["h1"], "OpenAI") {
			t.Errorf("%s names OpenAI in its head", path)
		}

		if strings.Contains(strings.ToLower(visible(body)), "calm") {
			t.Errorf("%s uses the word calm", path)
		}
	}

	for prefix := range want {
		if count[prefix] < 5 {
			t.Errorf("only %d pages under %s were checked", count[prefix], prefix)
		}
	}

	if official == 0 {
		t.Errorf("no outage history of a provider known through its official page was checked")
	}

	t.Logf("pages checked by family: %v", count)
}

func TestFamilyPagesAreInTheSitemapOnceAndAliasesNever(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	n := map[string]int{}
	for _, p := range w.SitemapPaths(s) {
		n[p]++
	}

	for _, want := range []string{"/outages/openai", "/outages/anthropic", "/latency/openai", "/latency/openrouter", "/uptime/openai/2026-09", "/uptime/openai/2026-08", "/alternatives/openai"} {
		if n[want] != 1 {
			t.Errorf("the sitemap lists %s %d times", want, n[want])
		}
	}

	// A service we only load the website of has no uptime figure, so it has
	// no page that ranks alternatives by uptime: not the one that has
	// nothing else, and not the one that stands on its official page.
	if site := s.Service("midjourney"); site == nil || site.WebsiteCheck == status.NoData || site.Status != status.NoData {
		t.Fatalf("the fixture's Midjourney is not a service with a website check and no status: the next line proves nothing")
	}

	if cursor := s.Service("cursor"); cursor == nil || cursor.WebsiteCheck == status.NoData || cursor.Source != engine.SourceOfficial {
		t.Fatalf("the fixture's Cursor does not stand on its official page beside a website check: the next line proves nothing")
	}

	for _, slug := range []string{"midjourney", "cursor"} {
		if n["/alternatives/"+slug] != 0 {
			t.Errorf("the sitemap lists /alternatives/%s, a ranking by uptime for a website check", slug)
		}
	}

	for _, not := range []string{"/outages/cohere", "/outages/groq", "/latency/chatgpt", "/latency/cloudflare-ai-gateway", "/outages/chatgpt", "/uptime/cohere/2026-09", "/alternatives/chatgpt", "/alternatives/github-copilot", "/fastest/llm-api", "/fastest/gateway"} {
		if n[not] != 0 {
			t.Errorf("the sitemap lists %s, which has no page to offer", not)
		}
	}

	for p, c := range n {
		if c != 1 {
			t.Errorf("the sitemap lists %s %d times", p, c)
		}

		seg := strings.Split(strings.Trim(p, "/"), "/")
		if len(seg) < 2 || (seg[0] != "outages" && seg[0] != "latency" && seg[0] != "uptime" && seg[0] != "alternatives") {
			continue
		}

		if v := s.Service(seg[1]); v == nil || v.Def.Slug != seg[1] {
			t.Errorf("the sitemap lists %s, which is not under a main slug", p)
		}

		if res := fetch(t, w, p); res.code != 200 {
			t.Errorf("the sitemap lists %s, which answers %d", p, res.code)
		}
	}

	// Monthly pages change as slowly as the monthly report.
	xml := do(t, w.sitemap, in{}).body
	if !regexp.MustCompile(`<loc>https://opensi\.health/uptime/openai/2026-09</loc><lastmod>[^<]+</lastmod><changefreq>weekly</changefreq>`).MatchString(xml) {
		t.Errorf("the monthly uptime page is not marked weekly")
	}

	if !regexp.MustCompile(`<loc>https://opensi\.health/outages/openai</loc><lastmod>[^<]+</lastmod><changefreq>hourly</changefreq>`).MatchString(xml) {
		t.Errorf("the outages page is not marked hourly")
	}
}

// An alias is another address for a service, not another page: it moves to
// the main slug.
func TestFamilyAliasesMoveToTheMainSlug(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	for from, to := range map[string]string{
		"/outages/gpt": "/outages/openai", "/latency/openai-api": "/latency/openai", "/alternatives/gpt-api": "/alternatives/openai",
		"/uptime/gpt/2026-09": "/uptime/openai/2026-09", "/outages/claude-api": "/outages/anthropic",
		// A named alias is an address too: the family pages are the provider's.
		"/latency/chatgpt": "/latency/openai", "/outages/claude": "/outages/anthropic", "/alternatives/chat-gpt": "/alternatives/openai",
	} {
		res := fetch(t, w, from)
		if got := res.ex.ResponseHeader("Location"); got != to {
			t.Errorf("%s: Location %q, want %s", from, got, to)
		}

		if strings.Contains(res.body, "<title>") || strings.Contains(res.body, "<h1") {
			t.Errorf("%s renders a page of its own", from)
		}
	}

	// An alias of a service whose page does not exist is not a redirect to a 404.
	if res := fetch(t, w, "/latency/cursor-ai"); res.code != 404 || res.ex.ResponseHeader("Location") != "" {
		t.Errorf("/latency/cursor-ai: %d, Location %q", res.code, res.ex.ResponseHeader("Location"))
	}
}

// No family page is an orphan: an existing page links to it, and it links back.
func TestFamilyPagesAreLinkedFromExistingPagesAndLinkBack(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	status := hrefs(page(t, w, "/status/openai"))
	for _, want := range []string{"/outages/openai", "/latency/openai", "/alternatives/openai", "/uptime/openai/2026-09", "/uptime/openai/2026-08"} {
		if !status[want] {
			t.Errorf("/status/openai does not link to %s", want)
		}
	}

	if !hrefs(page(t, w, "/reports/2026-09"))["/uptime/openai/2026-09"] {
		t.Errorf("the September report does not link to OpenAI's month")
	}

	if !hrefs(page(t, w, "/is-openai-down"))["/outages/openai"] {
		t.Errorf("/is-openai-down does not link to the outage history")
	}

	model := "/status/openai/" + w.Engine.Snapshot().Public().Service("openai").Models[0].Slug
	if !hrefs(page(t, w, model))["/latency/openai"] {
		t.Errorf("%s does not link to the latency page", model)
	}

	for _, path := range []string{"/outages/openai", "/latency/openai", "/alternatives/openai", "/uptime/openai/2026-09"} {
		if !hrefs(page(t, w, path))["/status/openai"] {
			t.Errorf("%s does not link back to /status/openai", path)
		}
	}

	// Every link between the families and the pages around them resolves.
	for _, from := range []string{"/status/openai", "/status/cohere", "/status/chatgpt", "/is-cohere-down", "/reports/2026-09", "/reports/2026-10", "/outages/openai", "/latency/openai", "/alternatives/openai", "/uptime/openai/2026-09", model} {
		for l := range hrefs(page(t, w, from)) {
			seg := strings.Split(strings.Trim(l, "/"), "/")
			if !strings.HasPrefix(l, "/") || (seg[0] != "outages" && seg[0] != "latency" && seg[0] != "uptime" && seg[0] != "alternatives" && seg[0] != "fastest") {
				continue
			}

			if res := fetch(t, w, l); res.code != 200 {
				t.Errorf("%s links to %s, which answers %d", from, l, res.code)
			}
		}
	}

	// Cohere has two hours of data: its status page offers no history pages.
	cohere := hrefs(page(t, w, "/status/cohere"))
	if cohere["/outages/cohere"] || cohere["/uptime/cohere/2026-09"] {
		t.Errorf("/status/cohere links to a page that does not exist")
	}
}

// The status page names its sections with the words people search for.
func TestStatusPageNamesItsSections(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	body := page(t, w, "/status/openai")
	for id, heading := range map[string]string{"uptime": "Status by day", "latency": "Latency and performance", "outages": "Outages and incidents"} {
		if !regexp.MustCompile(`(?s)<h2[^>]*>\s*`+heading).MatchString(body) || !strings.Contains(body, ` id="`+id+`"`) {
			t.Errorf("/status/openai has no %q section with id %q", heading, id)
		}
	}

	// The chart's own id is what the range tabs swap.
	if !strings.Contains(body, `id="ttft"`) {
		t.Errorf("/status/openai lost #ttft")
	}
}

// The model page answers "{model} speed" where the model's data already is.
func TestModelPageHasASpeedSection(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	m := w.Engine.Snapshot().Public().Service("openai").Models[0]

	body := page(t, w, "/status/openai/"+m.Slug)
	section := meta(body, `(?s)<section id="speed"[^>]*>(.*?)</section>`)
	text := strings.Join(strings.Fields(visible(section)), " ")

	if !strings.Contains(text, "Speed and latency") || !strings.Contains(text, "Total response time") {
		t.Errorf("no speed section: %q", text)
	}

	if n := len(regexp.MustCompile(`\b[1-9][0-9,]* ms\b`).FindAllString(text, -1)); n != 4 {
		t.Errorf("%d figures in the speed section, want 4: %q", n, text)
	}

	// The title says "speed" where the names leave room for it; the
	// description always does.
	if title := meta(body, `<title>([^<]*)</title>`); !strings.Contains(title, m.Name+" (OpenAI) status") {
		t.Errorf("title = %q", title)
	}

	if desc := meta(body, `<meta name="description" content="([^"]*)">`); !strings.Contains(desc, "speed") {
		t.Errorf("description = %q", desc)
	}

	grok := w.Engine.Snapshot().Public().Service("xai").Models[0]
	if title := meta(page(t, w, "/status/xai/"+grok.Slug), `<title>([^<]*)</title>`); !strings.HasPrefix(title, grok.Name+" (xAI) status and speed · OpenSI") {
		t.Errorf("title = %q", title)
	}
}

// The live path never reads MySQL: the site in these tests has no store at
// all, and every family rendered.
func TestFamilyPagesNeedNoDatabase(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	if w.Store != nil || w.Writer != nil {
		t.Fatal("the fixture has a database")
	}

	n := 0

	for _, p := range w.SitemapPaths(w.Engine.Snapshot().Public()) {
		for _, prefix := range []string{"/outages/", "/latency/", "/uptime/", "/alternatives/"} {
			if strings.HasPrefix(p, prefix) {
				page(t, w, p)

				n++
			}
		}
	}

	if n < 60 {
		t.Errorf("only %d family pages rendered", n)
	}

	// They are shared pages: cached, and the same for every visitor.
	first := fetch(t, w, "/outages/openai")
	second := fetch(t, w, "/outages/openai")

	if first.ex.ResponseHeader("Cache-Control") != "public, max-age=15" || second.ex.ResponseHeader("X-Cache") != "hit" {
		t.Errorf("Cache-Control %q, X-Cache %q", first.ex.ResponseHeader("Cache-Control"), second.ex.ResponseHeader("X-Cache"))
	}
}

func TestTitled(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		queries []string
		want    string
	}{
		{[]string{"Pricing"}, "Pricing · OpenSI Super Intelligence health check"},
		{[]string{"Fastest LLM API right now"}, "Fastest LLM API right now · OpenSI Super Intelligence health"},
		{[]string{"Is Cloudflare AI Gateway down right now?", "Is Cloudflare AI Gateway down?"}, "Is Cloudflare AI Gateway down? · OpenSI Super Intelligence"},
		{[]string{"Cloudflare AI Gateway vs Hugging Face Inference: uptime and speed", "Cloudflare AI Gateway vs Hugging Face Inference"}, "Cloudflare AI Gateway vs Hugging Face Inference · OpenSI Health"},
	} {
		got := titled(tc.queries...)
		if got != tc.want {
			t.Errorf("titled(%q) = %q, want %q", tc.queries, got, tc.want)
		}

		if utf8.RuneCountInString(tc.queries[len(tc.queries)-1])+27 <= TitleGuide && utf8.RuneCountInString(got) > TitleGuide {
			t.Errorf("%q runs over %d although its shortest form fits", got, TitleGuide)
		}
	}
}

// historyPages renders one site's worth of family pages, and the existing
// pages that link to them, from a site with a history. like is the site whose
// policy they are checked against: the two must send the same one.
func historyPages(t *testing.T, like *Web) map[string]string {
	t.Helper()

	hist, _ := seoSite(t)

	// The same engine under a site configured as like is: the policy is
	// fixed when a site is made.
	d := hist.Deps
	d.AdsProvider, d.AdsID = like.AdsProvider, like.AdsID
	d.PostHogKey, d.PostHogHost, d.PostHogAssets = like.PostHogKey, like.PostHogHost, like.PostHogAssets

	w, err := New(d)
	if err != nil {
		t.Fatal(err)
	}

	if got, want := w.CSP(false), like.CSP(false); got != want {
		t.Fatalf("the site with a history sends another policy: %q, want %q", got, want)
	}

	s := w.Engine.Snapshot().Public()
	paths := append(w.familyPaths(s), "/status/openai", "/status/openai/"+s.Service("openai").Models[0].Slug, "/reports/2026-09", "/is-openai-down", "/fastest-llm-api")

	out := map[string]string{}
	families := map[string]int{}

	for _, path := range paths {
		out[path] = page(t, w, path)
		families[strings.Split(path, "/")[1]]++
	}

	for _, name := range []string{"outages", "latency", "uptime", "alternatives"} {
		if families[name] == 0 {
			t.Fatalf("no /%s page to check", name)
		}
	}

	return out
}

// The speed section says how many of our calls its figures are made of, and a
// model called once a day says that a failed call is tried again: a page that
// says "called every 24 h" must not show figures that read as a day of calls.
func TestModelSpeedSaysHowManyCalls(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)
	h := w.Engine.History()

	// One model is called once a day here.
	for _, m := range w.Config.Get().Catalog.Monitors {
		if m.Target == "claude-haiku-5-5" {
			m.Every = 24 * time.Hour
		}
	}

	w.Engine.Build(now)

	text := func(slug string) (head, speed string) {
		body := page(t, w, slug)
		head = strings.Join(strings.Fields(visible(meta(body, `(?s)(<h1.*?</p>)`))), " ")
		speed = strings.Join(strings.Fields(visible(meta(body, `(?s)<section id="speed"[^>]*>(.*?)</section>`))), " ")

		return head, speed
	}

	// A model called all day: its count, and its percentiles.
	m := w.Engine.Snapshot().Public().Service("openai").Models[0]
	calls := 0

	for _, b := range h.Span(m.Monitor.ID, engine.Grain1h, now.Add(-24*time.Hour), now.Add(time.Hour)) {
		calls += int(b.N)
	}

	head, speed := text("/status/openai/" + m.Slug)
	if want := "from our " + Count(calls, "call", "calls") + " in the last 24 hours"; calls < 2 || !strings.Contains(speed, want) || !strings.Contains(speed, "p95") {
		t.Errorf("openai: want %q and percentiles: %q", want, speed)
	}

	if strings.Contains(head, "when a call fails") {
		t.Errorf("openai: a model called often says it is retried: %q", head)
	}

	// The once-a-day model: below the minimum sample its page shows no
	// figure, as its provider's page does not.
	haiku := w.Engine.Snapshot().Public().Service("anthropic")
	var hm *engine.Model

	for _, x := range haiku.Models {
		if x.Monitor != nil && x.Monitor.Target == "claude-haiku-5-5" {
			hm = x
		}
	}

	if hm == nil {
		t.Fatal("no Claude Haiku 5.5 in the fixture")
	}

	// Its last day holds two calls: every hour of the window is emptied first.
	for i := -1; i <= 25; i++ {
		h.Load(hm.Monitor.ID, engine.Grain1h, engine.Bucket{At: now.Truncate(time.Hour).Add(-time.Duration(i) * time.Hour)})
	}

	h.Load(hm.Monitor.ID, engine.Grain1h, engine.Bucket{At: now.Truncate(time.Hour).Add(-5 * time.Hour), N: 2, OK: 2, P50: 518, P95: 597, T50: 650, T95: 700, T99: 700})

	head, speed = text("/status/anthropic/" + hm.Slug)
	if !strings.Contains(head, "called every 24 h, and again after 5 min, 15 min and 60 min when a call fails") {
		t.Errorf("haiku header: %q", head)
	}

	// A section with no figure is left out.
	if speed != "" {
		t.Errorf("haiku has a speed section with nothing to show: %q", speed)
	}

	// Below the minimum sample the first-token chart draws each measured
	// time as a dot: no p50 or p95 line, and neither in its legend.
	if ttft := meta(page(t, w, "/status/anthropic/"+hm.Slug), `(?s)(<section id="ttft".*?</section>)`); ttft != "" {
		if v := visible(ttft); strings.Contains(v, "p50") || strings.Contains(v, "p95") || strings.Contains(ttft, "<polyline") ||
			!strings.Contains(ttft, `<path class="dots"`) || !strings.Contains(v, "each dot is a time we measured") {
			t.Errorf("haiku chart: want dots and no line or percentile under the minimum sample: %q", ttft)
		}

		if strings.Contains(ttft, "p50") || strings.Contains(ttft, "p95") {
			t.Errorf("haiku chart: the hover data names a percentile under the minimum sample")
		}
	} else {
		t.Error("haiku: no first-token chart in the fixture to check")
	}

	if ttft := meta(page(t, w, "/status/openai/"+m.Slug), `(?s)(<section id="ttft".*?</section>)`); !strings.Contains(visible(ttft), "p95") || strings.Count(ttft, "<polyline") != 2 {
		t.Errorf("openai chart: want the p50 and p95 lines and both in the legend: %q", visible(ttft))
	}

	// Enough calls: the figures come back.
	h.Load(hm.Monitor.ID, engine.Grain1h, engine.Bucket{At: now.Truncate(time.Hour).Add(-5 * time.Hour), N: 6, OK: 6, P50: 518, P95: 597, T50: 650, T95: 700, T99: 700})
	w.cache = map[string]cached{}

	if _, speed = text("/status/anthropic/" + hm.Slug); !strings.Contains(speed, "from our 6 calls in the last 24 hours") || !strings.Contains(speed, "p95 597 ms") {
		t.Errorf("haiku speed with 6 calls: %q", speed)
	}

	if desc := meta(page(t, w, "/status/anthropic/"+hm.Slug), `<meta name="description" content="([^"]*)"`); !hm.HasDrift && (!strings.Contains(desc, "from one call every 24 h") || strings.Contains(desc, "speed")) {
		t.Errorf("haiku: the description promises what one call a day cannot give: %q", desc)
	}

	// Nor has a model called often one before it has the answers.
	for i := -1; i <= 25; i++ {
		h.Load(m.Monitor.ID, engine.Grain1h, engine.Bucket{At: now.Truncate(time.Hour).Add(-time.Duration(i) * time.Hour)})
	}

	h.Load(m.Monitor.ID, engine.Grain1h, engine.Bucket{At: now.Truncate(time.Hour).Add(-5 * time.Hour), N: 2, OK: 2, P50: 518, P95: 597, T50: 650, T95: 700, T99: 700})
	w.cache = map[string]cached{}

	if _, speed = text("/status/openai/" + m.Slug); speed != "" {
		t.Errorf("openai speed with 2 calls: %q", speed)
	}
}

// An incident that runs on into the next month is counted in the month it
// began, and its time is shared between the two: no month holds more than it
// has, and the later one says whose time it is.
func TestTimeIsCutAtTheEndOfAMonth(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 19, 0, 0, 0, time.UTC)
	official := incident.Detail{Source: incident.SourceOfficial}
	long := &incident.Incident{ID: 1, ServiceID: 1, StartedAt: time.Date(2026, 11, 10, 2, 0, 0, 0, time.UTC), Detail: official}
	short := &incident.Incident{ID: 2, ServiceID: 1, StartedAt: now.Add(-2 * time.Hour), ResolvedAt: now.Add(-84 * time.Minute), Detail: official}

	months := monthsOf([]*incident.Incident{short, long}, now)
	if len(months) != 2 {
		t.Fatalf("%d months, want 2: %+v", len(months), months)
	}

	dec, nov := months[0], months[1]
	if nov.Label != "November 2026" || nov.Count != 1 || nov.Older != 0 || incident.Human(nov.Downtime) != "20 d 22 h" {
		t.Errorf("November is %+v", nov)
	}

	if dec.Count != 1 || dec.Older != 1 || incident.Human(dec.Downtime) != "36 min" || incident.Human(dec.OlderTime) != "23 d 19 h" {
		t.Errorf("December is %+v", dec)
	}

	if got, want := beganIn(months), "1 began in December 2026, 1 in November 2026"; got != want {
		t.Errorf("the months read %q, want %q", got, want)
	}

	// One already open at our first reading began we do not know when.
	first := *long
	first.Detail.AlreadyOpen = true

	if got, want := beganIn(monthsOf([]*incident.Incident{&first}, now)), "1 was already open when we started watching"; got != want {
		t.Errorf("one already open reads %q, want %q", got, want)
	}

	// The report of November counts the same time.
	v := svc("acme", "Acme", "", catalog.CatLLM, status.Major)
	v.Def.ID, v.HasO, v.Official = 1, true, status.Major
	s := &engine.Snapshot{Services: []*engine.Service{v}, Incidents: []*incident.Incident{short, long}}

	rep := Build(s, "2026-11", now)
	if rep == nil || len(rep.Rows) != 1 || rep.Rows[0].Downtime != nov.Downtime {
		t.Errorf("the November report is %+v, want %s in incident", rep, incident.Human(nov.Downtime))
	}
}

// The embedded card is 360 by 90 pixels: two lines of status, of about 286
// pixels each at 14 pixels a letter's height, which is 78 letters.
func TestTheCardFitsItsFrame(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 19, 0, 0, 0, time.UTC)

	for _, st := range []status.Status{status.Operational, status.Degraded, status.Partial, status.Major, status.NoData} {
		for _, long := range []*incident.Incident{nil, {}} {
			for _, open := range []*incident.Incident{nil, {StartedAt: now.Add(-time.Hour), Detail: incident.Detail{Source: incident.SourceOfficial, VendorID: "x"}}} {
				for _, has := range []bool{true, false} {
					v := svc("cloudflare-ai-gateway", "Cloudflare AI Gateway", "", catalog.CatGateway, st)
					v.HasO, v.OfficialAt, v.LongRunning, v.Open = has, now.Add(-88*time.Minute), long, open
					v.HasUptime, v.Uptime24h = true, 0.9998

					if got := embedLine(v, now); len([]rune(got)) > 78 {
						t.Errorf("%d letters do not fit the card: %q", len([]rune(got)), got)
					}
				}
			}
		}
	}
}

// With a suggestion for only a few codes there is no column for them, and no
// row has an empty cell for a meaning.
func TestSuggestionsStandWhereTheyAreFew(t *testing.T) {
	t.Parallel()

	if !doUnder(ownErrors["openrouter"].Codes) || doUnder(ownErrors["openai"].Codes) || doUnder(ownErrors["anthropic"].Codes) || doUnder(httpCodes) {
		t.Error("the suggestions of a provider stand in the wrong place")
	}

	w, _ := site(t)

	few := page(t, w, "/errors/openrouter")
	mustHave(t, "/errors/openrouter", squeeze(few), "What to do: Add credits and retry.")
	mustLack(t, "/errors/openrouter", squeeze(few), `<th scope="col">What to do</th>`)

	many := squeeze(untied(page(t, w, "/errors/openai")))
	mustHave(t, "/errors/openai", many, "No meaning given.", "Issue on [OpenAI’s] servers.")
	mustLack(t, "/errors/openai", many, "Please see this page", "Contact us")
}

// "Reports" leads to the newest report, so that page has no trail to itself.
func TestTheNewestReportHasNoTrailToItself(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)

	months := w.Reports.Months(w.Engine.Snapshot().Public(), now)
	if len(months) < 2 {
		t.Fatalf("the fixture has %d reports: the test proves nothing", len(months))
	}

	mustLack(t, "the newest", page(t, w, "/reports/"+months[0]), `aria-label="Breadcrumb"`)
	mustHave(t, "an older one", page(t, w, "/reports/"+months[1]), `aria-label="Breadcrumb"`)
}
