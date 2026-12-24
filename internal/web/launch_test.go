package web

import (
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// heroOf is the home hero above the live block: the headline and the one
// paragraph under it.
func heroOf(t *testing.T, body string) string {
	t.Helper()

	hero := meta(body, `(?s)<section class="hero\b[^>]*>(.*?)<ul class="hero-chips`)
	if hero == "" {
		t.Fatal("the home page has no hero")
	}

	return hero
}

// footOf is the footer of a page.
func footOf(t *testing.T, body string) string {
	t.Helper()

	at := strings.Index(body, "<footer")
	if at < 0 {
		t.Fatal("the page has no footer")
	}

	return body[at:]
}

// headOf is the header of a page.
func headOf(t *testing.T, body string) string {
	t.Helper()

	from, to := strings.Index(body, "<header"), strings.Index(body, "</header>")
	if from < 0 || to < from {
		t.Fatal("the page has no header")
	}

	return body[from:to]
}

// The first screen says what the site does before anything else: the
// headline, one line, the search, and then the answer. Its words are the
// owner's (2026-12-24), and the title names the three products people ask
// about.
func TestTheFirstScreenSaysWhatTheSiteDoes(t *testing.T) {
	w, _ := site(t)
	c := w.Config.Get().Catalog
	s := w.Engine.Snapshot().Public()

	read := readNow(s)
	if read < 2 {
		t.Fatalf("the fixture reads %d status pages: the test proves nothing", read)
	}

	line := Num(read) + " services, read from their own status pages. Get a message when one breaks, or ask from your AI app."

	body := with(t, w, capsAll, w.home, nil)
	if got := heroPart(body, "hero-title"); strings.Join(got, "\n") != "See which AI services are down" {
		t.Errorf("the headline reads %q", got)
	}

	if got := heroPart(body, "hero-line"); untied(strings.Join(got, "\n")) != line {
		t.Errorf("the line reads %q, want %q", got, line)
	}

	// While no alert is sent, no message is promised.
	if got := heroPart(with(t, w, capsNone, w.home, nil), "hero-line"); strings.Contains(strings.Join(got, ""), "Get a message") {
		t.Errorf("without alerts the line reads %q", got)
	}

	// The order of the first screen, and what follows it.
	at := -1
	for _, part := range []string{`class="hero-title"`, `class="hero-line"`, `id="provider-search"`, `class="hero-chips trio"`, `class="verdict `, `href="/methodology"`, `id="start"`, `id="problems"`} {
		i := strings.Index(body, part)
		if i <= at {
			t.Errorf("%s is at %d, want it after what stands before it (%d)", part, i, at)
		}

		at = i
	}

	start := body[strings.Index(body, `<ul id="start"`):]
	start = start[:strings.Index(start, "</ul>")]
	mustHave(t, "what to do here", start, `href="/tools"`, `href="/alerts"`, `href="/guides/mcp"`, "Use with your AI", "Free for up to 3 services")

	if n := strings.Count(start, "<a "); n != 3 {
		t.Errorf("%d things to do here, want 3", n)
	}

	if strings.Contains(visible(heroOf(t, body)), "stands for") {
		t.Errorf("the hero still says what OpenSI stands for")
	}

	title := meta(body, `<title>([^<]*)</title>`)
	if want := "AI services down? ChatGPT, Claude, Cursor" + shortTail; title != want {
		t.Errorf("the title is %q, want %q", title, want)
	}

	// A catalog without one of the three names nobody.
	for _, gone := range heroProducts {
		if got := heroTitle(func(slug string) string {
			if slug == gone {
				return ""
			}

			return c.Asked(slug)
		}); got != heroHeadline {
			t.Errorf("without %s the title asks %q", gone, got)
		}
	}
}

// readNow is the services whose official status page has a reading.
func readNow(s *engine.Snapshot) int {
	n := 0

	for _, v := range s.Services {
		if o := v.Def.Official; o != nil && !o.NoEnds && v.HasO && v.Official != status.NoData {
			n++
		}
	}

	return n
}

// The line counts the status pages we have a reading of. One that could not
// be read is not counted, and with none the line gives no number.
func TestTheHeroLineCountsWhatIsRead(t *testing.T) {
	page := func(id uint32, official status.Status) *engine.Service {
		v := numbered(id, fmt.Sprintf("s%d", id), official)
		v.Def.Official, v.HasO, v.Official = &catalog.OfficialSpec{}, true, official

		return v
	}

	const ask = "Get a message when one breaks, or ask from your AI app."

	for want, list := range map[string][]*engine.Service{
		"1 service, read from its own status page. " + ask:     {page(1, status.Operational), page(2, status.NoData)},
		"2 services, read from their own status pages. " + ask: {page(1, status.Operational), page(2, status.Major)},
		ask: {page(1, status.NoData)},
	} {
		if got := heroLine(&engine.Snapshot{Services: list}, true); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// What OpenSI stands for is said in the footer of every page, and in the
// text of /about.
func TestFooterSaysWhatOpenSIStandsFor(t *testing.T) {
	w, _ := site(t)

	const says = "OpenSI stands for Open Super Intelligence."

	for path, h := range map[string]gofr.Handler{"/": w.home, "/tools": w.tools, "/about": w.static_("about"), "/incidents": w.incidents} {
		body := do(t, h, in{}).body

		if n := strings.Count(untied(footOf(t, body)), says); n != 1 {
			t.Errorf("%s: the footer says it %d times, want once", path, n)
		}
	}

	about := do(t, w.static_("about"), in{}).body
	if n := strings.Count(untied(about[strings.Index(about, "<main"):strings.Index(about, "</main>")]), says); n != 1 {
		t.Errorf("/about says it %d times in its text, want once", n)
	}
}

// The hero card answers and offers a search; its buttons are outlines. The
// alerts row, with the page's one filled button, comes after the providers
// people watch most (walkthrough finding 7), so the first screen answers
// before it asks for an address.
func TestHeroCardHasOnePrimaryAction(t *testing.T) {
	w, _ := site(t)
	home := with(t, w, capsNone, w.home, nil)

	from, to := strings.Index(home, `<div id="live"`), strings.Index(home, `id="board"`)
	if from < 0 || to < from {
		t.Fatal("the hero card is not where it was: no #live before #board")
	}

	card := home[from:to]

	answer, search := strings.Index(card, `class="verdict `), strings.Index(card, `role="search"`)
	if search < 0 || answer < search || strings.Contains(card, `id="hero-alerts"`) {
		t.Fatalf("the card's order is search %d, answer %d, and alerts must not be in it", search, answer)
	}

	watched, alerts := strings.Index(home, `id="watched"`), strings.Index(home, `id="hero-alerts"`)
	if watched < 0 || alerts < watched {
		t.Fatalf("the alerts row (%d) is not after the most-watched list (%d)", alerts, watched)
	}

	row := home[alerts:]
	row = row[:strings.Index(row, "</form>")]

	for _, want := range []string{
		"Hear when a service you use has trouble",
		"Get an alert when a service goes down. Alerts are being built now; people on this list get them first.",
		`id="waitlist-alerts"`, `name="feature" value="alerts"`, `name="source" value="/"`, `name="email" type="email" required`,
		">Email me when it is down</button>",
	} {
		if !strings.Contains(row, want) {
			t.Errorf("the alerts row has no %s", want)
		}
	}

	// A filled control has a background of its own and white words. The
	// card has none; the alerts row has one, its submit button.
	filled := regexp.MustCompile(`<(?:button|a)\b[^>]*class="([^"]*)"[^>]*>`)

	count := func(html string) (n int, all []string) {
		for _, m := range filled.FindAllStringSubmatch(html, -1) {
			class := " " + m[1] + " "
			if strings.Contains(class, " btn ") || strings.Contains(class, " btn-accent ") || strings.Contains(class, " bg-night ") || strings.Contains(class, " bg-accent ") {
				n++
				all = append(all, m[0])
			}
		}

		return n, all
	}

	if n, all := count(card); n != 0 {
		t.Errorf("the hero card has %d filled controls, want 0: %v", n, all)
	}

	if n, all := count(row); n != 1 || !strings.Contains(all[0], `type="submit"`) {
		t.Errorf("the alerts row has filled controls %v, want its submit button alone", all)
	}

	form := card[search:]
	for _, want := range []string{`class="btn2"`, "Check status</button>", "Report a problem</a>"} {
		if !strings.Contains(form, want) {
			t.Errorf("the search row has no %s", want)
		}
	}

	if m := regexp.MustCompile(`<a href="#report" class="([^"]*)"`).FindStringSubmatch(form); m == nil || m[1] != "btn2" {
		t.Errorf("Report a problem is not an outline button: %v", m)
	}

	// With alerts live the row links to them and takes no address.
	live := with(t, w, capsMail, w.home, nil)
	row = live[strings.Index(live, `id="hero-alerts"`):]
	row = row[:strings.Index(row, "<details")]

	if strings.Contains(row, `action="/waitlist"`) || !strings.Contains(row, `<a href="/alerts"`) || !strings.Contains(row, "Free for up to 3 services.") || !strings.Contains(row, "again when it recovers") {
		t.Errorf("with alerts live the row is %q", visible(row))
	}

	if n, all := count(row); n != 1 {
		t.Errorf("with alerts live the row has filled controls %v, want one", all)
	}

	// Slack, Discord and a webhook are offered only where they can be added.
	if strings.Contains(row, "Slack") != storesSecrets(capsMail) || !strings.Contains(row, "one email a day") {
		t.Errorf("with alerts live the row says %q", visible(row))
	}
}

// alertsLink is an incident page's link to alerts, with the service when the
// page is about one.
var alertsLink = regexp.MustCompile(`<a href="/alerts(\?service=[a-z0-9-]+)?" class="(go|btn full)">Get an alert next time( →)?</a>`)

// "Get alerts" in the header leads to where an address is taken: the hero's
// form while alerts are coming soon, with the service on a service's page.
// "Sign in" is offered only where a visitor can sign in.
func TestHeaderLeadsToTheAlertsForm(t *testing.T) {
	w, _ := site(t)

	button := regexp.MustCompile(`<a class="btn" data-alerts href="([^"]*)">(?:Get alerts|Alerts waitlist)</a>`)

	for _, tc := range []struct {
		path         string
		caps         Capabilities
		want         string
		signin, name string
	}{
		{"/", capsNone, "/#hero-alerts", "no", "nothing connected"},
		{"/methodology", capsNone, "/#hero-alerts", "no", "nothing connected"},
		{"/incidents", capsNone, "/#hero-alerts", "no", "nothing connected"},
		{"/status/openai", capsNone, "/waitlist?feature=alerts&amp;service=openai", "no", "nothing connected"},
		{"/is-chatgpt-down", capsNone, "/waitlist?feature=alerts&amp;service=openai", "no", "nothing connected, by a named alias"},
		{"/is-chat-gpt-down", capsNone, "/waitlist?feature=alerts&amp;service=openai", "no", "nothing connected, by an alias"},
		{"/", capsGoogle, "/#hero-alerts", "yes", "Google only"},
		{"/", capsMail, "/alerts", "yes", "mail"},
		{"/status/openai", capsMail, "/alerts?service=openai", "yes", "mail"},
	} {
		h, params := route(w, tc.path)
		head := headOf(t, with(t, w, tc.caps, h, params))

		m := button.FindStringSubmatch(head)
		if m == nil || m[1] != tc.want {
			t.Errorf("%s (%s): Get alerts leads to %v, want %s", tc.path, tc.name, m, tc.want)
		}

		if got := strings.Contains(head, `href="/signin"`); got != (tc.signin == "yes") {
			t.Errorf("%s (%s): the header offers Sign in: %v", tc.path, tc.name, got)
		}
	}

}

// The home page keeps the plans on /pricing, and shows its box about the
// weekly email and alerts only while one of them works.
func TestHomeIsShorter(t *testing.T) {
	w, _ := site(t)

	for name, caps := range map[string]Capabilities{"nothing": capsNone, "mail": capsMail, "paid": capsPaid} {
		home := with(t, w, caps, w.home, nil)

		main := home[strings.Index(home, `<main id="main"`):strings.Index(home, "<footer")]
		mustLack(t, name, main, `id="pricing"`, "Pro covers every service you use", "Start free")

		// The plans are one click away.
		mustHave(t, name, headOf(t, home), `href="/pricing"`)
	}

	soon := with(t, w, capsNone, w.home, nil)
	mustLack(t, "nothing", soon, `id="weekly"`, `id="api"`, `name="feature" value="weekly_email"`, `"/alerts"`)
	// The footer's weekly email is marked coming soon and leads to its own
	// waitlist, not the hero's alerts form.
	mustHave(t, "nothing", footOf(t, soon), `<a href="/waitlist?feature=weekly_email">Weekly email (coming soon)</a>`)
	mustLack(t, "nothing", footOf(t, soon), `href="/#hero-alerts"`)

	live := with(t, w, capsMail, w.home, nil)
	mustHave(t, "mail", live, `<div id="weekly"`, `action="/newsletter"`)
	mustHave(t, "mail", footOf(t, live), `<a href="/#weekly">Weekly email</a>`)
}

var (
	hrefRe = regexp.MustCompile(` href="([^"]*)"`)
	idRe   = regexp.MustCompile(` id="([^"]*)"`)
)

// idsOf is every id of a page.
func idsOf(body string) map[string]bool {
	ids := map[string]bool{}

	for _, m := range idRe.FindAllStringSubmatch(body, -1) {
		ids[m[1]] = true
	}

	return ids
}

// A link to a place on a page names a place that is there, whatever is
// connected: on its own page, and on any other page of the site.
func TestNoLinkTargetsAMissingFragment(t *testing.T) {
	w, _ := site(t)

	var incident string

	for _, i := range w.Engine.Snapshot().Incidents {
		incident = "/incidents/" + jsonNumber(i.ID)
	}

	if incident == "" {
		t.Fatal("the fixture has no incident")
	}

	for name, caps := range map[string]Capabilities{"nothing": capsNone, "Google only": capsGoogle, "mail": capsMail, "paid": capsPaid} {
		rendered := map[string]map[string]bool{}

		// ids renders a page of the site once and returns its ids; nil for
		// a path the site does not serve.
		ids := func(path string) map[string]bool {
			if got, ok := rendered[path]; ok {
				return got
			}

			h, params := route(w, path)
			if h == nil {
				rendered[path] = nil

				return nil
			}

			w.Caps = caps

			w.mu.Lock()
			w.cache = map[string]cached{}
			w.mu.Unlock()

			res := do(t, h, in{path: params})
			if res.code != 200 {
				rendered[path] = nil

				return nil
			}

			rendered[path] = idsOf(res.body)

			return rendered[path]
		}

		checked := 0

		for _, page := range []string{"/", "/tools", "/status/openai", "/status/chatgpt", "/is-chatgpt-down", "/incidents", incident, "/methodology", "/pricing", "/about"} {
			h, params := route(w, page)
			body := with(t, w, caps, h, params)

			for _, m := range hrefRe.FindAllStringSubmatch(body, -1) {
				href := strings.ReplaceAll(m[1], "&amp;", "&")

				path, frag, ok := strings.Cut(href, "#")
				if !ok || frag == "" || strings.HasPrefix(path, "http") {
					continue
				}

				path, _, _ = strings.Cut(path, "?")

				target := idsOf(body)
				if path != "" && path != page {
					// The dashboard is behind a sign-in; it is not this test's.
					if strings.HasPrefix(path, "/app") {
						continue
					}

					if target = ids(path); target == nil {
						t.Errorf("%s (%s): %q leads to a page that is not there", page, name, href)

						continue
					}
				}

				checked++

				if !target[frag] {
					t.Errorf("%s (%s): %q names a place that is not on that page", page, name, href)
				}
			}
		}

		if checked < 10 {
			t.Fatalf("%s: only %d links to a place on a page were checked", name, checked)
		}
	}

	w.Caps = testCaps
}

// The line under the hero's title says a fact once. The title names the one
// provider that is down, so the line is the count and how long. With several
// down, or none, it is the count alone.
func TestHeroSubLineSaysEachFactOnce(t *testing.T) {
	w, _ := site(t)
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

	ok := func(slug, name string) *engine.Service {
		return svc(slug, name, name+" API", catalog.CatLLM, status.Operational)
	}

	bad := svc("openai", "OpenAI", "OpenAI API", catalog.CatLLM, status.Degraded)
	bad.Open = &incident.Incident{ID: 7, Service: "openai", ServiceName: "OpenAI", StartedAt: now.Add(-164 * time.Minute)}

	other := svc("groq", "Groq", "GroqCloud API", catalog.CatLLM, status.Major)

	for name, tc := range map[string]struct {
		s    *engine.Snapshot
		want string
		url  string
	}{
		"none down": {
			&engine.Snapshot{Services: []*engine.Service{ok("a", "Alpha"), ok("b", "Beta"), ok("c", "Gamma")}, Totals: engine.Totals{Monitored: 3, Operational: 3}},
			"3 services listed", "",
		},
		"one down with an open incident": {
			&engine.Snapshot{Services: []*engine.Service{bad, ok("b", "Beta"), ok("c", "Gamma")}, Totals: engine.Totals{Monitored: 3, Operational: 2, Degraded: 1, Worst: bad}},
			"2 of 3 services with no problem · open for 2 h 44 min", "/incidents/7",
		},
		"several down": {
			&engine.Snapshot{Services: []*engine.Service{bad, other, ok("c", "Gamma")}, Totals: engine.Totals{Monitored: 3, Operational: 1, Degraded: 1, Major: 1, Worst: other}},
			"1 of 3 services with no problem", "",
		},
	} {
		h := w.hero(tc.s, now)

		if h.Sub != tc.want {
			t.Errorf("%s: the line reads %q, want %q", name, h.Sub, tc.want)
		}

		if h.IncidentURL != tc.url {
			t.Errorf("%s: the incident link is %q, want %q", name, h.IncidentURL, tc.url)
		}

		// Neither a provider's name nor a duration is said twice between
		// the title and the line, which the description quotes together.
		both := h.Title + ": " + h.Sub
		for _, v := range tc.s.Services {
			if n := strings.Count(both, v.Def.Name); n > 1 {
				t.Errorf("%s: %q names %s %d times", name, both, v.Def.Name, n)
			}
		}

		if n := strings.Count(both, "2 h 44 min"); n > 1 {
			t.Errorf("%s: %q says the duration %d times", name, both, n)
		}
	}

	// The fixture's own page: with no problem the description quotes the title,
	// else it counts, and it says no name and no duration twice.
	s := w.Engine.Snapshot().Public()
	h := w.hero(s, w.Now())
	desc := meta(do(t, w.home, in{}).body, `<meta name="description" content="([^"]*)">`)

	want := h.Title + "."
	if n := problems(boardOf(s, w.Now(), nil)); n > 0 {
		want = fmt.Sprintf("%d of ", n)
	}

	if !strings.HasSuffix(desc, want) && (want == h.Title+"." || !strings.Contains(desc, want)) {
		t.Fatalf("the description %q does not quote the hero %q: %q", desc, h.Title, h.Sub)
	}

	for _, v := range s.Services {
		if strings.Contains(h.Sub, v.Def.Name) {
			t.Errorf("the line names %s: %q", v.Def.Name, h.Sub)
		}
	}

	if strings.Count(h.Sub, " · ") > 1 || strings.Count(h.Sub, " for ") > 1 {
		t.Errorf("the line says more than the count and one duration: %q", h.Sub)
	}
}

// forget drops the pages rendered so far, after a setting of the site was
// changed under it.
func forget(w *Web) {
	w.mu.Lock()
	w.cache = map[string]cached{}
	w.mu.Unlock()
}

// A comparison and a list of alternatives rank services by our own figures.
// With less than a week of them the ranking is noise, so the pages, their
// links and their sitemap entries wait for RankMinDays of data.
func TestThinRankingsWaitForAWeekOfData(t *testing.T) {
	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	if RankMinDays != 7 {
		t.Fatalf("a ranking waits for %d days of data, want 7", RankMinDays)
	}

	thin, full, peer := s.Service("cohere"), s.Service("openai"), s.Service("anthropic")
	if !measured(thin) || !measured(full) || !measured(peer) || thin.Def.Category != full.Def.Category {
		t.Fatal("the fixture does not measure cohere, openai and anthropic in one category")
	}

	if n, m := len(KnownDays(thin.Days)), len(KnownDays(full.Days)); n == 0 || n >= RankMinDays || m < RankMinDays || len(KnownDays(peer.Days)) < RankMinDays {
		t.Fatalf("the fixture holds %d days for cohere and %d for openai; want one under and one over %d", n, m, RankMinDays)
	}

	thinVs, fullVs := compareURL(s, full, thin), compareURL(s, full, peer)

	listed := func(path string) bool {
		for _, p := range w.SitemapPaths(w.Engine.Snapshot().Public()) {
			if p == path {
				return true
			}
		}

		return false
	}

	// With the threshold off a service with any figure is ranked, as before.
	for _, path := range []string{thinVs, fullVs, "/alternatives/cohere", "/alternatives/openai"} {
		if res := fetch(t, w, path); res.code != 200 || !listed(path) {
			t.Errorf("threshold off: %s answers %d, in the sitemap: %v", path, res.code, listed(path))
		}
	}

	if !strings.Contains(page(t, w, "/alternatives/openai"), `data-alt="cohere"`) || !strings.Contains(page(t, w, "/status/openai"), `href="/alternatives/openai"`) {
		t.Fatal("threshold off: the alternatives to openai do not list cohere, or its page has no link to them")
	}

	w.CompareMinDays = RankMinDays
	forget(w)

	for _, path := range []string{thinVs, "/alternatives/cohere"} {
		if res := fetch(t, w, path); res.code != 404 || listed(path) {
			t.Errorf("%s answers %d for a service with too little data, in the sitemap: %v", path, res.code, listed(path))
		}
	}

	for _, path := range []string{fullVs, "/alternatives/openai", "/alternatives/anthropic"} {
		if res := fetch(t, w, path); res.code != 200 || !listed(path) {
			t.Errorf("%s answers %d for services with enough data, in the sitemap: %v", path, res.code, listed(path))
		}
	}

	for _, p := range w.SitemapPaths(w.Engine.Snapshot().Public()) {
		if (strings.HasPrefix(p, "/compare/") || strings.HasPrefix(p, "/alternatives/")) && strings.Contains(p, "cohere") {
			t.Errorf("the sitemap lists %s", p)
		}
	}

	// No page links to a ranking that is not there.
	checked := 0

	for _, path := range []string{"/status/cohere", "/status/openai", "/status/anthropic", "/is-cohere-down", "/alternatives/openai", "/alternatives/anthropic", fullVs, "/tools"} {
		body := page(t, w, path)

		for _, m := range hrefRe.FindAllStringSubmatch(body, -1) {
			href := m[1]
			if !strings.HasPrefix(href, "/compare/") && !strings.HasPrefix(href, "/alternatives/") {
				continue
			}

			checked++

			if res := fetch(t, w, href); res.code != 200 {
				t.Errorf("%s links to %s, which answers %d", path, href, res.code)
			}
		}

		if strings.Contains(body, `data-alt="cohere"`) {
			t.Errorf("%s ranks cohere on %d days of data", path, len(KnownDays(thin.Days)))
		}
	}

	if checked < 5 {
		t.Fatalf("only %d links to a ranking were checked", checked)
	}
}

// A comparison does not say "90 days" of a history that is shorter: it says
// since when, in the words the incident list uses.
func TestComparisonNamesTheHistoryItHas(t *testing.T) {
	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	since := watchedSince(s)
	if since.IsZero() || !young(since, now) {
		t.Fatalf("the fixture's history starts %v: not a young one", since)
	}

	want := "since " + since.UTC().Format("2 Jan 2006")
	if got := historySpan(since, now); got != want {
		t.Errorf("a young history is named %q, want %q", got, want)
	}

	if got := historySpan(now.AddDate(0, 0, -120), now); got != "90 days" {
		t.Errorf("a full history is named %q, want 90 days", got)
	}

	body := page(t, w, compareURL(s, s.Service("openai"), s.Service("anthropic")))
	desc := meta(body, `<meta name="description" content="([^"]*)">`)

	for name, text := range map[string]string{"the page": squeeze(body[strings.Index(body, "<main"):strings.Index(body, "</main>")]), "the description": desc} {
		if strings.Contains(text, "90 days") || strings.Contains(text, "90-day") {
			t.Errorf("%s says 90 days of a history that began on %s: %q", name, since.Format("2 Jan 2006"), text)
		}

		if !strings.Contains(text, want) {
			t.Errorf("%s does not say %q: %.300q", name, want, text)
		}
	}

	if n := strings.Count(squeeze(body), "Incidents · "+want); n != 2 {
		t.Errorf("the incident count is labelled %q %d times, want once a side", want, n)
	}
}

// The tag M is for real model calls (I17): an endpoint check is not one. A website check loads a
// public page and is not a call to the product: it gives a tile no tag, and
// the directory's legend shows a tag only where a tile carries it.
func TestOnlyWhatWeCallCarriesTheTagM(t *testing.T) {
	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	const tipM = `data-tip="Measured by us"`

	for _, cat := range append([]catalog.Category{""}, catalog.Categories...) {
		params := map[string]string{}
		if cat != "" {
			params["category"] = string(cat)
		}

		res := do(t, w.tools, in{path: params})
		if res.code != 200 {
			continue
		}

		body := res.body
		dir := section(body, `id="live"`)
		tiles, nM, nSite := 0, 0, 0

		for _, m := range tileTag.FindAllStringSubmatch(dir, -1) {
			// A tile carries the tags of its lead, the first member.
			v := s.Service(strings.Fields(m[2])[0])
			if v == nil {
				t.Fatalf("a tile holds %q, whose first is no service", m[2])
			}

			tiles++

			hasM := strings.Contains(m[4], tipM)

			if strings.Contains(m[4], "Website check") || strings.Contains(m[4], `aria-hidden="true">W<`) {
				t.Errorf("%s: its tile carries a tag for a website check", v.Def.Slug)
			}

			switch measuredHow(v) {
			case howCalls:
				nM++

				if !hasM {
					t.Errorf("%s is called by us and has no M", v.Def.Slug)
				}
			case howEndpoint:
				// A check that the API server answers runs no model (I17).
				if hasM {
					t.Errorf("%s is only reached by us and carries M", v.Def.Slug)
				}
			default:
				if v.WebsiteCheck != status.NoData {
					nSite++
				}

				if hasM {
					t.Errorf("%s has no signal of ours and carries a tag of ours", v.Def.Slug)
				}
			}
		}

		if tiles == 0 {
			t.Fatalf("/tools/%s lists nothing", cat)
		}

		legend := body[strings.Index(body, `aria-label="Category"`):strings.Index(body, ` id="live"`)]

		if strings.Contains(legend, ">W</b>") || strings.Contains(legend, "Website check") {
			t.Errorf("/tools/%s: the legend explains a tag for a website check", cat)
		}

		// A tag shows its own words, so no key explains a letter.
		if strings.Contains(legend, `<b class="tag">`) {
			t.Errorf("/tools/%s: the page still explains the letters of its tags", cat)
		}

		if got := strings.Contains(body, `<span class="sr">Measured by us</span>`); got != (nM > 0) {
			t.Errorf("/tools/%s: a row says it is measured by us: %v, with %d tiles that carry the tag", cat, got, nM)
		}

		if cat == "" && (nSite == 0 || nM == 0) {
			t.Fatalf("the fixture has %d tiles with a website check and %d measured services; the test needs both", nSite, nM)
		}
	}

	text := squeeze(do(t, w.static_("methodology"), in{}).body)
	for _, want := range []string{
		"In the directory a service whose models we call says “Measured by us”.",
		"It shows that the site answers, not that the product works, so it is not a signal.",
		"It is a note on the service’s own page and it never decides a status, whether the check passes or fails.",
		"A service with a website check and nothing else has no status",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the methodology does not say %q", want)
		}
	}

	for _, never := range []string{"the tag W", "A website check does not outrank it"} {
		if strings.Contains(text, never) {
			t.Errorf("the methodology still says %q", never)
		}
	}
}

// The directory lists every service; it does not measure every one.
func TestDirectoryHeadingDoesNotOverclaim(t *testing.T) {
	w, _ := site(t)
	body := untied(do(t, w.tools, in{}).body)

	if !strings.Contains(body, ">Every Super Intelligence service we track, on one live board</h1>") {
		t.Errorf("the directory's heading is %q", visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`)))
	}

	if strings.Contains(body, "measured live") {
		t.Errorf("the directory still says every service is measured live")
	}
}

// A board tile lets a long merged name take a second line; it is not cut.
func TestBoardTileNameWraps(t *testing.T) {
	w, _ := site(t)
	board := section(do(t, w.home, in{}).body, `id="board"`)

	names := regexp.MustCompile(`<span class="hd">.*?</span><span><b>([^<]+)</b>`).FindAllStringSubmatch(board, -1)
	if len(names) < 10 {
		t.Fatalf("only %d tile names were found on the board", len(names))
	}

	merged := 0

	for _, m := range names {
		if strings.Contains(m[1], " · ") {
			merged++
		}
	}

	if merged == 0 {
		t.Fatal("the board has no merged name to wrap")
	}

	// The stylesheet cuts no name of a tile: none of its rules for one keeps
	// it to a line.
	rules := regexp.MustCompile(`[^{}]*\.tile[a-z. ]* b ?\{([^}]*)\}`).FindAllStringSubmatch(lookCSS(t), -1)
	if len(rules) == 0 {
		t.Fatal("the stylesheet has no rule for the name of a tile")
	}

	for _, r := range rules {
		if strings.Contains(r[1], "nowrap") || strings.Contains(r[1], "ellipsis") {
			t.Errorf("a name is cut to one line: %s", r[0])
		}
	}
}

// The heading of an "is it down" page reads as a sentence: a name that ends
// in "API" takes the article, as the answer under it does.
func TestIsDownHeadingTakesTheArticle(t *testing.T) {
	w, _ := site(t)
	s := w.Engine.Snapshot().Public()
	articled := 0

	for _, v := range s.Services {
		if !present(v) {
			continue
		}

		// The page of an address that asks about the API (gemini-api) is
		// headed and answered as the API's.
		name := v.Def.DownName()
		if view, unseen := askedView(v, v.Def.Slug); unseen == nil {
			v = view
		}

		body := page(t, w, "/is-"+v.Def.Slug+"-down")
		h1 := strings.Join(strings.Fields(visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`))), " ")

		want := "Is " + name + " down right now?"
		if strings.HasSuffix(name, " API") {
			articled++
			want = "Is the " + name + " down right now?"

			if working(v) && !strings.Contains(body, "No, the "+name+" is working") {
				t.Errorf("%s: the answer does not say \"the %s\"", v.Def.Slug, name)
			}
		}

		if h1 != want {
			t.Errorf("%s: the heading reads %q, want %q", v.Def.Slug, h1, want)
		}

		if strings.Contains(squeeze(body), "with "+name+" in the last 24 hours") && strings.HasSuffix(name, " API") {
			t.Errorf("%s: a sentence names %q without its article", v.Def.Slug, name)
		}
	}

	if articled == 0 {
		t.Fatal("the fixture has no service whose name ends in API")
	}

	if got := theName("OpenAI API"); got != "the OpenAI API" {
		t.Errorf("theName = %q", got)
	}

	if got := theName("ChatGPT"); got != "ChatGPT" {
		t.Errorf("theName = %q", got)
	}
}

