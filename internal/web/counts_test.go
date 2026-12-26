package web

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

var (
	metaDesc = regexp.MustCompile(`<meta name="description" content="([^"]*)"`)
	counted  = regexp.MustCompile(`\b(\d+)(?: of (\d+))? (?:[A-Za-z()]+ ){0,3}(?:services|providers)\b`)
)

// The home page counts one thing: the provider with a status. The list, the
// description and the share image say the same total, and the
// hero's "operational" is the board's total less its "have a problem".
func TestHomeCountsProvidersEverywhere(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{episode: 35 * time.Minute})
	s := w.Engine.Snapshot().Public()

	known := 0

	for _, v := range s.Services {
		if present(v) && v.Status != status.NoData {
			known++
		}
	}

	tiles := boardOf(s, now, nil)
	bad, named := 0, 0

	for _, tl := range tiles {
		if tl.Status.Bad() {
			bad++
		}

		if len(tl.V.Def.Also) > 0 {
			named++
		}
	}

	// One tile for each service with a status: a provider and its app are
	// one service, so nothing is counted twice.
	if len(tiles) != known {
		t.Fatalf("%d services with a status on %d tiles", known, len(tiles))
	}

	if bad == 0 || named < 3 || known < 10 {
		t.Fatalf("%d tiles, %d with a problem, %d of a provider with an app: the test proves nothing", len(tiles), bad, named)
	}

	for _, app := range []string{"chatgpt", "claude", "gemini", "perplexity"} {
		for _, v := range s.Services {
			if v.Def.Slug == app {
				t.Errorf("%s is counted as a service of its own", app)
			}
		}
	}

	all, ok := len(tiles), len(tiles)-bad
	home := do(t, w.home, in{}).body

	// The page counts once, over the list: every service. The line of now
	// names the ones with a problem, and the list has at most twelve of the
	// rest.
	list := section(home, `id="watched"`)
	mustHave(t, "the list", list, fmt.Sprintf(">%d services we watch</h2>", all), ">All services →</a>")

	if said := counted.FindAllString(visible(mainOf(t, home)), -1); len(said) != 1 {
		t.Errorf("the page counts services %d times, want once: %q", len(said), said)
	}

	if named := len(tileService.FindAllString(nowPart(home), -1)); named != bad {
		t.Errorf("the line of now names %d services, want the %d with a problem", named, bad)
	}

	if shown := len(tileService.FindAllString(list, -1)); shown != watchedMax || all <= shown+bad {
		t.Errorf("the list shows %d of %d services, want %d", shown, all, watchedMax)
	}

	desc := metaDesc.FindStringSubmatch(home)
	if desc == nil {
		t.Fatalf("the home page has no description")
	}

	_, line, _, _, err := w.shareText(s, "site")
	if err != nil {
		t.Fatal(err)
	}

	if want := fmt.Sprintf("%d of %d Super Intelligence services with no problem right now", ok, all); line != want {
		t.Errorf("the share image says %q, want %q", line, want)
	}

	for where, text := range map[string]string{"description": desc[1], "share image": line, "hero": w.hero(s, now).Sub} {
		said := counted.FindAllStringSubmatch(text, -1)
		if len(said) == 0 {
			t.Errorf("the %s counts nothing: %q", where, text)
		}

		for _, m := range said {
			if total := m[1+strings.Count(m[0], " of ")]; total != fmt.Sprint(all) {
				t.Errorf("the %s counts %s (%q); the board has %d tiles", where, total, m[0], all)
			}

			// The description counts the providers with a problem.
			first := ok
			if where == "description" {
				first = all - ok
			}

			if m[2] != "" && m[1] != fmt.Sprint(first) {
				t.Errorf("the %s says %s (%q); %d tiles have no problem", where, m[1], m[0], ok)
			}
		}
	}
}

func firstDay(s *engine.Snapshot) time.Time {
	var first time.Time

	early := func(at time.Time) {
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}

	for _, v := range s.Services {
		for _, d := range v.Days {
			if d.Status != status.NoData {
				early(d.Date)

				break
			}
		}
	}

	for _, inc := range s.Incidents {
		early(inc.StartedAt)
	}

	return first
}

