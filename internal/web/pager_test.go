package web

import (
	"fmt"
	"strings"
	"testing"
)

// A long list is cut into pages of ListPage rows. The first page is the list
// itself, with no parameter, so it has one address; a page the list does not
// have is not a page.
func TestPagedCutsAListAndLinksItsNeighbours(t *testing.T) {
	t.Parallel()

	rows := make([]int, 45)
	for i := range rows {
		rows[i] = i
	}

	tests := []struct {
		page       int
		ok         bool
		first, n   int
		prev, next string
	}{
		{1, true, 0, 20, "", "/incidents?page=2"},
		{2, true, 20, 20, "/incidents", "/incidents?page=3"},
		{3, true, 40, 5, "/incidents?page=2", ""},
		{4, false, 0, 0, "", ""},
		{0, false, 0, 0, "", ""},
	}

	for _, tc := range tests {
		shown, pg, ok := paged(rows, tc.page, "/incidents")
		if ok != tc.ok {
			t.Errorf("page %d: ok = %v, want %v", tc.page, ok, tc.ok)

			continue
		}

		if !ok {
			continue
		}

		if len(shown) != tc.n || shown[0] != tc.first {
			t.Errorf("page %d: %d rows from %d, want %d from %d", tc.page, len(shown), shown[0], tc.n, tc.first)
		}

		if pg == nil || pg.Page != tc.page || pg.Pages != 3 || pg.Prev != tc.prev || pg.Next != tc.next {
			t.Errorf("page %d: pager %+v, want page %d of 3, prev %q, next %q", tc.page, pg, tc.page, tc.prev, tc.next)
		}
	}

	// A list that fits one page has no pager, and an empty list is one page.
	if shown, pg, ok := paged(rows[:20], 1, "/incidents"); !ok || pg != nil || len(shown) != 20 {
		t.Errorf("20 rows: %d shown, pager %v, ok %v", len(shown), pg, ok)
	}

	if _, pg, ok := paged([]int{}, 1, "/incidents"); !ok || pg != nil {
		t.Errorf("an empty list: pager %v, ok %v", pg, ok)
	}
}

// The incident list answers its first page with and without ?page=1 words,
// refuses what is not a page number, and never shows more than ListPage past
// incidents at once.
func TestIncidentListIsPaged(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	first := do(t, w.incidents, in{})
	if first.code != 200 {
		t.Fatalf("the list answers %d", first.code)
	}

	past := first.body
	if i := strings.Index(past, "Happening now"); i >= 0 {
		past = past[i:]
	}

	if i := strings.Index(past, `</section>`); i >= 0 {
		past = past[i:]
	}

	if n := strings.Count(past, `href="/incidents/`); n > ListPage {
		t.Errorf("the first page shows %d past incidents, want at most %d", n, ListPage)
	}

	for _, bad := range []string{"0", "-1", "abc", "1.5", "01", "99999"} {
		if got := do(t, w.incidents, in{query: map[string]string{"page": bad}}); got.code != 404 {
			t.Errorf("?page=%s answers %d, want 404", bad, got.code)
		}
	}

	// When the fixture holds more than one page, the second is a page of its
	// own: its own address as canonical, its own title, a link back.
	if strings.Contains(first.body, `href="/incidents?page=2"`) {
		second := do(t, w.incidents, in{query: map[string]string{"page": "2"}})

		if second.code != 200 || !strings.Contains(second.body, `<link rel="canonical" href="`+w.BaseURL+`/incidents?page=2">`) {
			t.Errorf("page 2 answers %d, or its canonical address is not its own", second.code)
		}

		if !strings.Contains(second.body, "page 2") || !strings.Contains(second.body, `href="/incidents" rel="prev"`) {
			t.Error("page 2 does not say it is page 2, or does not link back to the first page")
		}

		if meta(second.body, `<title>(.*?)</title>`) == meta(first.body, `<title>(.*?)</title>`) {
			t.Error("page 2 has the title of page 1")
		}
	} else {
		t.Logf("the fixture's incidents fit one page; the second page is covered by TestPagedCutsAListAndLinksItsNeighbours")
	}
}

// Each page of a list after the first is a page of its own and can be
// indexed, so the sitemap lists it: one address for each page the list has,
// and none for a list that fits one page.
func TestTheSitemapListsEveryLaterPageOfAList(t *testing.T) {
	t.Parallel()

	for rows, want := range map[int]string{
		0: "", 1: "", 20: "", 21: "/incidents?page=2", 40: "/incidents?page=2",
		41: "/incidents?page=2 /incidents?page=3",
	} {
		if got := strings.Join(laterPages("/incidents", rows), " "); got != want {
			t.Errorf("%d rows: later pages %q, want %q", rows, got, want)
		}
	}

	// What the sitemap lists is what the list answers.
	for rows := 0; rows <= 61; rows++ {
		list := make([]int, rows)

		for _, u := range laterPages("/incidents", rows) {
			n := 0
			if _, err := fmt.Sscanf(u, "/incidents?page=%d", &n); err != nil {
				t.Fatalf("%q is not a page address", u)
			}

			if _, _, ok := paged(list, n, "/incidents"); !ok {
				t.Errorf("%d rows: the sitemap would list %s, which is not a page", rows, u)
			}
		}

		if _, _, ok := paged(list, len(laterPages("/incidents", rows))+2, "/incidents"); ok {
			t.Errorf("%d rows: the list has a page the sitemap would not list", rows)
		}
	}
}

// The search box of the 404 page carries its own list of providers for the script to
// show under it, and keeps the browser's list for a visitor with no script.
// A product name finds its provider: "ChatGPT" is in the row of OpenAI.
func TestSearchBoxCarriesItsOwnListOfProviders(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	res := do(t, w.status, in{path: map[string]string{"slug": "nope"}})
	if res.code != 404 {
		t.Fatalf("an unknown service answers %d", res.code)
	}

	body := res.body

	if n := strings.Count(body, `<ul id="provider-options" role="listbox"`); n != 1 {
		t.Fatalf("%d lists of providers, want 1", n)
	}

	if !strings.Contains(body, `list="provider-list"`) || !strings.Contains(body, `<datalist id="provider-list">`) {
		t.Error("the box lost the browser's own list, which a visitor with no script needs")
	}

	options := strings.Count(body, `<li role="option" aria-selected="false" data-value="`)
	if want := strings.Count(body, `<option value="`); options != want || options < 10 {
		t.Errorf("%d rows in our list, %d in the browser's; want the same, and at least 10", options, want)
	}

	if !strings.Contains(body, `data-value="OpenAI" data-name="OpenAI ChatGPT"`) {
		t.Error("typing ChatGPT would not find OpenAI")
	}

	if !strings.Contains(body, `class="combo"`) {
		t.Error("the box is not marked for the script")
	}
}