// The grid of provider cards is under the ranking when it has at least three
// cards, and never on the home page.
func TestTheGridNeedsThreeCards(t *testing.T) {
	a, b, c := svc("a", "Alpha", "Alpha API", catalog.CatLLM, status.Operational), svc("b", "Beta", "Beta API", catalog.CatLLM, status.Operational), svc("c", "Gamma", "Gamma API", catalog.CatLLM, status.Major)

	if gridMin != 3 {
		t.Fatalf("the grid needs %d cards, want 3", gridMin)
	}

	for _, tc := range []struct {
		route  *Route
		direct []*engine.Service
		want   bool
	}{
		{nil, nil, false},
		{nil, []*engine.Service{a, b}, false},
		{nil, []*engine.Service{a, b, c}, true},
		{&Route{Items: []*engine.Service{a, b, c}}, nil, true},
		{&Route{Items: []*engine.Service{a}}, []*engine.Service{b}, false},
		{&Route{Items: []*engine.Service{a}}, []*engine.Service{b, c}, true},
	} {
		if got := gridShown(tc.route, tc.direct); got != tc.want {
			t.Errorf("a grid of %v and %d is shown: %v", tc.route, len(tc.direct), got)
		}
	}

	// The fixture measures many providers: the ranking has them as cards.
	w, _ := site(t)
	full := do(t, w.fastest, in{}).body

	if !strings.Contains(full, `<section id="measured"`) || strings.Count(section(full, `id="measured"`), `class="tile cover`) < gridMin {
		t.Fatal("the fixture's ranking has no grid of at least three cards")
	}

	mustLack(t, "home", do(t, w.home, in{}).body, "Measured by us right now", `id="status"`)

	// A site that hears from two providers only: no grid, and the home page's
	// report panel closes to the board.
	keep := map[string]bool{"openai": true, "anthropic": true}

	var silent []string

	for _, v := range w.Config.Get().Catalog.Services {
		if (v.Category == catalog.CatLLM || v.Category == catalog.CatGateway) && !keep[v.Slug] {
			silent = append(silent, v.Slug)
		}
	}

	few, _ := siteFrom(t, fixture{silent: silent})
	home := do(t, few.home, in{}).body

	cards := 0

	for _, v := range few.Engine.Snapshot().Public().Services {
		if (v.Def.Category == catalog.CatLLM || v.Def.Category == catalog.CatGateway) && ((v.Source == engine.SourceMeasured && (v.HasUptime || v.P95Hour > 0)) || v.Status.Bad()) {
			cards++
		}
	}

	if cards == 0 || cards >= gridMin {
		t.Fatalf("the reduced fixture has %d providers with a card; the test needs one or two", cards)
	}

	mustLack(t, "two providers", home, `id="status"`, "Measured by us right now", `"#status"`, "We have no measurement of our own yet", `id="report-card-`)
	mustLack(t, "two providers, ranking", do(t, few.fastest, in{}).body, `id="measured"`)
	mustHave(t, "two providers", home, `<section id="board"`)

	if strings.Contains(home, `id="report"`) && !strings.Contains(home, `<a href="#board" class="btn3">Close</a>`) {
		t.Errorf("the report panel does not close to the board")
	}

	ids := idsOf(home)
	for _, m := range hrefRe.FindAllStringSubmatch(home, -1) {
		if frag, ok := strings.CutPrefix(m[1], "#"); ok && !ids[frag] {
			t.Errorf("with two providers a link names #%s, which is not on the page", frag)
		}
	}
}

