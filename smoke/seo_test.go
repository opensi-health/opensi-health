package smoke

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/input"
)

// families is one URL of each generated page family, found in the sitemap.
type families struct {
	outages, latency, uptime, alternatives string
	counts                                 map[string]int
	total                                  int
}

var familyPatterns = map[string]*regexp.Regexp{
	"/outages/{slug}":        regexp.MustCompile(`^/outages/[a-z0-9-]+$`),
	"/latency/{slug}":        regexp.MustCompile(`^/latency/[a-z0-9-]+$`),
	"/fastest/{category}":    regexp.MustCompile(`^/fastest/[a-z0-9-]+$`),
	"/uptime/{slug}/{month}": regexp.MustCompile(`^/uptime/[a-z0-9-]+/[0-9]{4}-[0-9]{2}$`),
	"/alternatives/{slug}":   regexp.MustCompile(`^/alternatives/[a-z0-9-]+$`),
}

// pattern names the route pattern of a sitemap path, for the count by pattern.
func pattern(path string) string {
	for name, re := range familyPatterns {
		if re.MatchString(path) {
			return name
		}
	}

	seg := strings.Split(strings.Trim(path, "/"), "/")

	switch {
	case path == "/":
		return "/"
	case strings.HasPrefix(seg[0], "is-") && strings.HasSuffix(seg[0], "-down"):
		return "/is-{slug}-down"
	case seg[0] == "status" && len(seg) == 3:
		return "/status/{slug}/{model}"
	case len(seg) == 2:
		return "/" + seg[0] + "/{…}"
	}

	return "/{page}"
}

func discoverFamilies(t *testing.T, s site) families {
	t.Helper()

	f := families{counts: map[string]int{}}
	seen := map[string]int{}

	var outages []string

	for _, m := range regexp.MustCompile(`<loc>([^<]+)</loc>`).FindAllStringSubmatch(get(t, "/sitemap.xml").Body, -1) {
		path := strings.TrimPrefix(m[1], baseURL)
		if path == "" {
			path = "/"
		}

		seen[path]++
		f.total++
		f.counts[pattern(path)]++

		switch {
		case familyPatterns["/outages/{slug}"].MatchString(path):
			outages = append(outages, path)
		case path == "/latency/"+s.slug:
			f.latency = path
		case strings.HasPrefix(path, "/uptime/"+s.slug+"/") && f.uptime == "":
			f.uptime = path
		case path == "/alternatives/"+s.slug:
			f.alternatives = path
		}
	}

	for path, n := range seen {
		if n != 1 {
			failf(t, "/sitemap.xml lists %s %d times", path, n)
		}
	}

	// An outage page with incidents on it, if the sample data has one.
	for _, path := range outages {
		if f.outages == "" || strings.Contains(get(t, path).Body, `href="/incidents/`) {
			f.outages = path

			if strings.Contains(get(t, path).Body, `href="/incidents/`) {
				break
			}
		}
	}

	names := make([]string, 0, len(f.counts))
	for name := range f.counts {
		names = append(names, name)
	}

	sort.Strings(names)

	for _, name := range names {
		t.Logf("sitemap: %4d  %s", f.counts[name], name)
	}

	t.Logf("sitemap: %4d  in all", f.total)

	for name, path := range map[string]string{"outages": f.outages, "latency": f.latency, "uptime": f.uptime, "alternatives": f.alternatives} {
		if path == "" {
			fatalf(t, "the sitemap lists no %s page for the seeded data (service %s)", name, s.slug)
		}
	}

	return f
}

var (
	msFigure  = regexp.MustCompile(`\b[1-9][0-9,]* ms\b`)
	pctFigure = regexp.MustCompile(`\b[0-9]{1,3}\.[0-9]{2}%`)
	emptyish  = regexp.MustCompile(`\bNaN\b|\bundefined\b|<no value>|\b0 incidents\b|\b0 days\b`)
	zeroTime  = regexp.MustCompile(`(^|[^0-9,.])0 ms\b`)
)

// shownCharts names the charts of a page that show, by their id.
const shownCharts = `[...document.querySelectorAll("main .chart[data-chart]")].filter(c => c.checkVisibility()).map(c => c.id).join(" ")`

