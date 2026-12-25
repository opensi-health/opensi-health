package web

import (
	"net/http"
	"slices"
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
const downMax = 8

// earlierMax is how many providers the line of ended incidents names. The
// incident list has them all.
const earlierMax = 5

// stillMax is how many further open incidents the board lists.
const stillMax = 5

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
	All      int       // every provider with a status: what the hero counts
	Down     []downRow // with a problem now, the worst first, at most downMax
	DownAll  int       // how many have a problem now, shown or not
	Still    []openRow // the open incidents that Down does not name, at most stillMax
	StillAll int       // how many those are, shown or not
	Earlier  []earlier // recovering, or ended in the last 24 hours, at most earlierMax
	// EarlierMore says that the incident list has further ones that ended in
	// that time. The line gives no number: it names services, once each.
	EarlierMore bool
	Watched     []tile // the rest, by interest, at most watchedMax
	Counted     bool   // an open or a search stands behind the order
	// Long is the open long-running regional events. They are in neither Down
	// nor any count of problems.
	Long []LongEvent
	// Checks says that a status here also comes from checks of ours, and
	// Unread names the status pages we could not read, or is empty.
	Checks bool
	Unread string
	// Late is set while our own checks are: what is read is then old.
	Late bool
}

// downRow is one row of "Problems now": a provider, and its open incident
// where there is one. A status can be bad for a few minutes before an
// incident opens; the row then says no more than the status.
type downRow struct {
	Tile tile
	URL  string
	Line *IncidentLine
	// Note is what the row says of its incident that the list has not said
	// for all of them, or "".
	Note string
}

// openRow is an open incident that the list of problems does not name.
type openRow struct {
	D          *catalog.Service // nil when it is not on the site any more
	Name, URL  string
	Line       IncidentLine
	Note, Slug string
	State      string // "Incident open" or "Recovering"
}

// Title is what the incident is called, or "" where that is the status the
// row shows already ("Partial outage").
func (r downRow) Title() string {
	if r.Line == nil || strings.EqualFold(r.Line.Title, r.Tile.Detail) {
		return ""
	}

	return r.Line.Title
}

// rowNote is what a row of "Problems now" adds: that the product is not
// known (I26), or that the times are not as the provider posted them.
func rowNote(inc *incident.Incident, l *IncidentLine) string {
	var notes []string

	if inc.Detail.ByPage {
		notes = append(notes, byPageNote)
	}

	if n := notPosted(inc); n != "" && l.Label == "" {
		notes = append(notes, n)
	}

	return strings.Join(notes, " · ")
}

func downRowOf(t tile, now time.Time) downRow {
	if inc := t.V.Open; inc != nil {
		l := RowLine(inc, now)

		return downRow{Tile: t, URL: incidentPath(inc), Line: &l, Note: rowNote(inc, &l)}
	}

	return downRow{Tile: t, URL: "/status/" + t.V.Def.Slug}
}

// earlier is one provider on the line of incidents that are over, or that
// are open with no problem at the last reading ("recovering").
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

	b := homeBoard{Late: s.MonitoringDegraded, Checks: checks, Unread: unreadLine(s), All: len(tiles), Long: longEvents(s)}

	var down, rest []tile

	scores := map[string]int{}

	for _, t := range tiles {
		if t.Status.Bad() {
			down = append(down, t)

			continue
		}

		n := week(t.V.Def.ID)
		scores[t.V.Def.Slug] = interestScore(t.V, s.Incidents, now, n)
		b.Counted = b.Counted || n.Opens+n.Searches > 0

		rest = append(rest, t)
	}

	sort.SliceStable(down, func(i, j int) bool { return down[i].Status > down[j].Status })

	// A bad day for many at once must not push the page down: the worst
	// are shown, and the directory, trouble first, has the rest.
	b.DownAll = len(down)
	for _, t := range down[:min(len(down), downMax)] {
		b.Down = append(b.Down, downRowOf(t, now))
	}

	sort.SliceStable(rest, func(i, j int) bool { return scores[rest[i].V.Def.Slug] > scores[rest[j].V.Def.Slug] })

	b.Still = stillOpenOf(s, tiles, now)
	b.StillAll = len(b.Still)
	b.Still = b.Still[:min(len(b.Still), stillMax)]
	b.Earlier = earlierOf(s.Incidents, rest, now)
	cut := len(b.Earlier) > earlierMax
	b.Earlier = b.Earlier[:min(len(b.Earlier), earlierMax)]
	b.EarlierMore = cut || endedBeside(s, b.Earlier, now)

	if len(rest) > watchedMax {
		rest = rest[:watchedMax]
	}

	b.Watched = rest

	return b
}

