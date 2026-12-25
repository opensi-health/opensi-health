package web

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// The interest score orders the services on the home page. It is made of
// this site's own numbers only.
const (
	// An open is one visit to a provider's page: the weakest sign.
	weightOpen = 1
	// A search is someone asking for the provider by name.
	weightSearch = 2
	// A problem report is someone who could not use it just now.
	weightReport = 5
	// An incident is a reason to look at a provider for weeks after.
	weightIncident = 3
)

// The time each part of the score looks back over.
const (
	interestSpan = engine.InterestDays * 24 * time.Hour // opens and searches
	reportSpan   = 24 * time.Hour                       // problem reports
	incidentSpan = 30 * 24 * time.Hour                  // incidents
)

// watchedMax is how many services the home page lists. The directory has them
// all.
const watchedMax = 12

// crawlerWords are parts of a User-Agent that is not a person: search
// engines, link previews, uptime checks, scripts and automated browsers.
// They are compared in lower case.
var crawlerWords = []string{"bot", "crawl", "spider", "slurp", "preview", "monitor", "curl", "wget", "python", "go-http-client", "headless"}

// countable reports whether a request is a person opening a page. Only a GET
// counts, so a HEAD does not. A request without a User-Agent or with a
// crawler's is left out, and so is one from HTMX: the 30-second refresh of a
// page that is already open. Only the page counter reads the User-Agent
// here; it is not stored.
func countable(method string, h http.Header) bool {
	if method != http.MethodGet || h.Get("HX-Request") != "" {
		return false
	}

	agent := strings.ToLower(strings.TrimSpace(h.Get("User-Agent")))
	if agent == "" {
		return false
	}

	for _, word := range crawlerWords {
		if strings.Contains(agent, word) {
			return false
		}
	}

	return true
}

// opened counts one open of the page of slug for its provider. A slug may be
// an alias or a product's name; a slug with no page counts for nobody. It
// runs on every request, also one served from the cache.
func (w *Web) opened(ctx *gofr.Context, slug string) {
	if ex := httpx.From(ctx); w.Interest == nil || !countable(ex.Method, ex.Header) {
		return
	}

	if v := w.Engine.Snapshot().Public().Service(slug); present(v) {
		w.Interest.Open(v.Def.ID, w.Now())
	}
}

// searched counts one search that led to v.
func (w *Web) searched(ctx *gofr.Context, v *engine.Service) {
	if ex := httpx.From(ctx); w.Interest != nil && countable(ex.Method, ex.Header) {
		w.Interest.Search(v.Def.ID, w.Now())
	}
}

// interestScore is how much a provider is looked at: n is its opens and
// searches of the last week. Problem reports and incidents come from the
// snapshot.
func interestScore(v *engine.Service, incs []*incident.Incident, now time.Time, n engine.InterestCount) int {
	reports := 0
	for _, h := range v.Crowd.Hourly { // the last 24 hours
		reports += h
	}

	recent := 0

	for _, inc := range incs {
		if inc.ServiceID == v.Def.ID && !inc.StartedAt.After(now) && now.Sub(inc.StartedAt) <= incidentSpan {
			recent++
		}
	}

	return weightOpen*int(n.Opens) + weightSearch*int(n.Searches) + weightReport*reports + weightIncident*recent
}

// homeBoard is what the home page says of the services: how many have a status
// and how many a problem now, and the ones people look at most.
type homeBoard struct {
	All     int // every service with a status
	DownAll int // how many of them have a problem now
	// StillAll is how many further incidents are open: ones that no status
	// shows a problem from.
	StillAll int
	// Ending is true where all of those are just ending.
	Ending  bool
	Watched []tile // the ones with no problem, by interest, at most watchedMax
	// Long is the open long-running regional events. They are in no count of
	// problems.
	Long []LongEvent
}

// downRow is a service with a problem now, and its open incident where there
// is one. A status can be bad for a few minutes before an incident opens; the
// row then says no more than the status.
type downRow struct {
	Tile tile
	URL  string
	Line *IncidentLine
}

// Title is what the incident is called, or "" where that is the status the
// row shows already ("Partial outage").
func (r downRow) Title() string {
	if r.Line == nil || strings.EqualFold(r.Line.Title, r.Tile.Detail) {
		return ""
	}

	return r.Line.Title
}

func downRowOf(t tile, now time.Time) downRow {
	if inc := t.V.Open; inc != nil {
		l := RowLine(inc, now)

		return downRow{Tile: t, URL: incidentPath(inc), Line: &l}
	}

	return downRow{Tile: t, URL: "/status/" + t.V.Def.Slug}
}

// boardFor builds the home board from a snapshot. week gives a service's
// opens and searches of the last week. The list is ordered by score, and has
// no service with a problem: the line of now is about those. Ties keep the
// catalog's order, so a site with no counts shows the catalog's.
func boardFor(s *engine.Snapshot, now time.Time, week func(service uint32) engine.InterestCount) homeBoard {
	tiles := boardOf(s, now, nil)
	b := homeBoard{All: len(tiles), DownAll: problems(tiles), Long: longEvents(s)}
	b.StillAll, b.Ending = openBeside(s, tiles)
	scores := map[string]int{}

	for _, t := range tiles {
		if t.Status.Bad() {
			continue
		}

		scores[t.V.Def.Slug] = interestScore(t.V, s.Incidents, now, week(t.V.Def.ID))
		b.Watched = append(b.Watched, t)
	}

	sort.SliceStable(b.Watched, func(i, j int) bool { return scores[b.Watched[i].V.Def.Slug] > scores[b.Watched[j].V.Def.Slug] })
	b.Watched = b.Watched[:min(len(b.Watched), watchedMax)]

	return b
}

// openBeside is how many open incidents no status shows a problem from: one of
// a service that shows no problem now (it may be recovering) or has no status,
// a second one of a service with a problem, and one of another product on a
// provider's page. Without it the page would say that there are no problems
// beside an incident the list calls ongoing. A long-running event is counted
// on its own.
func openBeside(s *engine.Snapshot, tiles []tile) (n int, ending bool) {
	shown := map[uint64]bool{}

	for _, t := range tiles {
		if t.Status.Bad() && t.V.Open != nil {
			shown[t.V.Open.ID] = true
		}
	}

	ending = true

	for _, inc := range withOthers(s.Incidents, s.Others) {
		if inc.Open() && !inc.Detail.LongRunning && !shown[inc.ID] {
			n++

			ending = ending && inc.Recovering()
		}
	}

	return n, n > 0 && ending
}

// board is the home board of a snapshot, ranked by this site's page counts.
// It reads the counter in memory, never the database.
func (w *Web) board(s *engine.Snapshot, now time.Time) homeBoard {
	return boardFor(s, now, func(id uint32) engine.InterestCount { return w.Interest.Week(id, now) })
}

// relatedOf is the related services of a status page in the order the home
// board would list them: its own category first, then by what people watch
// here (interestScore). The engine picks which services; this picks their
// order.
func (w *Web) relatedOf(s *engine.Snapshot, v *engine.Service, now time.Time) []*catalog.Service {
	out := append([]*catalog.Service(nil), v.Related...)
	score := map[string]int{}

	for _, d := range out {
		if o := s.Service(d.Slug); o != nil {
			score[d.Slug] = interestScore(o, s.Incidents, now, w.Interest.Week(o.Def.ID, now))
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Category == v.Def.Category, out[j].Category == v.Def.Category
		if a != b {
			return a
		}

		return score[out[i].Slug] > score[out[j].Slug]
	})

	return out
}
