package web

import (
	"strconv"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
)

// The whole directory is one section per category: a few tiles of each and a
// link to the rest. It stays a page of bounded length however many services
// the catalog has.
func TestTheDirectoryIsGroupedByCategory(t *testing.T) {
	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	inCat := map[catalog.Category]int{}
	for _, v := range listed(s) {
		inCat[v.Def.Category]++
	}

	body := do(t, w.tools, in{}).body
	live := section(body, `id="live"`)
	more := 0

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

		if got, want := strings.Count(group, `class="service-row`), min(n, groupShown); got != want {
			t.Errorf("%s shows %d tiles, want %d", c, got, want)
		}

		link := `href="/tools/` + string(c) + `"`
		if n > groupShown {
			more++

			if !strings.Contains(group, link) || !strings.Contains(group, "See all "+strconv.Itoa(n)+" ") {
				t.Errorf("%s has %d services and no link to all of them", c, n)
			}
		} else if strings.Contains(group, "See all") {
			t.Errorf("%s shows every service and still links to see all", c)
		}
	}

	if more == 0 {
		t.Fatal("no category is longer than a section shows: the test proves nothing")
	}

	if got := strings.Count(live, `class="service-row`); got >= len(listed(s)) {
		t.Errorf("the directory shows %d tiles of %d: every one, not a few of each", got, len(listed(s)))
	}
}

// A category is cut into pages of perPage tiles, each its own address, with
// links between them. A page past the last, or one that is not a number, is
// not a page.
func TestACategoryIsCutIntoPages(t *testing.T) {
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

		if got := strings.Count(live, `class="service-row`); got != want {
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

// The board on the home page shows at most downMax services with a problem
// however many have one, says how many in all, and offers each category.
func TestTheHomeBoardStaysShortOnABadDay(t *testing.T) {
	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	b := boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })
	if len(b.Cats) < 3 {
		t.Fatalf("the board offers %d categories", len(b.Cats))
	}

	for _, c := range b.Cats {
		if !strings.HasPrefix(c.URL, "/tools/") || !strings.Contains(c.Label, " · ") {
			t.Errorf("category link %+v", c)
		}
	}

	big := homeBoard{All: 90, DownAll: 30}
	for range downMax {
		big.Down = append(big.Down, tile{})
	}

	if big.DownMore() != 30-downMax || !strings.HasPrefix(big.DownLine(), "30 of 90 providers have") {
		t.Errorf("a bad day reads %q, %d more", big.DownLine(), big.DownMore())
	}
}
