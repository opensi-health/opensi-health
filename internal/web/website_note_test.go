package web

import (
	"fmt"
	"html"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// websiteOnly sorts the services of the live catalog that we check the
// website of and do not call: those that have an official status page too,
// and those that have nothing else. Both lists are read from the catalog,
// not from the snapshot, so the tests below compare what the engine decided
// with what the catalog says.
func websiteOnly(t *testing.T, w *Web) (page, alone []string) {
	t.Helper()

	for _, s := range w.Config.Get().Catalog.Services {
		api := false

		for _, m := range s.Monitors {
			api = api || m.Mode == catalog.ModeInference || m.Mode == catalog.ModeLiveness
		}

		switch {
		case len(s.HTTP) == 0 || api:
		case s.Official != nil:
			page = append(page, s.Slug)
		default:
			alone = append(alone, s.Slug)
		}
	}

	sort.Strings(page)
	sort.Strings(alone)

	if len(page) == 0 || len(alone) == 0 {
		t.Fatalf("the catalog has %d services with a website check beside an official page and %d with a website check alone; the test needs both", len(page), len(alone))
	}

	return page, alone
}

// websiteHistory is how many minutes of website checks the engine holds for
// a service. A test that says "no uptime figure" proves nothing when there
// was no history a figure could have come from.
func websiteHistory(t *testing.T, w *Web, slug string, now time.Time) int {
	t.Helper()

	n := 0

	for _, m := range w.Config.Get().Catalog.Service(slug).Monitors {
		if m.Mode == catalog.ModeHTTP {
			n += len(w.Engine.History().Span(m.ID, engine.Grain1m, now.Add(-24*time.Hour), now.Add(time.Minute)))
		}
	}

	return n
}

// uptimeFigure finds an uptime figure in the text of a page: the word and a
// percentage near it, in either order.
var uptimeFigure = regexp.MustCompile(`(?i)(uptime|website answered|checks passed|succeeded)[^.<]{0,60}\d+(\.\d+)?\s?%|\d+(\.\d+)?\s?%[^.<]{0,30}(uptime|of the time|of our checks)`)

// The tag W and its legend are gone: a page names two sources of a status,
// our measurement and the official status page.
func TestNoPageNamesAWebsiteCheckAsASource(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	page, alone := websiteOnly(t, w)

	month := now.Format("2006-01")

	pages := map[string]out{
		"/":                  do(t, w.home, in{}),
		"/tools":             do(t, w.tools, in{}),
		"/tools/app":         do(t, w.tools, in{path: map[string]string{"category": "app"}}),
		"/reports/" + month:  do(t, w.report, in{path: map[string]string{"month": month}}),
		"/status/" + page[0]: do(t, w.status, in{path: map[string]string{"slug": page[0]}}),
	}

	for path, got := range pages {
		if got.code != 200 {
			t.Fatalf("%s: %d", path, got.code)
		}

		for _, never := range []string{`>W</span>`, "Website check: we load its public page", "Website check, not an uptime figure",
			"Website answered", "from our checks of its website", "From our checks of its website", "Our website checks"} {
			if strings.Contains(got.body, never) {
				t.Errorf("%s still says %q", path, never)
			}
		}
	}

	// The legends that are left explain the tags that are left.
	if legend := section(pages["/reports/"+month].body, `id="report-legend"`); !strings.Contains(legend, ">O</span>") || !strings.Contains(legend, ">M</span>") {
		t.Errorf("the report legend lost a tag it still uses: %s", legend)
	}

	for _, r := range Build(s, month, now).Rows {
		if tag := r.SourceTag().Letter; tag != "O" && tag != "M" {
			t.Errorf("the report row of %s carries the tag %q (source %q)", r.Slug, tag, r.Source)
		}
	}

	// A service with a website check and nothing else has no tile to tag.
	for _, slug := range alone {
		if _, _, ok := tileWith(pages["/tools"].body, slug); ok {
			t.Errorf("/tools has a tile for %s", slug)
		}
	}
}

// A provider with nothing that could give it a status is "coming soon". It
// is on no board, in no report and in no count; the directory lists it
// apart from the tiles, and its own pages say what is missing and take an
// address.
func TestAProviderWithNoSourceIsComingSoon(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	_, alone := websiteOnly(t, w)
	month := now.Format("2006-01")

	home := do(t, w.home, in{})
	tools := do(t, w.tools, in{})
	report := do(t, w.report, in{path: map[string]string{"month": month}})

	if home.code != 200 || tools.code != 200 || report.code != 200 {
		t.Fatalf("home %d, tools %d, report %d", home.code, tools.code, report.code)
	}

	board := boardOf(s, now, nil)
	if len(board) == 0 || len(listed(s)) == 0 {
		t.Fatal("the fixture's board or directory is empty: the checks below prove nothing")
	}

	tiles := wholeDirectory(t, w)
	if len(tileTag.FindAllString(tiles, -1)) != len(listed(s)) {
		t.Fatalf("the directory has %d provider tiles for %d listed services", len(tileTag.FindAllString(tiles, -1)), len(listed(s)))
	}

	// The directory has no group of them any more: nothing on it lists them
	// until they are searched for.
	mustLack(t, "/tools", tools.body, `id="coming-soon"`, "Coming soon")

	// A service whose feed never says when an incident ends is one of them.
	want := slices.Clone(alone)
	for _, def := range s.Catalog().Services {
		if def.Official != nil && def.Official.NoEnds {
			want = append(want, def.Slug)
		}
	}

	// The filter as you type has a line for each, hidden until it is typed:
	// in the directory, outside #live, whose rows are what is counted, and
	// before the suggest box.
	live := section(tools.body, `id="live"`)
	lines := section(tools.body, `id="no-sources"`)
	if lines == "" || strings.Contains(live, "data-soon") || strings.Index(tools.body, `id="no-sources"`) > strings.Index(tools.body, `<section id="suggest"`) {
		t.Fatalf("/tools has no lines for the filter outside its list: %q", lines)
	}

	if strings.Contains(lines, `class="st `) || strings.Contains(lines, "data-service=") {
		t.Errorf("a line has a status dot or is marked as a provider row: %s", lines)
	}

	for _, slug := range want {
		def := s.Catalog().Service(slug)
		found := regexp.MustCompile(`<div data-soon="[^"]*" hidden><p class="notice no-source"><span>We have no status source for [^<]+ yet\.</span><a href="/status/` + slug + `" class="go">`)

		if !found.MatchString(lines) {
			t.Errorf("/tools: no hidden line for %s, which has no source", slug)
		}

		// A search for it by name stays on the directory, says so and
		// leads to its page. It is not a row.
		res := do(t, w.tools, in{query: map[string]string{"q": def.Name}})
		if res.code != 200 || res.location != "" {
			t.Errorf("/tools?q=%s: %d, redirect %q", def.Name, res.code, res.location)

			continue
		}

		matches := section(res.body, `id="matches"`)
		if !strings.Contains(squeeze(matches), "We have no status source for ") || !strings.Contains(matches, `href="/status/`+slug+`"`) {
			t.Errorf("/tools?q=%s does not say we have no status source for it: %q", def.Name, matches)
		}

		if strings.Contains(matches, `data-service="`+slug+`"`) || strings.Contains(res.body, "We don’t track") {
			t.Errorf("/tools?q=%s lists it as a row, or says we do not track it", def.Name)
		}
	}

	if n := strings.Count(lines, "data-soon="); n != len(want) {
		t.Errorf("%d lines for %d providers with no source", n, len(want))
	}

	for _, v := range quickChecks(s, 8) {
		for _, slug := range alone {
			if def := s.Catalog().Resolve(v.Slug); def != nil && def.Slug == slug {
				t.Errorf("the hero offers a check of %s", slug)
			}
		}
	}

	for _, slug := range alone {
		v := s.Service(slug)
		if v == nil {
			t.Fatalf("%s is not in the public snapshot: its own page would not answer", slug)
		}

		if v.WebsiteCheck == status.NoData || v.HasO || websiteHistory(t, w, slug, now) == 0 {
			t.Fatalf("fixture: %s website check %s, official page %v, %d minutes of website history; want a website that was checked and nothing else",
				slug, v.WebsiteCheck.Slug(), v.HasO, websiteHistory(t, w, slug, now))
		}

		name, short := v.Def.Name, v.Def.ShortName()

		if v.Status != status.NoData || v.Source != engine.SourceNone || v.Measured != status.NoData || v.HasM {
			t.Errorf("%s: %q from %q, measured %s, has a measurement %v; want no status and no measurement",
				slug, v.Status.Label(), v.Source, v.Measured.Slug(), v.HasM)
		}

		if v.HasUptime || v.Has90d || len(KnownDays(v.Days)) != 0 || v.Open != nil {
			t.Errorf("%s: uptime %v, long run %v, %d days, open incident %v; want none", slug, v.HasUptime, v.Has90d, len(KnownDays(v.Days)), v.Open != nil)
		}

		// On no list of providers with a status, and so in no count.
		for _, tl := range board {
			if tl.V.Def.Slug == slug {
				t.Errorf("%s is on the board, and so in the count of providers", slug)
			}
		}

		for _, o := range listed(s) {
			if o.Def.Slug == slug {
				t.Errorf("%s is among the directory's provider tiles", slug)
			}
		}

		for _, r := range Build(s, month, now).Rows {
			if r.Slug == slug {
				t.Errorf("%s has a row in the report", slug)
			}
		}

		link := `href="/status/` + slug + `"`
		for path, body := range map[string]string{"/": home.body, "/tools, the tiles": tiles, "/reports/" + month: report.body} {
			if strings.Contains(body, link) {
				t.Errorf("%s links to %s as a provider with a status", path, slug)
			}
		}

		if w.ranked(v) || measured(v) {
			t.Errorf("%s may be ranked beside others", slug)
		}

		// No page of the directory lists it: not the whole one, where it has
		// its hidden line and no more, and not its category's.
		if n := strings.Count(tools.body, link); n != 1 {
			t.Errorf("/tools links to %s %d times, want the one hidden line", slug, n)
		}

		for _, cat := range catalog.Categories {
			res := do(t, w.tools, in{path: map[string]string{"category": string(cat)}})
			if res.code == 200 && strings.Contains(res.body, link) {
				t.Errorf("/tools/%s lists %s", cat, slug)
			}
		}

		why := "We do not have a status source for " + name + " yet: it publishes no status page that we can read, and we do not call it."
		form := []string{
			`<input type="hidden" name="feature" value="alerts">`,
			`<input type="hidden" name="service" value="` + slug + `">`,
			">Tell me when " + short + " is watched</button>",
		}

		page := do(t, w.status, in{path: map[string]string{"slug": slug}})
		if page.code != 200 {
			t.Fatalf("/status/%s: %d; the page people search for must answer", slug, page.code)
		}

		if h1 := squeeze(meta(page.body, `(?s)<h1[^>]*>(.*?)</h1>`)); h1 != name+" status is coming soon" {
			t.Errorf("/status/%s is headed %q", slug, h1)
		}

		down := do(t, w.isDown, in{path: map[string]string{"slug": slug}})
		if down.code != 200 {
			t.Fatalf("/is-%s-down: %d; the page people search for must answer", slug, down.code)
		}

		if h1 := squeeze(meta(down.body, `(?s)<h1[^>]*>(.*?)</h1>`)); h1 != "Is "+short+" down right now?" {
			t.Errorf("/is-%s-down is headed %q; it keeps its question", slug, h1)
		}

		if answer := squeeze(meta(down.body, `(?s)<p class="answer[^>]*>(.*?)</p>`)); answer != name+" status is coming soon" {
			t.Errorf("/is-%s-down answers %q", slug, answer)
		}

		for path, h := range map[string]out{"/status/" + slug: page, "/is-" + slug + "-down": down} {
			text := squeeze(h.body)

			for _, want := range []string{
				name + " status is coming soon",
				why,
				"With an API key or credits, we could watch it.",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s lacks %q", path, want)
				}
			}

			// Its status page is all we load: no word of its website.
			if !pageLoaded(v) || strings.Contains(text, "Website check") || strings.Contains(text, "public website") {
				t.Errorf("%s speaks of a website that is not loaded", path)
			}

			for _, want := range append(form, `<a href="/contribute"`) {
				if !strings.Contains(h.body, want) {
					t.Errorf("%s lacks %s", path, want)
				}
			}

			// The heading or the answer says that it is coming soon: no pill
			// says it again.
			if strings.Contains(h.body, ">Coming soon<") {
				t.Errorf("%s says twice that it is coming soon", path)
			}

			main := meta(h.body, `(?s)<main[^>]*>(.*?)</main>`)
			if main == "" {
				t.Fatalf("%s has no main", path)
			}

			// No status of a real status, no figure, no history, no list
			// of incidents, and nothing that refreshes a status.
			for _, never := range []string{`class="st `, `class="verdict ok`, `class="pill ok`, `class="strip`, `id="outages"`, `id="uptime"`, `id="status-by-day"`, `id="failures"`, "hx-trigger"} {
				if strings.Contains(main, never) {
					t.Errorf("%s holds %q", path, never)
				}
			}

			for _, never := range []string{"Operational", "is operational", "is working", "No data", "Measured by us", "Our measurements", "Uptime", "Errors · 24 hours",
				"incidents", "Incidents", "last check", "from the official status page", "goes down", "website is up"} {
				if strings.Contains(squeeze(main), never) {
					t.Errorf("%s says %q of a provider with no status", path, never)
				}
			}

			if title := meta(h.body, `<title>(.*?)</title>`); strings.Contains(title, "uptime") {
				t.Errorf("%s is titled %q; a page with no figure does not promise uptime", path, title)
			}

			desc := html.UnescapeString(meta(h.body, `<meta name="description" content="([^"]*)"`))
			if !strings.Contains(desc, "coming soon") || !strings.Contains(desc, "no status page that we can read, and we do not call it") || strings.Contains(desc, "operational") {
				t.Errorf("%s is described as %q", path, desc)
			}

			if strings.Contains(html.UnescapeString(h.body), "is working") || strings.Contains(h.body, "We label each signal") {
				t.Errorf("%s says in its markup that a provider with no status is working, or names signals it lacks", path)
			}
		}

		// The form is there whether or not alerts are live: it is a list
		// for coverage, not for the feature.
		lw, _ := site(t)

		for i, caps := range []Capabilities{capsPaid, account.Deps{}.Capabilities()} {
			if caps.Live("alerts") != (i == 0) {
				t.Fatal("fixture: the two capability sets do not differ in alerts")
			}

			for path, body := range map[string]string{
				"/status/" + slug:       with(t, lw, caps, lw.status, map[string]string{"slug": slug}),
				"/is-" + slug + "-down": with(t, lw, caps, lw.isDown, map[string]string{"slug": slug}),
			} {
				for _, want := range form {
					if !strings.Contains(body, want) {
						t.Errorf("%s with alerts live %v lacks %s", path, caps.Live("alerts"), want)
					}
				}
			}
		}

		// The badge of a README keeps answering, in the neutral colour.
		badge := do(t, w.badge, in{path: map[string]string{"slug": slug}})
		if badge.code != 200 || !strings.Contains(badge.body, ">coming soon<") || !strings.Contains(badge.body, `fill="`+statusHex[status.NoData]+`"`) {
			t.Errorf("/badge/%s.svg: %d %q; want a neutral badge that says coming soon", slug, badge.code, badge.body)
		}

		for _, never := range []string{"operational", "no data", statusHex[status.Operational]} {
			if strings.Contains(badge.body, never) {
				t.Errorf("/badge/%s.svg holds %q", slug, never)
			}
		}

		// The widget other sites frame, and the share image.
		if text := squeeze(do(t, w.embed, in{path: map[string]string{"slug": slug}}).body); !strings.Contains(text, "Coming soon") || strings.Contains(text, "No data") {
			t.Errorf("/embed/%s reads %q", slug, text)
		}

		if img := w.shareOfService(s, v, time.Now()); img.State != "Coming soon" || img.Line != "No status source yet" || img.Status != status.NoData {
			t.Errorf("%s: the share image says %q and %q in the colour of %s", slug, img.State, img.Line, img.Status.Slug())
		}

		// A search for its name says on the directory that we have no status
		// source for it, and leads to its page, which says the rest.
		found := do(t, w.tools, in{query: map[string]string{"q": name}})
		if found.location != "" || !strings.Contains(section(found.body, `id="matches"`), `href="/status/`+slug+`"`) {
			t.Errorf("a search for %q redirects to %q, or does not link its page", name, found.location)
		}

		if got := SourceNote(v); got != "" {
			t.Errorf("%s: the card's note is %q", slug, got)
		}

		// Its two pages answer a visitor and have no status yet, so the
		// sitemap lists neither, nor a page of figures or of incidents.
		paths := strings.Join(w.SitemapPaths(s), "\n") + "\n"
		for _, soon := range []string{"/status/" + slug + "\n", "/is-" + slug + "-down\n"} {
			if strings.Contains(paths, soon) {
				t.Errorf("the sitemap lists %s, which has no status", strings.TrimSpace(soon))
			}
		}

		for _, never := range []string{"/alternatives/" + slug + "\n", "/latency/" + slug + "\n", "/outages/" + slug + "\n", "/compare/" + slug + "-vs-", "-vs-" + slug + "\n"} {
			if strings.Contains(paths, never) {
				t.Errorf("the sitemap lists %s for a provider with no status", strings.TrimSpace(never))
			}
		}
	}

	// The home page counts what the board shows, and no more.
	if want := fmt.Sprintf("Live status of %d artificial intelligence (AI) services", len(board)); !strings.Contains(home.body, want) {
		t.Errorf("the home page does not say %q", want)
	}
}

