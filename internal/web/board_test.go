package web

import (
	"bytes"
	"fmt"
	"html"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// browser is the User-Agent of a person's browser.
const browser = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15"

// person is the headers of a page opened by a person.
var person = map[string]string{"User-Agent": browser}

// The rule that keeps crawlers and our own machinery out of the count is one
// function: only a GET with a browser's User-Agent, and not the page's own
// 30-second refresh.
func TestOnlyAPersonOpeningAPageIsCounted(t *testing.T) {
	for _, tc := range []struct {
		name, method, agent string
		htmx                string
		want                bool
	}{
		{"Safari", "GET", browser, "", true},
		{"Chrome on a phone", "GET", "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Mobile Safari/537.36", "", true},
		{"Firefox", "GET", "Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0", "", true},

		{"no User-Agent", "GET", "", "", false},
		{"a blank User-Agent", "GET", "   ", "", false},
		{"Googlebot", "GET", "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", "", false},
		{"bingbot", "GET", "Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)", "", false},
		{"GPTBot", "GET", "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; GPTBot/1.2; +https://openai.com/gptbot", "", false},
		{"a crawler", "GET", "CCBot/2.0 (https://commoncrawl.org/faq/) crawl", "", false},
		{"a named crawler", "GET", "Screaming Frog SEO Spider/19.0 WebCrawler", "", false},
		{"a spider", "GET", "Sogou web spider/4.0", "", false},
		{"Baiduspider in capitals", "GET", "BAIDUSPIDER", "", false},
		{"Yahoo Slurp", "GET", "Mozilla/5.0 (compatible; Yahoo! Slurp; http://help.yahoo.com/help/us/ysearch/slurp)", "", false},
		{"a link preview", "GET", "Mozilla/5.0 (Macintosh) AppleWebKit/601.2.4 (KHTML, like Gecko) Version/9.0.1 Safari/601.2.4 facebookexternalhit/1.1 Facebot Twitterbot/1.0", "", false},
		{"a preview fetcher", "GET", "Mozilla/5.0 (compatible; Google-PageRenderer Google-InspectionTool; Preview)", "", false},
		{"an uptime monitor", "GET", "Mozilla/5.0 (compatible; UptimeRobot/2.0; http://www.uptimerobot.com/) monitor", "", false},
		{"a monitoring service", "GET", "Site24x7 Monitoring", "", false},
		{"curl", "GET", "curl/8.7.1", "", false},
		{"Wget", "GET", "Wget/1.21.4", "", false},
		{"python-requests", "GET", "python-requests/2.32.3", "", false},
		{"Python urllib", "GET", "Python-urllib/3.12", "", false},
		{"Go's client", "GET", "Go-http-client/2.0", "", false},
		{"headless Chrome", "GET", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/126.0.0.0 Safari/537.36", "", false},

		{"the page's own refresh", "GET", browser, "true", false},
		{"any HTMX request", "GET", browser, "1", false},
		{"HEAD", "HEAD", browser, "", false},
		{"POST", "POST", browser, "", false},
		{"no method", "", browser, "", false},
	} {
		h := http.Header{}
		if tc.agent != "" {
			h.Set("User-Agent", tc.agent)
		}

		if tc.htmx != "" {
			h.Set("HX-Request", tc.htmx)
		}

		if got := countable(tc.method, h); got != tc.want {
			t.Errorf("%s (%s, %q): counted = %v, want %v", tc.name, tc.method, tc.agent, got, tc.want)
		}
	}

	// The list of crawler words is short and each word is in lower case, as
	// the User-Agent is compared.
	if len(crawlerWords) == 0 || len(crawlerWords) > 12 {
		t.Fatalf("%d crawler words", len(crawlerWords))
	}

	for _, word := range crawlerWords {
		if word == "" || word != strings.ToLower(word) {
			t.Errorf("crawler word %q", word)
		}

		h := http.Header{}
		h.Set("User-Agent", "Mozilla/5.0 "+strings.ToUpper(word)+"/1.0")

		if countable("GET", h) {
			t.Errorf("a User-Agent with %q in it is counted", word)
		}
	}
}

// numbered is svc with the ID the counts are kept under.
func numbered(id uint32, slug string, st status.Status) *engine.Service {
	v := svc(slug, strings.ToUpper(slug[:1])+slug[1:], "", catalog.CatLLM, st)
	v.Def.ID = id

	return v
}

func tileSlugs(tiles []tile) string {
	out := make([]string, 0, len(tiles))
	for _, tl := range tiles {
		out = append(out, tl.V.Def.Slug)
	}

	return strings.Join(out, " ")
}

func downTiles(b homeBoard) []tile {
	var out []tile
	for _, r := range b.Down {
		out = append(out, r.Tile)
	}

	return out
}

// The board has two parts. The first is what has a problem now, the worst
// first. The second is the rest by the interest score, ties in catalog
// order, and a provider of the first part is not in it.
func TestBoardRanksTroubleFirstThenInterest(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour

	alpha, beta := numbered(1, "alpha", status.Operational), numbered(2, "beta", status.Operational)
	slow, out := numbered(3, "slow", status.Degraded), numbered(4, "out", status.Major)
	echo, fox := numbered(5, "echo", status.Operational), numbered(6, "fox", status.Operational)
	golf, hotel := numbered(7, "golf", status.Operational), numbered(8, "hotel", status.Operational)
	part := numbered(9, "part", status.Partial)
	quiet := numbered(10, "quiet", status.NoData)

	// Two reports in the last 24 hours, one of them 23 hours ago.
	beta.Crowd.Hourly[23], beta.Crowd.Hourly[0] = 1, 1

	s := &engine.Snapshot{
		Services: []*engine.Service{alpha, beta, slow, out, echo, fox, golf, hotel, part, quiet},
		Incidents: []*incident.Incident{
			{ID: 1, ServiceID: 1, Service: "alpha", StartedAt: now.Add(-29 * day), ResolvedAt: now.Add(-29*day + time.Hour)},
			{ID: 2, ServiceID: 1, Service: "alpha", StartedAt: now.Add(-3 * day), ResolvedAt: now.Add(-3*day + time.Hour)},
			{ID: 3, ServiceID: 7, Service: "golf", StartedAt: now.Add(-31 * day), ResolvedAt: now.Add(-31*day + time.Hour)}, // too old to count
		},
	}

	counts := map[uint32]engine.InterestCount{
		1: {},                         // 2 incidents               = 6
		2: {},                         // 2 reports                 = 10
		4: {Opens: 900, Searches: 90}, // down: in the first part only
		5: {Opens: 9},                 //                           = 9
		6: {Opens: 1, Searches: 4},    //                           = 9, after echo: catalog order
		8: {Searches: 1},              //                           = 2
	}

	b := boardFor(s, now, func(id uint32) engine.InterestCount { return counts[id] })

	if got, want := tileSlugs(downTiles(b)), "out part slow"; got != want {
		t.Errorf("down now = %q, want %q: the worst first", got, want)
	}

	if got, want := tileSlugs(b.Watched), "beta echo fox alpha hotel golf"; got != want {
		t.Errorf("most watched = %q, want %q", got, want)
	}

	if b.All != 9 {
		t.Errorf("the board counts %d providers, want 9: each with a status", b.All)
	}

	// The weights are the ones the score is described by.
	if weightOpen != 1 || weightSearch != 2 || weightReport != 5 || weightIncident != 3 {
		t.Errorf("weights = %d, %d, %d, %d; want 1, 2, 5, 3", weightOpen, weightSearch, weightReport, weightIncident)
	}

	for id, want := range map[uint32]int{1: 6, 2: 10, 5: 9, 6: 9, 7: 0, 8: 2} {
		v := s.Services[id-1]
		if got := interestScore(v, s.Incidents, now, counts[id]); got != want {
			t.Errorf("score of %s = %d, want %d", v.Def.Slug, got, want)
		}
	}

	// With no counts at all the order is the catalog's.
	fresh := &engine.Snapshot{Services: []*engine.Service{alpha, echo, fox, golf, hotel}}
	if got, want := tileSlugs(boardFor(fresh, now, func(uint32) engine.InterestCount { return engine.InterestCount{} }).Watched), "alpha echo fox golf hotel"; got != want {
		t.Errorf("a fresh instance shows %q, want the catalog order %q", got, want)
	}
}

// The second part shows at most twelve tiles, whatever the catalog holds,
// and the board still counts every provider.
func TestBoardShowsAtMostTwelveWatched(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	s := &engine.Snapshot{}

	for i := range 30 {
		st := status.Operational
		if i == 4 || i == 20 {
			st = status.Partial
		}

		s.Services = append(s.Services, numbered(uint32(i+1), fmt.Sprintf("p%02d", i), st))
	}

	// The last of the catalog is the most opened.
	b := boardFor(s, now, func(id uint32) engine.InterestCount {
		if id == 30 {
			return engine.InterestCount{Opens: 5}
		}

		return engine.InterestCount{}
	})

	if len(b.Watched) != watchedMax || watchedMax != 12 {
		t.Fatalf("%d tiles in the second part, want 12", len(b.Watched))
	}

	if got, want := tileSlugs(b.Watched), "p29 p00 p01 p02 p03 p05 p06 p07 p08 p09 p10 p11"; got != want {
		t.Errorf("most watched = %q, want %q", got, want)
	}

	if b.All != 30 || len(b.Down) != 2 {
		t.Errorf("the board counts %d providers and %d down, want 30 and 2", b.All, len(b.Down))
	}

	if got, want := b.AllLink(), "All 30 providers →"; got != want {
		t.Errorf("the link to the directory reads %q, want %q", got, want)
	}
}

// renderBoard is the board as the home page shows it.
func renderBoard(t *testing.T, w *Web, b homeBoard) string {
	t.Helper()

	var buf bytes.Buffer
	if err := w.sets["home"].ExecuteTemplate(&buf, "home-board", b); err != nil {
		t.Fatalf("home-board: %v", err)
	}

	return html.UnescapeString(buf.String())
}

// boardPart is one part of a rendered board: from its id to the next part.
func boardPart(body, id string) string {
	at := strings.Index(body, `id="`+id+`"`)
	if at < 0 {
		return ""
	}

	body = body[at+len(id):]

	end := len(body)

	for _, next := range []string{`id="down-now"`, `id="earlier"`, `id="watched"`, "</section>"} {
		if i := strings.Index(body, next); i >= 0 && i < end {
			end = i
		}
	}

	return body[:end]
}

func tilesIn(body string) []string {
	var out []string
	for _, m := range tileService.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}

	return out
}

// The three states of the first part: nothing down is one sentence and no
// tile; a provider that is down is a tile; an incident that ended in the
// last 24 hours is named on one line, and an older one is not.
func TestBoardSaysWhatIsDownAndWhatWasDownToday(t *testing.T) {
	w, _ := site(t)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	none := func(uint32) engine.InterestCount { return engine.InterestCount{} }

	fleet := func(bad map[string]status.Status) *engine.Snapshot {
		s := &engine.Snapshot{}

		for i, slug := range []string{"alpha", "beta", "gamma", "delta"} {
			st := status.Operational
			if b, ok := bad[slug]; ok {
				st = b
			}

			s.Services = append(s.Services, numbered(uint32(i+1), slug, st))
		}

		s.Incidents = []*incident.Incident{
			{ID: 11, ServiceID: 1, Service: "alpha", StartedAt: now.Add(-3 * time.Hour), ResolvedAt: now.Add(-2 * time.Hour)},
			{ID: 12, ServiceID: 2, Service: "beta", StartedAt: now.Add(-31 * time.Hour), ResolvedAt: now.Add(-30 * time.Hour)},
			{ID: 13, ServiceID: 3, Service: "gamma", StartedAt: now.Add(-50 * time.Minute), ResolvedAt: now.Add(-48 * time.Minute)},
			{ID: 14, ServiceID: 3, Service: "gamma", StartedAt: now.Add(-9 * time.Hour), ResolvedAt: now.Add(-8 * time.Hour)}, // an earlier one of the same provider
			{ID: 15, ServiceID: 9, Service: "gone", StartedAt: now.Add(-2 * time.Hour), ResolvedAt: now.Add(-time.Hour)},      // not on the board
		}

		return s
	}

	// Nothing is down.
	b := boardFor(fleet(nil), now, none)
	body := renderBoard(t, w, b)

	if !strings.Contains(body, ">Problems now</h2>") || !strings.Contains(body, ">None right now.</p>") || strings.Contains(body, "No provider reports a problem") {
		t.Errorf("with nothing down the list does not say so, or repeats the answer card:\n%s", body)
	}

	if strings.Contains(body, `id="down-now"`) || len(b.Down) != 0 {
		t.Errorf("with nothing down the first part has tiles:\n%s", body)
	}

	if got := strings.Join(tilesIn(body), " "); got != "gamma alpha beta delta" {
		t.Errorf("the tiles are %q, want the four of the second part, the one with two incidents first", got)
	}

	line := boardPart(body, "earlier")
	for _, want := range []string{"Ended in the last 24 hours:", `<a href="/incidents/13"`, "Gamma · 48 min ago", `<a href="/incidents/11"`, "Alpha · 2 hours ago"} {
		if !strings.Contains(line, want) {
			t.Errorf("the line of today's incidents has no %q:\n%s", want, line)
		}
	}

	if strings.Index(line, "Gamma") > strings.Index(line, "Alpha") {
		t.Errorf("the latest incident is not first:\n%s", line)
	}

	for _, gone := range []string{"Beta", "30 hours", "/incidents/12", "/incidents/14", "8 hours ago", "/incidents/15"} {
		if strings.Contains(line, gone) {
			t.Errorf("the line of today's incidents says %q:\n%s", gone, line)
		}
	}

	if len(b.Earlier) != 2 {
		t.Errorf("%d providers on the line, want 2: %+v", len(b.Earlier), b.Earlier)
	}

	// One provider is down: it is a tile of the first part and of nothing
	// else, and the sentence is gone.
	b = boardFor(fleet(map[string]status.Status{"delta": status.Major}), now, none)
	body = renderBoard(t, w, b)

	if strings.Contains(body, "None right now") || !strings.Contains(body, ">Problems now</h2>") {
		t.Errorf("with a provider down the board says nothing is, or has no heading:\n%s", body)
	}

	if got := strings.Join(tilesIn(boardPart(body, "down-now")), " "); got != "delta" {
		t.Errorf("the first part has the tiles %q, want delta", got)
	}

	if got := strings.Join(tilesIn(boardPart(body, "watched")), " "); got != "gamma alpha beta" {
		t.Errorf("the second part has the tiles %q, want gamma alpha beta", got)
	}

	if !strings.Contains(boardPart(body, "down-now"), status.Major.Label()) {
		t.Errorf("the tile of the provider that is down does not say %q", status.Major.Label())
	}

	if !strings.Contains(body, "1 of 4 providers has a problem") {
		t.Errorf("the board does not count what is down:\n%s", body)
	}

	// Several down, one of them with an incident that ended today: it is a
	// tile, so the line does not name it again.
	b = boardFor(fleet(map[string]status.Status{"delta": status.Degraded, "gamma": status.Major, "beta": status.Partial}), now, none)
	body = renderBoard(t, w, b)

	if got := strings.Join(tilesIn(boardPart(body, "down-now")), " "); got != "gamma beta delta" {
		t.Errorf("the first part has the tiles %q, want gamma beta delta: the worst first", got)
	}

	if line := boardPart(body, "earlier"); !strings.Contains(line, "Alpha · 2 hours ago") || strings.Contains(line, "Gamma") {
		t.Errorf("the line of today's incidents with gamma down:\n%s", line)
	}

	if !strings.Contains(body, "3 of 4 providers have a problem") {
		t.Errorf("the board does not count what is down:\n%s", body)
	}

	for _, slug := range tilesIn(body) {
		if n := strings.Count(body, `data-service="`+slug+`"`); n != 1 {
			t.Errorf("%s is on %d tiles", slug, n)
		}
	}

	// An incident that is still open is not one that ended.
	open := fleet(nil)
	open.Incidents = []*incident.Incident{{ID: 21, ServiceID: 1, Service: "alpha", StartedAt: now.Add(-time.Hour)}, {ID: 22, ServiceID: 1, Service: "alpha", StartedAt: now.Add(-5 * time.Hour), ResolvedAt: now.Add(-4 * time.Hour)}}

	if b := boardFor(open, now, none); len(b.Earlier) != 0 {
		t.Errorf("a provider with an open incident is on the line of ended ones: %+v", b.Earlier)
	}

	// One that is open with no problem at its last reading is recovering. It
	// is no problem now, and it has not ended.
	open.Incidents[0].Detail.RecoveringSince = now.Add(-3 * time.Minute)

	if !open.Incidents[0].Recovering() {
		t.Fatal("the incident is not recovering: the test proves nothing")
	}

	line = boardPart(renderBoard(t, w, boardFor(open, now, none)), "earlier")
	if !strings.Contains(line, "Recovering, or ended in the last 24 hours:") || !strings.Contains(line, `<a href="/incidents/21">Alpha · recovering</a>`) {
		t.Errorf("a recovering incident is not on the line:\n%s", line)
	}
}

// What the empty list says is no more than what was read.
func TestNoProblemsNowSaysNoMoreThanWasRead(t *testing.T) {
	for want, b := range map[string]homeBoard{
		"None right now.":                                          {All: 1},
		"No wide problem right now.":                               {All: 1, Long: 2},
		"None in what we could read right now.":                    {All: 1, Unread: "1 status page could not be read", Long: 2},
		"We can’t say right now: our own checks are running late.": {Late: true},
		"We have no status to show right now.":                     {},
		"No provider’s status shows a problem right now.":          {All: 1, Still: []openRow{{}}},
		"No status we could read shows a problem right now.":       {All: 1, Unread: "1 status page could not be read", Earlier: []earlier{{Ago: recoveringNow}}},
	} {
		if got := b.None(); got != want {
			t.Errorf("%+v says %q, want %q", b, got, want)
		}
	}
}

// A row of the list opens the provider's incident and says what it is called
// and since when; with no incident open yet it says the status alone and
// opens the provider's page.
func TestARowOfProblemsNow(t *testing.T) {
	w, _ := site(t)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	s := &engine.Snapshot{Services: []*engine.Service{numbered(1, "alpha", status.Major), numbered(2, "beta", status.Degraded)}}

	inc := &incident.Incident{ID: 31, ServiceID: 1, Service: "alpha", ServiceName: "Alpha", Severity: status.Major, StartedAt: now.Add(-40 * time.Minute)}
	inc.Detail.OfficialTitle = "Sign-in is failing"
	s.Incidents, s.Services[0].Open = []*incident.Incident{inc}, inc

	rows := boardPart(renderBoard(t, w, boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })), "down-now")
	alpha, beta, ok := strings.Cut(rows, "</li>")

	if !ok {
		t.Fatalf("no two rows:\n%s", rows)
	}

	mustHave(t, "alpha", alpha, `href="/incidents/31"`, "Sign-in is failing", status.Major.Label(), "40 min")
	// The status is said once: the incident's severity is on its own page.
	if n := strings.Count(alpha, status.Major.Label()); n != 1 {
		t.Errorf("the row says %q %d times, want once:\n%s", status.Major.Label(), n, alpha)
	}

	// This start is ours, not one the provider posted, and the row says so.
	mustHave(t, "alpha", alpha, notPosted(inc))
	mustHave(t, "beta", beta, `href="/status/beta"`, status.Degraded.Label())
	mustLack(t, "beta", beta, "/incidents/3", "min")
}

