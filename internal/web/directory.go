package web

import (
	"sort"
	"strconv"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/status"
)

// perPage is how many tiles a category page holds.
const perPage = 18

// toolGroup is one category of the whole directory: every tile of it, trouble
// first, how many there are, and how many have a problem. The page shows the
// first eight of a long one until it is asked for all (.all in look.css), and
// its filter reaches the rest with no request. The home page's wall of lights
// is made of the same groups.
type toolGroup struct {
	Cat   catalog.Category
	Name  string
	URL   string
	Total int
	Bad   int
	Tiles []tile
}

// pager is where a page of a list stands, with a link to each page.
type pager struct {
	Page, Pages     int
	From, To, Total int
	Prev, Next      string
	Links           []Tab
}

// countedTab is a category of the directory's menu and how many it lists.
type countedTab struct {
	Tab
	N int
}

// troubleFirst puts the tiles with a problem first, the worst first, and those
// with no status last. It keeps catalog order otherwise.
func troubleFirst(tiles []tile) []tile {
	out := append([]tile(nil), tiles...)

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Status, out[j].Status

		switch {
		case a.Bad() != b.Bad():
			return a.Bad()
		case a.Bad():
			return a > b
		}

		return a != status.NoData && b == status.NoData
	})

	return out
}

// groupTools cuts the directory into its categories, in catalog order.
func groupTools(tiles []tile) []toolGroup {
	var out []toolGroup

	for _, c := range catalog.Categories {
		g := toolGroup{Cat: c, Name: c.Plural(), URL: "/tools/" + string(c)}

		for _, t := range tiles {
			if t.V.Def.Category != c {
				continue
			}

			g.Total++

			if t.Status.Bad() {
				g.Bad++
			}

			g.Tiles = append(g.Tiles, t)
		}

		if g.Total > 0 {
			out = append(out, g)
		}
	}

	return out
}

// tilePage is page n of the tiles, perPage to a page, and the pager under it.
// A page past the last does not exist. One page needs no pager.
func tilePage(tiles []tile, n int, path string) ([]tile, *pager, bool) {
	pages := (len(tiles) + perPage - 1) / perPage
	if pages < 1 {
		pages = 1
	}

	if n < 1 || n > pages {
		return nil, nil, false
	}

	from := (n - 1) * perPage
	to := min(from+perPage, len(tiles))

	if pages == 1 {
		return tiles, nil, true
	}

	url := func(i int) string { return pageURL(path, i) }

	pg := &pager{Page: n, Pages: pages, From: from + 1, To: to, Total: len(tiles)}
	if n > 1 {
		pg.Prev = url(n - 1)
	}

	if n < pages {
		pg.Next = url(n + 1)
	}

	for i := 1; i <= pages; i++ {
		pg.Links = append(pg.Links, Tab{Label: strconv.Itoa(i), URL: url(i), On: i == n})
	}

	return tiles[from:to], pg, true
}
