package web

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// reads gives a service readings of its official page, two of them, so that
// what they say is applied.
func reads(t *testing.T, w *Web, now time.Time, slug string, st probe.OfficialState) {
	t.Helper()

	var m *catalog.Monitor

	for _, x := range w.Engine.Snapshot().Catalog().Service(slug).Monitors {
		if x.Mode == catalog.ModeOfficial {
			m = x
		}
	}

	if m == nil {
		t.Fatalf("%s has no official page", slug)
	}

	for _, at := range []time.Time{now.Add(-2 * time.Minute), now.Add(-time.Minute), now} {
		s := st
		w.Engine.Ingest(probe.Result{MonitorID: m.ID, At: at, Class: probe.OK, Official: &s})
		w.Engine.Step(at)
	}

	w.Engine.Build(now)
}

func troubled(title string, now time.Time) probe.OfficialState {
	return probe.OfficialState{State: probe.OfficialPartial, IncidentTitle: title, IncidentStarted: now.Add(-10 * time.Minute)}
}

func quiet(t *testing.T, w *Web, now time.Time, slugs ...string) {
	t.Helper()

	for _, s := range slugs {
		reads(t, w, now, s, probe.OfficialState{State: probe.OfficialOperational})
	}
}

// addLink puts a link of the test's own in the catalog, for a case the
// shipped links no longer hold. It counts from the next snapshot built.
func addLink(w *Web, service, uses string) {
	c := w.Engine.Snapshot().Catalog()
	c.Links = append(c.Links, &catalog.Link{Service: service, Uses: uses, Kind: "other", Strength: catalog.StrengthOneOf,
		Source: "https://a.example.test/s", SaidBy: "service", Quote: "q", Checked: "2026-10-01",
		CheckedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)})
}

func affected(t *testing.T, w *Web, slug string) out {
	t.Helper()

	w.mu.Lock()
	w.cache = map[string]cached{}
	w.mu.Unlock()

	return do(t, w.affectedBy, in{url: "/affected-by/" + slug, path: map[string]string{"slug": slug}})
}

func before(t *testing.T, name, body, a, b string) {
	t.Helper()

	i, j := strings.Index(body, a), strings.Index(body, b)
	if i < 0 || j < 0 || i > j {
		t.Errorf("%s: %q (%d) does not come before %q (%d)", name, a, i, b, j)
	}
}

var feedIDRe = regexp.MustCompile(`(?s)<guid[^>]*>.*?</guid>|<link>[^<]*</link>`)

var causedRe = regexp.MustCompile(`(?i)\bcaused\b`)

func TestAffectedByOnAQuietDay(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws"}})
	quiet(t, w, now, "aws")

	res := affected(t, w, "aws")
	mustHave(t, "quiet", res.body,
		">What is affected when AWS goes down?</h1>",
		"services we track use AWS, by their own word or a supplier’s. Using it does not mean they fail with it.",
		"AWS reports no broad incident right now.",
		">Use AWS</h2>", "How we know",
		"Each link rests on words published by the company, its supplier or a partner. We never guess a cause. Many companies don’t publish what they run on, so this list is not complete.",
		`href="/methodology#links"`,
		"What past outages showed", "From the providers’ own reports, before we kept records",
		`<q class="vendor-quote">Root cause confirmed to global Amazon Web Services outage.</q>`,
		"One part uses it: ", "Source", `data-start="aws"`,
		`<title>What is affected when AWS goes down?`,
		`rel="canonical" href="https://opensi.health/affected-by/aws"`)
	mustLack(t, "quiet", res.body, "Say AWS caused it", "Also have trouble", "Also use AWS", "Groq’s API and website", "is fine", "affected right now", "no trouble")

	if causedRe.MatchString(wording.WithoutQuotes(res.body)) {
		t.Errorf("quiet: the page says caused")
	}

	before(t, "quiet", res.body, "reports no broad incident", `data-o3d`)
	before(t, "quiet", res.body, `data-o3d`, ">Use AWS</h2>")
	before(t, "quiet", res.body, "How we know", "What past outages showed")
}

