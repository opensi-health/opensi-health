package web

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The whole directory is one section per category with every service of it, so
// that the filter finds each one with no request. A long section is folded to
// its first twelve by a checkbox and the stylesheet, with no script.
func TestTheDirectoryIsGroupedByCategory(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{episode: 35 * time.Minute})
	s := w.Engine.Snapshot().Public()

	inCat := map[catalog.Category]int{}
	bad := 0

	for _, v := range listed(s) {
		// What has a problem stands first and once, not in its category too.
		if v.Status.Bad() {
			bad++
		} else {
			inCat[v.Def.Category]++
		}
	}

	body := do(t, w.tools, in{}).body
	live := section(body, `id="live"`)
	folded := 0

	if got := listedIn(section(body, `id="down-now"`)); bad == 0 || got != bad {
		t.Errorf("%d services stand under a problem now, want %d", got, bad)
	}

	for _, c := range catalog.Categories {
		n := inCat[c]
		group := section(body, `id="cat-`+string(c)+`"`)

		if n == 0 {
			if group != "" {
				t.Errorf("%s has a section with nothing in it", c)
			}

			continue
		}

		if group == "" || !strings.Contains(live, group) {
			t.Errorf("%s has no section in #live", c)

			continue
		}

		if got := listedIn(group); got != n {
			t.Errorf("%s shows %d rows, want all %d", c, got, n)
		}

		// The rest of a long one is one press away, and the press says how
		// many there are.
		if !strings.Contains(group, `<input type="checkbox" id="all-`+string(c)+`">Show all `+strconv.Itoa(n)+"<") {
			t.Errorf("%s has no way to show all %d", c, n)
		}

		if !strings.Contains(body, `href="/tools/`+string(c)+`"`) {
			t.Errorf("%s has no link to its own page", c)
		}

		if n > 12 {
			folded++
		}
	}

	if folded == 0 {
		t.Fatal("no category is longer than a section shows at first: the test proves nothing")
	}

	css, err := os.ReadFile("../../web/static/look.css")
	if err != nil {
		t.Fatal(err)
	}

	for _, rule := range []string{".group:has(.view > :nth-child(13)) .all { display: inline-flex;", ".dir:not(.hit) .group:not(#down-now, :has(.all :checked)) .view > li:nth-child(n+13):not(:has(.g:not(.ok))) { display: none; }"} {
		if !strings.Contains(string(css), rule) {
			t.Errorf("the stylesheet does not fold a long section: no %q", rule)
		}
	}
}

// A category is cut into pages of perPage tiles, each its own address, with
// links between them. A page past the last, or one that is not a number, is
// not a page.
func TestACategoryIsCutIntoPages(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	inCat := map[catalog.Category]int{}
	for _, v := range listed(s) {
		inCat[v.Def.Category]++
	}

	var long catalog.Category

	for _, c := range catalog.Categories {
		if inCat[c] > perPage {
			long = c

			break
		}
	}

	if long == "" {
		t.Fatal("no category is longer than a page: the test proves nothing")
	}

	cat := map[string]string{"category": string(long)}
	path := "/tools/" + string(long)
	pages := (inCat[long] + perPage - 1) / perPage
	seen := map[string]bool{}

	for page := 1; page <= pages; page++ {
		res := do(t, w.tools, in{path: cat, query: map[string]string{"page": strconv.Itoa(page)}})
		if res.code != 200 {
			t.Fatalf("%s page %d: %d", path, page, res.code)
		}

		live := section(res.body, `id="live"`)
		want := min(perPage, inCat[long]-(page-1)*perPage)

		if got := listedIn(live); got != want {
			t.Errorf("page %d has %d tiles, want %d", page, got, want)
		}

		for _, m := range tileTag.FindAllStringSubmatch(live, -1) {
			if seen[m[1]] {
				t.Errorf("%s is on two pages", m[1])
			}

			seen[m[1]] = true
		}

		canonical := `<link rel="canonical" href="` + w.BaseURL + pageURL(path, page) + `"`
		if !strings.Contains(res.body, canonical) {
			t.Errorf("page %d is not its own canonical address", page)
		}

		// "And more" is said only of a page with more than the three it names.
		head, _, _ := strings.Cut(res.body, "</head>")
		if page > 1 && strings.Contains(head, " and more.") != (want > 3) {
			t.Errorf("page %d holds %d services, and its description is wrong on whether there are more", page, want)
		}

		if hasPrev := strings.Contains(res.body, `rel="prev"`); hasPrev != (page > 1) {
			t.Errorf("page %d: a link back is %v", page, hasPrev)
		}

		if hasNext := strings.Contains(res.body, `rel="next"`); hasNext != (page < pages) {
			t.Errorf("page %d: a link on is %v", page, hasNext)
		}

		if !strings.Contains(res.body, `aria-current="page"`) {
			t.Errorf("page %d does not mark itself in the pager", page)
		}
	}

	if len(seen) != inCat[long] {
		t.Errorf("the pages hold %d services of %d", len(seen), inCat[long])
	}

	for _, bad := range []string{strconv.Itoa(pages + 1), "0", "two", "-1"} {
		if res := do(t, w.tools, in{path: cat, query: map[string]string{"page": bad}}); res.code != 404 {
			t.Errorf("page %q answers %d, want 404", bad, res.code)
		}
	}

	// Every page after the first is in the sitemap.
	paths := w.SitemapPaths(s)
	for page := 2; page <= pages; page++ {
		found := false

		for _, p := range paths {
			found = found || p == pageURL(path, page)
		}

		if !found {
			t.Errorf("the sitemap has no %s", pageURL(path, page))
		}
	}
}