// The line on the methodology names the checks this instance runs right now. A
// site that calls no model does not mention model calls.
func TestHomeNamesOnlyTheChecksItRuns(t *testing.T) {
	w, _ := callingSite(t)
	s := w.Engine.Snapshot().Public()
	p := w.Config.Get().Cost.Active()

	all := checksNow(s, w.Config.Get().Cost, "bom")
	if want := Cadence(p) + " from one region (Mumbai)"; !strings.HasPrefix(all, Cadence(p)) || !strings.HasSuffix(all, " from one region (Mumbai)") {
		t.Errorf("a site that calls models says %q, want it to start and end as %q", all, want)
	}

	if !strings.Contains(squeeze(do(t, w.static_("methodology"), in{}).body), all) {
		t.Errorf("the methodology does not say %q", all)
	}

	// The same services with no model called: reachability only.
	reach := *s
	reach.Services = nil
	calls := 0

	for _, v := range s.Services {
		c := *v

		if measuredHow(v) == howCalls {
			calls++
			c.MeasuredVia, c.Models, c.EndpointOnly = "", nil, true
		}

		reach.Services = append(reach.Services, &c)
	}

	if calls == 0 {
		t.Fatal("the fixture calls no model")
	}

	got := checksNow(&reach, w.Config.Get().Cost, "bom")
	if strings.Contains(got, "model") || !strings.HasPrefix(got, "API reachability "+Every(p.Liveness.D())) {
		t.Errorf("with no model called the line reads %q", got)
	}

	// Nothing of ours at all: the official pages are what is read.
	bare := *s
	bare.Services = nil

	for _, v := range s.Services {
		c := *v
		c.Measured, c.MeasuredVia, c.Models = status.NoData, "", nil
		bare.Services = append(bare.Services, &c)
	}

	got = checksNow(&bare, w.Config.Get().Cost, "bom")
	if strings.Contains(got, "model") || strings.Contains(got, "reachability") || got != "Official status pages "+Every(p.Official.D())+" from one region (Mumbai)" {
		t.Errorf("with no check of ours the line reads %q", got)
	}

	// Several regions are counted and named.
	many := *s
	many.Regions = []string{"bom", "fra", "iad"}

	if got := checksNow(&many, w.Config.Get().Cost, "bom"); !strings.HasSuffix(got, " from 3 regions (Mumbai, Frankfurt and Virginia)") {
		t.Errorf("with three regions the line reads %q", got)
	}
}

