package web

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
)

// homeCards is the slug and name of every provider card on the home grid, in
// page order.
func homeCards(t *testing.T, home string) (slugs, names []string) {
	t.Helper()

	i := strings.Index(home, "Measured by us right now")
	if i < 0 {
		t.Fatal("the home page has no provider grid")
	}

	grid := home[i:]
	grid = grid[:strings.Index(grid, "</section>")]

	for _, m := range regexp.MustCompile(`<a href="/status/([^"/]+)"[^>]*>\s*<div[^>]*>\s*<span[^>]*>([^<]+)</span>`).FindAllStringSubmatch(grid, -1) {
		slugs = append(slugs, m[1])
		names = append(names, html.UnescapeString(m[2]))
	}

	if len(slugs) == 0 {
		t.Fatal("the grid is empty")
	}

	return slugs, names
}

// reportSection is the home page's "Having a problem?" section, or "".
func reportSection(home string) string {
	i := strings.Index(home, `<section id="report"`)
	if i < 0 {
		return ""
	}

	rest := home[i:]

	return rest[:strings.Index(rest, "</section>")]
}

const reportIcon = `data-icon="report"`

func TestHomeAsksForProblemReportsInTheHeroASectionAndEveryCard(t *testing.T) {
	w, _ := site(t)

	home, _, _ := call(t, w.home, nil, "")
	slugs, names := homeCards(t, home)

	// The hero: a link to the section, ahead of it, with the icon; the search
	// button is still there and still the form's only submit.
	section := strings.Index(home, `<section id="report"`)
	if section < 0 {
		t.Fatal(`no <section id="report"> on the home page`)
	}

	hero := regexp.MustCompile(`<a href="#report"[^>]*>(.*?)</a>`).FindStringSubmatchIndex(home)
	if hero == nil || hero[0] > section {
		t.Fatalf(`no link to #report in the hero, before the section`)
	}

	// The card's one filled button takes an address; this one is an outline.
	if link := home[hero[0]:hero[1]]; !strings.Contains(link, "Report a problem") || !strings.Contains(link, reportIcon) || !strings.Contains(link, `class="btn-ghost `) {
		t.Errorf("the hero link is not an outline button with the icon and the words: %s", link)
	}

	search := home[strings.Index(home, `role="search"`):]
	search = search[:strings.Index(search, "</form>")]

	if strings.Count(search, `type="submit"`) != 1 || !strings.Contains(search, "Check status</button>") || !strings.Contains(search, `class="btn-ghost `) {
		t.Errorf("the search form no longer has Check status as its one, secondary, submit button: %s", search)
	}

	// The section: the visitor's words, what a report does, one form each.
	body := reportSection(home)

	for _, want := range []string{"Having a problem with a Super Intelligence provider?", "anonymous", `href="/tools"`} {
		if !strings.Contains(untied(body), want) {
			t.Errorf("the report section does not say %q", want)
		}
	}

	if grid := strings.Index(home, "Measured by us right now"); section > grid {
		t.Error("the report section comes after the provider grid")
	}

	for i, slug := range slugs {
		form := fmt.Sprintf(`<form method="post" action="/report/%s" hx-post="/report/%s" hx-swap="outerHTML"`, slug, slug)
		label := fmt.Sprintf(`aria-label="Report a problem with %s"`, html.EscapeString(names[i]))

		// Once in the section, once on the card.
		if got := strings.Count(home, form); got != 2 {
			t.Errorf("%s: %d report forms on the home page, want 2 (section and card)", slug, got)
		}

		if got := strings.Count(body, form); got != 1 {
			t.Errorf("%s: %d report forms in the section, want 1", slug, got)
		}

		// The block around both is itself an HTMX target with a select; a
		// form that inherited them would wipe the block with its answer.
		if got := strings.Count(home, form+` hx-target="this" hx-select="unset"`); got != 2 {
			t.Errorf("%s: %d report forms name their own target and unset the inherited select, want 2", slug, got)
		}

		if got := strings.Count(home, label); got != 2 {
			t.Errorf("%s: %d buttons named %s, want 2", slug, got, label)
		}
	}

	// Nothing else is asked for: one form per listed service and place.
	if got := strings.Count(home, `action="/report/`); got != 2*len(slugs) {
		t.Errorf("%d report forms for %d cards", got, len(slugs))
	}

	buttons := regexp.MustCompile(`(?s)<form method="post" action="/report/[^>]*>\s*<button type="submit"[^>]*>(.*?)</button>`).FindAllStringSubmatch(home, -1)
	if len(buttons) != 2*len(slugs) {
		t.Fatalf("%d report forms hold a submit button, want %d", len(buttons), 2*len(slugs))
	}

	for _, b := range buttons {
		if !strings.Contains(b[1], reportIcon) {
			t.Errorf("a report button without the icon: %s", b[0])
		}
	}

	// One icon, drawn the same everywhere, hidden from a screen reader.
	icons := regexp.MustCompile(`<svg[^>]*data-icon="report"[^>]*>.*?</svg>`).FindAllString(home, -1)
	if len(icons) != 1+2*len(slugs) {
		t.Errorf("%d report icons, want %d", len(icons), 1+2*len(slugs))
	}

	for _, ic := range icons {
		if ic != icons[0] || !strings.Contains(ic, `aria-hidden="true"`) || !strings.Contains(ic, "currentColor") {
			t.Fatalf("the icon is not one shared, decorative, currentColor drawing: %s", ic)
		}
	}

	// A pill that replaced a button must outlive the 30-second refresh of
	// the block it sits in.
	if got := strings.Count(home, " hx-preserve"); got != 2*len(slugs) {
		t.Errorf("%d report controls are kept across the live refresh, want %d", got, 2*len(slugs))
	}

	for _, banned := range []string{"hx-on", "onclick="} {
		if strings.Contains(home, banned) {
			t.Errorf("the home page carries %q", banned)
		}
	}
}