// The heading of the second part claims only what was counted: "Most
// watched" needs an open or a search behind it.
func TestBoardHeadingClaimsOnlyWhatWasCounted(t *testing.T) {
	w, _ := site(t)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	s := &engine.Snapshot{Services: []*engine.Service{numbered(1, "alpha", status.Operational), numbered(2, "beta", status.Operational)}}

	fresh := boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })
	if fresh.Counted || fresh.Heading() == "Most watched" || fresh.Heading() == "" {
		t.Errorf("with nothing counted the heading is %q", fresh.Heading())
	}

	if body := renderBoard(t, w, fresh); strings.Contains(body, "Most watched") || strings.Contains(body, "most watched") {
		t.Errorf("with nothing counted the board says “most watched”:\n%s", body)
	}

	counted := boardFor(s, now, func(id uint32) engine.InterestCount {
		if id == 2 {
			return engine.InterestCount{Opens: 1}
		}

		return engine.InterestCount{}
	})
	if !counted.Counted || counted.Heading() != "Most watched" {
		t.Errorf("with one open counted the heading is %q", counted.Heading())
	}

	body := renderBoard(t, w, counted)
	if !strings.Contains(body, ">Most watched</h2>") {
		t.Errorf("the board has no “Most watched” heading:\n%s", body)
	}

	// Both say what the order stands on, in the windows the score uses.
	for _, b := range []homeBoard{fresh, counted} {
		for _, want := range []string{"7 days", "24 hours", "30 days"} {
			if !strings.Contains(b.Rule(), want) {
				t.Errorf("the rule %q does not say %q", b.Rule(), want)
			}
		}
	}

	if interestSpan != engine.InterestDays*24*time.Hour || reportSpan != 24*time.Hour || incidentSpan != 30*24*time.Hour {
		t.Errorf("the score's windows are %s, %s and %s", interestSpan, reportSpan, incidentSpan)
	}
}