// /contribute names the model APIs this instance does not call, from the
// snapshot: what a key or credits would add.
func TestContributeNamesTheProvidersNotCalled(t *testing.T) {
	w, _ := site(t)

	called := svc("openai", "OpenAI", "OpenAI API", catalog.CatLLM, status.Operational)
	called.Measured, called.MeasuredVia, called.Source = status.Operational, "OpenRouter", engine.SourceMeasured

	// A provider with an app is one service: it is listed once, as the
	// provider whose API a key would reach.
	app := known(svc("anthropic", "Anthropic", "Claude API and claude.ai", catalog.CatLLM, status.Operational), "claude", "Claude")
	s := &engine.Snapshot{Services: []*engine.Service{
		called, app,
		svc("groq", "Groq", "GroqCloud API", catalog.CatLLM, status.Operational),
		svc("xai", "xAI", "Grok API", catalog.CatLLM, status.Degraded),
		svc("openrouter", "OpenRouter", "OpenRouter", catalog.CatGateway, status.Operational),
	}}

	var names []string
	for _, v := range notCalled(s) {
		names = append(names, v.Def.Name)
	}

	if strings.Join(names, ",") != "Anthropic,Groq,xAI" {
		t.Fatalf("the providers not called are %q, want Anthropic, Groq and xAI", names)
	}

	p := w.page("t", "d", "/contribute")
	p.D = map[string]any{"NotCalled": notCalled(s)}

	body, err := w.html("contribute", p)
	if err != nil {
		t.Fatal(err)
	}

	list := section(string(body), `<section id="not-called"`)
	if list == "" {
		t.Fatal("the page has no list of the providers not called")
	}

	for _, want := range []string{"Not yet called by us", "A key or credits for one of these lets us publish its real uptime and speed.", `href="/status/groq"`, ">Groq<", `href="/status/anthropic"`, ">Anthropic<", `href="/status/xai"`, ">xAI<"} {
		if !strings.Contains(list, want) {
			t.Errorf("the list has no %s", want)
		}
	}

	if strings.Contains(list, "OpenAI") || strings.Contains(list, "Claude") || strings.Contains(list, "/status/claude") || strings.Contains(list, "OpenRouter") || regexp.MustCompile(`[$€]|\b20\d\d\b`).MatchString(visible(list)) {
		t.Errorf("the list names a provider we call, something that is no model API, a price or a date: %q", visible(list))
	}

	// The real page lists what the real snapshot gives, and nothing when
	// every model API is called.
	real := do(t, w.contribute, in{}).body
	want := notCalled(w.Engine.Snapshot().Public())

	if got := strings.Contains(real, `id="not-called"`); got != (len(want) > 0) {
		t.Errorf("/contribute shows the list: %v, with %d providers not called", got, len(want))
	}

	for _, v := range want {
		if !strings.Contains(section(real, `<section id="not-called"`), `href="/status/`+v.Def.Slug+`"`) {
			t.Errorf("/contribute does not list %s", v.Def.Slug)
		}
	}
}

