package web

import (
	"encoding/json"
	"html"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/wording"
)

// The wording rule of the site. What a visitor, a screen reader or a feed
// reader can read says "Super Intelligence" in full: no "AI", no "artificial
// intelligence", no abbreviation "SI". The words people search by live only
// where a search engine reads them and a visitor does not: the three
// description tags and the description, keywords and alternateName of the
// structured data. A third party's name stays as its owner spells it.

var (
	wordAI     = regexp.MustCompile(`\bAI\b`)
	bareSI     = regexp.MustCompile(`\bSI\b`)
	longFormAI = regexp.MustCompile(`(?i)artificial intelligence`)

	seoMetaRe = regexp.MustCompile(`(<meta (?:name="description"|property="og:description"|name="twitter:description") content=")[^"]*(">)`)
	jsonLDRe  = regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`)
)

// seoOnlyKeys are the structured-data fields a search engine reads and a
// visitor never sees.
var seoOnlyKeys = map[string]bool{"description": true, "keywords": true, "alternateName": true}

// thirdParty is every name the catalog gives a service or a model, longest
// first: "AI" inside one of them ("Vercel AI Gateway", "Mistral AI") is the
// owner's spelling, not our word.
func thirdParty(w *Web) []string {
	seen := map[string]bool{}

	c := w.Config.Get().Catalog
	for _, s := range c.Services {
		seen[s.Name], seen[s.ShortName()], seen[s.Product] = true, true, true
	}

	for _, m := range c.Monitors {
		seen[m.Name] = true
	}

	for _, v := range w.Engine.Snapshot().Services {
		for _, m := range v.Models {
			seen[m.Name], seen[m.Via] = true, true
		}
	}

	delete(seen, "")

	out := sortedKeys(seen)
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })

	return out
}

// ownWords is a title without the third-party names in it.
func ownWords(title string, names []string) string {
	return wording.Without(title, names...)
}

func meta(body, pattern string) string {
	m := regexp.MustCompile(pattern).FindStringSubmatch(body)
	if m == nil {
		return ""
	}

	return html.UnescapeString(m[1])
}

// untied is a page with the non-breaking space that ties "Super Intelligence"
// together in a heading or a button read as the space it is.
func untied(body string) string {
	return strings.ReplaceAll(html.UnescapeString(body), "\u00a0", " ")
}

// visible is the text a reader sees: no tags, scripts or styles.
func visible(body string) string {
	body = regexp.MustCompile(`(?s)<(script|style|head)\b.*?</(script|style|head)>`).ReplaceAllString(body, " ")
	body = regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, " ")

	return html.UnescapeString(body)
}

// jsonLD is every structured-data document of a page.
func jsonLD(t *testing.T, path, body string) []map[string]any {
	t.Helper()

	var docs []map[string]any

	for _, m := range jsonLDRe.FindAllStringSubmatch(body, -1) {
		var doc map[string]any
		if err := json.Unmarshal([]byte(m[1]), &doc); err != nil {
			t.Fatalf("%s: JSON-LD does not parse: %v: %.80s", path, err, m[1])
		}

		docs = append(docs, doc)
	}

	return docs
}

// withoutSEO drops the fields only a search engine reads from a structured
// data value. An FAQ mirrors a visible FAQ, so nothing of it is dropped.
func withoutSEO(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if x["@type"] == "FAQPage" {
			return x
		}

		out := map[string]any{}

		for k, val := range x {
			if !seoOnlyKeys[k] {
				out[k] = withoutSEO(val)
			}
		}

		return out
	case []any:
		out := make([]any, 0, len(x))
		for _, val := range x {
			out = append(out, withoutSEO(val))
		}

		return out
	}

	return v
}

// shown is everything of a rendered page a visitor can come to read: the
// whole document (its text, its <title>, every attribute, inline scripts and
// the other meta tags) with only the search-only fields taken out. It is
// wider than the visible text on purpose: an alt, an aria-label, a title
// attribute, a feed's link title, a share link's text and a structured-data
// name are all in it.
func shown(t *testing.T, path, body string) string {
	t.Helper()

	body = seoMetaRe.ReplaceAllString(body, "$1$2")
	body = jsonLDRe.ReplaceAllStringFunc(body, func(s string) string {
		var doc any
		if err := json.Unmarshal([]byte(jsonLDRe.FindStringSubmatch(s)[1]), &doc); err != nil {
			t.Fatalf("%s: JSON-LD does not parse: %v", path, err)
		}

		rest, _ := json.Marshal(withoutSEO(doc))

		return " " + string(rest) + " "
	})

	// Text reaches a reader escaped for HTML, and for a URL in a share link.
	return strings.ReplaceAll(html.UnescapeString(wording.WithoutQuotes(body)), "%20", " ")
}

// everyPage is the site rendered every way a person can meet it: signed out,
// signed in, as an admin, and with nothing connected ("coming soon", where
// the waitlist stands in for sign-in, alerts, the weekly email and the paid
// plans). Each holds every sitemap URL plus /pricing, /signin, the
// dashboard, /admin and the 404 page.
func everyPage(t *testing.T, w *Web) map[string]map[string]string {
	t.Helper()

	visitors(w)

	out := map[string]map[string]string{}

	for _, v := range []struct {
		name, cookie string
		caps         Capabilities
	}{
		{"live", "", testCaps}, {"signed in", "opensi_session=ada", testCaps}, {"admin", "opensi_session=admin", testCaps},
		{"coming soon", "", capsNone}, {"coming soon, admin", "opensi_session=admin", capsNone},
	} {
		w.Caps = v.caps

		w.mu.Lock()
		w.cache = map[string]cached{}
		w.mu.Unlock()

		out[v.name] = pages(t, w, v.cookie)
	}

	w.Caps = testCaps

	return out
}

// (a) No page shows "AI", "artificial intelligence" or "SI" to a reader.
func TestNoPageShowsAIOrSI(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	names := thirdParty(w)
	checked, slips := 0, map[string]bool{}

	for variant, all := range everyPage(t, w) {
		for path, body := range all {
			if !strings.Contains(body, "</html>") {
				continue
			}

			checked++

			for _, s := range wording.Slips(shown(t, path, body), names...) {
				// One line per fault, not one per page and variant that repeats it.
				if !slips[s] {
					slips[s] = true

					t.Errorf("%s (%s): %q", path, variant, s)
				}
			}
		}
	}

	t.Logf("%d renders checked, %d distinct slips", checked, len(slips))

	if checked < 300 {
		t.Fatalf("only %d renders were checked", checked)
	}
}

// The embed widget is a fragment on somebody else's page, the badge is an
// image there, and the feed is read in a feed reader: none of them is a page
// of the sweep above, and each is read by a person.
func TestFeedBadgeAndWidgetSayTheTermInFull(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	names := thirdParty(w)
	slug := map[string]string{"slug": "openai"}

	for name, body := range map[string]string{
		"/rss/incidents.xml":      do(t, w.rss, in{}).body,
		"/badge/openai.svg":       do(t, w.badge, in{path: slug}).body,
		"/embed/openai":           do(t, w.embed, in{path: slug}).body,
		"the API page's markdown": meta(do(t, w.static_("docs_api"), in{}).body, `data-copy="([^"]*)"`),
	} {
		if strings.TrimSpace(body) == "" {
			t.Errorf("%s: nothing to read", name)
		}

		for _, s := range wording.Slips(html.UnescapeString(body), names...) {
			t.Errorf("%s: %q", name, s)
		}
	}

	// The badge names itself the way the owner chose.
	if got, want := BadgeName("openai", "Operational"), "openai Super Intelligence status: Operational · OpenSI Health"; got != want {
		t.Errorf("the badge is named %q, want %q", got, want)
	}

	feed := do(t, w.rss, in{}).body
	for _, want := range []string{"<title>OpenSI Health: Super Intelligence incidents</title>", "Super Intelligence services"} {
		if !strings.Contains(feed, want) {
			t.Errorf("the feed does not say %q", want)
		}
	}
}