// earlierOf names each provider of rest whose incident is recovering, once
// for each such incident, and
// then each whose latest one ended in the last 24 hours, the latest first. A
// provider with an incident still open and not recovering is left out: that
// one has not ended.
func earlierOf(incs []*incident.Incident, rest []tile, now time.Time) []earlier {
	last := map[uint32]*incident.Incident{}
	open := map[uint32]*incident.Incident{}

	for _, inc := range incs {
		switch {
		case inc.Open():
			// One that is not recovering decides for the provider.
			if o := open[inc.ServiceID]; o == nil || o.Recovering() {
				open[inc.ServiceID] = inc
			}
		case inc.ResolvedAt.After(now) || now.Sub(inc.ResolvedAt) > earlierSpan:
		case last[inc.ServiceID] == nil || inc.ResolvedAt.After(last[inc.ServiceID].ResolvedAt):
			last[inc.ServiceID] = inc
		}
	}

	var out []earlier

	for _, t := range rest {
		o, inc := open[t.V.Def.ID], last[t.V.Def.ID]

		switch {
		case o != nil && o.Recovering():
			for _, r := range recoveringOf(incs, t.V.Def.ID) {
				out = append(out, earlier{Name: t.Name, Ago: recoveringNow, URL: incidentPath(r), at: now})
			}
		case o == nil && inc != nil:
			out = append(out, earlier{Name: t.Name, Ago: Ago(inc.ResolvedAt, now), URL: incidentPath(inc), at: inc.ResolvedAt})
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].at.After(out[j].at) })

	return out
}

// endedBeside reports whether an incident that ended in the last 24 hours is
// not among the named ones.
func endedBeside(s *engine.Snapshot, named []earlier, now time.Time) bool {
	return slices.ContainsFunc(withOthers(s.Incidents, s.Others), func(inc *incident.Incident) bool {
		return !inc.Open() && !inc.ResolvedAt.After(now) && now.Sub(inc.ResolvedAt) <= earlierSpan &&
			!slices.ContainsFunc(named, func(e earlier) bool { return e.URL == incidentPath(inc) })
	})
}

// stillOpenOf is each open incident that no other part of the board names, in
// the order of the incident lists: one of a provider that shows no problem
// now or has no status, a second one of a provider in Down, and one of
// another product on a provider's page. Without it the page would say "None"
// beside an incident the list calls ongoing. A long-running event is counted
// on a line of its own, and Earlier has the recovering ones it can place.
func stillOpenOf(s *engine.Snapshot, tiles []tile, now time.Time) []openRow {
	named := map[uint64]bool{}

	for _, t := range tiles {
		if t.Status.Bad() {
			if t.V.Open != nil {
				named[t.V.Open.ID] = true
			}

			continue
		}

		for _, inc := range recoveringOf(s.Incidents, t.V.Def.ID) {
			named[inc.ID] = true
		}
	}

	var out []openRow

	for _, inc := range withOthers(s.Incidents, s.Others) {
		if !inc.Open() || inc.Detail.LongRunning || named[inc.ID] {
			continue
		}

		o := openRow{Slug: inc.Service, URL: incidentPath(inc), Line: RowLine(inc, now), State: "Incident open"}
		o.Name, _ = shownIncident(s, inc)
		o.Note = rowNote(inc, &o.Line)

		if inc.Recovering() {
			o.State = "Recovering"
		}

		if l := inc.OtherLabel(); l != "" {
			o.Name = l
		} else if v := s.Service(inc.Service); v != nil {
			o.D = v.Def
		}

		out = append(out, o)
	}

	return out
}