func TestHomeHasNoReportControlsWhenCrowdReportsAreSwitchedOff(t *testing.T) {
	w, _ := site(t)

	b := *w.Config.Get()
	cost := *b.Cost
	cost.Flags.Crowd = false
	b.Cost = &cost
	w.Config = config.Static(&b)

	home, _, _ := call(t, w.home, nil, "")
	homeCards(t, home)

	for _, gone := range []string{`id="report"`, `href="#report"`, `/report/`, "Report a problem", reportIcon, "hx-preserve", "in the last hour", "Having a problem"} {
		if strings.Contains(home, gone) {
			t.Errorf("with the crowd flag off the home page still carries %q", gone)
		}
	}

	// With no report action the search button is still an outline: the
	// card's one filled button is the one that takes an address.
	if !strings.Contains(home, `class="btn-ghost min-h-[52px] flex-auto px-[26px] text-base sm:flex-none" style="font-family: inherit">Check status</button>`) {
		t.Error("with the crowd flag off Check status is not the outline button it is beside Report a problem")
	}
}

func TestHomeShowsAReportCountOnlyWhereThereAreReports(t *testing.T) {
	w, now := site(t)

	first, _, _ := call(t, w.home, nil, "")
	slugs, _ := homeCards(t, first)

	if len(slugs) < 3 {
		t.Fatalf("need three cards, have %d", len(slugs))
	}

	// What the simulated history already holds, then two reports for one
	// service and one for another.
	want := map[string]int{}
	for _, slug := range slugs {
		want[slug] = w.Engine.Snapshot().Service(slug).Crowd.LastHour
	}

	two, one := slugs[0], slugs[1]

	for slug, n := range map[string]int{two: 2, one: 1} {
		for range n {
			w.Engine.Report(w.Engine.Snapshot().Service(slug).Def.ID, now)
		}

		want[slug] += n
	}

	w.Engine.Build(now)
	w.cache = map[string]cached{}

	home, _, _ := call(t, w.home, nil, "")
	total := 0

	for _, slug := range slugs {
		n := want[slug]
		note := fmt.Sprintf(`data-reports="%s">%d %s in the last hour<`, slug, n, plural(n, "report", "reports"))

		if n == 0 {
			if strings.Contains(home, `data-reports="`+slug+`"`) {
				t.Errorf("%s has no reports and still shows a count", slug)
			}

			continue
		}

		total += 2

		// Beside the control in the section and on the card.
		if got := strings.Count(home, note); got != 2 {
			t.Errorf("%s: the count %q appears %d times, want 2", slug, note, got)
		}
	}

	if got := strings.Count(home, `data-reports="`); got != total {
		t.Errorf("%d report counts on the page, want %d", got, total)
	}

	if want[one] == 1 && !strings.Contains(home, ">1 report in the last hour<") {
		t.Error("one report is not written in the singular")
	}

	if strings.Contains(home, ">0 reports") {
		t.Error("a zero count is shown")
	}
}

var tagRE = regexp.MustCompile(`(?i)<(/?)(a|button|form|summary|details|input|select|textarea|label)\b[^>]*>`)

