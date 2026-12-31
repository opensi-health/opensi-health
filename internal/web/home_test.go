package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// nowLineOf is the line of now of a snapshot, as the home page shows it.
func nowLineOf(t *testing.T, w *Web, s *engine.Snapshot, now time.Time) string {
	t.Helper()

	var buf bytes.Buffer
	if err := w.sets["home"].ExecuteTemplate(&buf, "now-line", nowOf(s, w.hero(s, now), w.board(s, now), now)); err != nil {
		t.Fatalf("now-line: %v", err)
	}

	return html.UnescapeString(buf.String())
}

// having gives a service an open incident of its official page that began ago
// before now.
func having(v *engine.Service, title string, now time.Time, ago time.Duration) *engine.Service {
	v.Open = &incident.Incident{ID: uint64(v.Def.ID), ServiceID: v.Def.ID, Service: v.Def.Slug, ServiceName: v.Def.Name, Severity: v.Status, Current: v.Status, StartedAt: now.Add(-ago)}
	v.Open.Detail.Source, v.Open.Detail.OfficialTitle = incident.SourceOfficial, title

	return v
}

// The line of now names what has a problem, the worst first, at most two, and
// counts the rest. A small problem of more than a day is not news: it is a
// link beside the line, unless there is nothing newer. With no problem the
// line says so, and no more than was read.
func TestTheLineOfNow(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour

	bad := func(id uint32, slug string, st status.Status, title string, ago time.Duration) *engine.Service {
		return having(numbered(id, slug, st), title, now, ago)
	}
	fine := numbered(90, "fine", status.Operational)

	unread := numbered(91, "quiet", status.NoData)
	unread.WebsiteCheck = status.Operational

	long := numbered(92, "cloud", status.Operational)
	long.LongRunning = &incident.Incident{ID: 92, ServiceID: 92, StartedAt: now.Add(-30 * day), Detail: incident.Detail{LongRunning: true}}

	// A tag reads as a space: none belongs before a mark.
	tidy := strings.NewReplacer(" :", ":", " ,", ",")

	for name, tc := range map[string]struct {
		services []*engine.Service
		want     string
		class    string
	}{
		"one": {[]*engine.Service{fine, bad(1, "alpha", status.Partial, "Chat is failing", 40*time.Minute)},
			"Alpha has a problem: Chat is failing → For 40 min", "part"},
		"one that is named by its status alone": {[]*engine.Service{fine, bad(1, "alpha", status.Partial, "Partial outage", 40*time.Minute)},
			"Alpha has a problem For 40 min", "part"},
		"one with no incident yet": {[]*engine.Service{fine, numbered(1, "alpha", status.Major)},
			"Alpha has a problem", "maj"},
		"two, the worst first": {[]*engine.Service{bad(1, "alpha", status.Degraded, "Slow", time.Hour), bad(2, "beta", status.Major, "Down", 2*time.Hour), fine},
			"Beta and Alpha have problems", "maj"},
		"two of a kind, the newest first": {[]*engine.Service{bad(1, "alpha", status.Partial, "Slow", 2*time.Hour), bad(2, "beta", status.Partial, "Down", time.Hour), fine},
			"Beta and Alpha have problems", "part"},
		"five": {[]*engine.Service{bad(1, "alpha", status.Degraded, "Slow", time.Hour), bad(2, "beta", status.Major, "Down", time.Hour), bad(3, "gamma", status.Partial, "Down", time.Hour),
			bad(4, "delta", status.Degraded, "Slow", 2*time.Hour), bad(5, "echo", status.Degraded, "Slow", 3*day)},
			"Beta, Gamma and 2 more have problems See them all", "maj"},
		"a new one beside an old small one": {[]*engine.Service{bad(1, "alpha", status.Degraded, "Slow", 3*day), bad(2, "beta", status.Degraded, "Errors", time.Hour), fine},
			"Beta has a problem: Errors → For 1 h 1 older problem", "deg"},
		"a large one is never old": {[]*engine.Service{bad(1, "alpha", status.Major, "Down", 3*day), bad(2, "beta", status.Degraded, "Errors", time.Hour), fine},
			"Alpha and Beta have problems", "maj"},
		"only an old small one": {[]*engine.Service{bad(1, "alpha", status.Degraded, "Slow", 3*day), fine},
			"Alpha has a problem: Slow → For 3 d", "deg"},
		"only two old small ones": {[]*engine.Service{bad(1, "alpha", status.Degraded, "Slow", 9*day), bad(2, "beta", status.Degraded, "Errors", 3*day), fine},
			"Beta has a problem: Errors → For 3 d 1 older problem", "deg"},
		"none":                        {[]*engine.Service{fine}, "No problems reported right now", "ok"},
		"none, and one unread":        {[]*engine.Service{fine, unread}, "No problems in what we can read right now", "ok"},
		"none but a long-running one": {[]*engine.Service{fine, long}, "No wide problems reported right now 1 open incident", "ok"},
	} {
		s := &engine.Snapshot{Services: tc.services, Totals: engine.Totals{Monitored: len(tc.services)}}

		for _, v := range tc.services {
			if v.Open != nil {
				s.Incidents = append(s.Incidents, v.Open)
			}
		}

		// The engine's own totals name the worst service: its status colours
		// the line where nothing is named.
		for _, v := range tc.services {
			switch v.Status {
			case status.Degraded:
				s.Totals.Degraded++
			case status.Partial:
				s.Totals.Partial++
			case status.Major:
				s.Totals.Major++
			}
		}

		line := nowLineOf(t, w, s, now)
		if got := tidy.Replace(strings.Join(strings.Fields(untied(visible(line))), " ")); got != tc.want {
			t.Errorf("%s: the line reads\n%q, want\n%q", name, got, tc.want)
		}

		mustHave(t, name, line, `class="now `+tc.class+`"`)

		// Each name leads to its incident, or to its page while there is none.
		for _, v := range tc.services {
			if !strings.Contains(line, `data-service="`+v.Def.Slug+`"`) {
				continue
			}

			to := "/status/" + v.Def.Slug
			if v.Open != nil {
				to = incidentPath(v.Open)
			}

			mustHave(t, name, line, `<a href="`+to+`" data-service="`+v.Def.Slug+`"><b>`+v.Def.Name+"</b>")
		}
	}

	// While our own checks run late, or have not run yet, nothing is said of
	// the services.
	for want, s := range map[string]*engine.Snapshot{
		"Monitoring degraded":          {Services: []*engine.Service{fine}, MonitoringDegraded: true, Totals: engine.Totals{Monitored: 1}},
		"Waiting for the first checks": {},
	} {
		if got := strings.TrimSpace(visible(nowLineOf(t, w, s, now))); got != want {
			t.Errorf("the line reads %q, want %q", got, want)
		}
	}
}