// TestFamilyPages opens one page of each generated family at desktop and at
// phone width: the heading, the figures, the chart, the links between the
// families, and a picture of each.
func TestFamilyPages(t *testing.T) {
	s := discover(t)
	f := discoverFamilies(t, s)

	cases := []struct {
		name, path, heading string
		figures             []*regexp.Regexp
		links               []string // hrefs the page must carry, as prefixes
	}{
		{"outages", f.outages, " outages", nil, []string{"/status/", "/is-", "/incidents"}},
		{"latency", f.latency, "latency and performance", []*regexp.Regexp{msFigure}, []string{"/status/" + s.slug, "/outages/", "/methodology"}},
		{"uptime", f.uptime, "uptime, ", []*regexp.Regexp{pctFigure}, []string{"/status/" + s.slug, "/reports/"}},
		{"alternatives", f.alternatives, "alternatives", []*regexp.Regexp{pctFigure}, []string{"/status/", "/compare/"}},
	}

	for _, width := range []struct {
		name string
		opts []tabOption
	}{{"1280px", nil}, {"390px", []tabOption{phone()}}} {
		p := open(t, width.opts...)

		for _, c := range cases {
			where := c.path + " at " + width.name

			p.see(where, p.goTo(c.path), 200, c.heading)

			body := p.text("main")
			for _, re := range c.figures {
				if !re.MatchString(body) {
					failf(t, "%s: no measured figure (%s) on the page", where, re)
				}
			}

			if m := emptyish.FindString(body); m != "" {
				failf(t, "%s: the page shows %q", where, m)
			}

			// "0 ms" is the foot of a chart's axis; as a figure in a tile,
			// a table or a list it would be a measurement we do not have.
			if cells := p.str(`[...document.querySelectorAll("main .tile, main td, main li, main dd")].map(function (e) { return e.innerText; }).join(" | ")`); zeroTime.MatchString(cells) {
				failf(t, "%s: a figure on the page reads 0 ms", where)
			}

			for _, prefix := range c.links {
				if !p.has(`main a[href^="` + prefix + `"]`) {
					failf(t, "%s: no link to %s…", where, prefix)
				}
			}

			title := p.str(`document.title`)
			if n := len(regexp.MustCompile(`Super Intelligence`).FindAllString(title, -1)); n != 1 || !strings.Contains(title, "OpenSI") {
				failf(t, "%s: title %q", where, title)
			}

			if canonical := p.str(`document.querySelector('link[rel="canonical"]').href`); canonical != baseURL+c.path {
				failf(t, "%s: canonical %q", where, canonical)
			}

			if n := p.num(`[...document.querySelectorAll('script[type="application/ld+json"]')].filter(function (s) { JSON.parse(s.textContent); return true; }).length`); n < 2 {
				failf(t, "%s: %v JSON-LD documents parse, want the breadcrumbs and the page's own", where, n)
			}

			if over := p.overflow(); over > 0 {
				failf(t, "%s: the page scrolls sideways by %vpx", where, over)
			}

			p.page(c.name + " at " + width.name)
			p.clean(where)
		}

		// The latency page: one row per model with four figures, and a
		// chart for every range that answers to the pointer.
		where := f.latency + " at " + width.name

		p.goTo(f.latency)

		rows := p.num(`document.querySelectorAll("main tr[data-model]").length`)
		good := p.num(`[...document.querySelectorAll("main tr[data-model]")].filter(function (r) { return (r.innerText.match(/[1-9][0-9,]* ms/g) || []).length === 4; }).length`)

		if rows == 0 || rows != good {
			failf(t, "%s: %v of %v model rows carry four figures", where, good, rows)
		}

		charts := int(p.num(`document.querySelectorAll("main .chart[data-chart]").length`))
		if charts == 0 {
			failf(t, "%s: no chart on the page", where)
		}

		p.run("mark charts", waitFor, script(`document.querySelectorAll("main .chart[data-chart]").forEach(function (c, i) { c.id = "family-chart-" + i; })`))

		for i := range charts {
			sel := fmt.Sprintf("#family-chart-%d", i)

			// One range shows at a time; the switch above it shows the others.
			if charts > 1 {
				p.click(fmt.Sprintf("%s range %d", where, i+1), fmt.Sprintf(`main .ranges .seg label:nth-child(%d)`, i+1))
				p.until(fmt.Sprintf("%s: range %d shows, alone", where, i+1), shownCharts+` === `+q(sel[1:]))
			}

			d := p.chart(where, sel)
			x, y := p.point(where, sel, 0.62, 0.5)

			if width.opts == nil {
				p.mouseTo(where, x, y)
				p.hovered(fmt.Sprintf("%s chart %d", where, i+1), sel, d, 0.62)
			} else {
				p.touch(where+": finger down", input.DispatchTouchEventTypeTouchStart, x, y)
				p.hovered(fmt.Sprintf("%s chart %d, finger down", where, i+1), sel, d, 0.62)
				p.touch(where+": finger up", input.DispatchTouchEventTypeTouchEnd, x, y)
			}
		}

		if over := p.overflow(); over > 0 {
			failf(t, "%s: the page scrolls sideways by %vpx after the charts were used", where, over)
		}

		p.clean(where + " charts")

		// The monthly page draws a bar for every day it counts.
		p.goTo(f.uptime)

		if bars := p.num(`document.querySelectorAll("main [data-day]").length`); bars < 7 {
			failf(t, "%s at %s: %v day bars, want at least a week", f.uptime, width.name, bars)
		}

		// From one family to the next, by the links on the pages.
		hop := func(from, what, sel, heading string) string {
			t.Helper()

			where := from + " " + what + " at " + width.name

			p.goTo(from)

			// A service with a quiet month is in the report's closed list, and
			// one with less trouble than most is under the table's first rows.
			p.str(`(function () { var d = document.getElementById("quiet-providers"); if (d) d.open = true; return ""; })()`)
			p.unfold(sel)

			if !p.has(sel) {
				failf(t, "%s: no such link (%s)", where, sel)

				return ""
			}

			p.see(where, p.clickThrough(where, sel), 200, heading)

			return p.location()
		}

		status := "/status/" + s.slug

		hop(status, "chip latency", `main a[href="`+f.latency+`"]`, "latency and performance")
		hop(status, "chip alternatives", `main .ways a[href="`+f.alternatives+`"]`, "alternatives")
		hop(status, "uptime by month", `main a.tab[href="`+f.uptime+`"]`, "uptime, ")
		hop(f.latency, "back to status", `main a.tab[href="`+status+`"]`, "")
		hop(f.alternatives, "side by side", `main a[href^="/compare/"]`, " vs ")
		hop(f.uptime, "the month's report", `main a[href^="/reports/"]`, monthName(strings.TrimPrefix(f.uptime, "/uptime/"+s.slug+"/")))
		hop("/reports/"+strings.TrimPrefix(f.uptime, "/uptime/"+s.slug+"/"), "a service's month", `main tr:not(.quiet-row) a[href="`+f.uptime+`"], #quiet-providers a[href="`+f.uptime+`"]`, "uptime, ")

		outSlug := strings.TrimPrefix(f.outages, "/outages/")

		hop("/status/"+outSlug, "outage history", `main a[href="`+f.outages+`"]`, " outages")
		hop("/is-"+outSlug+"-down", "outage history", `main a[href="`+f.outages+`"]`, " outages")
		hop(f.outages, "back to status", `main a.tab[href="/status/`+outSlug+`"]`, "")

		// The status page's named sections are there to link to.
		p.goTo(status)

		for _, id := range []string{"uptime", "latency", "outages"} {
			if !p.has("#" + id) {
				failf(t, "%s at %s: no section #%s", status, width.name, id)
			}
		}

		if over := p.overflow(); over > 0 {
			failf(t, "%s at %s: the page scrolls sideways by %vpx", status, width.name, over)
		}

		p.shot("status page sections at " + width.name)
		p.clean(status + " at " + width.name)
	}
}