// An incident recorded while a website check was a source is not shown as
// the history of a provider that is coming soon: it has no outage page.
func TestAProviderThatIsComingSoonHasNoOutagePage(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	_, alone := websiteOnly(t, w)

	v := *s.Service(alone[0])
	old := &incident.Incident{ID: 7, ServiceID: v.Def.ID, Service: v.Def.Slug, StartedAt: now.Add(-48 * time.Hour), ResolvedAt: now.Add(-47 * time.Hour), Severity: status.Major}

	with := *s
	with.Incidents = append([]*incident.Incident{old}, s.Incidents...)

	// The same incident gives a provider with a status its outage page.
	other := s.Service("cursor")
	if other == nil || other.Status == status.NoData {
		t.Fatal("fixture: cursor has no status")
	}

	mine := *old
	mine.ServiceID = other.Def.ID
	with.Incidents = append([]*incident.Incident{&mine}, with.Incidents...)

	if _, ok := outagesOf(&with, other, now); !ok {
		t.Fatal("fixture: an incident does not give a provider with a status an outage history")
	}

	if _, ok := outagesOf(&with, &v, now); ok {
		t.Errorf("%s is coming soon and has an outage history", v.Def.Slug)
	}
}

// A website that answers is never an uptime figure: not on the pages of a
// service we only load the website of, not on a list that names it, and not
// in the widget other sites frame.
func TestAWebsiteCheckReachesNoUptimeFigure(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	page, alone := websiteOnly(t, w)
	month := now.Format("2006-01")

	rep := Build(s, month, now)
	if rep == nil || rep.Measured() == 0 {
		t.Fatal("the fixture's report has no measured row: a missing figure would prove nothing")
	}

	rows := map[string]ReportRow{}
	for _, r := range rep.Rows {
		rows[r.Slug] = r
	}

	// The fixture can show an uptime figure: a service we call has one.
	called := do(t, w.embed, in{path: map[string]string{"slug": "openai"}})
	if !uptimeFigure.MatchString(visible(called.body)) {
		t.Fatalf("the widget of a service we call shows no uptime figure: the pattern proves nothing: %q", squeeze(called.body))
	}

	for _, slug := range append(append([]string{}, page...), alone...) {
		v := s.Service(slug)
		if v == nil || v.WebsiteCheck == status.NoData || websiteHistory(t, w, slug, now) == 0 {
			t.Fatalf("fixture: %s has no website check with history: %+v", slug, v)
		}

		if v.HasUptime || v.Has90d || len(KnownDays(v.Days)) != 0 || v.SparkPoints != 0 || v.Errors24h != 0 {
			t.Errorf("%s: uptime %v, long run %v, %d days, %d sparkline points, errors %v; a website check gives no figure",
				slug, v.HasUptime, v.Has90d, len(KnownDays(v.Days)), v.SparkPoints, v.Errors24h)
		}

		if r, ok := rows[slug]; ok && (r.Days != 0 || r.Uptime != 0 || r.WorstDay != "") {
			t.Errorf("%s: the report row carries a figure: %+v", slug, r)
		}

		if line := shareLine(v); uptimeFigure.MatchString(line) {
			t.Errorf("%s: the share image says %q", slug, line)
		}

		for path, h := range map[string]out{
			"/status/" + slug:       do(t, w.status, in{path: map[string]string{"slug": slug}}),
			"/is-" + slug + "-down": do(t, w.isDown, in{path: map[string]string{"slug": slug}}),
			"/embed/" + slug:        do(t, w.embed, in{path: map[string]string{"slug": slug}}),
		} {
			if h.code != 200 {
				t.Fatalf("%s: %d", path, h.code)
			}

			if got := uptimeFigure.FindString(visible(h.body)); got != "" {
				t.Errorf("%s shows an uptime figure for a service we only load the website of: %q", path, got)
			}

			// The description and the structured data are read by search
			// engines and by previews.
			if got := uptimeFigure.FindString(h.body); got != "" {
				t.Errorf("%s carries an uptime figure in its markup: %q", path, got)
			}
		}
	}
}