// cityData is the data of the picture as the page carries it.
func cityData(t *testing.T, home string) []cityLight {
	t.Helper()

	_, raw, ok := strings.Cut(home, `<script type="application/json" id="city-data">`)
	if !ok {
		t.Fatal("the home page carries no data for its picture")
	}

	raw, _, _ = strings.Cut(raw, "</script>")

	var out []cityLight
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("the data of the picture does not parse: %v", err)
	}

	return out
}

// A service whose status page could not be read is not said to be fine: the
// line of now says that it speaks of what we can read, the picture draws it
// neither lit nor dark, and the directory names it.
func TestAnUnreadServiceIsNotSaidToBeFine(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"replit"}})
	s := w.Engine.Snapshot().Public()

	if len(s.Waiting) != 1 || s.Waiting[0].Def.Slug != "replit" || s.Service("replit") != nil {
		t.Fatalf("%d services wait for a reading: the test needs replit alone", len(s.Waiting))
	}

	home := do(t, w.home, in{}).body
	mustHave(t, "the line", nowPart(home), "No problems in what we can read right now")
	mustLack(t, "the line", nowPart(home), "No problems reported")

	mustHave(t, "/tools", do(t, w.tools, in{}).body, `<p id="waiting" class="small">We can’t read Replit right now.</p>`)

	found := 0

	for _, l := range cityData(t, home) {
		if l[0] == "replit" {
			found++

			if l[4] != "none" || l[5] != "not read right now" {
				t.Errorf("the picture has replit as %v, %v", l[4], l[5])
			}
		}
	}

	if found != 1 {
		t.Errorf("the picture has replit %d times, want once", found)
	}

	// With every page read the directory names nobody.
	all, _ := site(t)
	if n := len(all.Engine.Snapshot().Public().Waiting); n != 0 {
		t.Fatalf("%d services of the full fixture wait for a reading, want none", n)
	}

	mustLack(t, "/tools with all read", do(t, all.tools, in{}).body, `id="waiting"`)

	// A smaller check of ours that is fine does not stand in for the page.
	half := numbered(1, "half", status.Operational)
	half.Official = status.NoData
	fine := numbered(2, "fine", status.Operational)
	two := &engine.Snapshot{Services: []*engine.Service{half, fine}, Totals: engine.Totals{Monitored: 2}}

	if got := w.cityOf(two, now); got[0][4] != "none" || got[1][4] != "ok" {
		t.Errorf("the picture has them as %v and %v, want none and ok", got[0][4], got[1][4])
	}

	if got := nowLineOf(t, w, two, now); !strings.Contains(got, "No problems in what we can read right now") {
		t.Errorf("with one of two unread the line is %s", got)
	}

	// The status that stands as a picture is one that was read.
	tiles := tilesOf([]*engine.Service{numbered(3, "none", status.NoData), fine}, now, nil)
	if got := shownTile(tiles, nil); got == nil || got.V != fine {
		t.Errorf("the picture of a status is of %+v", got)
	}

	if got := shownTile(tiles[:1], nil); got != nil {
		t.Errorf("with nothing read the picture of a status is of %+v", got)
	}

	// Nor is it the service of the alert beside it, unless there is no other.
	other := numbered(4, "other", status.Operational)
	beside := &alertPicture{Name: fine.Def.Name}

	if got := shownTile(tilesOf([]*engine.Service{fine, other}, now, nil), beside); got == nil || got.V != other {
		t.Errorf("beside an alert of the first service the picture is of %+v", got)
	}

	if got := shownTile(tiles, beside); got == nil || got.V != fine {
		t.Errorf("with no other service the picture is of %+v", got)
	}
}