// A site that has watched for a day cannot say "the last 90 days". Until it
// has 90 days of history every such sentence says since when, from the data
// the snapshot holds.
func TestAYoungSiteSaysSinceWhenItHasWatched(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	first := firstDay(s)
	if first.IsZero() || now.Sub(first) > 3*24*time.Hour {
		t.Fatalf("the fixture's history starts %v: the test proves nothing", first)
	}

	on := first.UTC().Format("2 Jan 2006")
	quiet := ""

	for _, v := range s.Services {
		if len(v.Recent) == 0 {
			quiet = v.Def.Slug
		}
	}

	if quiet == "" {
		t.Fatalf("every service of the fixture has an incident: the test proves nothing")
	}

	page := do(t, w.status, in{path: map[string]string{"slug": quiet}}).body
	mustHave(t, "/status/"+quiet, page, "No incidents since we started watching on "+on+".")
	mustLack(t, "/status/"+quiet, page, "No incidents in the last 90 days")

	list := do(t, w.incidents, in{}).body
	mustHave(t, "/incidents", list, "outages and slowdowns recorded since "+on+",", `<h2>Recorded since `+on+`</h2>`)
	mustLack(t, "/incidents", list, "90 days")

	// With 90 days behind it the site says so, as before.
	old := now.AddDate(0, 0, -89).Truncate(24 * time.Hour)

	for name, got := range map[string][2]string{
		"no incidents, young":  {noIncidents(first, now), "No incidents since we started watching on " + on + "."},
		"no incidents, old":    {noIncidents(old, now), "No incidents in the last 90 days."},
		"no incidents, no day": {noIncidents(time.Time{}, now), "No incidents since we started watching."},
		"period, young":        {incidentsPeriod(first, now), "since " + on},
		"period, old":          {incidentsPeriod(old, now), "of the last 90 days"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %q, want %q", name, got[0], got[1])
		}
	}

	full := &engine.Snapshot{Services: []*engine.Service{svc("a", "A", "", catalog.CatLLM, status.Operational)}}
	full.Services[0].Days = []engine.Day{{Date: old, Status: status.Operational, Uptime: 1, Measured: true}, {Date: now.Truncate(24 * time.Hour), Status: status.Operational, Uptime: 1}}

	if got := watchedSince(full); !got.Equal(old) {
		t.Errorf("watchedSince = %v, want the first day with data, %v", got, old)
	}

	if got := watchedSince(s); !got.Equal(first) {
		t.Errorf("watchedSince = %v, want %v", got, first)
	}
}

// The monthly report's heading is its month alone, so that it stays on one
// line. Beside it the page says "so far" while the month is not over, and from
// which day it has data when that is after the 1st.
func TestTheReportsTopSaysItsMonthAndFromWhichDay(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	first := firstDay(s)
	if first.Day() == 1 || first.Format("2006-01") != "2026-10" {
		t.Fatalf("the fixture's history starts %v: the test proves nothing", first)
	}

	rep := Build(s, "2026-10", now)
	if rep == nil {
		t.Fatal("no report")
	}

	day := first.UTC().Format("2 January")
	if got := rep.FromDay(); got != day {
		t.Errorf("from %q, want %q", got, day)
	}

	h, params := route(w, "/reports/2026-10")
	body := do(t, h, in{path: params}).body
	mustHave(t, "/reports/2026-10", body, `<h1 class="tie">October 2026</h1>`, `<a href="#about-data"`, `id="about-data"`)
	mustHave(t, "/reports/2026-10", squeeze(body), "Reliability report, so far", " · from "+day)
	mustHave(t, "/reports/2026-10", squeeze(section(body, `id="report-lede"`)), "We hold data from "+day+", so this is not a full month.")

	over, _ := site(t)
	over.Reports.Put(Build(s, "2026-10", time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)))
	mustLack(t, "a finished month", squeeze(page(t, over, "/reports/2026-10")), "Reliability report, so far", "outages so far")

	// Data from the 1st: nothing to add. A report stored before the start
	// was recorded says nothing about it either.
	whole := &engine.Snapshot{Services: []*engine.Service{svc("a", "A", "", catalog.CatLLM, status.Operational)}}
	whole.Services[0].Days = []engine.Day{{Date: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Status: status.Operational, Uptime: 1, Measured: true}}

	for what, r := range map[string]*Report{
		"a whole month": Build(whole, "2026-10", time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)), "a stored one": {Month: "2026-09", Complete: true},
	} {
		if r.FromDay() != "" || r.PartialNote() != "" {
			t.Errorf("%s says %q and %q", what, r.FromDay(), r.PartialNote())
		}
	}
}