func TestI77AndI79ACauseIsSaidInTheServicesOwnSentence(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws", "vercel"}})
	quiet(t, w, now, "aws")
	id := named(t, w, now, "vercel", "This is due to an ongoing AWS outage.")

	res := affected(t, w, "aws")
	mustHave(t, "named", res.body,
		">AWS incident: who names it as the cause</h1>", "1 service we track says AWS caused its trouble. AWS reports no broad incident right now.",
		"Say AWS caused it", "Vercel", "Compute, CDN and Firewall",
		`<q class="vendor-quote">This is due to an ongoing AWS outage.</q>`,
		"from Vercel’s status page, ", "UTC", `href="/incidents/`+strconv.FormatUint(id, 10)+`"`,
		`data-claim="named"`)
	before(t, "named", res.body, "Say AWS caused it", `data-o3d`)
	mustLack(t, "named", res.body, "What past outages showed", "is affected right now")

	home := do(t, w.home, in{}).body
	mustHave(t, "home", home, "1 service says an AWS incident affects it.", `href="/affected-by/aws"`, "See who")

	for _, path := range []string{"status", "isdown"} {
		h := w.status
		if path == "isdown" {
			h = w.isDown
		}

		page := do(t, h, in{path: map[string]string{"slug": "vercel"}}).body
		mustHave(t, path, page, "Vercel says AWS caused this", "Compute, CDN and Firewall",
			`<q class="vendor-quote">This is due to an ongoing AWS outage.</q>`, "What it runs on", `href="/affected-by/aws"`,
			`rounded-full dot-`)
	}
}

// A provider in trouble, and a service that uses it in trouble too: the page
// gives the provider's own report and says nothing of the other.
func TestI79NobodyNamedSaysSoAndNothingOfTheUsers(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws", "vercel"}})
	reads(t, w, now, "aws", troubled("N. Virginia: increased error rates", now))
	reads(t, w, now, "vercel", troubled("Errors on Vercel", now))

	res := affected(t, w, "aws")
	mustHave(t, "trouble", res.body,
		">AWS incident</h1>",
		`We have found no service we track that names AWS as the cause. AWS reports: <q class="vendor-quote">N. Virginia: increased error rates</q>.`,
		">Use AWS</h2>")
	mustLack(t, "trouble", res.body, "Say AWS caused it", "reports no broad incident", "affects", "have trouble",
		"incident began", "open incident", "Our incident page", `data-claim="both"`)

	if causedRe.MatchString(wording.WithoutQuotes(res.body)) {
		t.Errorf("trouble: the page says caused")
	}

	page := do(t, w.status, in{path: map[string]string{"slug": "vercel"}}).body
	home := do(t, w.home, in{}).body

	for name, body := range map[string]string{"status": page, "home": home, "feed": do(t, w.rss, in{}).body} {
		if causedRe.MatchString(body) || strings.Contains(body, "incident affects them") || strings.Contains(body, "incident affects it") {
			t.Errorf("%s: a shared bad hour is worded as a cause", name)
		}
	}
}

var (
	mainRe    = regexp.MustCompile(`(?s)<main.*</main>`)
	nodesRe   = regexp.MustCompile(`(?s)<ul data-nodes hidden>.*?</ul>`)
	runsOnRe  = regexp.MustCompile(`(?s)<section id="runs-on".*?</section>`)
	nodeLiRe  = regexp.MustCompile(`(?m)^<li data-node="([^"]*)".*$`)
	mapTileRe = regexp.MustCompile(`(?s)<li><a href="/affected-by/([^"]*)" class="tile-sm.*?</li>`)
)

