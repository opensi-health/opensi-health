package web

import (
	"fmt"
	"html"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

func svc(slug, name, product string, cat catalog.Category, st status.Status) *engine.Service {
	return &engine.Service{
		Def:    &catalog.Service{Slug: slug, Name: name, Product: product, Category: cat},
		Status: st, Official: st, Source: engine.SourceOfficial, HasO: true,
	}
}

// known gives a service a product people know it by: a named alias.
func known(v *engine.Service, slug, name string) *engine.Service {
	v.Def.Also = append(v.Def.Also, &catalog.Named{Slug: slug, Name: name, Of: v.Def})

	return v
}

// A provider is one service, so it is one tile with one status. The tile
// names the products people know the provider by, and its tooltip is one
// line for the one check: it never lists two statuses.
func TestATileIsOneServiceWithOneStatus(t *testing.T) {
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

	anthropic := known(svc("anthropic", "Anthropic", "Claude API and claude.ai", catalog.CatLLM, status.Partial), "claude", "Claude")
	anthropic.LastCheck = now.Add(-2 * time.Minute)
	perplexity := known(svc("perplexity-api", "Perplexity", "Sonar API and the Perplexity app", catalog.CatLLM, status.Operational), "perplexity", "Perplexity")
	gemini := known(svc("gemini-api", "Google Gemini", "Gemini API", catalog.CatLLM, status.Operational), "gemini", "Gemini")
	alone := svc("groq", "Groq", "GroqCloud API", catalog.CatLLM, status.Operational)

	list := []*engine.Service{anthropic, perplexity, gemini, alone}
	got := tilesOf(list, now, map[string]string{"anthropic": "Incident 2 hours ago"})

	if len(got) != len(list) {
		t.Fatalf("%d services on %d tiles, want one each", len(list), len(got))
	}

	var names []string

	for i, tl := range got {
		names = append(names, tl.Name+"="+tl.V.Def.Slug)

		if tl.V != list[i] || tl.Status != list[i].Status || tl.Detail != list[i].Status.Label() {
			t.Errorf("the tile of %s does not carry its service's own status: %+v", list[i].Def.Slug, tl)
		}

		// One check, one line: a tooltip that lists a status per part
		// shows the visitor two checks.
		if strings.Contains(tl.Tip, ": ") || strings.Count(tl.Tip, "Operational")+strings.Count(tl.Tip, status.Partial.Label()) != 0 {
			t.Errorf("the tooltip of %s lists a status: %q", list[i].Def.Slug, tl.Tip)
		}
	}

	// A product the provider's name already holds is not said twice.
	want := "Anthropic · Claude=anthropic|Perplexity=perplexity-api|Google Gemini=gemini-api|Groq=groq"
	if strings.Join(names, "|") != want {
		t.Fatalf("tiles = %s\n   want %s", strings.Join(names, "|"), want)
	}

	first := got[0]
	if first.Note != "Incident 2 hours ago" || first.Line != "LLM API · "+status.Partial.Label() {
		t.Errorf("the provider's tile: note %q, line %q", first.Note, first.Line)
	}

	if want := "Anthropic · Claude · from the official status page · last check " + Ago(anthropic.LastCheck, now); first.Tip != want {
		t.Errorf("tooltip = %q, want %q", first.Tip, want)
	}

	if got[3].Note != "" || got[3].Tip != "Groq · from the official status page" {
		t.Errorf("a service with no note and no check time: %+v", got[3])
	}
}

// The catalog has one service per provider, and the pages follow. Every
// service with a status is on exactly one tile of the directory. The home
// board shows the providers that are down and at most twelve of the rest,
// each on one tile and nothing else on any. A provider's tile names its app,
// and no tile is the app's own.
func TestBoardAndDirectoryShowOneTilePerProvider(t *testing.T) {
	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	// The apps people ask about, each a name of a provider with a status.
	apps := map[string]*engine.Service{}

	for _, v := range s.Services {
		for _, n := range v.Def.Also {
			if present(v) && v.Status != status.NoData {
				apps[n.Slug] = v
			}
		}
	}

	if len(apps) < 3 {
		t.Fatalf("the fixture has %d named aliases of a provider with a status: the test proves nothing", len(apps))
	}

	// What the home board shows, by its own rule.
	ranked := w.board(s, now)
	onBoard := map[string]bool{}

	for _, tl := range append(downTiles(ranked), ranked.Watched...) {
		onBoard[tl.V.Def.Slug] = true
	}

	if len(ranked.Watched) != watchedMax || ranked.All <= len(onBoard) {
		t.Fatalf("the board shows %d of %d providers: the test needs a fixture with more than it shows", len(onBoard), ranked.All)
	}

	for name, body := range map[string]string{"home board": section(do(t, w.home, in{}).body, `id="board"`), "directory": wholeDirectory(t, w)} {
		shown := func(v *engine.Service) bool { return name == "directory" || onBoard[v.Def.Slug] }
		named := 0

		for app, provider := range apps {
			if strings.Contains(body, `data-service="`+app+`"`) || strings.Contains(body, `href="/status/`+app+`"`) {
				t.Errorf("%s: %s has a tile of its own", name, app)
			}

			if !shown(provider) {
				continue
			}

			named++

			_, inner, ok := tileWith(body, provider.Def.Slug)
			if !ok || !strings.Contains(html.UnescapeString(inner), provider.Def.FullName()) {
				t.Errorf("%s: the tile of %s does not name it %q", name, provider.Def.Slug, provider.Def.FullName())
			}
		}

		if named < 3 {
			t.Fatalf("%s: %d providers with an app are shown: the test proves nothing", name, named)
		}

		// Every service the page shows is on exactly one tile, a service it
		// does not show is on none, and no tile is of anything else.
		known, want := 0, 0

		for _, v := range s.Services {
			if !present(v) || v.Status == status.NoData {
				continue
			}

			known++

			tiles := 0
			if shown(v) {
				tiles = 1
				want++
			}

			if n := strings.Count(body, `data-service="`+v.Def.Slug+`"`); n != tiles {
				t.Errorf("%s: %s is on %d tiles, want %d", name, v.Def.Slug, n, tiles)
			}
		}

		if n := len(tileService.FindAllString(body, -1)); n != want || want < 10 || known != ranked.All {
			t.Errorf("%s: %d tiles for the %d it shows of %d services with a status", name, n, want, known)
		}

		if name == "directory" && want != known {
			t.Errorf("the directory shows %d of %d services with a status", want, known)
		}

		if name == "home board" && want != len(ranked.Down)+watchedMax {
			t.Errorf("the home board shows %d tiles, want the %d that are down and %d more", want, len(ranked.Down), watchedMax)
		}
	}
}

var tileService = regexp.MustCompile(`data-service="([^"]*)"`)

// section is the part of a page from marker to the end of that section.
func section(body, marker string) string {
	at := strings.Index(body, marker)
	if at < 0 {
		return ""
	}

	// The element the marker is in: from its own "<" to its matching close,
	// counting the elements of its name nested in it. One that is not a
	// section or a div ends at the first "</section>", as it always did.
	open := strings.LastIndex(body[:at], "<")
	name := ""

	if open >= 0 {
		rest := body[open+1:]
		if end := strings.IndexAny(rest, " >"); end > 0 {
			name = rest[:end]
		}
	}

	body = body[at:]

	if name != "section" && name != "div" {
		if end := strings.Index(body, "</section>"); end > 0 {
			body = body[:end]
		}

		return body
	}

	depth := 1

	for i := 0; i < len(body); i++ {
		switch {
		case strings.HasPrefix(body[i:], "<"+name+" ") || strings.HasPrefix(body[i:], "<"+name+">"):
			depth++
		case strings.HasPrefix(body[i:], "</"+name+">"):
			depth--
			if depth == 0 {
				return body[:i]
			}
		}
	}

	return body
}

var tileTag = regexp.MustCompile(`(?s)<a href="/(?:status/([a-z0-9-]+)|incidents/\d+)" data-service="([^"]*)"([^>]*)>(.*?)</a>`)

// tileWith is the tile of a page section for slug: its opening tag and its
// text. ok is false when no tile, or more than one, is of it, or when the
// tile opens another service's page.
func tileWith(body, slug string) (tag, inner string, ok bool) {
	n := 0

	for _, m := range tileTag.FindAllStringSubmatch(body, -1) {
		if m[2] == slug {
			tag, inner = html.UnescapeString(m[3]), m[4]
			n++

			// A provider with a problem now opens its incident instead.
			if m[1] != "" && m[1] != slug {
				return tag, inner, false
			}
		}
	}

	return tag, inner, n == 1
}

// The home page and the directory are where a visitor reads what is down.
// Every service with a status is on one tile of the directory, whatever the
// status stands on; the home board shows the ones that are down and at most
// twelve of the rest. On both, a tile says the status, and under the pointer
// it lifts and says at once what it is, where the status comes from and when
// it was checked. The tooltip is ours: a title attribute makes a browser
// wait.
func TestEveryServiceIsOnATileThatAnswersThePointer(t *testing.T) {
	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	// The board's twelve are the most looked at. People open the page of a
	// service we do not measure and of one that is no API or gateway, so
	// that the board holds a tile of each kind, as the directory does.
	var unmeasuredOne, otherOne *engine.Service

	for _, v := range s.Services {
		if !present(v) || v.Status == status.NoData || v.Status.Bad() {
			continue
		}

		if unmeasuredOne == nil && !measured(v) {
			unmeasuredOne = v
		}

		if v.Def.Category != catalog.CatLLM && v.Def.Category != catalog.CatGateway {
			otherOne = v // the last: far from the catalog's first twelve
		}
	}

	if unmeasuredOne == nil || otherOne == nil {
		t.Fatal("the fixture has no service without measured figures, or none outside APIs and gateways: the test proves nothing")
	}

	for range 5 {
		do(t, w.status, in{path: map[string]string{"slug": unmeasuredOne.Def.Slug}, header: person})
		do(t, w.status, in{path: map[string]string{"slug": otherOne.Def.Slug}, header: person})
	}

	ranked := w.board(s, now)
	onBoard := map[string]bool{}

	for _, tl := range append(downTiles(ranked), ranked.Watched...) {
		onBoard[tl.V.Def.Slug] = true
	}

	if !onBoard[unmeasuredOne.Def.Slug] || !onBoard[otherOne.Def.Slug] || len(ranked.Watched) != watchedMax || ranked.All <= len(onBoard) {
		t.Fatalf("the pages people opened are not on the board, or the board shows every provider: %s %v, %s %v, %d of %d shown",
			unmeasuredOne.Def.Slug, onBoard[unmeasuredOne.Def.Slug], otherOne.Def.Slug, onBoard[otherOne.Def.Slug], len(onBoard), ranked.All)
	}

	pages := map[string]string{"home board": section(do(t, w.home, in{}).body, `id="board"`), "directory": wholeDirectory(t, w)}
	classes := map[string]string{"home board": `class="tile"`, "directory": `class="row svc"`}

	for name, body := range pages {
		known, unmeasured, other, named := 0, 0, 0, 0

		for _, v := range s.Services {
			if !present(v) || v.Status == status.NoData {
				continue
			}

			// The home board shows some of them. One it does not show has
			// no tile there.
			if name == "home board" && !onBoard[v.Def.Slug] {
				if strings.Contains(body, `data-service="`+v.Def.Slug+`"`) {
					t.Errorf("%s: %s has a tile although the board does not show it", name, v.Def.Slug)
				}

				continue
			}

			known++

			if !measured(v) {
				unmeasured++
			}

			if v.Def.Category != catalog.CatLLM && v.Def.Category != catalog.CatGateway {
				other++
			}

			tag, inner, ok := tileWith(body, v.Def.Slug)
			if !ok {
				t.Errorf("%s: %s (%s, %s) is not on exactly one tile", name, v.Def.Slug, v.Def.Category, v.Status.Label())

				continue
			}

			if !strings.Contains(tag, classes[name]) {
				t.Errorf("%s: the tile of %s is not one of its page: %s", name, v.Def.Slug, tag)
			}

			// The row says the status and, under the pointer, one line for
			// the one check: the name, the source and the last check. The
			// small cards of the board have no such box, and no days: the
			// page they open has both.
			tip := v.Def.FullName() + " · " + sourceLine(v)
			if !v.LastCheck.IsZero() {
				tip += " · last check " + Ago(v.LastCheck, now)
			}

			if name == "home board" {
				if strings.Contains(tag+inner, "data-tip") || strings.Contains(inner, "strip") {
					t.Errorf("%s: the card of %s has a hover box or the days: %s%s", name, v.Def.Slug, tag, inner)
				}
			} else if !strings.Contains(tag, `data-tip="`+tip+`"`) {
				t.Errorf("%s: the tooltip of %s is not %q: %s", name, v.Def.Slug, tip, tag)
			}

			if !strings.Contains(inner, v.Status.Label()) {
				t.Errorf("%s: the tile of %s does not say %q", name, v.Def.Slug, v.Status.Label())
			}

			// A tooltip never lists a status: that would be a second check.
			for _, st := range []status.Status{status.Operational, status.Degraded, status.Partial, status.Major} {
				if strings.Contains(tip, st.Label()) {
					t.Errorf("%s: the tooltip of %s lists a status: %q", name, v.Def.Slug, tip)
				}
			}

			if len(v.Def.Also) > 0 && v.Def.FullName() != v.Def.Name {
				named++
			}
		}

		if known < 10 || unmeasured == 0 || other == 0 || named < 2 {
			t.Fatalf("%s: %d services with a status, %d without measured figures, %d outside APIs and gateways, %d named with a product: the test proves nothing", name, known, unmeasured, other, named)
		}
	}

	css := do(t, w.asset, in{path: map[string]string{"path": "look.css"}}).body
	// A row says its source and its last check in words, so no box over it
	// says them again.
	for _, rule := range []string{"[data-tip]:hover::after", "[data-tip]:focus-visible::after", ".tile:hover", ".row:hover", ".row.svc[data-tip]::after, "} {
		if !strings.Contains(css, rule) {
			t.Errorf("the stylesheet has no %s rule", rule)
		}
	}

	for name, body := range map[string]string{"tools": do(t, w.tools, in{}).body, "home": do(t, w.home, in{}).body, "status": do(t, w.status, in{path: map[string]string{"slug": "openai"}}).body} {
		if m := regexp.MustCompile(`<(a|span|div|button|svg|td|th|li)\b[^>]*\stitle="`).FindString(body); m != "" {
			t.Errorf("%s has an element with a title attribute: %s", name, m)
		}
	}
}

// The hero says what is down, by name when it is one provider and by count
// when it is several, and links each one. A provider is named with the
// product people know it by, and counts once.
func TestHeroNamesWhatIsDown(t *testing.T) {
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

	fleet := func(bad map[string]status.Status) *engine.Snapshot {
		s := &engine.Snapshot{}

		for _, v := range []*engine.Service{
			known(svc("anthropic", "Anthropic", "Claude API", catalog.CatLLM, status.Operational), "claude", "Claude"),
			svc("openai", "OpenAI", "OpenAI API", catalog.CatLLM, status.Operational),
			svc("groq", "Groq", "GroqCloud API", catalog.CatLLM, status.Operational),
			svc("cursor", "Cursor", "Cursor editor", catalog.CatApp, status.Operational),
			svc("quiet", "Quiet", "", catalog.CatApp, status.NoData),
		} {
			if st, ok := bad[v.Def.Slug]; ok {
				v.Status, v.Official = st, st
			}

			s.Services = append(s.Services, v)
		}

		return s
	}

	names := func(down []tile) string {
		var out []string
		for _, d := range down {
			out = append(out, d.Name+"→"+d.V.Def.Slug)
		}

		return strings.Join(out, ", ")
	}

	for name, tc := range map[string]struct {
		bad         map[string]status.Status
		title, down string
	}{
		"nothing down":               {nil, "", ""},
		"one provider, with its app": {map[string]status.Status{"anthropic": status.Partial}, "Anthropic’s status page reports a problem", "Anthropic · Claude→anthropic"},
		"one tool":                   {map[string]status.Status{"cursor": status.Degraded}, "Cursor’s status page reports a problem", "Cursor→cursor"},
		"several, worst first": {map[string]status.Status{"groq": status.Degraded, "openai": status.Major, "anthropic": status.Partial},
			"3 services have a problem", "OpenAI→openai, Anthropic · Claude→anthropic, Groq→groq"},
	} {
		title, down := heroDown(fleet(tc.bad), now)
		if title != tc.title || names(down) != tc.down {
			t.Errorf("%s: title %q, down %q; want %q, %q", name, title, names(down), tc.title, tc.down)
		}
	}

	// The page: nothing is down in the fixture, so the hero has no list.
	w, _ := site(t)

	home := do(t, w.home, in{}).body
	if _, down := heroDown(w.Engine.Snapshot().Public(), now); len(down) != 0 || strings.Contains(home, `id="down"`) {
		t.Fatalf("the fixture has %d providers down and the page lists them: the page half of the test assumes none", len(down))
	}

	// With a provider down the template names and links it, at most heroNamed, and counts the rest.
	many := &engine.Snapshot{}
	for i := range 9 {
		many.Services = append(many.Services, svc(fmt.Sprintf("p%d", i), fmt.Sprintf("Provider %d", i), "", catalog.CatLLM, status.Major))
	}

	title, down := heroDown(many, now)

	p := w.page("t", "d", "/")
	p.D = map[string]any{"Headline": heroHeadline, "Hero": Hero{Title: title, Sub: "x", Status: status.Major, Down: down}}

	body, err := w.html("home", p)
	if err != nil {
		t.Fatal(err)
	}

	list := section(string(body), `id="down"`)
	if title != "9 services have a problem" || strings.Count(list, `href="/status/p`) != heroNamed || !strings.Contains(list, `href="#board"`) || !strings.Contains(list, "7 more") {
		t.Errorf("nine down: title %q, list %q", title, list)
	}
}

// The home page asks for the one thing a visitor can leave, an email address
// for alerts, after the board. While alerts are coming soon the address goes
// to their waitlist.
func TestHeroAsksForAnAlertAddress(t *testing.T) {
	w, _ := site(t)

	// With alerts live the row sends the visitor to them instead.
	live := with(t, w, capsMail, w.home, nil)
	if hero := live[strings.Index(live, `id="hero-alerts"`):]; strings.Contains(hero, `id="waitlist-alerts"`) || !strings.Contains(hero, `<a href="/alerts" class="btn"`) {
		t.Errorf("with alerts live the row does not link to them, or still shows the waitlist form")
	}

	home := with(t, w, capsNone, w.home, nil)

	hero := home[strings.Index(home, `id="hero-alerts"`):]

	start := strings.Index(hero, `id="waitlist-alerts"`)
	if start < 0 {
		t.Fatalf("the hero has no alerts form")
	}

	form := hero[start:]
	form = form[:strings.Index(form, "</form>")]

	for _, want := range []string{
		`method="post" action="/waitlist"`, `hx-post="/waitlist"`, `name="feature" value="alerts"`, `name="source" value="/"`,
		`name="email" type="email" required`, ">Email me when it is down</button>", `id="waitlist-alerts-answer"`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("the alerts form has no %s", want)
		}
	}

	// It survives the live refresh of the hero, with what was typed in it.
	if !strings.Contains(hero[start:start+80], `hx-preserve="true"`) {
		t.Errorf("the alerts form is not kept across the live refresh")
	}

	if n := strings.Count(home, `id="waitlist-alerts"`); n != 1 {
		t.Errorf("%d elements with the id waitlist-alerts, want 1", n)
	}
}