// An incident is listed once, under the name on its service's tile, so that
// a reader who knows the product ("ChatGPT") finds it.
func TestIncidentListsNameAnIncidentOnceLikeItsTile(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 6, 16, 0, 0, 0, time.UTC)
	day := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)

	mk := func(id uint32, slug, name string, cat catalog.Category) *engine.Service {
		v := svc(slug, name, "", cat, status.Operational)
		v.Def.ID = id

		return v
	}

	inc := func(id uint64, v *engine.Service, startMin, lenMin int) *incident.Incident {
		i := &incident.Incident{
			ID: id, ServiceID: v.Def.ID, Service: v.Def.Slug, ServiceName: v.Def.Name, Severity: status.Degraded, Current: status.Degraded,
			StartedAt: day.Add(time.Duration(startMin) * time.Minute),
		}

		if lenMin > 0 {
			i.ResolvedAt = i.StartedAt.Add(time.Duration(lenMin) * time.Minute)
		}

		return i
	}

	openai := known(mk(1, "openai", "OpenAI", catalog.CatLLM), "chatgpt", "ChatGPT")
	anthropic := known(mk(3, "anthropic", "Anthropic", catalog.CatLLM), "claude", "Claude")
	cursor := mk(5, "cursor", "Cursor", catalog.CatApp)

	s := &engine.Snapshot{
		Services: []*engine.Service{openai, anthropic, cursor},
		// Newest first, as the snapshot holds them.
		Incidents: []*incident.Incident{
			inc(1, anthropic, 900, 0), // Anthropic, open since 15:00
			inc(4, openai, 600, 29),   // OpenAI 10:00-10:29
			inc(5, cursor, 605, 10),   // Cursor at the same time: another provider
			inc(7, openai, 100, 10),   // OpenAI, earlier
		},
	}

	var got []string
	for _, r := range incidentRows(s) {
		got = append(got, fmt.Sprintf("%d|%s", r.I.ID, r.Name))
	}

	want := []string{"1|Anthropic · Claude", "4|OpenAI · ChatGPT", "5|Cursor", "7|OpenAI · ChatGPT"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The name is the tile's.
	for _, tl := range tilesOf(s.Services, now, nil) {
		for _, r := range incidentRows(s) {
			if r.I.ServiceID == tl.V.Def.ID && r.Name != tl.Name {
				t.Errorf("incident %d is named %q, its tile %q", r.I.ID, r.Name, tl.Name)
			}
		}
	}

	// The pages draw the rows: one link for each incident, under its name.
	w, _ := site(t)

	for _, name := range []string{"incidents"} {
		p := w.page("t", "d", "/")
		p.Now = now
		rows := incidentRows(s)
		p.D = map[string]any{"Days": byDay(w.listRows(s, listFilter{}, now), now), "Filter": filterForm(s, listFilter{}), "Lead": "l", "Since": "Last 90 days"}

		body, err := w.html(name, p)
		if err != nil {
			t.Fatal(err)
		}

		for _, r := range rows {
			if n := strings.Count(string(body), fmt.Sprintf(`href="/incidents/%d"`, r.I.ID)); n != 1 {
				t.Errorf("%s: incident %d is linked %d times, want 1", name, r.I.ID, n)
			}
		}

		if n := strings.Count(string(body), `href="/incidents/`); n != len(rows) {
			t.Errorf("%s: %d incident links for %d incidents", name, n, len(rows))
		}

		mustHave(t, name, string(body), `<b>OpenAI · ChatGPT</b>`)
	}
}

// A provider whose models we call is "measured by us" in the monthly report as
// on the home page, even when the calls run too rarely to be its uptime: the
// report then counts it, tags it M and still shows no uptime figure for it.
func TestReportCountsWhatWeCallAsMeasured(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	month := now.Format("2006-01")

	called, checked := s.Service("anthropic"), s.Service("openrouter")
	if called == nil || checked == nil {
		t.Fatal("no anthropic or openrouter in the fixture")
	}

	// Both have figures of checks that the API server answers only; model
	// calls ran on the days of one of them.
	for _, v := range []*engine.Service{called, checked} {
		v.Reach = true

		for i := range v.Days {
			v.Days[i].Calls = v == called && v.Days[i].Measured
		}
	}

	rep := Build(s, month, now)
	if rep == nil {
		t.Fatal("no report")
	}

	rows := map[string]ReportRow{}
	for _, r := range rep.Rows {
		rows[r.Slug] = r
	}

	if r := rows["anthropic"]; !r.Called || r.HasUptime() || r.SourceTag().Letter != "M" {
		t.Errorf("anthropic: called %v, uptime %v, tag %q; want called, no uptime figure, M", r.Called, r.HasUptime(), r.SourceTag().Letter)
	}

	if r := rows["openrouter"]; r.Called || r.SourceTag().Letter == "M" {
		t.Errorf("openrouter: called %v, tag %q; no model call ran", r.Called, r.SourceTag().Letter)
	}

	// Its API is checked every minute: the row says so beside the official
	// page, and the legend explains the tag.
	if r := rows["openrouter"]; r.SourceTag().Letter == "O" && !r.AlsoChecked() {
		t.Errorf("openrouter: stands on the official page with no sign of our API checks: %+v", r)
	}

	if !rep.AnyReach() {
		t.Error("the legend does not explain the A tag")
	}

	n := 0
	for _, r := range rep.Rows {
		if r.Called || r.Source == "Our calls" {
			n++
		}
	}

	if rep.Measured() != n || n == 0 {
		t.Errorf("measured = %d, want %d (at least anthropic)", rep.Measured(), n)
	}
}