// TestFamilyPagesWithoutJavaScript: every family page is complete as HTML.
func TestFamilyPagesWithoutJavaScript(t *testing.T) {
	s := discover(t)
	f := discoverFamilies(t, s)
	p := open(t, noScript())

	for path, want := range map[string]string{
		f.outages: "Is ", f.latency: "Total response time", f.uptime: "Day by day", f.alternatives: "Ranked by ",
	} {
		p.see(path+" without JavaScript", p.goTo(path), 200, "")

		if !strings.Contains(p.text("main"), want) {
			failf(t, "%s without JavaScript: the page does not show %q", path, want)
		}
	}

	p.goTo(f.latency)

	if p.num(`document.querySelectorAll("main svg polyline").length`) == 0 {
		failf(t, "%s without JavaScript: the charts are not drawn", f.latency)
	}

	// The switch between its ranges needs no script either.
	p.run("mark charts", waitFor, script(`document.querySelectorAll("main .chart[data-chart]").forEach(function (c, i) { c.id = "family-chart-" + i; })`))

	if p.num(`document.querySelectorAll("main .ranges .seg label").length`) > 1 {
		p.click(f.latency+" without JavaScript: the second range", `main .ranges .seg label:nth-child(2)`)
		p.until(f.latency+" without JavaScript: the second range shows, alone", shownCharts+` === "family-chart-1"`)
	}

	p.page("latency without JavaScript")
}

