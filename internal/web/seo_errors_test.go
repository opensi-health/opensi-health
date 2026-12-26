package web

import (
	"slices"
	"strings"
	"testing"
)

// "{name} error" is the third largest search about a provider. The errors
// page gives the live answer, the standard meaning of each code, and the
// questions people type, on the page and as structured data.
func TestErrorsPageExplainsTheCodesAndGivesTheLiveAnswer(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	listed := map[string]bool{}
	for _, p := range w.SitemapPaths(s) {
		listed[p] = true
	}

	// Only a page with the provider's own error names is offered.
	if !listed["/errors/anthropic"] {
		t.Fatal("the sitemap does not list the Anthropic errors page")
	}

	for p := range listed {
		if slug, ok := strings.CutPrefix(p, "/errors/"); ok {
			if _, own := ownErrors[slug]; !own {
				t.Errorf("the sitemap lists %s, which says nothing of its own", p)
			}
		}
	}

	for slug, own := range ownErrors {
		if !strings.HasPrefix(own.Source, "https://") || own.Page == "" || own.Read == "" || len(own.Codes) == 0 {
			t.Errorf("%s: its error names have no source, date or rows", slug)
		}
	}

	h, params := route(w, "/errors/openai")
	body := with(t, w, capsNone, h, params)

	if h1 := strings.Join(strings.Fields(visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`))), " "); h1 != "OpenAI errors" {
		t.Errorf("the heading is %q", h1)
	}

	if title := visible(meta(body, `<title>(.*?)</title>`)); !strings.HasPrefix(title, "OpenAI errors") {
		t.Errorf("the title is %q", title)
	}

	// A provider with a table of its own shows its names and their source.
	for _, want := range []string{"credit_balance_exhausted", "server_is_overloaded", `href="https://developers.openai.com/api/docs/guides/error-codes"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the OpenAI page lacks %q", want)
		}
	}

	// Any other has the standard codes, one row each.
	gh, gparams := route(w, "/errors/mistral")
	generic := with(t, w, capsNone, gh, gparams)

	for _, code := range []string{"400", "401", "403", "404", "429", "500", "502", "503", "504"} {
		if n := strings.Count(generic, `<td class="num code-c">`+code+" "); n != 1 {
			t.Errorf("code %s has %d rows, want 1", code, n)
		}
	}

	for _, q := range []string{"Is it OpenAI or my request?", "What does OpenAI error 429 mean?", "What does OpenAI error 500 or 503 mean?", "Why do I get OpenAI error 401?"} {
		if strings.Count(body, "<span>"+q+"</span>") != 1 || !strings.Contains(body, `"name":"`+q+`"`) {
			t.Errorf("the question %q is not on the page once and in the structured data", q)
		}
	}

	if !strings.Contains(body, "Is the OpenAI API failing right now?") && !strings.Contains(body, "Is OpenAI failing right now?") {
		t.Error("the page does not give the live answer under its own heading")
	}

	ah, aparams := route(w, "/errors/anthropic")
	anthropic := with(t, w, capsNone, ah, aparams)

	if !strings.Contains(anthropic, `<td class="num code-c">529 `) || !strings.Contains(anthropic, "What does Anthropic error 529 mean?") {
		t.Error("the Anthropic page does not explain 529")
	}

	// Anthropic's page lists no 503, so the question does not name it.
	if strings.Contains(anthropic, "error 500 or 503") || !strings.Contains(anthropic, "What does Anthropic error 500 mean?") {
		t.Error("the Anthropic page asks about a code it does not answer for")
	}

	for slug, own := range ownErrors {
		for _, c := range own.Codes {
			if (c.Code == "" && !own.Messages) || c.Name == "" || (c.Means == "" && c.Do == "") {
				t.Errorf("%s: a row lacks its code or name, or says nothing: %+v", slug, c)
			}
		}
	}

	// A provider's own errors take no side: its page is not the HTTP standard.
	// The standard codes do, and a rate limit is not told to fail for good.
	if strings.Contains(body, "Whose side") || strings.Contains(body, "fails again until") {
		t.Error("a page of a provider's own errors says whose side they are on")
	}

	if !strings.Contains(generic, "Whose side") || !strings.Contains(generic, "a rate limit passes after waiting") || strings.Contains(generic, "403, 404 or 429") {
		t.Error("the standard codes do not say whose side they are on, with 429 apart")
	}

	// A row with nothing to say has no label over a lone dash.
	if strings.Contains(anthropic, `data-l="What to do"></td>`) || strings.Contains(anthropic, ">—</td>") || !strings.Contains(anthropic, `<td class="wide"></td>`) {
		t.Error("an empty cell of the table has a label or a dash")
	}

	// A row with no suggestion of ours does not say the provider has none.
	if strings.Contains(anthropic, "No suggestion") {
		t.Error("the page says the provider suggests nothing")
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
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	for _, v := range s.Services {
		has := slices.Contains(w.errorPaths(s), "/errors/"+v.Def.Slug)
		if want := present(v) && !noSource(v); has != want {
			t.Errorf("%s: has an errors page = %v, want %v", v.Def.Slug, has, want)
		}
	}

	// Every errors page says the same as the sitemap about search engines:
	// offered when it quotes the provider's own names, noindex when not.
	listed, seen := w.SitemapPaths(s), map[bool]int{}

	for _, path := range w.errorPaths(s) {
		_, own := ownErrors[strings.TrimPrefix(path, "/errors/")]
		res := fetch(t, w, path)
		noindex := strings.Contains(res.body, `<meta name="robots" content="noindex">`)

		if in := slices.Contains(listed, path); res.code != 200 || in != own || noindex == own {
			t.Errorf("%s: %d, own names %t, noindex %t, in the sitemap %t", path, res.code, own, noindex, in)
		}

		seen[own]++
	}

	if seen[true] == 0 || seen[false] == 0 {
		t.Errorf("the fixture does not show both kinds of errors page: %v", seen)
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

// Some errors look alike and need different answers. Where a provider's own
// pages tell them apart, the page says so above the table, with the page it
// read and the day.
func TestErrorsPageTellsLookalikesApart(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	for slug, want := range map[string][]string{
		"anthropic":    {"529 or 429?", "ramp_limit_exceeded", "enforced_spend_limit_reached", `href="/errors/claude-code"`},
		"openrouter":   {"Is it OpenRouter, or the model behind it?", "X-RateLimit-Reset"},
		"bedrock":      {"Your quota, or AWS’s capacity?", "350 seconds"},
		"deepseek":     {"Slow, or failed?", "402 "},
		"azure-openai": {"A 429 when you are under your quota", "What a 429 means", "Any other code", "Azure OpenAI 429: three causes", `href="/errors/openai"`},
	} {
		body := fetch(t, w, "/errors/"+slug).body
		mustHave(t, "/errors/"+slug, body, want...)
		mustHave(t, "/errors/"+slug, section(body, `id="which-one"`), "as read on 25 December 2026", `rel="noopener nofollow"`)
	}

	// The page that reads a whole message knows those of Claude and OpenAI.
	for slug, knows := range map[string]bool{"anthropic": true, "openai": true, "claude-code": true, "deepseek": false, "mistral": false} {
		if got := strings.Contains(mainOf(t, fetch(t, w, "/errors/"+slug).body), `href="`+downOrMePath+`"`); got != knows {
			t.Errorf("/errors/%s leads to the page that reads a message: %t, want %t", slug, got, knows)
		}
	}

	// Nothing is said where nothing was read.
	mustLack(t, "/errors/mistral", fetch(t, w, "/errors/mistral").body, `id="which-one"`)

	// The standard codes under Microsoft's table do not repeat its 429.
	azure := fetch(t, w, "/errors/azure-openai").body
	if n := strings.Count(azure, `<td class="num code-c">429 `); n != 3 {
		t.Errorf("the Azure page has %d rows for a 429, want the 3 of Microsoft's page", n)
	}

	if !strings.Contains(azure, `<td class="num code-c">503 `) {
		t.Error("the Azure page has no row for a 503")
	}
}

// Claude Code shows its errors as messages: the table goes by message, and a
// question names a code only where the message has one.
func TestErrorsPageOfAnAppGoesByMessage(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	body := fetch(t, w, "/errors/claude-code").body

	mustHave(t, "/errors/claude-code", body, "What each message means", `<th scope="col">Message</th>`, "You’ve hit your weekly limit",
		"What does Claude Code error 529 mean?", "Of the message “Repeated 529 Overloaded errors”, Claude Code’s own page says: “")
	mustLack(t, "/errors/claude-code", body, `<td class="num code-c">`, "Claude Code calls", "error 401?", "error names")
}
