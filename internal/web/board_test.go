package web

import (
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
	t.Parallel()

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

// The board counts what has a problem now, and lists the rest by the interest
// score, ties in catalog order. A provider with a problem is not in the list:
// the line of now names it.
func TestBoardCountsTroubleAndRanksTheRestByInterest(t *testing.T) {
	t.Parallel()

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
		4: {Opens: 900, Searches: 90}, // down: not in the list
		5: {Opens: 9},                 //                           = 9
		6: {Opens: 1, Searches: 4},    //                           = 9, after echo: catalog order
		8: {Searches: 1},              //                           = 2
	}

	b := boardFor(s, now, func(id uint32) engine.InterestCount { return counts[id] })

	if b.DownAll != 3 {
		t.Errorf("%d services have a problem, want 3", b.DownAll)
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

	if interestSpan != engine.InterestDays*24*time.Hour || reportSpan != 24*time.Hour || incidentSpan != 30*24*time.Hour {
		t.Errorf("the score's windows are %s, %s and %s", interestSpan, reportSpan, incidentSpan)
	}

	// With no counts at all the order is the catalog's.
	fresh := &engine.Snapshot{Services: []*engine.Service{alpha, echo, fox, golf, hotel}}
	if got, want := tileSlugs(boardFor(fresh, now, func(uint32) engine.InterestCount { return engine.InterestCount{} }).Watched), "alpha echo fox golf hotel"; got != want {
		t.Errorf("a fresh instance shows %q, want the catalog order %q", got, want)
	}
}

// The board lists at most twelve services, whatever the catalog holds, and
// still counts every one.
func TestBoardShowsAtMostTwelveWatched(t *testing.T) {
	t.Parallel()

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
		t.Fatalf("%d services listed, want 12", len(b.Watched))
	}

	if got, want := tileSlugs(b.Watched), "p29 p00 p01 p02 p03 p05 p06 p07 p08 p09 p10 p11"; got != want {
		t.Errorf("most watched = %q, want %q", got, want)
	}

	if b.All != 30 || b.DownAll != 2 {
		t.Errorf("the board counts %d providers and %d down, want 30 and 2", b.All, b.DownAll)
	}
}

func tilesIn(body string) []string {
	var out []string
	for _, m := range tileService.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}

	return out
}

// uncached forgets the rendered pages, so that the next request builds the
// page again. The fixture's clock does not move.
func uncached(w *Web) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.cache = map[string]cached{}
}

func homeOn(t *testing.T, w *Web) string {
	t.Helper()
	uncached(w)

	return html.UnescapeString(do(t, w.home, in{}).body)
}

// watchedOn is the services the home page lists, by slug, in their order.
func watchedOn(t *testing.T, w *Web) []string {
	t.Helper()

	list := section(homeOn(t, w), `id="watched"`)
	if !strings.Contains(list, `<ul class="wall-of">`) {
		t.Fatal("the home page lists no services")
	}

	return tilesIn(list)
}

// On the page: with nothing down the line of now says so, once, and the list
// has twelve services and the way to all of them.
func TestHomeWithNothingDown(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public().AI()
	tiles := boardOf(s, now, nil)

	if problems(tiles) != 0 || len(tiles) <= watchedMax {
		t.Fatalf("the fixture has %d providers and %d with a problem: the test needs more than %d and none down", len(tiles), problems(tiles), watchedMax)
	}

	home := homeOn(t, w)
	list := section(home, `id="watched"`)

	if n := strings.Count(home, "No problems reported right now"); n != 1 {
		t.Errorf("the page says %d times that there is no problem, want once", n)
	}

	mustLack(t, "the line", nowPart(home), "has a problem", "have problems")
	mustHave(t, "the list", list, `<a href="/tools" class="go">All services →</a>`)
	// The page asks for no money: no credits or sponsor link.
	mustLack(t, "the list", list, `href="/contribute"`, "sponsor")

	// Alerts are one press away, as long as this instance sends them.
	mustHave(t, "what we do", section(home, `id="what"`), `href="/alerts">Set up alerts →</a>`)

	// The answer and the list count the same services.
	all := len(tiles)
	if want := fmt.Sprintf("%d services listed", all); !strings.Contains(w.hero(s, now).Sub, want) {
		t.Errorf("the hero says %q, the board counts %d", w.hero(s, now).Sub, all)
	}

	mustHave(t, "the list", list, fmt.Sprintf(">%d SI services we watch</h2>", all))

	// Twelve, in catalog order while nothing is counted: model providers
	// first.
	got := watchedOn(t, w)
	if len(got) != watchedMax {
		t.Fatalf("%d services on the list, want %d", len(got), watchedMax)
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
		t.Errorf("the services are\n   %s\nwant\n   %s", strings.Join(got, " "), strings.Join(want, " "))
	}

	if v := s.Service(got[1]); v.Def.Category != catalog.CatLLM {
		t.Errorf("the first service in catalog order is %s, a %s: model providers come first", got[1], v.Def.Category)
	}
}