// Two linked services down at once, neither naming the other: nothing on the
// pages, in the 3D data, the feeds or the records alerts are written from
// sets one beside the other. Each output for the pair is that of one alone,
// or of none.
func TestI78TwoLinkedServicesDownAtOnceAreNotRelated(t *testing.T) {
	type seen struct {
		provider, runsOn, rows string
		nodes, tiles           map[string]string
		records, feed          map[string]string
		lastmod                string
	}

	look := func(down ...string) seen {
		w, now := siteFrom(t, fixture{silent: []string{"aws", "vercel"}})
		quiet(t, w, now, "aws", "vercel")

		for _, slug := range down {
			reads(t, w, now, slug, troubled("Errors on "+slug, now))
		}

		out := seen{nodes: map[string]string{}, tiles: map[string]string{}, records: map[string]string{}, feed: map[string]string{}}

		page := affected(t, w, "aws").body
		out.provider = verRe.ReplaceAllString(nodesRe.ReplaceAllString(mainRe.FindString(page), ""), "")

		for _, m := range nodeLiRe.FindAllStringSubmatch(page, -1) {
			out.nodes[m[1]] = m[0]
		}

		body := mapPage(t, w)
		for _, m := range mapTileRe.FindAllStringSubmatch(body, -1) {
			out.tiles[m[1]] = m[0]
		}

		for _, m := range row3dRe.FindAllString(body, -1) {
			out.rows += m + "\n"
		}

		out.runsOn = runsOnRe.FindString(do(t, w.status, in{path: map[string]string{"slug": "vercel"}}).body)

		s := w.Engine.Snapshot()
		for _, slug := range []string{"aws", "vercel"} {
			if v := s.Service(slug); v.Open != nil {
				x := *v.Open
				x.ID = 0
				out.records[slug] = fmt.Sprintf("%+v", x)
			}

			feed := do(t, w.rssService, in{path: map[string]string{"slug": slug}}).body
			out.feed[slug] = feedIDRe.ReplaceAllString(feed, "")
		}

		out.lastmod = w.lastChanges(s.Public(), []string{"/affected-by/aws"})["/affected-by/aws"]

		if out.provider == "" || out.runsOn == "" || out.rows == "" || len(out.nodes) == 0 || len(out.tiles) == 0 {
			t.Fatalf("%v: nothing to compare", down)
		}

		return out
	}

	none, user, provider, both := look(), look("vercel"), look("aws"), look("aws", "vercel")

	same := func(what, got, want string) {
		t.Helper()

		if got != want {
			t.Errorf("%s differs:\n%s\n---\n%s", what, got, want)
		}
	}

	same("the provider's page, the user down", user.provider, none.provider)
	same("the provider's page, both down", both.provider, provider.provider)
	same("what it runs on, the provider down", provider.runsOn, none.runsOn)
	same("what it runs on, both down", both.runsOn, none.runsOn)

	same("the sitemap's date, the user down", user.lastmod, none.lastmod)
	same("the sitemap's date, both down", both.lastmod, provider.lastmod)

	for name, x := range map[string]seen{"user": user, "provider": provider, "both": both} {
		same("the 3D links, "+name+" down", x.rows, none.rows)
	}

	for _, each := range []struct {
		slug  string
		alone seen
	}{{"aws", provider}, {"vercel", user}} {
		same(each.slug+"'s node", both.nodes[each.slug], each.alone.nodes[each.slug])
		same(each.slug+"'s tile", both.tiles[each.slug], each.alone.tiles[each.slug])
		same(each.slug+"'s incident", both.records[each.slug], each.alone.records[each.slug])
		same(each.slug+"'s feed", both.feed[each.slug], each.alone.feed[each.slug])
	}
}

func TestI91AnUnreadablePageIsNeverCalledHealthy(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws"}})
	reads(t, w, now, "aws", probe.OfficialState{State: probe.OfficialUnknown})

	res := affected(t, w, "aws")
	mustHave(t, "unreadable", res.body, "What is affected when AWS goes down?", "We can’t read AWS’s status page right now.")
	mustLack(t, "unreadable", res.body, "no broad incident", "is fine", "operational right now")
}

func TestAffectedByNamesALongRunningEvent(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws"}})
	reads(t, w, now, "aws", probe.OfficialState{State: probe.OfficialOperational,
		LongTitle: "Bahrain: power loss", LongStarted: now.AddDate(0, -7, 0), LongRegions: "Bahrain"})

	res := affected(t, w, "aws")
	mustHave(t, "long", res.body, "What is affected when AWS goes down?", "Long-running regional event:", "Bahrain: power loss")
	mustLack(t, "long", res.body, "AWS incident:")
}