// A provider with an official status page stands on that page. Its website
// check is a note on its own pages and the source of nothing.
func TestAProviderWithAnOfficialPageStandsOnIt(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	page, _ := websiteOnly(t, w)

	tools := do(t, w.tools, in{})
	if tools.code != 200 {
		t.Fatalf("/tools: %d", tools.code)
	}

	tags := map[string]string{}

	for _, m := range tileTag.FindAllStringSubmatch(wholeDirectory(t, w), -1) {
		tags[strings.Fields(m[2])[0]] = m[4]
	}

	rep := Build(s, now.Format("2006-01"), now)
	if rep == nil {
		t.Fatal("the fixture has no report for its own month")
	}

	rows := map[string]ReportRow{}
	for _, r := range rep.Rows {
		rows[r.Slug] = r
	}

	const tipM, tipO = `data-tip="Measured by us"`, `data-tip="Official status page"`

	for _, slug := range page {
		v := s.Service(slug)
		if v == nil || v.Official == status.NoData || v.WebsiteCheck == status.NoData {
			t.Fatalf("%s: the fixture lacks its official reading or its website check: %+v", slug, v)
		}

		if v.Source != engine.SourceOfficial || v.Status != v.Official {
			t.Errorf("%s: %q from %q; want what its official page says (%q)", slug, v.Status.Label(), v.Source, v.Official.Label())
		}

		if measuredHow(v) != howNone || v.HasM || v.Measured != status.NoData {
			t.Errorf("%s stands on a signal of ours (%v, measured %s); want none beside its official page", slug, measuredHow(v), v.Measured.Slug())
		}

		if got := sourceLine(v); got != "from the official status page" {
			t.Errorf("%s: the source line is %q", slug, got)
		}

		if got := SourceNote(v); got != "From the official status page" {
			t.Errorf("%s: the card's note is %q", slug, got)
		}

		if got := shareLine(v); got != "From the official status page" {
			t.Errorf("%s: the share image says %q", slug, got)
		}

		tile, ok := tags[slug]
		if !ok {
			t.Fatalf("/tools has no tile for %s", slug)
		}

		if strings.Contains(tile, tipM) || !strings.Contains(tile, tipO) {
			t.Errorf("%s: its tile carries M %v and O %v; want O alone", slug, strings.Contains(tile, tipM), strings.Contains(tile, tipO))
		}

		row, ok := rows[slug]
		if !ok {
			t.Fatalf("the report has no row for %s", slug)
		}

		if row.Source != "Official status page" || row.SourceTag().Letter != "O" || row.Days != 0 {
			t.Errorf("%s: the report row is %+v; want the official page as its source and no uptime figure", slug, row)
		}

		body := do(t, w.status, in{path: map[string]string{"slug": slug}})
		if body.code != 200 {
			t.Fatalf("/status/%s: %d", slug, body.code)
		}

		text := squeeze(body.body)

		for _, never := range []string{"Uptime · 24 hours", "Measured by us", "Coming soon", "coming soon"} {
			if strings.Contains(text, never) {
				t.Errorf("/status/%s says %q of a provider that stands on its official page", slug, never)
			}
		}

		// The website check is still shown, as a note of its own.
		for _, want := range []string{"from the official status page", "Status by day",
			"Website check Answering · we load its public website on a schedule; we do not call the product itself. It is a note: it never decides the status"} {
			if !strings.Contains(text, want) {
				t.Errorf("/status/%s lacks %q", slug, want)
			}
		}

		down := do(t, w.isDown, in{path: map[string]string{"slug": slug}})
		if down.code != 200 {
			t.Fatalf("/is-%s-down: %d", slug, down.code)
		}

		if got := answerDetail(v, now, false); !strings.HasPrefix(got, "We last read it ") || strings.Contains(got, "website") {
			t.Errorf("%s: the answer's detail is %q; want what the official page reports", slug, got)
		}

		if text := squeeze(down.body); strings.Contains(text, "Endpoint checks") || strings.Contains(text, "Our measurements") ||
			!strings.Contains(text, "Website check Answering We only load its public website. This never sets the status") {
			t.Errorf("/is-%s-down does not show the website check as the note it is", slug)
		}
	}
}