// (b) and (c). The title promotes the product's word: it says
// "Super Intelligence" once, names OpenSI, and carries neither "AI" nor "SI".
// The description is where the searcher's word lives: it says "AI" once and
// "Super Intelligence" once, never "SI", and the social cards repeat it. No
// two pages share a title or a description.
func TestTitlesSayTheTermAndDescriptionsCarryTheSearchTerm(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	titles, descs := map[string]string{}, map[string]string{}
	long, longTitles := 0, 0
	names := thirdParty(w)
	paths := append(w.SitemapPaths(w.Engine.Snapshot().Public()), "/pricing")

	var over []string

	for _, path := range paths {
		h, params := route(w, path)
		if h == nil {
			t.Errorf("%s: no route", path)

			continue
		}

		body := do(t, h, in{path: params}).body
		title := meta(body, `<title>([^<]*)</title>`)
		desc := meta(body, `<meta name="description" content="([^"]*)">`)
		canonical := meta(body, `<link rel="canonical" href="([^"]*)">`)

		if title == "" {
			t.Errorf("%s: no title", path)
		} else {
			if n := wording.Count(title); !titleNamesTheProduct(title) {
				t.Errorf("%s: the title says Super Intelligence %d times, want once (or the short name, when the term does not fit): %q", path, n, title)
			}

			if s := wording.Slips(title, names...); len(s) > 0 {
				t.Errorf("%s: the title uses AI or SI as a word of ours: %q", path, title)
			}
		}

		if desc == "" {
			t.Errorf("%s: no description", path)
		} else {
			own := ownWords(desc, names)

			if n := len(wordAI.FindAllString(own, -1)); n != 1 {
				t.Errorf("%s: the description says AI %d times, want once: %q", path, n, desc)
			}

			if n := wording.Count(own); n != 1 {
				t.Errorf("%s: the description says Super Intelligence %d times, want once: %q", path, n, desc)
			}

			if bad := wording.Misspelt(own); len(bad) > 0 {
				t.Errorf("%s: the description spells the term %q: %q", path, bad, desc)
			}
		}

		for name, text := range map[string]string{
			"og:title": meta(body, `<meta property="og:title" content="([^"]*)">`), "og:description": meta(body, `<meta property="og:description" content="([^"]*)">`),
			"twitter:title": meta(body, `<meta name="twitter:title" content="([^"]*)">`), "twitter:description": meta(body, `<meta name="twitter:description" content="([^"]*)">`),
		} {
			// A chat or a feed shows the site's name beside the title, and
			// the description is written for people there: it may differ
			// from the one for search engines (Page.ShareDesc).
			if strings.HasSuffix(name, "title") && (text == "" || title != text && !strings.HasPrefix(title, text+" · OpenSI")) {
				t.Errorf("%s: %s is %q, the page says %q", path, name, text, title)
			}

			if text == "" {
				t.Errorf("%s: %s is empty", path, name)
			}
		}

		if !strings.Contains(title, "OpenSI") {
			t.Errorf("%s: the title does not name OpenSI: %q", path, title)
		}

		// The structured data's own description is read by the same engines.
		for _, doc := range jsonLD(t, path, body) {
			d, ok := doc["description"].(string)
			if !ok || doc["@type"] == "FAQPage" {
				continue
			}

			if own := ownWords(d, names); !wordAI.MatchString(own) || wording.Count(own) == 0 {
				t.Errorf("%s: the %v description needs AI and Super Intelligence: %q", path, doc["@type"], d)
			}
		}

		// An alias page is the same page under another address; it names
		// the main one as canonical and is not a second page.
		if other, ok := titles[title]; ok && other != canonical {
			t.Errorf("%s and %s share the title %q", path, other, title)
		}

		if other, ok := descs[desc]; ok && other != canonical {
			t.Errorf("%s and %s share the description %q", path, other, desc)
		}

		titles[title], descs[desc] = canonical, canonical

		if n := utf8.RuneCountInString(title); n > 60 {
			long++
			longTitles++

			t.Logf("%s: title of %d characters: %s", path, n, title)
		}

		// Reported, not refused: a figure or a long name can carry a
		// description past the guide.
		if n := utf8.RuneCountInString(desc); n > 160 {
			long++

			over = append(over, path)

			t.Logf("%s: description of %d characters: %s", path, n, desc)
		}
	}

	t.Logf("%d pages, %d titles or descriptions over the 60/160 guide", len(titles), long)
	t.Logf("%d URLs checked, %d titles over 60 characters, %d descriptions over 160: %s", len(paths), longTitles, len(over), strings.Join(over, " "))

	if len(titles) < 50 {
		t.Fatalf("only %d pages were checked", len(titles))
	}
}

