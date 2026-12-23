package web

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The interest score orders the second part of the home board. It is made of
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

// watchedMax is how many tiles the second part of the board shows. The
// directory has them all.
const watchedMax = 12

// downMax is how many services with a problem the board shows.
const downMax = 12

// earlierSpan is how long after its end an incident is still named on the
// board.
const earlierSpan = 24 * time.Hour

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

// homeBoard is the board of the home page: what is down now, what had an
// incident today, and the providers people look at most.
type homeBoard struct {
	All     int       // every provider with a status: what the hero counts
	Down    []tile    // with a problem now, the worst first, at most downMax
	DownAll int       // how many have a problem now, shown or not
	Earlier []earlier // an incident that ended in the last 24 hours
	Watched []tile    // the rest, by interest, at most watchedMax
	Counted bool      // an open or a search stands behind the order
	Cats    []Tab     // each category with a status to show, with its count
	// Long is the open long-running regional events, and Note the rule said
	// over them. They are in neither Down nor any count of problems.
	Long []LongEvent
	Note string
	// Checks says that a status here also comes from checks of ours, and
	// Unread names the status pages we could not read, or is empty.
	Checks bool
	Unread string
}

// earlier is one provider on the "Had an incident today" line.
type earlier struct {
	Name, Ago, URL string
	at             time.Time
}

// boardFor builds the home board from a snapshot. week gives a service's
// opens and searches of the last week. A provider with a problem is in the
// first part and never in the second. The second is ordered by score; ties
// keep the catalog's order, so a site with no counts shows the catalog's.
func boardFor(s *engine.Snapshot, now time.Time, week func(service uint32) engine.InterestCount) homeBoard {
	tiles := boardOf(s, now, boardNotes(s.Incidents, now))
	checks := false

	for _, t := range tiles {
		checks = checks || t.V.Measured != status.NoData
	}

	b := homeBoard{Checks: checks, Unread: unreadLine(s), All: len(tiles), Long: longEvents(s), Note: longRule}

	var rest []tile

	scores := map[string]int{}

	for _, t := range tiles {
		if t.Status.Bad() {
			b.Down = append(b.Down, t)

			continue
		}

		n := week(t.V.Def.ID)
		scores[t.V.Def.Slug] = interestScore(t.V, s.Incidents, now, n)
		b.Counted = b.Counted || n.Opens+n.Searches > 0

		rest = append(rest, t)
	}

	sort.SliceStable(b.Down, func(i, j int) bool { return b.Down[i].Status > b.Down[j].Status })

	// A bad day for many at once must not push the page down: the worst
	// are shown, and the directory, trouble first, has the rest.
	b.DownAll = len(b.Down)
	if len(b.Down) > downMax {
		b.Down = b.Down[:downMax]
	}
	sort.SliceStable(rest, func(i, j int) bool { return scores[rest[i].V.Def.Slug] > scores[rest[j].V.Def.Slug] })

	b.Earlier = earlierOf(s.Incidents, rest, now)

	inCat := map[catalog.Category]int{}
	for _, t := range tiles {
		inCat[t.V.Def.Category]++
	}

	for _, c := range catalog.Categories {
		if n := inCat[c]; n > 0 {
			b.Cats = append(b.Cats, Tab{Label: c.Plural() + " · " + strconv.Itoa(n), URL: "/tools/" + string(c)})
		}
	}

	if len(rest) > watchedMax {
		rest = rest[:watchedMax]
	}

	b.Watched = rest

	return b
}

// earlierOf names each provider of rest whose latest incident ended in the
// last 24 hours, the latest first. A provider with an incident still open is
// left out: that one has not ended.
func earlierOf(incs []*incident.Incident, rest []tile, now time.Time) []earlier {
	last := map[uint32]*incident.Incident{}
	open := map[uint32]bool{}

	for _, inc := range incs {
		switch {
		case inc.Open():
			open[inc.ServiceID] = true
		case inc.ResolvedAt.After(now) || now.Sub(inc.ResolvedAt) > earlierSpan:
		case last[inc.ServiceID] == nil || inc.ResolvedAt.After(last[inc.ServiceID].ResolvedAt):
			last[inc.ServiceID] = inc
		}
	}

	var out []earlier

	for _, t := range rest {
		if inc := last[t.V.Def.ID]; inc != nil && !open[t.V.Def.ID] {
			out = append(out, earlier{Name: t.Name, Ago: Ago(inc.ResolvedAt, now), URL: fmt.Sprintf("/incidents/%d", inc.ID), at: inc.ResolvedAt})
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].at.After(out[j].at) })

	return out
}

// Sentence is what the board says in place of tiles when nothing is down.
// The number is the hero's.
func (b homeBoard) Sentence() string {
	wide := ""
	if len(b.Long) > 0 {
		wide = "wide "
	}

	line := "No provider reports a " + wide + "problem. " + Count(b.All, "provider", "providers") + " listed with a status."
	if b.Unread != "" {
		line = fmt.Sprintf("No %sproblem in what we could read; %s.", wide, b.Unread)
	}

	return line
}

// From says where the board's statuses come from. User reports set none.
func (b homeBoard) From() string {
	if b.Checks {
		return "from the providers’ own status pages, and our checks where we have them"
	}

	return "from the providers’ own status pages"
}

// DownLine counts what is down, when something is.
func (b homeBoard) DownLine() string {
	return fmt.Sprintf("%d of %s %s a problem", b.DownAll, Count(b.All, "provider", "providers"), plural(b.DownAll, "has", "have"))
}

// DownMore is how many with a problem the board does not show.
func (b homeBoard) DownMore() int { return b.DownAll - len(b.Down) }

// Heading names the second part. "Most watched" is said only when an open
// or a search was counted: without one the order is the catalog's, moved by
// reports and incidents alone.
func (b homeBoard) Heading() string {
	if b.Counted {
		return "Most watched"
	}

	return "Providers and tools"
}

// Rule says what the second part is ordered by, in the score's own windows.
func (b homeBoard) Rule() string {
	return fmt.Sprintf("Ordered by page opens and searches here in the last %d days, problem reports in the last %d hours and incidents in the last %d days.",
		int(interestSpan/(24*time.Hour)), int(reportSpan/time.Hour), int(incidentSpan/(24*time.Hour)))
}

// AllLink is the link to the directory, with the number the hero counts.
func (b homeBoard) AllLink() string {
	return fmt.Sprintf("All %s →", Count(b.All, "provider", "providers"))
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
