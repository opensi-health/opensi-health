package web

import (
	"fmt"
	"html/template"
	"slices"
	"sort"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The first screen of the home page says four things: what is asked, what we
// do, what is wrong now, and where to name a project of your own. The picture
// beside them shows every service. What else the site knows has a page.

const (
	// nowNamed is how many services the line of now names.
	nowNamed = 2

	// oldAfter is when a small problem stops being news. A provider can leave
	// a "degraded" standing for weeks: the line then says what is newer, and
	// counts these in the link beside it. A partial or a major outage is never
	// counted there.
	oldAfter = 24 * time.Hour
)

// nowLine is the one line of the first screen about now: a sentence, or the
// services with a problem, and one quiet link to the rest.
type nowLine struct {
	Status status.Status
	// Named are the services with a problem, at most nowNamed, and More how
	// many further new or large ones there are.
	Named []nowRow
	More  int
	// Text is what the only one's incident is called, or, with none named, the
	// whole line.
	Text string
	// Since is since when the only one has it.
	Since string
	// Rest is the quiet link: the older problems, or incidents that no status
	// shows a problem from.
	Rest, RestURL string
}

// nowRow is one named service and the page of its incident.
type nowRow struct{ Slug, Name, URL string }

// nowOf is the line from the hero's words and the board.
func nowOf(s *engine.Snapshot, h Hero, b homeBoard, now time.Time) nowLine {
	l := nowLine{Status: h.Status, Text: h.Title, RestURL: "/incidents"}

	switch {
	case s.MonitoringDegraded || s.Totals.Monitored == 0:
		return l
	case b.DownAll > 0:
		l.name(s, now)

		return l
	}

	// What could not be read is never said to be fine.
	wide := ""
	if len(b.Long) > 0 {
		wide = "wide "
	}

	l.Text = "No " + wide + "problems reported right now"
	if unreadIn(s, now) > 0 {
		l.Text = "No " + wide + "problems in what we can read right now"
	}

	if n := b.StillAll + len(b.Long); n > 0 {
		l.Rest = Count(n, "open incident", "open incidents")

		// "1 open incident" under "No problems" reads as a contradiction where
		// the service is fine again and the incident is about to close.
		if b.Ending && len(b.Long) == 0 {
			l.Rest = Count(n, "incident just ending", "incidents just ending")
		}
	}

	return l
}

// fineLine is the line under the line of now: the products most visitors come
// for, when nothing we read shows a problem with them. Who asks whether Claude
// is down reads the answer without a press.
type fineLine struct {
	Status status.Status
	// Beside says that the line of now names a problem elsewhere, or an open
	// incident: "That includes" under one reads as if it were of these.
	Beside bool
	Names  []fineName
}

// fineName is one product and the page that asks whether it is down.
type fineName struct{ Name, URL string }

// fineOf is empty where nothing can be said of any of heroProducts. A product
// with an open incident, planned work or many reports from visitors is left
// out, and so is one whose page we could not read just now, whatever its
// status: nobody here says that it is fine.
func fineOf(s *engine.Snapshot, l nowLine) fineLine {
	f := fineLine{Status: status.Operational, Beside: len(l.Named) > 0 || l.Rest != ""}
	if s.MonitoringDegraded || s.Totals.Monitored == 0 || s.Catalog() == nil {
		return f
	}

	for _, slug := range heroProducts {
		v := s.Service(slug)
		if n := s.Catalog().Named(slug); n != nil {
			v = s.Service(n.Of.Slug)
		}

		if v == nil || v.Status != status.Operational || unmonitored(v) || unreadNow(v) || v.Open != nil || len(v.AlsoOpen) > 0 || otherOpen(s, v) || v.Maintenance || v.Crowd.Spike {
			continue
		}

		f.Names = append(f.Names, fineName{s.Catalog().Asked(slug), "/is-" + slug + "-down"})
	}

	return f
}

// NothingElse reports whether there is nothing to say of v beside its status:
// no open incident, planned work or wave of reports.
func NothingElse(s *engine.Snapshot, v *engine.Service) bool {
	return v.Open == nil && len(v.AlsoOpen) == 0 && !otherOpen(s, v) && !v.Maintenance && !v.Crowd.Spike
}

// otherOpen reports whether the provider's page has an incident open of
// another product than the one the status is of.
func otherOpen(s *engine.Snapshot, v *engine.Service) bool {
	return slices.ContainsFunc(s.Others, func(inc *incident.Incident) bool { return inc.ServiceID == v.Def.ID && inc.Open() })
}

// name puts what has a problem now on the line, the worst first and of the
// same kind the newest: the new and the large ones, or with none of those the
// newest of the old.
func (l *nowLine) name(s *engine.Snapshot, now time.Time) {
	fresh, old := problemsNow(s, now)

	shown := fresh[:min(len(fresh), nowNamed)]
	for _, t := range shown {
		l.Named = append(l.Named, nowRow{t.V.Def.Slug, t.Name, downRowOf(t, now).URL})
	}

	l.Status, l.Text, l.More = shown[0].Status, "", len(fresh)-len(shown)
	if len(fresh) == 1 {
		l.Text, l.Since = downRowOf(fresh[0], now).Title(), sinceOf(fresh[0].V, now)
	}

	// With more than the line names, the link is to all of them.
	if n := len(old); l.More > 0 {
		l.Rest = "See them all"
	} else if n > 0 {
		l.Rest = Count(n, "older problem", "older problems")
	}
}

// problemsNow is what has a problem now, the worst first and of the same kind
// the newest: the new and the large ones, or with none of those the newest of
// the old, and then the rest of the old.
func problemsNow(s *engine.Snapshot, now time.Time) (fresh, old []tile) {
	for _, t := range boardOf(s, now, nil) {
		switch {
		case !t.Status.Bad():
		case oldProblem(t.V, now):
			old = append(old, t)
		default:
			fresh = append(fresh, t)
		}
	}

	for _, ts := range [][]tile{fresh, old} {
		sort.SliceStable(ts, func(i, j int) bool {
			if ts[i].Status != ts[j].Status {
				return ts[i].Status > ts[j].Status
			}

			return began(ts[i].V).After(began(ts[j].V))
		})
	}

	if len(fresh) == 0 && len(old) > 0 {
		fresh, old = old[:1], old[1:]
	}

	return fresh, old
}

// sinceOf is since when a service's open incident runs, as the line says it,
// or "" with none.
func sinceOf(v *engine.Service, now time.Time) string {
	if v.Open == nil {
		return ""
	}

	since := strings.TrimPrefix(heroSince(v.Open, now), "open ")

	return strings.ToUpper(since[:1]) + since[1:]
}

// began is when a service's open incident began, or zero.
func began(v *engine.Service) time.Time {
	if v.Open == nil {
		return time.Time{}
	}

	at, _ := v.Open.Began()

	return at
}

// shownTile is the service whose status stands as the picture of the first
// point: the first one people look at that has a reading now, or nil.
func shownTile(tiles []tile) *tile {
	for i := range tiles {
		if tiles[i].Status != status.NoData {
			return &tiles[i]
		}
	}

	return nil
}

// alertPicture is an alert as we send it: the subject and the first sentence
// of internal/notify for an incident on the site.
type alertPicture struct {
	Status                  status.Status
	Name, State, Has, Title string
}

// alertShown is the alert of the worst problem now, the newest of its kind, or
// with none now of the newest incident on the site. It is nil when there is
// neither.
func alertShown(s *engine.Snapshot, now time.Time) *alertPicture {
	var shown *incident.Incident

	for _, inc := range s.Incidents {
		// Nor one we can't say the level of now: the picture says "has".
		if inc.Detail.LongRunning || inc.StartedAt.After(now) || inc.LevelUnknown() {
			continue
		}

		switch {
		case shown == nil, inc.Open() && !shown.Open():
			shown = inc
		case inc.Open() != shown.Open():
		case inc.Open() && inc.Level() != shown.Level():
			if inc.Level() > shown.Level() {
				shown = inc
			}
		case inc.StartedAt.After(shown.StartedAt):
			shown = inc
		}
	}

	if shown == nil {
		return nil
	}

	level := shown.Level()

	a := &alertPicture{Status: level, Name: shown.ServiceName, State: level.Label(), Has: statusClause(level)}
	if t := shown.Detail.OfficialTitle; !strings.EqualFold(t, a.State) {
		a.Title = strings.TrimRight(t, ".")
	}

	return a
}

// chooserApp is one app of "or use your AI". One with a Link of its own that
// fills us in needs one press: After is what is left to do there. Any other
// has a Line to paste, and Do says where. Line is the address, or a command
// that ends with {ask}, the sentence to the AI (static/chooser.js fills it
// in). Page is where the link leads without a script. Front marks an app with
// a button on the first screen, Desk one that a phone hasn't.
type chooserApp struct {
	Name, Mark, Page, After, Do, Line string
	Link                              template.URL
	Web, Front, Desk                  bool
}

// chooserApps are the apps in the order shown, the ones of one press first.
// Their links and lines are those of their pages under /ai (aiapps.go).
func chooserApps(mcpURL string, mine bool) []chooserApp {
	apps := map[string]aiApp{}
	for _, a := range aiApps(mcpURL, mine) {
		apps[a.Slug] = a
	}

	of := func(slug string, c chooserApp) chooserApp {
		a := apps[slug]
		c.Name, c.Mark, c.Page, c.Link, c.Desk = a.Name, a.Mark, AIPath+"/"+slug, a.Link, a.Computer

		return c
	}

	const terminal = "Paste this in your terminal. It adds us and asks for you."

	return []chooserApp{
		of("claude", chooserApp{After: "Press Add in Claude, then paste in a chat.", Web: true, Front: true}),
		// No link fills in the address in ChatGPT, so the press copies it.
		of("chatgpt", chooserApp{Do: "For ChatGPT Business, Enterprise and Edu. Press + there, then Add custom MCP server, and paste.",
			Line: mcpURL, Web: true, Front: true}),
		of("cursor", chooserApp{After: "Press Install in Cursor, then paste in a chat.", Front: true}),
		of("vscode", chooserApp{After: "Press Install in VS Code, then paste in its chat."}),
		of("claude-code", chooserApp{Do: terminal, Line: apps["claude-code"].Line + " && claude {ask}"}),
		of("codex", chooserApp{Do: terminal, Line: apps["codex"].Line + " && codex {ask}"}),
	}
}

// homeTiles is every service the first screen speaks of: the ones with a
// status, and the ones whose status page we could not read just now.
func homeTiles(s *engine.Snapshot, now time.Time) []tile {
	var vs []*engine.Service

	for _, v := range s.Services {
		if present(v) && (v.Status != status.NoData || unreadNow(v)) {
			vs = append(vs, v)
		}
	}

	return tilesOf(append(vs, s.Waiting...), now, nil)
}

// waitingLine names the services that have no row in the list for now: their
// status page could not be read, and nothing else is known of them.
func waitingLine(s *engine.Snapshot) string {
	var names []string

	for _, v := range s.Waiting {
		names = append(names, v.Def.FullName())
	}

	if len(names) == 0 {
		return ""
	}

	return "We can’t read " + joinAnd(names) + " right now."
}

// unreadNow reports whether a service's official status page could not be read
// just now and nothing of ours shows a problem in its place (Unread).
func unreadNow(v *engine.Service) bool {
	return !noSource(v) && v.HasO && v.Official == status.NoData && !unmonitored(v) && !v.Status.Bad()
}

// unreadIn is how many services could not be read just now.
func unreadIn(s *engine.Snapshot, now time.Time) int {
	n := 0

	for _, t := range homeTiles(s, now) {
		if unreadNow(t.V) {
			n++
		}
	}

	return n
}

// oldProblem reports whether what a service has now is a small problem of more
// than a day.
func oldProblem(v *engine.Service, now time.Time) bool {
	if v.Status != status.Degraded || v.Open == nil {
		return false
	}

	at, known := v.Open.Began()

	return known && now.Sub(at) > oldAfter
}

// cityLight is one building of the picture on the first screen, as city.js
// reads it: slug, name, category, how many listed services are known to use
// it, its status as a colour key and in words, and whether it has a logo: 0 is
// none, 1 is one, and from 2 on it also has a sign in the city, the n-1st of
// signs. Last is its place in the line for a sign while it has a problem, from
// 1, and 0 for one that has none or an old small one.
type cityLight [8]any

// cityOf is every service with a status or waiting for one, in the catalog's order. One that
// could not be read has the key "none": it is drawn neither lit nor dark.
func (w *Web) cityOf(s *engine.Snapshot, now time.Time) []cityLight {
	tiles := homeTiles(s, now)
	uses := map[string]int{}

	for _, u := range s.Impact() {
		for _, l := range u.Links {
			if l.Listed {
				uses[u.Slug]++
			}
		}
	}

	out, need := make([]cityLight, 0, len(tiles)), cityNeeds(s, now, uses)

	for _, t := range tiles {
		key, says := statusKey(t.Status), t.Detail
		if unreadNow(t.V) {
			key, says = statusKey(status.NoData), "not read right now"
		}

		out = append(out, cityLight{t.V.Def.Slug, t.Name, string(t.V.Def.Category), uses[t.V.Def.Slug], key, says, w.signOf(t.V.Def.Slug), need[t.V.Def.Slug]})
	}

	return out
}

// cityNeeds is the line of the services with a problem for a sign in the city,
// from 1: the worst first, then the best known. They are the ones that the line
// of now speaks of, so that an old small problem holds no sign for weeks. While
// our own monitoring runs late nobody is in it.
func cityNeeds(s *engine.Snapshot, now time.Time, uses map[string]int) map[string]int {
	if s.MonitoringDegraded {
		return nil
	}

	bad, _ := problemsNow(s, now)
	place := map[string]int{}

	for i, v := range s.Services {
		place[v.Def.Slug] = i
	}

	// Those with a sign of their own, then those that many others use, then by
	// the order of the catalog.
	known := func(t tile) int {
		slug := t.V.Def.Slug
		if i := slices.Index(signs, slug); i >= 0 {
			return 1<<30 - i
		}

		return uses[slug]<<16 - place[slug]
	}

	sort.SliceStable(bad, func(i, j int) bool {
		if bad[i].Status != bad[j].Status {
			return bad[i].Status > bad[j].Status
		}

		return known(bad[i]) > known(bad[j])
	})

	out := make(map[string]int, len(bad))
	for i, t := range bad {
		out[t.V.Def.Slug] = i + 1
	}

	return out
}

func (w *Web) home(ctx *gofr.Context) (any, error) {
	return w.public(ctx, "home", func() (string, *Page, error) {
		return "home", w.homeOf(w.page("", "", "/")), nil
	})
}

// weekly is GET /weekly: the form of the weekly email. While the email is not
// sent yet its waitlist takes the address instead.
func (w *Web) weekly(ctx *gofr.Context) (any, error) {
	if p := w.page("", "", weeklyPath); !p.Can("weekly_email") {
		return response.Redirect{URL: p.WeeklyHref()}, nil
	}

	return w.public(ctx, "weekly", func() (string, *Page, error) {
		return "weekly", w.page(titled("Weekly email"),
			"One email a week: the Super Intelligence (AI) service incidents we recorded and how long they lasted.", weeklyPath), nil
	})
}

// homeOf fills the home page from the snapshot the page holds.
func (w *Web) homeOf(p *Page) *Page {
	// The headline asks about AI services: the page counts those and no other,
	// and one line leads to the big services beside them.
	s := p.S.AI()
	b := w.Config.Get()
	p.Title = titled(heroTitle(b.Catalog.Asked))

	board := w.board(s, p.Now)
	hero := w.hero(s, p.Now)
	tiles := boardOf(s, p.Now, nil)

	// A card of a service whose page could not be read says that, and not what
	// a smaller check of ours shows.
	for i, t := range board.Watched {
		if unreadNow(t.V) {
			board.Watched[i].Status, board.Watched[i].Detail = status.NoData, "Not read right now"
		}
	}

	// The description counts what the answer counts.
	says := hero.Title + ": " + hero.Sub
	if !s.MonitoringDegraded && s.Totals.Monitored > 0 {
		says = hero.Title
		if bad := problems(tiles); bad > 0 {
			says = fmt.Sprintf("%d of %s %s a problem now", bad, Count(len(tiles), "service", "services"), plural(bad, "has", "have"))
		}
	}

	// The heading over the list counts every service we watch, those whose
	// status page could not be read among them. This line counts the ones
	// with a status, and says so where the two differ.
	counted := fmt.Sprintf("%d artificial intelligence (AI) services", board.All)
	if all := len(homeTiles(s, p.Now)); all != board.All {
		counted = fmt.Sprintf("%d of the %d artificial intelligence (AI) services we watch", board.All, all)
	}

	p.Desc = fmt.Sprintf("Live status of %s by OpenSI (Open Super Intelligence). %s.", counted, strings.TrimSuffix(says, "."))
	p.ShareDesc = strings.TrimSuffix(w.shareOfSite(s, p.Now).State, ".") + ". Live, from official status pages and our own checks. Get an alert when one you use breaks."
	if s.MonitoringDegraded {
		p.ShareDesc = checksLate
	}

	p.Nav, p.Live, p.LiveURL, p.City = "status", true, "/", true

	p.JSONLD = append(p.JSONLD, JSONLD(map[string]any{
		"@context": "https://schema.org", "@type": "WebSite", "name": "OpenSI Health", "url": w.BaseURL + "/",
		"alternateName": []string{"OpenSI", "Open Super Intelligence", "OpenSI Health"},
		"description":   "Independent, live status of Super Intelligence (SI) services, which most people call artificial intelligence (AI): from official status pages and our own checks, each labelled, with user reports counted beside them.",
	}))

	line := nowOf(s, hero, board, p.Now)
	all := len(homeTiles(s, p.Now))
	listed := w.listRows(s, listFilter{}, p.Now)

	p.D = map[string]any{
		"Fine": fineOf(s, line), "Basis": basisLine(s, w.Config.Get().Cost),
		"Headline": heroHeadline, "What": whatWeSay(p.OwnApp()), "Tell": tellOf(p.OwnApp(), p.Can(account.FeatureAlerts)), "Channels": p.AlertChannels(), "Sentence": p.aiSentence(), "Now": line, "Board": board,
		"All": all, "City": w.cityOf(s, p.Now), "Signs": w.signsURL(), "Host": w.hostOf(), "Apps": chooserApps(w.BaseURL+"/mcp", p.MyServices),
		"Shown": shownTile(board.Watched), "Alert": alertShown(s, p.Now), "More": moreOf(p.S),
		"Week": weekOf(listed, incidentRows(s), FirstRead(s), p.Now), "Latest": latestOf(listed),
	}

	return p
}

// weekDay is one day of "This week": the 24 hours up to End, its incidents and
// their share of the busiest day, in percent.
type weekDay struct {
	End      time.Time
	N, Share int
}

// Label is the date the day's 24 hours start on, as the bars name it.
func (d weekDay) Label() string { return d.End.Add(-24 * time.Hour).UTC().Format("2 Jan") }

// Says is the day as a screen reader says it.
func (d weekDay) Says() string { return d.Label() + ": " + Count(d.N, "incident", "incidents") }

// Y is where the day's bar starts, from the top of a plot 100 high.
func (d weekDay) Y() int { return 100 - d.Share }

// weekDays is how many days "This week" is of.
const weekDays = 7

// weekRank is a service of the ranking: its incidents this week and their
// share of the largest, in percent, for its meter.
type weekRank struct {
	Name, Slug string
	D          *catalog.Service
	N, Share   int
}

// homeWeek is "This week": the incidents of the last seven days, how many of
// them were a major outage, how many services they hit, the incidents of each
// day, and the services with the most of them, with how many more were hit.
type homeWeek struct {
	Incidents, Major, Hit int
	Days                  []weekDay
	Rank                  []weekRank
	More                  int
}

// homeRankMax is how many services the ranking of the week shows.
const homeRankMax = 5

// weekOf counts the week from the rows of the incidents list, so a vendor's
// incident over several services counts as the list shows it, each from its
// counted start, as the monthly report counts it. One not begun, one the
// provider opened before we saw it, and a long-running regional event count
// in nothing. It is nil until we have read for a whole week.
//
// The services are counted from each, the incidents of every service: a row of
// the list has one name, and an incident of two services is one of both.
func weekOf(rows []listRow, each []incidentRow, first, now time.Time) *homeWeek {
	week := now.Add(-weekDays * 24 * time.Hour)
	if first.IsZero() || first.After(week) {
		return nil
	}

	w, top := homeWeek{Days: make([]weekDay, weekDays)}, 0
	counts := func(inc *incident.Incident) bool {
		at := inc.CountStart()

		return !at.After(now) && !at.Before(week) && !apartStart(inc)
	}

	for i := range w.Days {
		w.Days[i].End = week.Add(time.Duration(i+1) * 24 * time.Hour)
	}

	for _, r := range rows {
		if !counts(r.I) {
			continue
		}

		w.Incidents++

		if r.I.Severity == status.Major { // at its worst: one that eased was still a major outage
			w.Major++
		}

		d := &w.Days[min(int(r.I.CountStart().Sub(week)/(24*time.Hour)), weekDays-1)]
		d.N++
		top = max(top, d.N)
	}

	for i, d := range w.Days {
		if top > 0 {
			w.Days[i].Share = (d.N*100 + top/2) / top
		}
	}

	var (
		order []incidentRow // the first row of each service hit
		hit   = map[string]int{}
		seen  = map[[2]string]bool{}
	)

	for _, r := range each {
		// Another product of the provider is no service of ours.
		if !counts(r.I) || r.I.Detail.Other != "" {
			continue
		}

		// Kept twice, it is still one incident of the provider's.
		if v := r.I.Detail.Vendor; v != nil && r.I.FromOfficial() {
			key := [2]string{r.I.Service, v.Key}
			if seen[key] {
				continue
			}

			seen[key] = true
		}

		if hit[r.I.Service] == 0 {
			order = append(order, r)
		}

		hit[r.I.Service]++
	}

	w.Hit = len(order)

	// Most first; among equals, the one hit most lately, as they are newest first.
	slices.SortStableFunc(order, func(a, b incidentRow) int { return hit[b.I.Service] - hit[a.I.Service] })

	for _, r := range order[:min(len(order), homeRankMax)] {
		n, most := hit[r.I.Service], hit[order[0].I.Service]
		w.Rank = append(w.Rank, weekRank{Name: r.Name, Slug: r.I.Service, D: r.D, N: n, Share: (n*100 + most/2) / most})
	}

	w.More = len(order) - len(w.Rank)

	return &w
}

// homeRecentMax is how many of the newest incidents the home page lists.
const homeRecentMax = 5

// homeLatest is the newest incidents and how many more the incidents page lists.
type homeLatest struct {
	Rows []listRow
	More int
}

// latestOf is the newest incidents of the list, in its order: newest first.
// One whose start we didn't see, as it was open before we first read the
// service or runs for weeks in a region, has no "3 h ago" to say: it is one of
// the more, which the incidents page tells of.
func latestOf(rows []listRow) homeLatest {
	out := homeLatest{Rows: make([]listRow, 0, homeRecentMax)}

	for _, r := range rows {
		if len(out.Rows) == homeRecentMax {
			break
		}

		if !apartStart(r.I) {
			out.Rows = append(out.Rows, r)
		}
	}

	out.More = len(rows) - len(out.Rows)

	return out
}