// heroPart is one element of the home hero as a reader sees it, a line
// break kept as a line.
func heroPart(body, class string) []string {
	m := regexp.MustCompile(`(?s)<(h1|p) class="` + class + `\b[^>]*>(.*?)</(h1|p)>`).FindStringSubmatch(body)
	if m == nil {
		return nil
	}

	var lines []string

	for _, l := range regexp.MustCompile(`<br\s*/?>`).Split(m[2], -1) {
		lines = append(lines, strings.Join(strings.Fields(untied(tagRe.ReplaceAllString(l, ""))), " "))
	}

	return lines
}

// (d) The home hero is the owner's headline, word for word. What OpenSI
// stands for is said in the footer. The words people search by are in the description and the
// site-level structured data, and nowhere a visitor reads.
func TestTheHomeHeroSaysTheTermInFull(t *testing.T) {
	t.Parallel()

	w, _ := callingSite(t)
	body := do(t, w.home, in{}).body

	for class, want := range map[string][]string{
		"hero-title": {heroHeadline},
	} {
		if got := heroPart(body, class); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("the hero's %s reads %q, want %q", class, got, want)
		}
	}

	hero := section(body, `<section class="first"`)
	if !strings.Contains(hero, `class="hero-title"`) {
		t.Fatal("the home page has no first screen")
	}

	if foot := untied(visible(body[strings.Index(body, "<footer"):])); !strings.Contains(foot, "OpenSI stands for Open Super Intelligence.") {
		t.Errorf("the footer does not name Open Super Intelligence: %q", foot)
	}

	// The names in the search list are the providers' own.
	if s := wording.Slips(visible(hero), thirdParty(w)...); len(s) > 0 {
		t.Errorf("the hero says %q", s)
	}

	var site map[string]any

	for _, doc := range jsonLD(t, "/", body) {
		if doc["@type"] == "WebSite" {
			site = doc
		}
	}

	if site == nil {
		t.Fatal("no WebSite JSON-LD on the home page")
	}

	alt, _ := json.Marshal(site["alternateName"])
	for _, want := range []string{`"OpenSI"`, `"Open Super Intelligence"`, `"OpenSI Health"`} {
		if !strings.Contains(string(alt), want) {
			t.Errorf("alternateName is %s, without %s", alt, want)
		}
	}

	if name, _ := site["name"].(string); name != "OpenSI Health" {
		t.Errorf("the WebSite is named %q", name)
	}

	if got := meta(body, `<meta property="og:site_name" content="([^"]*)">`); got != "OpenSI Health" {
		t.Errorf("og:site_name is %q", got)
	}

	// The site-level entries carry all three: the short form, the long form
	// and the product's word.
	about := do(t, w.static_("about"), in{}).body
	siteDesc, _ := site["description"].(string)

	for name, d := range map[string]string{
		"the WebSite description": siteDesc,
		"the home description":    meta(body, `<meta name="description" content="([^"]*)">`),
		"the /about description":  meta(about, `<meta name="description" content="([^"]*)">`),
	} {
		if !wordAI.MatchString(d) || !longFormAI.MatchString(d) || wording.Count(d) == 0 {
			t.Errorf("%s needs AI, artificial intelligence and Super Intelligence: %q", name, d)
		}
	}

	// The visible site no longer explains itself through "AI": /about says
	// what OpenSI stands for, once, and /methodology says what we measure.
	// The footer of every page says it too, so the count is of the text.
	if n := strings.Count(visible(about[:strings.Index(about, "<footer")]), "OpenSI stands for Open Super Intelligence."); n != 1 {
		t.Errorf("/about says what OpenSI stands for %d times, want once", n)
	}

	for name, page := range map[string]string{"about": about, "methodology": do(t, w.static_("methodology"), in{}).body} {
		text := visible(page)
		if longFormAI.MatchString(text) || wording.Count(text) == 0 {
			t.Errorf("/%s must say Super Intelligence and not explain it as artificial intelligence", name)
		}
	}
}