// The picture has one building for each service, with an address that opens, a
// name, a colour the script knows and a logo that is there. The one count on
// the page is theirs.
func TestThePictureHasEachServiceOnce(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{silent: []string{"replit"}, episode: 35 * time.Minute})
	s := w.Engine.Snapshot().Public()
	home := do(t, w.home, in{}).body
	city := cityData(t, home)

	kinds := map[string]bool{}
	for _, c := range catalog.Categories {
		kinds[string(c)] = true
	}

	seen, keys := map[any]bool{}, map[any]int{}

	for _, l := range city {
		slug, _ := l[0].(string)
		if seen[slug] {
			t.Errorf("%s is in the picture twice", slug)
		}

		seen[slug] = true
		keys[l[4]]++

		v := s.Service(slug)
		if slug == "replit" {
			v = s.Waiting[0]
		}

		if v == nil {
			t.Errorf("%q is no service of the site", slug)

			continue
		}

		if l[1] != v.Def.FullName() || !kinds[fmt.Sprint(l[2])] {
			t.Errorf("%s is called %v and is of the kind %v", slug, l[1], l[2])
		}

		if n, ok := l[3].(float64); !ok || n < 0 || l[5] == "" {
			t.Errorf("%s: %v services use it, and its status reads %v", slug, l[3], l[5])
		}

		if want := statusKey(v.Status); l[4] != want {
			t.Errorf("%s has the colour %v, want %s", slug, l[4], want)
		}

		if f, _ := l[6].(string); f != "" {
			if res := do(t, w.asset, in{path: map[string]string{"path": "logos/" + f}}); res.code != 200 {
				t.Errorf("%s: its logo %s answers %d", slug, f, res.code)
			}
		}
	}

	for k := range keys {
		if k != "ok" && k != "deg" && k != "part" && k != "maj" && k != "none" {
			t.Errorf("the script knows no colour %v", k)
		}
	}

	if keys["ok"] < 10 || keys["none"] != 1 || len(keys) < 3 {
		t.Fatalf("the picture has %v: the test needs some fine, one with a problem and one unread", keys)
	}

	for _, tl := range boardOf(s.AI(), w.Now(), nil) {
		if !seen[tl.V.Def.Slug] {
			t.Errorf("%s has a status and is not in the picture", tl.V.Def.Slug)
		}
	}

	mustHave(t, "the count", section(home, `id="watched"`), fmt.Sprintf(`<h2 id="watched-title">%s SI services we watch</h2>`, Num(len(city))))
}