// On a bad day the home page stays short: the line of now names nowNamed
// services however many have a problem, and says how many more there are.
func TestTheHomePageStaysShortOnABadDay(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	now := time.Now()

	s := &engine.Snapshot{Totals: engine.Totals{Monitored: 30}}
	for i := range 30 {
		s.Services = append(s.Services, numbered(uint32(i+1), fmt.Sprintf("s%d", i), status.Degraded))
	}

	b := boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })
	if b.DownAll != 30 || len(b.Watched) != 0 {
		t.Errorf("30 down: %d counted, %d listed as fine", b.DownAll, len(b.Watched))
	}

	if l := nowOf(s, w.hero(s, now), b, now); len(l.Named) != nowNamed || l.More != 30-nowNamed || l.Rest != "See them all" {
		t.Errorf("30 down: %d named, %d more, %q", len(l.Named), l.More, l.Rest)
	}
}

// An incident we no longer hold sends the visitor to its service: the last
// five digits of its ID are its service's.
func TestAnOldIncidentLinkFindsItsService(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	get := func(id string) out {
		return do(t, w.incident, in{path: map[string]string{"id": id}})
	}

	// The Fireworks incident of a link that was shared, gone from memory.
	fw := s.Service("fireworks")
	if !present(fw) || fw.Def.ID%100000 != 67918 || s.Incident(179377254667918) != nil {
		t.Fatalf("the fixture does not hold Fireworks as the link expects: %+v", fw)
	}

	want := "/status/fireworks"
	if _, ok := outagesOf(s, fw, w.Now().UTC()); ok {
		want = "/outages/fireworks"
	}

	// The status of the move (301) is checked on a running server, in smoke.
	if loc := get("179377254667918").ex.ResponseHeader("Location"); loc != want {
		t.Fatalf("the Fireworks link moves to %q, want %q", loc, want)
	}

	// Where it is sent answers, and does not send the visitor back.
	if want == "/outages/fireworks" {
		if res := do(t, w.outages, in{path: map[string]string{"slug": "fireworks"}}); res.code != 200 {
			t.Fatalf("%s answers %d", want, res.code)
		}
	}

	// An ID no service ends with is not a page.
	taken := map[uint32]bool{}
	for _, v := range s.Services {
		taken[v.Def.ID%100000] = true
	}

	free := uint32(0)
	for taken[free] {
		free++
	}

	if res := get(strconv.FormatUint(179377200000000+uint64(free), 10)); res.code != 404 {
		t.Errorf("an ID of no service answers %d, want 404", res.code)
	}

	if res := get("not-a-number"); res.code != 404 {
		t.Errorf("a word answers %d, want 404", res.code)
	}

	// An incident we hold is its own page, not a redirect.
	if len(s.Incidents) == 0 {
		t.Fatal("the fixture holds no incident")
	}

	if inc := s.Incidents[0]; true {
		if res := get(strconv.FormatUint(inc.ID, 10)); res.code != 200 || res.ex.ResponseHeader("Location") != "" {
			t.Errorf("incident %d answers %d to %q", inc.ID, res.code, res.ex.ResponseHeader("Location"))
		}
	}
}

// The number over the list is the number of rows under it, a service with no
// status source is in neither, and "Is it down?" counts its own links. The
// page ends: the list, the suggest box, the folded checks, and no more.
func TestTheEndOfTheDirectory(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	body := do(t, w.tools, in{}).body

	rows := listedIn(section(body, `id="live"`))
	if rows == 0 || !strings.Contains(body, `<p class="small" id="count" role="status">`+strconv.Itoa(rows)+" services</p>") {
		t.Errorf("the count over the list is not the %d rows listed", rows)
	}

	_, checks, ok := strings.Cut(body, `<details id="down-checks" class="folded">`)
	checks, rest, closed := strings.Cut(checks, "</details>")

	if !ok || !closed {
		t.Fatal("/tools has no folded Is it down?")
	}

	links := strings.Count(checks, "<a href=")
	if links == 0 || !strings.Contains(checks, `<summary><h2 class="h3">Is it down?</h2>`) || strings.Contains(checks, "quick checks") {
		t.Errorf("Is it down? has %d links, or counts them", links)
	}

	// Nothing follows it but the ends of the boxes it is in.
	rest, _, _ = strings.Cut(rest, "</main>")
	if left := strings.TrimSpace(strings.ReplaceAll(rest, "</div>", "")); left != "" {
		t.Errorf("something follows the quick checks: %q", left)
	}

	// The suggest box is under the list, in the list's own column.
	_, column, _ := strings.Cut(body, `<nav class="side"`)
	at := strings.Index(column, `<section id="suggest"`)

	if at < 0 || at < strings.Index(column, `id="live"`) || at > strings.Index(column, `id="down-checks"`) {
		t.Fatal("the suggest box is not between the list and the quick checks")
	}

	if d := strings.Count(column[:at], "<div") - strings.Count(column[:at], "</div>"); d != 1 {
		t.Errorf("the suggest box is %d boxes deep in the list's column, want 1", d)
	}

	mustHave(t, "suggest", column[at:], `action="/suggest"`, `name="name"`, `name="url"`)

	// A search that names a service with no source does not change the count.
	searched := do(t, w.tools, in{query: map[string]string{"q": "midjourney"}}).body
	if got := listedIn(section(searched, `id="live"`)); got != rows || !strings.Contains(searched, ">"+strconv.Itoa(rows)+" services</p>") {
		t.Errorf("a search: %d rows listed, the list has %d", got, rows)
	}
}

// listedIn is how many services a part of the page lists: as rows, which are
// those with a problem, and as tiles.
func listedIn(part string) int {
	return strings.Count(part, `class="row svc"`) + strings.Count(part, `class="svc-tile"`) + strings.Count(part, `class="svc-tile bad"`)
}