// uncached forgets the rendered pages, so that the next request builds the
// page again. The fixture's clock does not move.
func uncached(w *Web) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.cache = map[string]cached{}
}

func homeBoardOf(t *testing.T, w *Web) string {
	t.Helper()
	uncached(w)

	board := html.UnescapeString(section(do(t, w.home, in{}).body, `id="board"`))
	if board == "" {
		t.Fatal("the home page has no board")
	}

	return board
}

// On the page: with nothing down the board is the one sentence, the tiles of
// the second part and the link to all; the count is the hero's.
func TestHomeBoardWithNothingDown(t *testing.T) {
	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	tiles := boardOf(s, now, nil)

	if problems(tiles) != 0 || len(tiles) <= watchedMax {
		t.Fatalf("the fixture has %d providers and %d with a problem: the test needs more than %d and none down", len(tiles), problems(tiles), watchedMax)
	}

	board := homeBoardOf(t, w)
	all := len(tiles)

	// The answer card above says that nothing is down. The board does not say
	// it a second time.
	mustLack(t, "board", board, "No provider reports a problem", `id="down-now"`)
	mustHave(t, "board", board, ">Problems now</h2>", ">None right now.</p>", `<a href="/incidents" class="go">All incidents →</a>`)
	mustHave(t, "board", board,
		fmt.Sprintf(`<a href="/tools" class="go">All %d providers →</a>`, all))
	// The board asks for no money: no credits or sponsor link.
	mustLack(t, "board", board, `id="down-now"`, `href="/contribute"`, "sponsor")

	// The hero counts the same providers.
	if want := fmt.Sprintf("%d providers listed", all); !strings.Contains(w.hero(s, now).Sub, want) {
		t.Errorf("the hero says %q, the board counts %d", w.hero(s, now).Sub, all)
	}

	// Twelve tiles, in catalog order while nothing is counted: model
	// providers first.
	got := tilesIn(board)
	if len(got) != watchedMax {
		t.Fatalf("%d tiles on the board, want %d", len(got), watchedMax)
	}

	// The fixture's incident ended in the last 24 hours and counts 3 for its
	// provider, so that one leads; the rest keep the catalog's order.
	var want []string

	for _, tl := range tiles {
		if tl.V.Def.Slug != "anthropic" {
			want = append(want, tl.V.Def.Slug)
		}
	}

	want = append([]string{"anthropic"}, want...)[:watchedMax]
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the tiles are\n   %s\nwant\n   %s", strings.Join(got, " "), strings.Join(want, " "))
	}

	if v := s.Service(got[1]); v.Def.Category != catalog.CatLLM {
		t.Errorf("the first tile in catalog order is %s, a %s: model providers come first", got[1], v.Def.Category)
	}

	// The fixture's incident is named on the line under the sentence.
	notes := boardNotes(s.Incidents, now)
	if !strings.HasPrefix(notes["anthropic"], "Incident ") || notes["anthropic"] == "Incident ongoing" {
		t.Fatalf("the fixture's incident did not end in the last 24 hours: %q", notes["anthropic"])
	}

	line := boardPart(board, "earlier")
	if !strings.Contains(line, "Ended in the last 24 hours:") || !strings.Contains(line, s.Service("anthropic").Def.FullName()+" · "+strings.TrimPrefix(notes["anthropic"], "Incident ")) ||
		!strings.Contains(line, `href="/incidents/`) {
		t.Errorf("the line of today's incidents does not name the fixture's:\n%s", line)
	}
}