// The alert on the home page is one we would send now: of the worst open
// incident, the newest of its kind, or with none open of the newest one that
// ended. A site with no incident shows none.
func TestTheAlertShownIsOfTheWorstOpenIncident(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

	one := func(name string, st status.Status, ago, lasted time.Duration) *incident.Incident {
		inc := &incident.Incident{Service: strings.ToLower(name), ServiceName: name, Severity: st, Current: st, StartedAt: now.Add(-ago)}
		inc.Detail.Source, inc.Detail.OfficialTitle = incident.SourceOfficial, name+" is failing."

		if lasted > 0 {
			inc.ResolvedAt = inc.StartedAt.Add(lasted)
		}

		return inc
	}

	eased, unknown := one("Eased", status.Major, time.Minute, 0), one("Unknown", status.Major, time.Minute, 0)
	eased.Current, unknown.Current = status.Degraded, status.NoData

	long := one("Long", status.Major, 30*24*time.Hour, 0)
	long.Detail.LongRunning = true

	for name, tc := range map[string]struct {
		incs []*incident.Incident
		want string
	}{
		"the worst open one": {[]*incident.Incident{one("Small", status.Degraded, time.Minute, 0), one("Ended", status.Major, 2*time.Minute, time.Minute), one("Worst", status.Major, time.Hour, 0), one("Middle", status.Partial, time.Hour, 0)},
			"Worst: Major outage. Worst has a major outage. Worst is failing."},
		"the newest of a kind": {[]*incident.Incident{one("Older", status.Partial, 2*time.Hour, 0), one("Newer", status.Partial, time.Hour, 0)},
			"Newer: Partial outage. Newer has a partial outage. Newer is failing."},
		"not one that was worse and has eased": {[]*incident.Incident{eased, one("Middle", status.Partial, time.Hour, 0)},
			"Middle: Partial outage. Middle has a partial outage. Middle is failing."},
		"not one whose level now is not known": {[]*incident.Incident{unknown, one("Small", status.Degraded, time.Hour, 0)},
			"Small: Degraded. Small is degraded. Small is failing."},
		"none open": {[]*incident.Incident{one("First", status.Major, 9*time.Hour, time.Hour), one("Last", status.Degraded, 3*time.Hour, time.Hour), long},
			"Last: Degraded. Last is degraded. Last is failing."},
		"not one that has not begun":      {[]*incident.Incident{one("Later", status.Major, -time.Hour, 0)}, ""},
		"not a long-running regional one": {[]*incident.Incident{long}, ""},
		"none":                            {nil, ""},
	} {
		got := ""
		if a := alertShown(&engine.Snapshot{Incidents: tc.incs}, now); a != nil {
			got = fmt.Sprintf("%s: %s. %s %s. %s.", a.Name, a.State, a.Name, a.Has, a.Title)
		}

		if got != tc.want {
			t.Errorf("%s: the alert reads %q, want %q", name, got, tc.want)
		}
	}

	// On the page: the fixture's incident is the only one, and with none
	// there is no picture of an alert.
	w, _ := site(t)

	if incs := w.Engine.Snapshot().Public().Incidents; len(incs) != 1 {
		t.Fatalf("the fixture has %d incidents: the test needs one", len(incs))
	} else {
		mustHave(t, "home", do(t, w.home, in{}).body, `<div class="shot-alert `+statusKey(incs[0].Severity)+`"><b>`+incs[0].ServiceName+": "+incs[0].Severity.Label()+"</b>")
	}

	p := w.page("", "", "/")
	bare := *p.S
	bare.Incidents, p.S = nil, &bare

	body, err := w.html("home", w.homeOf(p))
	if err != nil {
		t.Fatal(err)
	}

	mustLack(t, "home with no incident", string(body), `class="shot-alert`)
}

