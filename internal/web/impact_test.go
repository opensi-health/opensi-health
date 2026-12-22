package web

import (
	"bytes"
	"compress/gzip"
	"html/template"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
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

var causedRe = regexp.MustCompile(`(?i)\bcaused\b`)

func TestAffectedByOnAQuietDay(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws"}})
	quiet(t, w, now, "aws")

	res := affected(t, w, "aws")
	mustHave(t, "quiet", res.body,
		">What is affected when AWS goes down?</h1>",
		"services we track use AWS, by their own word or a supplier’s. Using it does not mean they fail with it.",
		"AWS reports no broad incident right now.",
		"Use AWS, no trouble reported", "How we know",
		"Each link rests on words published by the company, its supplier or a partner. We never guess a cause. Many companies don’t publish what they run on, so this list is not complete.",
		`href="/methodology#links"`,
		"What past outages showed", "From the providers’ own reports, before we kept records",
		`<q class="vendor-quote">Root cause confirmed to global Amazon Web Services outage.</q>`,
		"One part uses it: ", "Source", `<div id="impact-map" hidden`, `data-selected="aws"`,
		`<title>What is affected when AWS goes down?`,
		`rel="canonical" href="https://opensi.health/affected-by/aws"`)
	mustLack(t, "quiet", res.body, "Say AWS caused it", "Also have trouble", "Groq’s API and website", "is fine", "affected right now")

	if causedRe.MatchString(res.body) {
		t.Errorf("quiet: the page says caused")
	}

	before(t, "quiet", res.body, "reports no broad incident", `id="impact-map"`)
	before(t, "quiet", res.body, `id="impact-map"`, "Use AWS, no trouble reported")
	before(t, "quiet", res.body, "How we know", "What past outages showed")
}

func TestI77AndI79ACauseIsSaidInTheServicesOwnSentence(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws", "huggingface"}})
	quiet(t, w, now, "aws")
	id := named(t, w, now, "huggingface", "This is due to an ongoing AWS outage.")

	res := affected(t, w, "aws")
	mustHave(t, "named", res.body,
		">AWS incident: who says it affects them</h1>", "1 service we track says AWS caused its trouble. AWS reports no broad incident right now.",
		"Say AWS caused it", "Hugging Face", "Hub, Git hosting",
		`<q class="vendor-quote">This is due to an ongoing AWS outage.</q>`,
		"from Hugging Face Inference’s status page, ", "UTC", `href="/incidents/`+strconv.FormatUint(id, 10)+`"`,
		`data-claim="vendor_named_it"`)
	before(t, "named", res.body, "Say AWS caused it", `id="impact-map"`)
	mustLack(t, "named", res.body, "What past outages showed", "is affected right now")

	home := do(t, w.home, in{}).body
	mustHave(t, "home", home, "1 service says an AWS incident affects it.", `href="/affected-by/aws"`, "See who")

	for _, path := range []string{"status", "isdown"} {
		h := w.status
		if path == "isdown" {
			h = w.isDown
		}

		page := do(t, h, in{path: map[string]string{"slug": "huggingface"}}).body
		mustHave(t, path, page, "Hugging Face Inference says AWS caused this", "Hub, Git hosting",
			`<q class="vendor-quote">This is due to an ongoing AWS outage.</q>`, "What it runs on", `href="/affected-by/aws"`)
	}
}

func TestI78AndI79BothInTroubleIsNeverWordedAsACause(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws", "huggingface"}})
	reads(t, w, now, "aws", troubled("N. Virginia: increased error rates", now))
	reads(t, w, now, "huggingface", troubled("Errors", now))

	res := affected(t, w, "aws")
	mustHave(t, "trouble", res.body,
		">AWS incident: who says it affects them</h1>",
		`Nobody we track so far. AWS reports: <q class="vendor-quote">N. Virginia: increased error rates</q>.`,
		"Also have trouble", "They use AWS and have an open incident too. We haven’t found AWS named as the cause on their status pages.",
		"AWS’s incident began", "Hugging Face Inference’s began", `data-claim="both_in_trouble"`)
	mustLack(t, "trouble", res.body, "Say AWS caused it", "reports no broad incident")

	if causedRe.MatchString(res.body) {
		t.Errorf("trouble: the page says caused")
	}

	// Nothing is said of Both on the service's own page or the home page.
	page := do(t, w.status, in{path: map[string]string{"slug": "huggingface"}}).body
	home := do(t, w.home, in{}).body

	for name, body := range map[string]string{"status": page, "home": home, "feed": do(t, w.rss, in{}).body} {
		if causedRe.MatchString(body) || strings.Contains(body, "incident affects them") || strings.Contains(body, "incident affects it") {
			t.Errorf("%s: a shared bad hour is worded as a cause", name)
		}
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

var (
	rowRe  = regexp.MustCompile(`<li data-link data-slug="([^"]*)" data-name="[^"]*" data-floor="[012]" data-claim="[a-z_]+" data-strength="[a-z-]*" data-status="[a-z-]+" data-upstream="([^"]*)"`)
	nodeRe = regexp.MustCompile(`data-node data-slug="([^"]*)" data-name="[^"]+" data-floor="[012]" data-status="[a-z-]+"`)
)

// The list holds everything the picture shows, the part is shown wherever its
// link is, and no page is too big.
func TestI90AndI92TheListHoldsEveryLinkWithItsPart(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"aws", "huggingface"}})
	reads(t, w, now, "aws", troubled("Errors", now))
	named(t, w, now, "huggingface", "This is due to an ongoing AWS outage.")

	all := w.Engine.Snapshot().Impact()
	linked := map[string]bool{}

	for _, u := range all {
		linked[u.Slug] = true

		for _, l := range u.Links {
			linked[l.Service] = true
		}
	}

	for _, u := range all {
		res := affected(t, w, u.Slug)
		want := map[[2]string]string{}

		for _, l := range u.Links {
			want[[2]string{l.Service, u.Slug}] = l.Part
		}

		for _, up := range all {
			for _, l := range up.Links {
				if l.Service == u.Slug {
					want[[2]string{u.Slug, up.Slug}] = l.Part
				}
			}
		}

		rows := rowRe.FindAllStringSubmatch(res.body, -1)
		if len(rows) != len(want) {
			t.Errorf("%s: %d rows for %d links", u.Slug, len(rows), len(want))
		}

		for _, row := range rows {
			part, ok := want[[2]string{row[1], row[2]}]
			if !ok {
				t.Errorf("%s: a row %s uses %s that is no link", u.Slug, row[1], row[2])
			}

			if part != "" && !strings.Contains(res.body, template.HTMLEscapeString(part)) {
				t.Errorf("%s: lacks the part %q", u.Slug, part)
			}
		}

		nodes := map[string]bool{}
		for _, n := range nodeRe.FindAllStringSubmatch(res.body, -1) {
			nodes[n[1]] = true
		}

		if len(nodes) != len(linked) {
			t.Errorf("%s: %d nodes for %d linked services", u.Slug, len(nodes), len(linked))
		}

		var z bytes.Buffer

		g := gzip.NewWriter(&z)
		_, _ = g.Write([]byte(res.body))
		_ = g.Close()

		if z.Len() > 40*1024 {
			t.Errorf("%s: %d bytes compressed, more than 40 KB", u.Slug, z.Len())
		}
	}
}

func TestMapPage(t *testing.T) {
	w, _ := siteFrom(t, fixture{})

	body := do(t, w.impactMap, in{url: "/map"}).body
	mustHave(t, "/map", body, ">What runs on what</h1>", `<div id="impact-map" hidden`, `data-selected="aws"`,
		`href="/affected-by/aws"`, `href="/affected-by/microsoft-365"`, "services use it", "1 service uses it",
		`href="/map" class="py-3 no-underline font-semibold text-ink" aria-current="page">Map</a>`)
	before(t, "menu", body, ">Incidents</a>", ">Map</a>")

	for _, u := range w.Engine.Snapshot().Impact() {
		mustHave(t, "/map", body, `href="/affected-by/`+u.Slug+`"`)

		if u.Slug != "aws" {
			continue
		}

		if n := len(rowRe.FindAllString(body, -1)); n < len(u.Links) {
			t.Errorf("/map: %d rows for the %d links of AWS", n, len(u.Links))
		}
	}

	mustHave(t, "llms.txt", do(t, w.llms, in{}).body, "https://opensi.health/map")
	mustHave(t, "methodology", do(t, w.static_("methodology"), in{}).body, `id="links"`, "Uses it", "Both have trouble now", "The service says it was the cause")
}