// One provider down: the title names it and is the link. A list of one
// would say the same thing twice, and a separate incident link would push
// the title onto two lines.
func TestHeroWithOneProviderDownLinksItsTitle(t *testing.T) {
	w, _ := site(t)
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

	one := &engine.Snapshot{Services: []*engine.Service{
		svc("openai", "OpenAI", "OpenAI API", catalog.CatLLM, status.Degraded),
		svc("groq", "Groq", "GroqCloud API", catalog.CatLLM, status.Operational),
	}}

	title, down := heroDown(one, now)

	render := func(h Hero) string {
		p := w.page("t", "d", "/")
		p.D = map[string]any{"Headline": heroHeadline, "Hero": h}

		body, err := w.html("home", p)
		if err != nil {
			t.Fatal(err)
		}

		return string(body)
	}

	body := render(Hero{Title: title, Sub: "x", Status: status.Degraded, Down: down})
	if strings.Contains(body, `id="down"`) || strings.Contains(body, "View incident") {
		t.Errorf("one provider down: the hero still has a list or a separate incident link")
	}

	if !strings.Contains(body, `<a href="/status/openai" class="hero-answer`) || !strings.Contains(body, ">OpenAI’s status page reports a problem</a>") {
		t.Errorf("one provider down: the title is not a link to its page")
	}

	// With an open incident the title opens the incident.
	body = render(Hero{Title: title, Sub: "x", Status: status.Degraded, Down: down, IncidentURL: "/incidents/42"})
	if !strings.Contains(body, `<a href="/incidents/42" class="hero-answer`) {
		t.Errorf("one provider down with an incident: the title does not open the incident")
	}

	// Nothing down: a plain title.
	if body = render(Hero{Title: "All systems operational", Sub: "x", Status: status.Operational}); strings.Contains(body, `class="hero-answer`) {
		t.Errorf("nothing down: the title is a link")
	}
}