func TestI94APageUnderThreeLinksIsNotOfferedToSearch(t *testing.T) {
	w, _ := siteFrom(t, fixture{})

	res := affected(t, w, "microsoft-365")
	mustHave(t, "supplier", res.body, "What is affected when Microsoft 365 goes down?",
		"We can’t read Microsoft 365’s status. We show what other providers say about it.",
		"Anthropic", "Microsoft 365 connector", `name="robots" content="noindex"`,
		`<q class="vendor-quote">because of a Microsoft 365 service incident</q>`)
	mustLack(t, "supplier", res.body, "/status/microsoft-365", "/badge/microsoft-365")

	paths := w.SitemapPaths(w.Engine.Snapshot().Public())
	if slices.Contains(paths, "/affected-by/microsoft-365") {
		t.Error("a page under three links is in the sitemap")
	}

	for _, want := range []string{"/affected-by/aws", "/map"} {
		if !slices.Contains(paths, want) {
			t.Errorf("the sitemap lacks %s", want)
		}
	}

	if got := w.lastChanges(w.Engine.Snapshot().Public(), []string{"/affected-by/aws", "/map"}); got["/affected-by/aws"] == "" || got["/map"] == "" {
		t.Errorf("lastmod: %v", got)
	}

}

func TestAffectedByRedirectsAnAliasAndRefusesAnUnknownName(t *testing.T) {
	w, _ := siteFrom(t, fixture{})

	c := w.Config.Get().Catalog
	alias, main := "", ""

	for _, u := range w.Engine.Snapshot().Impact() {
		if s := c.Service(u.Slug); s != nil && len(s.Aliases) > 0 {
			alias, main = s.Aliases[0], s.Slug

			break
		}
	}

	if alias == "" {
		t.Fatal("no upstream has an alias")
	}

	if res := affected(t, w, alias); !strings.Contains(res.body, `<a href="/affected-by/`+main+`">Moved</a>`) {
		t.Errorf("%s: %q", alias, res.body)
	}

	if res := affected(t, w, "nope"); res.code != 404 {
		t.Errorf("unknown: %d", res.code)
	}
}

func TestMapPage(t *testing.T) {
	w, _ := siteFrom(t, fixture{})

	body := do(t, w.impactMap, in{url: "/map"}).body
	mustHave(t, "/map", body, ">What runs on what</h1>", `<section class="o3d" data-o3d`,
		`href="/affected-by/aws"`, `href="/affected-by/microsoft-365"`, "services use it", "1 service uses it",
		`href="/map" class="py-3 no-underline font-semibold text-ink" aria-current="page">Map</a>`)
	mustLack(t, "/map", body, "data-start", "who uses it</a>")
	before(t, "menu", body, ">Incidents</a>", ">Map</a>")
	before(t, "picture first", body, "data-o3d", `href="/affected-by/aws"`)

	for _, u := range w.Engine.Snapshot().Impact() {
		mustHave(t, "/map", body, `href="/affected-by/`+u.Slug+`"`)
	}

	mustHave(t, "llms.txt", do(t, w.llms, in{}).body, "https://opensi.health/map")
	mustHave(t, "methodology", do(t, w.static_("methodology"), in{}).body, `id="links"`, "Uses it", "Two claims are kept apart", "The service says it was the cause")
	mustLack(t, "methodology", do(t, w.static_("methodology"), in{}).body, "Both have trouble")
}

// A source dated more than a year ago says its date beside the words.
func TestAnOldDatedLinkSaysWhen(t *testing.T) {
	w, _ := siteFrom(t, fixture{})
	s := w.Engine.Snapshot()
	l := engine.ImpactLink{Strength: catalog.StrengthPart, Part: "apps", Dated: "2025-09-04"}
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

	if got, want := linkRow(s, "aws", l, "vercel", now).Words, "One part uses it: apps, as of "+dayOrRaw("2025-09-04"); got != want {
		t.Errorf("old: %q, want %q", got, want)
	}

	l.Dated = "2026-11-02"
	if got := linkRow(s, "aws", l, "vercel", now).Words; got != "One part uses it: apps" {
		t.Errorf("new: %q", got)
	}
}

// A provider that no link names any more has no page and no place in the
// sitemap.
func TestAProviderWithNoLinkHasNoPage(t *testing.T) {
	w, _ := siteFrom(t, fixture{})
	paths := w.SitemapPaths(w.Engine.Snapshot().Public())

	for _, slug := range []string{"supabase", "gemini-api", "neon"} {
		if res := affected(t, w, slug); res.code != 404 {
			t.Errorf("%s: %d", slug, res.code)
		}

		if slices.Contains(paths, "/affected-by/"+slug) {
			t.Errorf("%s is in the sitemap", slug)
		}

		mustLack(t, "/map", mapPage(t, w), `href="/affected-by/`+slug+`"`)
	}
}