// On the page: a provider that is down is a tile of the first part, the
// sentence is gone, and the provider is on no tile of the second part.
func TestHomeBoardWithOneDown(t *testing.T) {
	w, now := siteFrom(t, fixture{episode: 35 * time.Minute})
	s := w.Engine.Snapshot().Public()
	tiles := boardOf(s, now, nil)

	var bad []string

	for _, tl := range tiles {
		if tl.Status.Bad() {
			bad = append(bad, tl.V.Def.Slug)
		}
	}

	if len(bad) != 1 {
		t.Fatalf("the fixture has %d providers with a problem (%v): the test needs one", len(bad), bad)
	}

	board := homeBoardOf(t, w)

	mustLack(t, "board", board, "None right now", "No provider reports a problem")
	mustHave(t, "board", board, fmt.Sprintf("1 of %d providers has a problem", len(tiles)), fmt.Sprintf("All %d providers →", len(tiles)))

	if got := strings.Join(tilesIn(boardPart(board, "down-now")), " "); got != bad[0] {
		t.Errorf("the first part has the tiles %q, want %s", got, bad[0])
	}

	watched := tilesIn(boardPart(board, "watched"))
	if len(watched) != watchedMax {
		t.Errorf("%d tiles in the second part, want %d", len(watched), watchedMax)
	}

	for _, slug := range watched {
		if slug == bad[0] {
			t.Errorf("%s is down and is also a tile of the second part", slug)
		}
	}

	if _, inner, ok := tileWith(board, bad[0]); !ok || !strings.Contains(inner, s.Service(bad[0]).Status.Label()) || !strings.Contains(inner, " UTC") {
		t.Errorf("the row of %s does not say its status and when its incident began: %s", bad[0], inner)
	}

	// It is down now: the line of incidents that ended does not name it.
	if line := boardPart(board, "earlier"); strings.Contains(line, s.Service(bad[0]).Def.FullName()) {
		t.Errorf("the line of ended incidents names a provider that is down:\n%s", line)
	}
}