// uniqueIDs reports every id a page uses more than once.
func uniqueIDs(t *testing.T, name, body string) {
	t.Helper()

	seen := map[string]int{}
	for _, m := range idRe.FindAllStringSubmatch(body, -1) {
		seen[m[1]]++
	}

	for id, n := range seen {
		if n > 1 {
			t.Errorf("%s has %d elements with the id %q", name, n, id)
		}
	}
}

// formAt is the waitlist form inside the element with the given id.
func formAt(t *testing.T, name, body, id string) string {
	t.Helper()

	at := strings.Index(body, `id="`+id+`"`)
	if at < 0 {
		t.Fatalf("%s has no element with the id %s", name, id)
	}

	form := body[at:]

	end := strings.Index(form, "</form>")
	if end < 0 {
		t.Fatalf("%s: #%s holds no form", name, id)
	}

	return form[:end]
}

// A monthly report asks for an address for the weekly email: no new list and
// no new key.
func TestReportPageTakesAnAddress(t *testing.T) {
	w, now := seoSite(t)

	months := w.Reports.Months(w.Engine.Snapshot().Public(), now)
	if len(months) == 0 {
		t.Fatal("the fixture has no monthly report")
	}

	path := "/reports/" + months[0]
	h, params := route(w, path)

	soon := with(t, w, capsNone, h, params)
	form := formAt(t, path, soon, "waitlist-weekly_email")

	for _, want := range []string{
		`hx-preserve="true"`, `method="post" action="/waitlist"`, `hx-post="/waitlist"`,
		`<input type="hidden" name="feature" value="weekly_email">`, `<input type="hidden" name="source" value="` + path + `">`,
		`name="email" type="email" required`, ">Send me the weekly email</button>", `id="waitlist-weekly_email-answer"`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("%s: the form has no %s", path, want)
		}
	}

	if !strings.Contains(soon, "Get the weekly email.") {
		t.Errorf("%s does not ask for an address", path)
	}

	uniqueIDs(t, path, soon)

	// No promise of a date beside the form.
	block := squeeze(soon[strings.Index(soon, `id="report-email"`):strings.Index(soon, "</main>")])
	if regexp.MustCompile(`\b(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)[a-z]*\b|\b20\d\d\b|next month`).MatchString(block) {
		t.Errorf("%s: the block beside the form names a date: %q", path, block)
	}

	// With the weekly email live there is no waitlist to join.
	live := with(t, w, capsMail, h, params)
	if strings.Contains(live, `action="/waitlist"`) || !strings.Contains(live[strings.Index(live, `id="report-email"`):], `href="/#weekly"`) {
		t.Errorf("%s with the weekly email live: it still shows the waitlist form, or no link to the email", path)
	}

	w.Caps = testCaps
}