// nestedControls lists every interactive element that sits inside another one
// that may not hold it: a button, form field or link inside a link or a
// button.
func nestedControls(body string) []string {
	var (
		open []string
		bad  []string
	)

	for _, m := range tagRE.FindAllStringSubmatch(body, -1) {
		tag := strings.ToLower(m[2])

		if m[1] == "/" {
			for i := len(open) - 1; i >= 0; i-- {
				if open[i] == tag {
					open = open[:i]

					break
				}
			}

			continue
		}

		for _, o := range open {
			if (o == "a" || o == "button") && tag != "label" {
				bad = append(bad, "<"+tag+"> inside <"+o+">: "+m[0])
			}
		}

		if tag != "input" {
			open = append(open, tag)
		}
	}

	return bad
}

func TestHomeHasNoControlNestedInsideALink(t *testing.T) {
	if got := nestedControls(`<a href="/x"><span>x</span><form><button type="submit">y</button></form></a>`); len(got) != 2 {
		t.Fatalf("the check itself misses a form and a button inside a link: %v", got)
	}

	if got := nestedControls(`<div><a href="/x">x</a><form><button>y</button></form></div>`); len(got) != 0 {
		t.Fatalf("the check itself refuses siblings: %v", got)
	}

	w, _ := site(t)

	home, _, _ := call(t, w.home, nil, "")
	if !strings.Contains(home, `action="/report/`) {
		t.Fatal("no report form on the home page: nothing is being checked")
	}

	for _, bad := range nestedControls(home) {
		t.Errorf("invalid nesting on the home page: %s", bad)
	}

	// Each card is still one link to its service, and the control beside it
	// is not inside that link.
	slugs, _ := homeCards(t, home)
	for _, slug := range slugs {
		if got := strings.Count(home, `<a href="/status/`+slug+`" class="flex flex-col`); got != 1 {
			t.Errorf("%s: %d card links, want 1", slug, got)
		}
	}
}

func TestReportAsksListsTwelveServicesAndKeepsTheRestBehindMore(t *testing.T) {
	svc := func(i int) *engine.Service {
		return &engine.Service{Def: &catalog.Service{Slug: fmt.Sprintf("s%02d", i), Name: fmt.Sprintf("S%02d", i), Category: catalog.CatLLM}}
	}

	var route, direct []*engine.Service

	for i := range 9 {
		route = append(route, svc(i))
	}

	for i := 9; i < 15; i++ {
		direct = append(direct, svc(i))
	}

	// The page's own order: the gateway section, then the direct one.
	ask := reportAsks(&Route{Name: "G", Items: route}, direct)
	if ask == nil || len(ask.First) != 12 || len(ask.More) != 3 {
		t.Fatalf("15 services: %+v, want 12 and 3 more", ask)
	}

	if ask.First[0].Def.Slug != "s00" || ask.First[11].Def.Slug != "s11" || ask.More[0].Def.Slug != "s12" || ask.More[2].Def.Slug != "s14" {
		t.Errorf("the order is not the page's: first %s..%s, more %s..%s", ask.First[0].Def.Slug, ask.First[11].Def.Slug, ask.More[0].Def.Slug, ask.More[2].Def.Slug)
	}

	if ask = reportAsks(nil, direct); ask == nil || len(ask.First) != 6 || len(ask.More) != 0 {
		t.Errorf("6 direct services: %+v, want all 6 and none behind More", ask)
	}

	// Nothing on the grid: no section, so no button that leads nowhere.
	if ask = reportAsks(nil, nil); ask != nil {
		t.Errorf("no services: %+v, want nil", ask)
	}
}

func TestHomePutsServicesPastTheTwelfthBehindMoreServices(t *testing.T) {
	w, _ := site(t)

	home, _, _ := call(t, w.home, nil, "")
	slugs, _ := homeCards(t, home)
	body := reportSection(home)

	more := ""
	if i := strings.Index(body, "<details"); i >= 0 {
		more = body[i:]
	}

	if len(slugs) <= 12 {
		if more != "" {
			t.Errorf("%d services and a More services disclosure", len(slugs))
		}

		return
	}

	if !strings.Contains(more, "More services</summary>") && !strings.Contains(more, "More services</span>") {
		t.Fatalf("%d services and no More services disclosure", len(slugs))
	}

	if got := strings.Count(more, `action="/report/`); got != len(slugs)-12 {
		t.Errorf("%d services behind More services, want %d", got, len(slugs)-12)
	}
}