// On the page: a provider that is down is named on the line of now, with its
// status, since when and the way to its incident, and is not in the list.
func TestHomeWithOneDown(t *testing.T) {
	t.Parallel()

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

	v := s.Service(bad[0])
	if v.Open == nil {
		t.Fatal("the fixture's problem has no incident: the test proves nothing")
	}

	home := homeOn(t, w)
	line := nowPart(home)

	mustLack(t, "home", home, "No problems", "No service reports a problem")
	mustHave(t, "the line", line, `class="now `+statusKey(v.Status)+`"`, `<a href="`+incidentPath(v.Open)+`" data-service="`+bad[0]+`"><b>`+v.Def.FullName()+"</b>", "a problem", "For "+incident.Human(v.Open.ShownDuration(now)))

	watched := watchedOn(t, w)
	if len(watched) != watchedMax {
		t.Errorf("%d services on the list, want %d", len(watched), watchedMax)
	}

	for _, slug := range watched {
		if slug == bad[0] {
			t.Errorf("%s is down and is also on the list of the ones that are not", slug)
		}
	}
}

// An open of /status/<slug> or /is-<slug>-down counts for the provider,
// under whatever name it was asked for, and a search that finds one service
// counts as a search. The page's own refresh, a HEAD, a crawler and a page
// that does not exist count nothing.
func TestOpensAndSearchesAreCountedForTheProvider(t *testing.T) {
	t.Parallel()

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

	if got := watchedOn(t, bare); len(got) != watchedMax {
		t.Errorf("without a counter the home page lists %d services", len(got))
	}
}

// A crawler cannot move the order of the list, however often it asks, nor
// can the page's own refresh. People can.
func TestACrawlerCannotMoveTheOrder(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	before := watchedOn(t, w)
	if len(before) != watchedMax {
		t.Fatalf("%d services on the list, want %d", len(before), watchedMax)
	}

	// A provider with a status that the list does not show.
	shown := map[string]bool{}
	for _, slug := range before {
		shown[slug] = true
	}

	var hidden *engine.Service

	for _, tl := range boardOf(s.AI(), now, nil) {
		if !shown[tl.V.Def.Slug] && !tl.Status.Bad() {
			hidden = tl.V
		}
	}

	if hidden == nil {
		t.Fatal("every provider of the fixture is on the list: the test proves nothing")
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

	if after := watchedOn(t, w); strings.Join(after, " ") != strings.Join(before, " ") {
		t.Fatalf("crawlers moved the list:\n   %s\nwas\n   %s", strings.Join(after, " "), strings.Join(before, " "))
	}

	// Four people open the page: it leads the list, above the provider
	// whose incident counts 3.
	for range 4 {
		do(t, w.status, in{path: path, header: person})
	}

	after := watchedOn(t, w)

	if len(after) != watchedMax || after[0] != hidden.Def.Slug {
		t.Fatalf("after four opens by people the list is\n   %s\nwant %s first", strings.Join(after, " "), hidden.Def.Slug)
	}

	if strings.Join(after[1:], " ") != strings.Join(before[:watchedMax-1], " ") {
		t.Errorf("the other services changed their order:\n   %s\nwas\n   %s", strings.Join(after[1:], " "), strings.Join(before, " "))
	}
}