// The incident pages take an address for alerts while alerts are coming
// soon. One incident's page carries that incident's service; the list has
// none to carry. Neither keeps a bare link to the alerts waitlist.
func TestIncidentPagesTakeAnAlertAddress(t *testing.T) {
	w, _ := site(t)

	var inc *incident.Incident

	for _, i := range w.Engine.Snapshot().Public().Incidents {
		if i.Service == "anthropic" {
			inc = i
		}
	}

	if inc == nil {
		t.Fatal("the fixture has no incident for anthropic")
	}

	one := "/incidents/" + jsonNumber(inc.ID)

	list := with(t, w, capsNone, w.incidents, nil)
	form := formAt(t, "/incidents", list, "waitlist-alerts")

	for _, want := range []string{`<input type="hidden" name="feature" value="alerts">`, `<input type="hidden" name="source" value="/incidents">`, `name="email" type="email" required`, `id="waitlist-alerts-answer"`} {
		if !strings.Contains(form, want) {
			t.Errorf("/incidents: the form has no %s", want)
		}
	}

	if strings.Contains(form, `name="service"`) {
		t.Errorf("/incidents: the form names a service")
	}

	h, params := route(w, one)
	page := with(t, w, capsNone, h, params)
	form = formAt(t, one, page, "waitlist-alerts-anthropic")

	for _, want := range []string{
		`<input type="hidden" name="feature" value="alerts">`, `<input type="hidden" name="source" value="` + one + `">`,
		`<input type="hidden" name="service" value="anthropic">`, `id="waitlist-alerts-anthropic-answer"`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("%s: the form has no %s", one, want)
		}
	}

	for name, body := range map[string]string{"/incidents": list, one: page} {
		uniqueIDs(t, name, body)

		// The form keeps its line when the answer arrives.
		if !strings.Contains(body, `<div class="service-alerts">`) {
			t.Errorf("%s: the form is not in a bar that keeps its line", name)
		}

		if strings.Contains(body, `href="/waitlist?feature=alerts"`) || strings.Contains(body, `"/alerts"`) {
			t.Errorf("%s: a link to the alerts waitlist forgets the service, or leads to a box that is not there", name)
		}
	}

	// The header of one incident's page carries its service too.
	if !strings.Contains(headOf(t, page), `href="/waitlist?feature=alerts&amp;service=anthropic"`) {
		t.Errorf("%s: the header's Get alerts forgets the service", one)
	}

	// With alerts live both link to them and take no address.
	for name, hp := range map[string]gofr.Handler{"/incidents": w.incidents, one: h} {
		live := with(t, w, capsMail, hp, params)
		if strings.Contains(live, `action="/waitlist"`) || strings.Contains(live, "/waitlist?") || !alertsLink.MatchString(live) {
			t.Errorf("%s with alerts live: it still shows the waitlist, or no link to alerts", name)
		}
	}

	w.Caps = testCaps
}

