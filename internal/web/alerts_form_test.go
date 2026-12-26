package web

import (
	"regexp"
	"strings"
	"testing"
)

var elementID = regexp.MustCompile(` id="([^"]+)"`)

// A visitor on a service's page wants to hear about that service. While
// alerts are coming soon the status page and the "is it down" page take the
// address there and then, and the form, like the "Alert me" link, carries
// the service. With alerts live the pages link to them and show no form.
//
// The page of a named alias (ChatGPT) asks under the alias's name, and the
// form carries the provider: there is one service to be alerted about.
func TestServicePagesAskForAnAlertAddress(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()
	v := s.Service("chatgpt")

	if v == nil || v.Def.Slug != "openai" || s.Catalog().Named("chatgpt") == nil {
		t.Fatalf("the fixture's chatgpt is not a named alias of openai: %+v", v)
	}

	// path, the slug in its route, and the name the page asks under.
	pages := []struct{ path, slug, name string }{
		{"/status/openai", "openai", v.Def.ShortName()},
		{"/is-openai-down", "openai", v.Def.ShortName()},
		{"/is-chatgpt-down", "chatgpt", "ChatGPT"},
	}

	for _, pg := range pages {
		path, params := pg.path, map[string]string{"slug": pg.slug}

		h, _ := route(w, path)
		soon := with(t, w, capsNone, h, params)

		start := strings.Index(soon, `id="waitlist-alerts-openai"`)
		if start < 0 {
			t.Fatalf("%s has no alerts form for the service", path)
		}

		bar := soon[strings.LastIndex(soon[:start], `<div class="service-alerts`):]
		bar = bar[:strings.Index(bar, "</form>")]

		for _, want := range []string{
			"Alerts aren’t live yet. Leave your email and we’ll send one message when they start.",
			`hx-preserve="true"`, `method="post" action="/waitlist"`, `hx-post="/waitlist"`, `hx-swap="outerHTML"`, `hx-target="this"`, `hx-select="unset"`,
			`<input type="hidden" name="feature" value="alerts">`, `<input type="hidden" name="source" value="` + path + `">`,
			`<input type="hidden" name="service" value="openai">`, `name="email" type="email" required`,
			">Tell me when alerts start</button>", `id="waitlist-alerts-openai-answer"`, `class="ask-form"`,
		} {
			if !strings.Contains(bar, want) {
				t.Errorf("%s: the alerts form has no %s", path, want)
			}
		}

		// One element for each id: the answer finds its form.
		seen := map[string]int{}
		for _, m := range elementID.FindAllStringSubmatch(soon, -1) {
			seen[m[1]]++
		}

		for id, n := range seen {
			if n > 1 {
				t.Errorf("%s has %d elements with the id %q", path, n, id)
			}
		}

		// Every link to the alerts waitlist carries the service: the
		// header's "Get alerts" on both pages, and the step on the "is it
		// down" page. The status page's own button leads to its form.
		if n := strings.Count(soon, `href="/waitlist?feature=alerts&amp;service=openai"`); n == 0 || strings.Contains(soon, `href="/waitlist?feature=alerts"`) || strings.Contains(soon, "service=chatgpt") {
			t.Errorf("%s: a link to the alerts waitlist forgets the service, or names one that is not a service", path)
		}

		live := with(t, w, capsMail, h, params)
		if strings.Contains(live, `id="waitlist-alerts-openai"`) || strings.Contains(live, "/waitlist?") || !strings.Contains(live, `href="/signin"`) {
			t.Errorf("%s with alerts live: it still shows the waitlist form, or no link to alerts", path)
		}
	}

	// On the "is it down" page the form sits directly under the answer.
	for _, slug := range []string{"openai", "chatgpt"} {
		h, _ := route(w, "/is-"+slug+"-down")
		page := with(t, w, capsNone, h, map[string]string{"slug": slug})

		answer, form, signals := strings.Index(page, `class="answer"`), strings.Index(page, `id="waitlist-alerts-openai"`), strings.Index(page, `aria-label="Signals"`)
		if answer < 0 || form < answer || signals < form {
			t.Errorf("/is-%s-down: the form is not between the answer (%d) and the signals (%d): %d", slug, answer, signals, form)
		}

		if between := page[answer:form]; strings.Count(between, "<section") != 0 {
			t.Errorf("/is-%s-down: another section sits between the answer and the form", slug)
		}
	}

	// On the status page it is beside the "Alert me" link, above the figures.
	h, params := route(w, "/status/openai")
	page := with(t, w, capsNone, h, params)

	link, form, figures := strings.Index(page, `<a href="#waitlist-alerts-openai" class="btn big">Tell me when alerts start</a>`), strings.Index(page, `id="waitlist-alerts-openai"`), strings.Index(page, `aria-label="Key numbers"`)
	if link < 0 || form < link || figures < form {
		t.Errorf("/status/openai: the form is not between the Alert me link (%d) and the figures (%d): %d", link, figures, form)
	}
}

// The answer takes the place of the form: one line, the same height, the
// sentence beside it gone. Nothing below it moves.
func TestServiceAlertsAnswerStaysOnItsLine(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	css := strings.ReplaceAll(do(t, w.asset, in{path: map[string]string{"path": "look.css"}}).body, " ", "")
	for _, rule := range []string{".service-alerts:has(.notice)>span{display:none;}", ".grow-form{flex:11320px;}", ".ask-form.btn,.ask-form.btn2{min-height:44px;}"} {
		if !strings.Contains(css, rule) {
			t.Errorf("the stylesheet has no %s", rule)
		}
	}

	if at := strings.Index(css, ".grow-form>.notice{"); at < 0 || !strings.Contains(css[at:at+40], "min-height:44px") {
		t.Errorf("the answer is not as high as the form it replaces")
	}
}