// The strings the owner chose, as they stand under the wording rule.
func TestTheOwnersStringsAreOnThePage(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"/tools": {do(t, w.tools, in{}).body, []string{
			`>Every Super Intelligence service we track, on one live board</h1>`, "Live status for every Super Intelligence service we track: ",
		}},
		"/": {do(t, w.home, in{}).body, []string{
			`>Know when something breaks</h2>`, "We’re independent, not affiliated with any provider.",
			"Not affiliated with any provider. Names and marks belong to their owners.",
		}},
		"the 404 page": {do(t, w.status, in{path: map[string]string{"slug": "nope"}}).body, []string{`<a href="/tools" class="btn2">All Super Intelligence services</a>`}},
	} {
		for _, want := range tc.want {
			if !strings.Contains(untied(tc.body), want) {
				t.Errorf("%s does not say %q", name, want)
			}
		}
	}
}

// (e) OpenAI is a provider we monitor: its pages name it exactly, and no
// other page borrows the name.
func TestOpenAIIsNamedOnItsOwnPagesOnly(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for path, h := range map[string]func() out{
		"/status/openai":  func() out { return do(t, w.status, in{path: map[string]string{"slug": "openai"}}) },
		"/is-openai-down": func() out { return do(t, w.isDown, in{path: map[string]string{"slug": "openai"}}) },
	} {
		body := h().body

		for name, text := range map[string]string{
			"title":       meta(body, `<title>([^<]*)</title>`),
			"h1":          visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`)),
			"description": meta(body, `<meta name="description" content="([^"]*)">`),
		} {
			if !regexp.MustCompile(`\bOpenAI\b`).MatchString(text) {
				t.Errorf("%s: the %s does not name OpenAI: %q", path, name, text)
			}
		}
	}

	for name, h := range map[string]func() out{
		"about": func() out { return do(t, w.static_("about"), in{}) }, "pricing": func() out { return do(t, w.static_("pricing"), in{}) },
		"methodology": func() out { return do(t, w.static_("methodology"), in{}) }, "terms": func() out { return do(t, w.static_("terms"), in{}) },
		"privacy": func() out { return do(t, w.static_("privacy"), in{}) }, "drift title": func() out { return do(t, w.drift, in{}) },
	} {
		body := h().body
		if s := meta(body, `<title>([^<]*)</title>`) + meta(body, `<meta name="description" content="([^"]*)">`); strings.Contains(s, "OpenAI") {
			t.Errorf("%s: a page that is not about OpenAI names it: %q", name, s)
		}
	}
}