// The answer to the alerts form takes the place of the form, on the same
// line and at the same height: nothing below it moves when it arrives.
func TestHeroAlertsAnswerStaysOnItsLine(t *testing.T) {
	w, _ := site(t)

	home := with(t, w, capsNone, w.home, nil)

	line := home[strings.Index(home, `id="hero-alerts"`):]
	line = line[:strings.Index(line, "</form>")]

	if !strings.Contains(line, `id="waitlist-alerts"`) || !strings.Contains(line, `class="ask-form"`) {
		t.Fatalf("the alerts form is not inside the hero's alerts line at a height of 44px")
	}

	css := strings.ReplaceAll(do(t, w.asset, in{path: map[string]string{"path": "look.css"}}).body, " ", "")
	for _, rule := range []string{".ask-form.btn,.ask-form.btn2{min-height:44px;}", ".grow-form{flex:11320px;}", ".grow-form>.notice{min-height:44px;"} {
		if !strings.Contains(css, rule) {
			t.Errorf("the stylesheet has no %s", rule)
		}
	}
}

// The monthly report counts every incident of the month. A service known
// through its official status page has no uptime figure of ours, and its
// incidents still belong in the report.
func TestReportIncludesAServiceWeDoNotMeasure(t *testing.T) {
	now := time.Date(2026, 10, 6, 16, 0, 0, 0, time.UTC)
	day := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)

	measured := svc("replicate", "Replicate", "", catalog.CatInference, status.Operational)
	measured.Def.ID = 1
	measured.Days = []engine.Day{{Date: day, Status: status.Operational, Uptime: 0.998, Measured: true}}

	official := svc("openai", "OpenAI", "OpenAI API", catalog.CatLLM, status.Degraded)
	official.Def.ID = 2

	quiet := svc("groq", "Groq", "", catalog.CatLLM, status.Operational)
	quiet.Def.ID = 3

	s := &engine.Snapshot{
		Services: []*engine.Service{measured, official, quiet},
		Incidents: []*incident.Incident{
			{ID: 10, ServiceID: 2, Service: "openai", ServiceName: "OpenAI", StartedAt: now.Add(-3 * time.Hour), ResolvedAt: now.Add(-3*time.Hour + 19*time.Minute)},
			{ID: 11, ServiceID: 2, Service: "openai", ServiceName: "OpenAI", StartedAt: now.Add(-30 * time.Minute)},
			{ID: 12, ServiceID: 2, Service: "openai", ServiceName: "OpenAI", StartedAt: now.AddDate(0, -1, 0), ResolvedAt: now.AddDate(0, -1, 0).Add(time.Hour)},
		},
	}

	rep := Build(s, "2026-10", now)
	if rep == nil {
		t.Fatal("no report")
	}

	rows := map[string]ReportRow{}
	for _, r := range rep.Rows {
		rows[r.Slug] = r
	}

	if len(rep.Rows) != 3 || rep.Incidents != 2 || rep.Measured() != 1 {
		t.Fatalf("report has %d rows, %d incidents, %d measured; want 3, 2, 1: %+v", len(rep.Rows), rep.Incidents, rep.Measured(), rep.Rows)
	}

	if o := rows["openai"]; o.Days != 0 || o.Incidents != 2 || o.Downtime != 19*time.Minute+30*time.Minute {
		t.Errorf("the unmeasured service: %+v, want 2 incidents and 49 minutes in incident", o)
	}

	// A provider we watch that had a quiet month is on the report too: no
	// incident, no time in incident, and no uptime figure of ours.
	if q, listed := rows["groq"]; !listed || q.Days != 0 || q.Uptime != 0 || q.Incidents != 0 || q.Downtime != 0 || q.WorstDay != "" || q.Source != "Official status page" {
		t.Errorf("the quiet provider we do not measure: %+v (listed %v); want a row with no figure and no incident", q, listed)
	}

	// What had the most time in incident comes first; the quiet one is last.
	if rep.Rows[0].Slug != "openai" || rep.Rows[2].Slug != "groq" {
		t.Errorf("rows = %s, %s, %s; want the service with incidents first and the quiet one last", rep.Rows[0].Slug, rep.Rows[1].Slug, rep.Rows[2].Slug)
	}

	// A month we held nothing for has no report, whatever has a status now.
	if empty := Build(s, "2026-08", now); empty != nil {
		t.Errorf("August has a report of %d rows with no day of data and no incident in it", len(empty.Rows))
	}

	// With nothing measured there is still a report when there was an incident.
	if only := Build(&engine.Snapshot{Services: []*engine.Service{official}, Incidents: s.Incidents}, "2026-10", now); only == nil || len(only.Rows) != 1 {
		t.Errorf("a month with incidents and no measurement has no report")
	}
}