// A website that stops answering while the official page reports no problem
// does not change what a page says of the provider. The failed check is a
// note on the status page.
func TestAFailedWebsiteCheckIsANoteBesideTheOfficialPage(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	page, _ := websiteOnly(t, w)

	// A copy: the snapshot is shared.
	v := *w.Engine.Snapshot().Public().Service(page[0])
	if v.Source != engine.SourceOfficial || v.Official != status.Operational || v.WebsiteCheck != status.Operational {
		t.Fatalf("fixture: %s is %q from %q, official %s, website check %s", v.Def.Slug, v.Status.Label(), v.Source, v.Official.Slug(), v.WebsiteCheck.Slug())
	}

	v.WebsiteCheck = status.Major

	if got := Answer(&v, false); got != "xAI’s status page reports no problem with Cursor" {
		t.Errorf("the answer is %q; want the official page's", got)
	}

	if got := answerDetail(&v, now, false); !strings.HasPrefix(got, "We last read it ") || !strings.HasSuffix(got, " ago, and we don’t make our own calls to this service.") {
		t.Errorf("the detail is %q; want the official page's", got)
	}

	if measured, _, _ := signalText(&v, now); strings.Contains(strings.ToLower(measured), "answering") || strings.Contains(measured, "website") {
		t.Errorf("the line of our measurements is %q; a website check is not one", measured)
	}

	if want := "Not answering · we load its public website on a schedule; we do not call the product itself. The status of " + v.Def.Name + " is the one its official page reports"; websiteNote(&v) != want {
		t.Errorf("the website note is %q, want %q", websiteNote(&v), want)
	}

	if got := statusDesc(&v, now); !strings.HasPrefix(got, "xAI’s status page reports no problem with Cursor.") {
		t.Errorf("the description is %q", got)
	}
}