// An open of /status/<slug> or /is-<slug>-down counts for the provider,
// under whatever name it was asked for, and a search that finds one service
// counts as a search. The page's own refresh, a HEAD, a crawler and a page
// that does not exist count nothing.
func TestOpensAndSearchesAreCountedForTheProvider(t *testing.T) {
	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	openai := s.Service("openai")

	if s.Catalog().Named("chatgpt") == nil || s.Service("chatgpt") != openai {
		t.Fatal("the fixture has no named alias chatgpt of openai")
	}

	// A plain alias of a provider with a page.
	alias, of := "", (*engine.Service)(nil)

	for a, def := range s.Catalog().Aliases() {
		if v := s.Service(def.Slug); present(v) && v != openai && (alias == "" || a < alias) {
			alias, of = a, v
		}
	}

	if alias == "" {
		t.Fatal("the fixture has no plain alias of a provider with a page")
	}

	week := func(v *engine.Service) engine.InterestCount { return w.Interest.Week(v.Def.ID, now) }
	slug := func(s string) map[string]string { return map[string]string{"slug": s} }

	if got := week(openai); got != (engine.InterestCount{}) {
		t.Fatalf("before any request openai has %+v", got)
	}

	for _, r := range []struct {
		name string
		h    func() out
		want engine.InterestCount // of openai, after it
	}{
		{"/status/openai", func() out { return do(t, w.status, in{path: slug("openai"), header: person}) }, engine.InterestCount{Opens: 1}},
		{"the same page from the cache", func() out { return do(t, w.status, in{path: slug("openai"), header: person}) }, engine.InterestCount{Opens: 2}},
		{"/is-openai-down", func() out { return do(t, w.isDown, in{path: slug("openai"), header: person}) }, engine.InterestCount{Opens: 3}},
		{"/is-chatgpt-down", func() out { return do(t, w.isDown, in{path: slug("chatgpt"), header: person}) }, engine.InterestCount{Opens: 4}},
		{"/status/chatgpt", func() out { return do(t, w.status, in{path: slug("chatgpt"), header: person}) }, engine.InterestCount{Opens: 5}},
		{"the 30-second refresh", func() out {
			return do(t, w.status, in{path: slug("openai"), header: map[string]string{"User-Agent": browser, "HX-Request": "true"}})
		}, engine.InterestCount{Opens: 5}},
		{"HEAD", func() out { return do(t, w.status, in{method: "HEAD", path: slug("openai"), header: person}) }, engine.InterestCount{Opens: 5}},
		{"a crawler", func() out {
			return do(t, w.isDown, in{path: slug("openai"), header: map[string]string{"User-Agent": "Mozilla/5.0 (compatible; Googlebot/2.1)"}})
		}, engine.InterestCount{Opens: 5}},
		{"no User-Agent", func() out { return do(t, w.status, in{path: slug("openai")}) }, engine.InterestCount{Opens: 5}},
		{"a search for chatgpt", func() out { return do(t, w.tools, in{query: map[string]string{"q": "ChatGPT"}, header: person}) }, engine.InterestCount{Opens: 5, Searches: 1}},
		{"a crawler's search", func() out {
			return do(t, w.tools, in{query: map[string]string{"q": "openai"}, header: map[string]string{"User-Agent": "curl/8.7.1"}})
		}, engine.InterestCount{Opens: 5, Searches: 1}},
		{"a search that finds nothing", func() out { return do(t, w.tools, in{query: map[string]string{"q": "zzzzqqqqxxxx"}, header: person}) }, engine.InterestCount{Opens: 5, Searches: 1}},
		{"the directory without a search", func() out { return do(t, w.tools, in{header: person}) }, engine.InterestCount{Opens: 5, Searches: 1}},
		{"a model's page", func() out {
			return do(t, w.model, in{path: map[string]string{"slug": "openai", "model": openai.Models[0].Slug}, header: person})
		}, engine.InterestCount{Opens: 5, Searches: 1}},
	} {
		res := r.h()

		if res.code >= 400 {
			t.Fatalf("%s: status %d", r.name, res.code)
		}

		if got := week(openai); got != r.want {
			t.Errorf("after %s openai has %+v, want %+v", r.name, got, r.want)
		}
	}

	// The search went to the provider's page.
	if res := do(t, w.tools, in{query: map[string]string{"q": "ChatGPT"}, header: person}); res.location != "/status/openai" {
		t.Fatalf("a search for ChatGPT leads to %q", res.location)
	}

	// A plain alias counts for its provider, on both pages.
	do(t, w.status, in{path: slug(alias), header: person})
	do(t, w.isDown, in{path: slug(alias), header: person})

	if got := week(of); got != (engine.InterestCount{Opens: 2}) {
		t.Errorf("after two opens under the alias %s, %s has %+v", alias, of.Def.Slug, got)
	}

	// A page that does not exist counts for nobody.
	if res := do(t, w.status, in{path: slug("no-such-service"), header: person}); res.code != 404 {
		t.Fatalf("/status/no-such-service: %d", res.code)
	}

	total := 0

	for _, v := range s.Services {
		n := week(v)
		total += int(n.Opens + n.Searches)
	}

	if total != 5+2+2 {
		t.Errorf("%d opens and searches are counted in all, want 9", total)
	}

	// A site without a counter still serves its pages.
	bare, _ := site(t)
	bare.Interest = nil

	if res := do(t, bare.status, in{path: slug("openai"), header: person}); res.code != 200 {
		t.Errorf("without a counter /status/openai answers %d", res.code)
	}

	if got := tilesIn(homeBoardOf(t, bare)); len(got) != watchedMax {
		t.Errorf("without a counter the board has %d tiles", len(got))
	}
}

