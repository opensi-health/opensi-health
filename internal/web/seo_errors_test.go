package web

import (
	"strings"
	"testing"
)

// "{name} error" is the third largest search about a provider. The errors
// page gives the live answer, the standard meaning of each code, and the
// questions people type, on the page and as structured data.
func TestErrorsPageExplainsTheCodesAndGivesTheLiveAnswer(t *testing.T) {
	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	listed := map[string]bool{}
	for _, p := range w.SitemapPaths(s) {
		listed[p] = true
	}

	if !listed["/errors/openai"] || !listed["/errors/anthropic"] {
		t.Fatal("the sitemap does not list the errors pages")
	}

	h, params := route(w, "/errors/openai")
	body := with(t, w, capsNone, h, params)

	if h1 := strings.Join(strings.Fields(visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`))), " "); h1 != "OpenAI errors" {
		t.Errorf("the heading is %q", h1)
	}

	if title := visible(meta(body, `<title>(.*?)</title>`)); !strings.HasPrefix(title, "OpenAI errors") {
		t.Errorf("the title is %q", title)
	}

	for _, code := range []string{"400", "401", "403", "404", "429", "500", "502", "503", "504"} {
		if n := strings.Count(body, `<td class="font-mono whitespace-nowrap">`+code+" "); n != 1 {
			t.Errorf("code %s has %d rows, want 1", code, n)
		}
	}

	// 529 is Anthropic's own code. It is stated of Anthropic and of nobody else.
	if strings.Contains(body, "529") {
		t.Error("the OpenAI page states 529, which is Anthropic's code")
	}

	for _, q := range []string{"Is it OpenAI or my request?", "What does OpenAI error 429 mean?", "What does OpenAI error 500 or 503 mean?", "Why do I get OpenAI error 401?"} {
		if strings.Count(body, "<span>"+q+"</span>") != 1 || !strings.Contains(body, `"name":"`+q+`"`) {
			t.Errorf("the question %q is not on the page once and in the structured data", q)
		}
	}

	if !strings.Contains(body, "Is OpenAI API failing right now?") && !strings.Contains(body, "Is OpenAI failing right now?") {
		t.Error("the page does not give the live answer under its own heading")
	}

	ah, aparams := route(w, "/errors/anthropic")
	anthropic := with(t, w, capsNone, ah, aparams)

	if !strings.Contains(anthropic, `<td class="font-mono whitespace-nowrap">529 `) || !strings.Contains(anthropic, "What does Anthropic error 529 mean?") {
		t.Error("the Anthropic page does not explain 529")
	}

	// The status page and the answer page lead to it.
	for _, from := range []string{"/status/openai", "/is-openai-down"} {
		fh, fp := route(w, from)
		if !strings.Contains(with(t, w, capsNone, fh, fp), `href="/errors/openai"`) {
			t.Errorf("%s does not link to the errors page", from)
		}
	}
}

// A provider with no status source has no errors page: we cannot say whether
// it fails. A second spelling of a slug moves to the main one.
func TestErrorsPageNeedsASourceAndOneAddress(t *testing.T) {
	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	for _, v := range s.Services {
		has := false

		for _, p := range w.errorPaths(s) {
			has = has || p == "/errors/"+v.Def.Slug
		}

		if want := present(v) && !noSource(v); has != want {
			t.Errorf("%s: errors page listed = %v, want %v", v.Def.Slug, has, want)
		}
	}

	if got := do(t, w.errorsPage, in{path: map[string]string{"slug": "no-such-service"}}); got.code != 404 {
		t.Errorf("an unknown service answers %d, want 404", got.code)
	}

	// The status of the move (301) is checked on a running server, in smoke.
	got := do(t, w.errorsPage, in{path: map[string]string{"slug": "chat-gpt"}})
	if loc := got.ex.ResponseHeader("Location"); loc != "/errors/openai" {
		t.Errorf("an alias moves to %q, want /errors/openai", loc)
	}
}