// The README shows the live badge of every service in the catalog, linked
// to its status page. A service added to the catalog gets a line there.
func TestReadmeHasABadgeForEveryService(t *testing.T) {
	raw, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}

	readme := string(raw)
	w, _ := site(t)
	n := 0

	for _, v := range w.Engine.Snapshot().Catalog().Services {
		want := "[![" + v.Name + " status](https://opensi.health/badge/" + v.Slug + ".svg)](https://opensi.health/status/" + v.Slug + ")"
		if strings.Count(readme, want) != 1 {
			t.Errorf("README.md has %d lines for %s, want one: %s", strings.Count(readme, want), v.Slug, want)
		}

		n++
	}

	if n < 30 || strings.Count(readme, "https://opensi.health/badge/") != n {
		t.Errorf("README.md has %d badges for %d services", strings.Count(readme, "https://opensi.health/badge/"), n)
	}
}

// The report is read from the top: what had trouble comes first, the longest
// time in incident first. A provider is one row, named with the product
// people know it by, and each of its incidents is counted once. Every row
// says where its figures come from.
func TestReportPutsTroubleFirstAndListsAProviderOnce(t *testing.T) {
	now := time.Date(2026, 10, 6, 16, 0, 0, 0, time.UTC)
	day := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)

	mk := func(id uint32, slug, name string, cat catalog.Category, up float64) *engine.Service {
		v := svc(slug, name, "", cat, status.Operational)
		v.Def.ID = id

		if up > 0 {
			v.Days = []engine.Day{{Date: day, Status: status.Operational, Uptime: up, Measured: true}}
			v.Source, v.Measured = engine.SourceMeasured, status.Operational
		}

		return v
	}

	at := func(startMin, lenMin int) (time.Time, time.Time) {
		s := day.Add(time.Duration(startMin) * time.Minute)

		return s, s.Add(time.Duration(lenMin) * time.Minute)
	}

	inc := func(id uint64, svcID uint32, startMin, lenMin int) *incident.Incident {
		s, e := at(startMin, lenMin)

		return &incident.Incident{ID: id, ServiceID: svcID, StartedAt: s, ResolvedAt: e}
	}

	s := &engine.Snapshot{
		Services: []*engine.Service{
			mk(7, "quiet", "Quiet", catalog.CatApp, 0),
			mk(1, "perfect", "Perfect", catalog.CatInfra, 1),
			known(mk(2, "openai", "OpenAI", catalog.CatLLM, 0), "chatgpt", "ChatGPT"),
			mk(3, "wobbly", "Wobbly", catalog.CatInference, 0.9979),
			mk(5, "anthropic", "Anthropic", catalog.CatLLM, 0),
			mk(6, "also-perfect", "Also Perfect", catalog.CatInfra, 1),
			mk(8, "also-quiet", "Also Quiet", catalog.CatApp, 0),
		},
		Incidents: []*incident.Incident{
			inc(1, 2, 60, 40),  // OpenAI 01:00-01:40
			inc(3, 2, 300, 20), // OpenAI again, 05:00-05:20
			inc(4, 5, 400, 10), // Anthropic 06:40-06:50
			inc(9, 4, 70, 30),  // a service that is not in the snapshot: no row, not counted
		},
	}

	rep := Build(s, "2026-10", now)
	if rep == nil {
		t.Fatal("no report")
	}

	var got []string
	for _, r := range rep.Rows {
		got = append(got, fmt.Sprintf("%s|%d|%s|%s", r.Name, r.Incidents, r.Downtime, r.Source))
	}

	want := []string{
		"OpenAI · ChatGPT|2|1h0m0s|Official status page",
		"Anthropic|1|10m0s|Official status page",
		"Wobbly|0|0s|Our calls",
		"Perfect|0|0s|Our calls",
		"Also Perfect|0|0s|Our calls",
		// What we do not measure and had no incident: last, in catalog order.
		"Quiet|0|0s|Official status page",
		"Also Quiet|0|0s|Official status page",
	}

	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if rep.Incidents != 3 {
		t.Errorf("the month has %d incidents, want 3: each incident of a listed service, once", rep.Incidents)
	}

	slugs := map[string]int{}
	for _, r := range rep.Rows {
		slugs[r.Slug]++
	}

	for slug, n := range slugs {
		if n != 1 {
			t.Errorf("%s is on %d rows of the report, want 1", slug, n)
		}
	}
}