// recoveringOf is the open incidents of a service when all of them are
// recovering, and nothing while one is not.
func recoveringOf(incs []*incident.Incident, service uint32) []*incident.Incident {
	var out []*incident.Incident

	for _, inc := range incs {
		switch {
		case inc.ServiceID != service || !inc.Open() || inc.Detail.LongRunning:
		case !inc.Recovering():
			return nil
		default:
			out = append(out, inc)
		}
	}

	return out
}

// recoveringNow is said of an open incident with no problem at its last reading.
const recoveringNow = "recovering"

// hasOpen reports whether an incident that Down does not name is still open,
// one that is recovering included.
func (b homeBoard) hasOpen() bool {
	return len(b.Still) > 0 || slices.ContainsFunc(b.Earlier, func(e earlier) bool { return e.Ago == recoveringNow })
}

// EarlierLabel opens the line of Earlier.
func (b homeBoard) EarlierLabel() string {
	for _, e := range b.Earlier {
		if e.Ago == recoveringNow {
			return "Recovering, or ended in the last 24 hours:"
		}
	}

	return "Ended in the last 24 hours:"
}

// LongLine is the one line about the long-running regional events, by the
// services they are of, or "".
func (b homeBoard) LongLine() string {
	var names []string

	for _, l := range b.Long {
		if !slices.Contains(names, l.Service) {
			names = append(names, l.Service)
		}
	}

	what := "a problem in part of its regions"
	switch {
	case len(names) == 0:
		return ""
	case len(names) > 1:
		what = "problems in part of their regions"
	case len(b.Long) > 1:
		what = strconv.Itoa(len(b.Long)) + " problems in part of its regions"
	}

	return joinAnd(names) + " " + plural(len(names), "has", "have") + " had " + what + " for more than " + strconv.Itoa(longDaysMin) + " days. Not counted as down."
}

// None is what "Problems now" says while its list is empty. The first screen
// has just given the answer for every provider: this repeats no count.
func (b homeBoard) None() string {
	switch {
	case b.Late:
		return "We can’t say right now: our own checks are running late."
	case b.All == 0:
		return "We have no status to show right now."
	case b.hasOpen() && b.Unread != "":
		return "No status we could read shows a problem right now."
	case b.hasOpen():
		return "No service’s status shows a problem right now."
	case b.Unread != "":
		return "None in what we could read right now."
	case len(b.Long) > 0:
		return "No wide problem right now."
	}

	return "None right now."
}

// From says where the board's statuses come from. User reports set none.
func (b homeBoard) From() string {
	if b.Checks {
		return "From official status pages, and our checks where we have them."
	}

	return "From official status pages."
}

// DownMore is how many with a problem the board does not show.
func (b homeBoard) DownMore() int { return b.DownAll - len(b.Down) }

// Shown reports whether the board has anything to say. An open incident is
// said even while no status could be read.
func (b homeBoard) Shown() bool {
	return b.All > 0 || len(b.Long) > 0 || len(b.Still) > 0 || len(b.Earlier) > 0
}

// StillMore is how many open incidents the second list leaves out.
func (b homeBoard) StillMore() int { return b.StillAll - len(b.Still) }

// Heading names the second part. "Most watched" is said only when an open
// or a search was counted: without one the order is the catalog's, moved by
// reports and incidents alone.
func (b homeBoard) Heading() string {
	if b.Counted {
		return "Most watched"
	}

	return "Services"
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
