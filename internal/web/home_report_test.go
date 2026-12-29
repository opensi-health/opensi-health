package web

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
)

// cardsAsked is the slug and name of every provider with a card on the
// ranking's page, each with a report control: the ones we measure and the ones
// with a problem.
func cardsAsked(t *testing.T, w *Web) (slugs, names []string) {
	t.Helper()

	s := w.Engine.Snapshot().Public()
	route, _, direct := routes(gridProviders(s), "")

	var list []*engine.Service
	if route != nil {
		list = append(list, route.Items...)
	}

	seen := map[string]bool{}

	for _, v := range append(list, direct...) {
		// Reports are of the product of the page, not of the API we call.
		if !seen[v.Def.Slug] && compared(v) == v {
			seen[v.Def.Slug] = true
			slugs, names = append(slugs, v.Def.Slug), append(names, v.Def.Name)
		}
	}

	if len(slugs) == 0 {
		t.Fatal("the ranking has no card to report from")
	}

	return slugs, names
}

const reportIcon = `data-icon="report"`

// Each card of the ranking has one report control, beside its link: a form that
// works without a script, with a name of its own and an answer that takes the
// form's place only.
func TestEachCardHasOneReportControl(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	page := do(t, w.fastest, in{}).body
	slugs, names := cardsAsked(t, w)

	for i, slug := range slugs {
		// The block around it is itself an HTMX target with a select; a form
		// that inherited them would wipe the block with its answer.
		form := fmt.Sprintf(`<form method="post" action="/report/%s" hx-post="/report/%s" hx-swap="outerHTML" hx-target="this" hx-select="unset"`, slug, slug)
		if got := strings.Count(page, form); got != 1 {
			t.Errorf("%s: %d report forms with a target of their own, want 1", slug, got)
		}

		label := fmt.Sprintf(`aria-label="Report a problem with %s"`, html.EscapeString(names[i]))
		if got := strings.Count(page, label); got != 1 {
			t.Errorf("%s: %d buttons named %s, want 1", slug, got, label)
		}
	}

	if got := strings.Count(page, `action="/report/`); got != len(slugs) {
		t.Errorf("%d report forms for %d cards", got, len(slugs))
	}

	buttons := regexp.MustCompile(`(?s)<form method="post" action="/report/[^>]*>\s*<button type="submit"[^>]*>(.*?)</button>`).FindAllStringSubmatch(page, -1)
	if len(buttons) != len(slugs) {
		t.Fatalf("%d report forms hold a submit button, want %d", len(buttons), len(slugs))
	}

	for _, b := range buttons {
		if !strings.Contains(b[1], reportIcon) {
			t.Errorf("a report button without the icon: %s", b[0])
		}
	}

	// One icon, drawn the same everywhere, hidden from a screen reader.
	icons := regexp.MustCompile(`<svg[^>]*data-icon="report"[^>]*>.*?</svg>`).FindAllString(page, -1)
	if len(icons) != len(slugs) {
		t.Errorf("%d report icons, want %d", len(icons), len(slugs))
	}

	for _, ic := range icons {
		if ic != icons[0] || !strings.Contains(ic, `aria-hidden="true"`) || !strings.Contains(ic, "currentColor") {
			t.Fatalf("the icon is not one shared, decorative, currentColor drawing: %s", ic)
		}
	}

	// A pill that replaced a button must outlive the 30-second refresh of
	// the block it sits in.
	if got := strings.Count(page, " hx-preserve") - strings.Count(page, `id="all-of-`); got != len(slugs) {
		t.Errorf("%d report controls are kept across the live refresh, want %d", got, len(slugs))
	}

	for path, body := range map[string]string{"/fastest-llm-api": page, "/": do(t, w.home, in{}).body} {
		mustLack(t, path, body, "hx-on", "onclick=")
	}
}

// With reports switched off no page asks for one: the address behind the button
// answers 404 then. With them on the incident list leads to the form.
func TestNoPageAsksForReportsWhenTheyAreSwitchedOff(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	mustHave(t, "/incidents, reports on", do(t, w.incidents, in{}).body, "Report a problem →</a>")

	b := *w.Config.Get()
	cost := *b.Cost
	cost.Flags.Crowd = false
	b.Cost = &cost
	w.Config = config.Static(&b)
	forget(w)

	cardsAsked(t, w)

	for path, h := range map[string]gofr.Handler{"/": w.home, "/incidents": w.incidents, "/fastest-llm-api": w.fastest} {
		mustLack(t, path+", reports off", do(t, h, in{}).body, `"/report"`, `/report/`, `/report?`, "Report a problem", reportIcon, "in the last hour")
	}
}

// A card shows how many reported in the last hour, and nothing where nobody
// did.
func TestACardShowsAReportCountOnlyWhereThereAreReports(t *testing.T) {
	t.Parallel()

	w, now := site(t)

	slugs, _ := cardsAsked(t, w)

	if len(slugs) < 3 {
		t.Fatalf("need three providers, have %d", len(slugs))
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

	page := do(t, w.fastest, in{}).body
	total := 0

	for _, slug := range slugs {
		n := want[slug]
		note := fmt.Sprintf(`data-reports="%s">%d %s in the last hour<`, slug, n, plural(n, "report", "reports"))

		if n == 0 {
			if strings.Contains(page, `data-reports="`+slug+`"`) {
				t.Errorf("%s has no reports and still shows a count", slug)
			}

			continue
		}

		total++

		if got := strings.Count(page, note); got != 1 {
			t.Errorf("%s: the count %q appears %d times, want 1", slug, note, got)
		}
	}

	if got := strings.Count(page, `data-reports="`); got != total {
		t.Errorf("%d report counts on the page, want %d", got, total)
	}

	if want[one] == 1 && !strings.Contains(page, ">1 report in the last hour<") {
		t.Error("one report is not written in the singular")
	}

	if strings.Contains(page, ">0 reports") {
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
	t.Parallel()

	if got := nestedControls(`<a href="/x"><span>x</span><form><button type="submit">y</button></form></a>`); len(got) != 2 {
		t.Fatalf("the check itself misses a form and a button inside a link: %v", got)
	}

	if got := nestedControls(`<div><a href="/x">x</a><form><button>y</button></form></div>`); len(got) != 0 {
		t.Fatalf("the check itself refuses siblings: %v", got)
	}

	w, _ := site(t)

	home, _, _ := call(t, w.home, nil, "")
	if !strings.Contains(home, "<form") || strings.Count(home, "<a ") < 30 {
		t.Fatal("no form or no links on the home page: nothing is being checked")
	}

	for _, bad := range nestedControls(home) {
		t.Errorf("invalid nesting on the home page: %s", bad)
	}

	// Each card of the ranking is one link to its service.
	cards := do(t, w.fastest, in{}).body
	if !strings.Contains(cards, `action="/report/`) {
		t.Fatal("no report form on the ranking: nothing is being checked")
	}

	for _, bad := range nestedControls(cards) {
		t.Errorf("invalid nesting on the ranking: %s", bad)
	}

	slugs, _ := cardsAsked(t, w)
	for _, slug := range slugs {
		if got := strings.Count(cards, `<b><a href="/status/`+slug+`"`); got != 1 {
			t.Errorf("%s: %d card links, want 1", slug, got)
		}
	}
}