// The "not here" page offers the two things a lost visitor can do: look a
// provider up, and leave an address for alerts.
func TestNotFoundPageOffersSearchAndAlerts(t *testing.T) {
	w, _ := site(t)

	lost := func(caps Capabilities) string {
		w.Caps = caps
		forget(w)

		res := do(t, w.status, in{path: map[string]string{"slug": "nope"}})
		if res.code != 404 {
			t.Fatalf("an unknown service answers %d", res.code)
		}

		return res.body
	}

	soon := lost(capsNone)

	search := soon[strings.Index(soon, `role="search"`):]
	search = search[:strings.Index(search, "</form>")]

	for _, want := range []string{`name="q"`, `type="search"`, `list="provider-list"`, `<option value="OpenAI"></option>`, `type="submit"`} {
		if !strings.Contains(search, want) {
			t.Errorf("the 404 page's search has no %s", want)
		}
	}

	if !strings.Contains(soon, `<form class="`) || !strings.Contains(soon, `method="get" action="/tools" role="search"`) {
		t.Errorf("the 404 page's search does not go to the directory")
	}

	form := formAt(t, "the 404 page", soon, "waitlist-alerts")
	for _, want := range []string{`<input type="hidden" name="feature" value="alerts">`, `name="email" type="email" required`, `id="waitlist-alerts-answer"`} {
		if !strings.Contains(form, want) {
			t.Errorf("the 404 page's alerts form has no %s", want)
		}
	}

	uniqueIDs(t, "the 404 page", soon)

	live := lost(capsMail)
	if strings.Contains(live, `action="/waitlist"`) || !strings.Contains(live, `role="search"`) || !strings.Contains(live[strings.Index(live, "<main"):], `href="/alerts"`) {
		t.Errorf("the 404 page with alerts live: it still shows the waitlist form, or no search, or no link to alerts")
	}

	// Another refusal is not a place to ask for an address.
	w.Caps = capsNone
	forget(w)

	p := w.page("t", "d", "/")
	p.D = map[string]any{"Code": 429, "Message": "Too many."}

	body, err := w.html("error", p)
	if err != nil {
		t.Fatal(err)
	}

	if main := string(body)[strings.Index(string(body), "<main"):strings.Index(string(body), "</main>")]; strings.Contains(main, "<form") {
		t.Errorf("a 429 page shows a form")
	}

	w.Caps = testCaps
}