// The apps on the first screen open with our server filled in: by the links of
// the guide, and no others. The lines for a terminal are those of the app's own
// page, and go on to ask.
func TestTheAppsOpenAsTheGuideHasThem(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	mcp := w.BaseURL + "/mcp"
	home := do(t, w.home, in{}).body
	first, list := section(home, `class="ai-row"`), home[strings.Index(home, `<dialog id="chooser"`):]

	link := map[string]string{}
	for _, i := range installs(mcp, false) {
		link[i.App] = html.EscapeString(string(i.Href))
	}

	for _, app := range []string{"Claude", "Cursor"} {
		if link[app] == "" {
			t.Fatalf("the guide has no link for %s", app)
		}

		mustHave(t, "the first screen", first, `<a href="`+link[app]+`" class="ai" data-app="`+app+`"`)
	}

	for _, app := range []string{"Claude", "Cursor", "VS Code"} {
		mustHave(t, "the list of apps", list, `<a href="`+link[app]+`" data-app="`+app+`"`)
	}

	mustHave(t, "the first screen", first, `<a href="https://chatgpt.com/plugins" class="ai" data-app="ChatGPT"`, `<a href="/ai" class="ai more-ai" data-chooser`)
	mustHave(t, "the list of apps", list, `<a href="/ai"><i class="app-mark" aria-hidden="true">+</i>More apps</a>`)

	if n := strings.Count(first, "data-app="); n != 3 {
		t.Errorf("%d apps on the first screen, want 3", n)
	}

	lines := 0

	for _, a := range chooserApps(mcp, false) {
		// An app either opens by one press or has a line to paste and says
		// where; the page has what it says.
		if (a.Line == "") != (a.After != "") || (a.Line == "") != (a.Do == "") || a.Line == "" && a.Link == "" {
			t.Errorf("%s has neither a press nor a line, or both: %+v", a.Name, a)
		}

		mustHave(t, a.Name, html.UnescapeString(list), `data-after="`+a.After+`"`, `data-do="`+a.Do+`"`, `data-line="`+a.Line+`"`)

		at := strings.LastIndex(a.Line, " && ")
		if at < 0 {
			if a.Line != "" && a.Line != mcp {
				t.Errorf("%s: the line to paste is %q, want our address", a.Name, a.Line)
			}

			continue
		}

		lines++

		h, params := route(w, a.Page)
		mustHave(t, a.Page, html.UnescapeString(do(t, h, in{path: params}).body), a.Line[:at])

		if tool, _, _ := strings.Cut(a.Line, " "); a.Line[at+4:] != tool+" {ask}" {
			t.Errorf("%s goes on with %q", a.Name, a.Line[at+4:])
		}
	}

	if lines != 2 {
		t.Errorf("%d apps have a line for a terminal, want 2", lines)
	}
}