// A crawler cannot move the order of the board, however often it asks, nor
// can the page's own refresh. People can.
func TestACrawlerCannotMoveTheOrder(t *testing.T) {
	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	before := tilesIn(boardPart(homeBoardOf(t, w), "watched"))
	if len(before) != watchedMax {
		t.Fatalf("%d tiles in the second part, want %d", len(before), watchedMax)
	}

	// A provider with a status that the board does not show.
	shown := map[string]bool{}
	for _, slug := range before {
		shown[slug] = true
	}

	var hidden *engine.Service

	for _, tl := range boardOf(s, now, nil) {
		if !shown[tl.V.Def.Slug] && !tl.Status.Bad() {
			hidden = tl.V
		}
	}

	if hidden == nil {
		t.Fatal("every provider of the fixture is on the board: the test proves nothing")
	}

	path := map[string]string{"slug": hidden.Def.Slug}

	for range 300 {
		for _, h := range []map[string]string{
			{"User-Agent": "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"},
			{"User-Agent": "curl/8.7.1"},
			{"User-Agent": "python-requests/2.32.3"},
			{"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/126.0.0.0 Safari/537.36"},
			{"User-Agent": browser, "HX-Request": "true"},
			{},
		} {
			do(t, w.status, in{path: path, header: h})
			do(t, w.isDown, in{path: path, header: h})
			do(t, w.tools, in{query: map[string]string{"q": hidden.Def.Name}, header: h})
		}

		do(t, w.status, in{method: "HEAD", path: path, header: person})
	}

	if got := w.Interest.Week(hidden.Def.ID, now); got != (engine.InterestCount{}) {
		t.Fatalf("crawlers and refreshes counted %+v for %s", got, hidden.Def.Slug)
	}

	if after := tilesIn(boardPart(homeBoardOf(t, w), "watched")); strings.Join(after, " ") != strings.Join(before, " ") {
		t.Fatalf("crawlers moved the board:\n   %s\nwas\n   %s", strings.Join(after, " "), strings.Join(before, " "))
	}

	if strings.Contains(homeBoardOf(t, w), ">Most watched</h2>") {
		t.Error("the board says “Most watched” although no person opened a page")
	}

	// Four people open the page: it leads the board, above the provider
	// whose incident counts 3.
	for range 4 {
		do(t, w.status, in{path: path, header: person})
	}

	board := homeBoardOf(t, w)
	after := tilesIn(boardPart(board, "watched"))

	if len(after) != watchedMax || after[0] != hidden.Def.Slug {
		t.Fatalf("after four opens by people the board is\n   %s\nwant %s first", strings.Join(after, " "), hidden.Def.Slug)
	}

	if strings.Join(after[1:], " ") != strings.Join(before[:watchedMax-1], " ") {
		t.Errorf("the other tiles changed their order:\n   %s\nwas\n   %s", strings.Join(after[1:], " "), strings.Join(before, " "))
	}

	if !strings.Contains(board, ">Most watched</h2>") {
		t.Error("the board does not say “Most watched” once people's opens rank it")
	}
}