// A status page has one control that takes an address for alerts: the form.
// The button beside the heading leads to it. The form's page also has the
// README badge at a place a link can name.
func TestStatusPageHasOneAlertsControl(t *testing.T) {
	w, _ := site(t)
	path := map[string]string{"slug": "openai"}

	soon := with(t, w, capsNone, w.status, path)
	main := soon[strings.Index(soon, "<main"):strings.Index(soon, "</main>")]

	if !strings.Contains(main, `<a href="#waitlist-alerts-openai" class="btn">Tell me when alerts start</a>`) {
		t.Errorf("the button beside the heading does not lead to the form")
	}

	if !idsOf(soon)["waitlist-alerts-openai"] {
		t.Fatalf("the form the button names is not on the page")
	}

	if n := strings.Count(main, `/waitlist?feature=alerts`); n != 0 {
		t.Errorf("the page has %d links to the alerts waitlist beside its form", n)
	}

	if n := strings.Count(main, `action="/waitlist"`); n != 1 {
		t.Errorf("the page has %d waitlist forms, want 1", n)
	}

	if !regexp.MustCompile(`<section id="badge"[^>]*>\s*<h2[^>]*>Add this status to your README</h2>`).MatchString(soon) {
		t.Errorf("the README badge has no place a link can name")
	}

	live := with(t, w, capsMail, w.status, path)
	mustHave(t, "live", live, `<a href="/signin?next=%2Fapp%2Falerts%3Fservice%3Dopenai" class="btn">Alert me about OpenAI</a>`)

	w.Caps = testCaps
}

// The feed tells one event once: an item for each incident, named as
// /incidents names it.
func TestFeedListsAnIncidentOnce(t *testing.T) {
	w, _ := site(t)

	s := w.Engine.Snapshot().Public()
	rows := incidentRows(s)

	named := 0

	for _, r := range rows {
		if r.Name != r.I.ServiceName {
			named++
		}
	}

	if len(rows) == 0 || len(rows) != len(s.Incidents) || named == 0 {
		t.Fatalf("%d incidents in %d rows, %d of a provider named with its app: the test proves nothing", len(s.Incidents), len(rows), named)
	}

	var feed struct {
		Items []struct {
			Title string `xml:"title"`
			Link  string `xml:"link"`
			GUID  string `xml:"guid"`
		} `xml:"channel>item"`
	}

	if err := xml.Unmarshal([]byte(do(t, w.rss, in{}).body), &feed); err != nil {
		t.Fatal(err)
	}

	if len(feed.Items) != len(rows) {
		t.Fatalf("the feed has %d items for %d incidents", len(feed.Items), len(rows))
	}

	seen := map[string]bool{}

	for i, item := range feed.Items {
		if want := "https://opensi.health/incidents/" + jsonNumber(rows[i].I.ID); item.Link != want || item.GUID != want {
			t.Errorf("item %d leads to %s, want %s", i, item.Link, want)
		}

		if seen[item.Link] {
			t.Errorf("%s is in the feed twice", item.Link)
		}

		seen[item.Link] = true

		if !strings.HasPrefix(item.Title, rows[i].Name+" ") {
			t.Errorf("item %d is titled %q, want it to open with %q", i, item.Title, rows[i].Name)
		}
	}
}