// TestFamilyPagesOnlyExistWithData: a second spelling moves to the first, and
// a page with nothing to show is the styled 404, never an empty one.
func TestFamilyPagesOnlyExistWithData(t *testing.T) {
	s := discover(t)
	f := discoverFamilies(t, s)

	// An alias page answers and names the main page as canonical. The
	// sitemap lists canonical pages only, so the alias is found by trying
	// the usual other spellings, and it must not be in the sitemap.
	alias, main := "", strings.TrimPrefix(f.outages, "/outages/")

	sitemap := get(t, "/sitemap.xml").Body

	for _, c := range []string{main + "-api", main + "-ai", "open-ai", "chat-gpt", "anthropic-api", "claude-ai"} {
		if c != main && strings.Contains(get(t, "/is-"+c+"-down").Body, `<link rel="canonical" href="`+baseURL+`/status/`+main+`">`) {
			alias = c

			break
		}
	}

	if alias != "" && strings.Contains(sitemap, `<loc>`+baseURL+`/is-`+alias+`-down</loc>`) {
		failf(t, "the sitemap lists /is-%s-down, whose canonical page is /status/%s", alias, main)
	}

	if alias == "" {
		fatalf(t, "found no alias of %s among the usual spellings", main)
	}

	if a := get(t, "/outages/"+alias); a.Status != 301 || a.Location != "/outages/"+main {
		failf(t, "/outages/%s: HTTP %d to %q, want 301 to /outages/%s", alias, a.Status, a.Location, main)
	}

	if a := get(t, "/errors/"+alias); a.Status != 301 || a.Location != "/errors/"+main {
		failf(t, "/errors/%s: HTTP %d to %q, want 301 to /errors/%s", alias, a.Status, a.Location, main)
	}

	if e := get(t, "/errors/"+main); e.Status != 200 || !strings.Contains(e.Body, "What each error code means") {
		failf(t, "/errors/%s: HTTP %d, or no table of codes", main, e.Status)
	}

	// An incident we do not hold, from an old link: Fireworks' ID ends with
	// 67918, so the link finds Fireworks, and the page it moves to answers.
	if a := get(t, "/incidents/179377254667918"); a.Status != 301 ||
		(a.Location != "/outages/fireworks" && a.Location != "/status/fireworks") {
		failf(t, "/incidents/179377254667918: HTTP %d to %q, want 301 to Fireworks", a.Status, a.Location)
	} else if to := get(t, a.Location); to.Status != 200 {
		failf(t, "%s: HTTP %d", a.Location, to.Status)
	}

	if a := get(t, "/incidents/179377254600000"); a.Status != 404 {
		failf(t, "/incidents/179377254600000: HTTP %d, want 404", a.Status)
	}

	if a := get(t, "/fastest/llm-api"); a.Status != 301 || a.Location != "/fastest-llm-api" {
		failf(t, "/fastest/llm-api: HTTP %d to %q, want 301 to /fastest-llm-api", a.Status, a.Location)
	}

	p := open(t)

	gone := []string{
		"/outages/no-such-service", "/latency/no-such-service", "/alternatives/no-such-service", "/fastest/no-such-category",
		"/uptime/" + s.slug + "/1999-01", "/uptime/" + s.slug + "/2026-13", "/uptime/" + s.slug + "/latest",
	}

	// A ranking of a category the catalog measures too few of.
	for _, cat := range []string{"gateway", "inference", "app", "infra"} {
		if f.counts["/fastest/{category}"] == 0 {
			gone = append(gone, "/fastest/"+cat)
		}
	}

	for _, path := range gone {
		p.see(path, p.goTo(path), 404, "That page isn’t here")

		if !p.has(`main a[href="/"]`) || !p.has(`meta[name="robots"][content="noindex"]`) {
			failf(t, "%s: the 404 has no way home or may be indexed", path)
		}
	}

	p.shot("a family page with no data is the styled 404")
}