// Each way to be told is offered only where it works.
func TestGoogleIsOfferedOnlyWhereItWorks(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = func() float64 { return 0 }

	const byGoogle, byMail = `<a class="btn2 tell-google" href="/auth/google"`, `<input id="watch-mail" name="email" type="email" required`

	box := section(with(t, w, capsAll, w.home, nil), `id="watch"`)
	mustHave(t, "both", box, byMail)

	box = section(with(t, w, capsGoogle, w.home, nil), `id="watch"`)
	mustHave(t, "Google", box, byGoogle, "Continue with Google")
	mustLack(t, "Google", box, byMail)

	box = section(with(t, w, capsMail, w.home, nil), `id="watch"`)
	mustHave(t, "mail only", box, byMail)
	mustLack(t, "mail only", box, "google", "Google")
}

// The visitor's own app is spoken of only where it can be added: with the
// switch on, and with a way to sign in.
func TestYourOwnAppIsOfferedOnlyWhereItCanBeAdded(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	own := []string{`id="watch"`, "and your app too", "We tell you when either breaks.", "Watch your own app", "every 5 minutes"}
	apps := []string{`data-app="Claude"`, `<dialog id="chooser"`}

	off := with(t, w, capsMail, w.home, nil)
	mustLack(t, "while off", off, own...)
	mustHave(t, "while off", off, append(apps, "We watch the Super Intelligence (SI) services your app depends on.", `data-ask="Which model APIs have a problem right now?"`)...)

	w.PrivateChecks = func() float64 { return 0 }
	on := with(t, w, capsMail, w.home, nil)
	mustHave(t, "while on", on, append(append(own, apps...), `data-ask="Watch my app and tell me when it breaks."`)...)

	none := with(t, w, capsNone, w.home, nil)
	mustLack(t, "with no sign-in", none, `id="watch"`)
	mustHave(t, "with no sign-in", none, apps...)
}

// The page has one heading of the first rank, says who we are to the
// providers, and works without a script: the box posts to its page.
func TestTheHomePageStandsOnItsOwn(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = func() float64 { return 0 }
	home := do(t, w.home, in{}).body

	if n := len(regexp.MustCompile(`<h1\b`).FindAllString(home, -1)); n != 1 {
		t.Errorf("%d h1 headings, want 1", n)
	}

	if n := strings.Count(home, "We’re independent, not affiliated with any provider."); n != 1 {
		t.Errorf("the page says %d times that we are independent, want once", n)
	}

	mustHave(t, "home", home, `<form action="/watch" method="post" class="watch-form">`, `<form class="find" method="get" action="/tools" role="search">`)
	uniqueIDs(t, "/", home)
}

// The weekly email has a page of its own, with the form while the email is
// sent. While it is not, the address is taken by its waitlist.
func TestTheWeeklyEmailHasAPage(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	live := with(t, w, capsMail, w.weekly, nil)
	form := section(live, `<form method="post" action="/newsletter"`)
	mustHave(t, "/weekly", live, "<h1>One email a week</h1>", `rel="canonical" href="`+w.BaseURL+`/weekly"`, `/static/look.css`)
	mustHave(t, "the form", form, `<label for="weekly-email" class="sr">Email address</label>`, `<input id="weekly-email" name="email" type="email" required`, ">Subscribe</button>")

	for name, caps := range map[string]Capabilities{"nothing": capsNone, "Google only": capsGoogle, "no unsubscribe links": capsNoLinks} {
		w.Caps = caps
		forget(w)

		res := do(t, w.weekly, in{})
		if res.location != "/waitlist?feature=weekly_email" || strings.Contains(res.body, "<form") {
			t.Errorf("%s: /weekly leads to %q, want its waitlist", name, res.location)
		}
	}
}