// The report's source column is a small tag, as on the directory, and says
// in one short clause under the pointer where the row's figures come from: a
// long sentence there was cut at the edge of the table. The legend under the
// table is where the longer explanation is. There are two sources, the
// official status page and our measurement: a website check is not one.
func TestReportSourceIsATagThatExplainsItself(t *testing.T) {
	for source, want := range map[string][2]string{
		"Official status page": {"O", "Official status page"},
		"Our calls":            {"M", "Measured by us with real calls"},
		// Not M: a check that the API server answers runs no model (I17).
		"Our checks": {"A", reachTitle + ": no model is run"},
	} {
		tag := ReportRow{Source: source}.SourceTag()
		if tag.Letter != want[0] || tag.Tip != want[1] || tag.Class == "" {
			t.Errorf("%s: tag %+v, want %s with %q", source, tag, want[0], want[1])
		}
	}

	if tag := (ReportRow{}).SourceTag(); tag.Letter != "" {
		t.Errorf("a row with no source has the tag %+v", tag)
	}

	// A report stored while a website check was a source keeps its rows.
	// The source is no longer one, so such a row carries no tag.
	if tag := (ReportRow{Source: "Our website checks"}).SourceTag(); tag.Letter != "" {
		t.Errorf("a stored row of a website check has the tag %+v", tag)
	}

	w, _ := site(t)

	page := do(t, w.report, in{path: map[string]string{"month": "2026-10"}})
	if page.code != 200 {
		t.Fatalf("report: %d", page.code)
	}

	body := page.body[strings.Index(page.body, "<tbody>"):]
	body = body[:strings.Index(body, "</tbody>")]

	rows := strings.Count(body, "<tr")
	if rows == 0 || strings.Count(body, `class="tag" data-tip="`) != rows {
		t.Errorf("%d rows and %d source tags", rows, strings.Count(body, `class="tag" data-tip="`))
	}

	// What a screen reader is given in place of the letter is the tooltip's
	// clause, and "Official status page" is one. It is not a spelled-out
	// cell, so it is set aside before the cells are read.
	seen := regexp.MustCompile(`<span class="sr">[^<]*</span>`).ReplaceAllString(body, "")
	if strings.Count(body, `<span class="sr">`) < rows || strings.Contains(seen, `class="sr"`) {
		t.Fatalf("%d rows and %d texts for screen readers, want at least the tag's in every row, and all of them set aside", rows, strings.Count(body, `<span class="sr">`))
	}

	for _, long := range []string{">Official status page<", ">Our checks<", ">Our calls<", ">Not measured<"} {
		if strings.Contains(seen, long) {
			t.Errorf("a cell still spells out %s", long)
		}
	}

	// The legend under the table says what each letter is.
	legend := page.body[strings.Index(page.body, "</tbody>"):]
	if !strings.Contains(legend, `id="report-legend"`) {
		t.Errorf("the report has no legend for its source tags")
	}

	for _, want := range []string{
		"Official status page: we count its incidents and have no uptime figure of our own",
		"Measured by us",
	} {
		if !strings.Contains(squeeze(legend), want) {
			t.Errorf("the legend lacks %q", want)
		}
	}

	if text := squeeze(section(legend, `id="report-legend"`)); strings.Contains(text, "Website") || strings.Contains(text, " W ") {
		t.Errorf("the legend still explains a website check: %q", text)
	}
}

// wholeDirectory is every tile of the directory: the tiles of each category,
// page after page. The directory's first page shows a few of each category;
// a category's own pages show all of it.
func wholeDirectory(t *testing.T, w *Web) string {
	t.Helper()

	var b strings.Builder

	for _, c := range catalog.Categories {
		for page := 1; ; page++ {
			res := do(t, w.tools, in{path: map[string]string{"category": string(c)}, query: map[string]string{"page": strconv.Itoa(page)}})
			if res.code != 200 {
				break
			}

			b.WriteString(section(res.body, `id="live"`))

			if !strings.Contains(res.body, `rel="next"`) {
				break
			}
		}
	}

	return b.String()
}
