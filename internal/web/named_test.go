package web

import (
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

var (
	canonicalLink = regexp.MustCompile(`<link rel="canonical" href="([^"]*)"`)
	h1Text        = regexp.MustCompile(`(?s)<h1[^>]*>(.*?)</h1>`)
	answerText    = regexp.MustCompile(`(?s)<p class="answer[^>]*>(.*?)</p>`)
	quickChip     = regexp.MustCompile(`<a href="/is-([a-z0-9-]+)-down"(?: class="tab")?>([^<]*)</a>`)
)

// namedOf is every named alias of the fixture's catalog whose service has a
// page. The test that uses it dies when there are too few to prove anything.
func namedOf(t *testing.T, s *engine.Snapshot) []*catalog.Named {
	t.Helper()

	var out []*catalog.Named

	for _, v := range s.Services {
		if present(v) {
			out = append(out, v.Def.Also...)
		}
	}

	if len(out) < 4 {
		t.Fatalf("the fixture has %d named aliases: the test proves nothing", len(out))
	}

	return out
}

// The app's name stays findable. "Is ChatGPT down" is its own page, under
// the app's name, and it shows the provider's one status and says so.
func TestANamedAliasHasItsOwnIsDownPage(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	for _, n := range namedOf(t, s) {
		v := s.Service(n.Of.Slug)
		path := "/is-" + n.Slug + "-down"

		h, params := route(w, path)
		page := do(t, h, in{path: params})

		if page.code != 200 {
			t.Errorf("%s: %d", path, page.code)

			continue
		}

		// An app the provider's official page leaves out (Grok) has its own
		// page too, and no answer on it (TestNoPageClaimsAProductItsSourceExcludes).
		view, unseen := askedView(v, n.Slug)

		// Its own search intent: its own canonical address.
		if m := canonicalLink.FindStringSubmatch(page.body); m == nil || m[1] != "https://opensi.health"+path {
			t.Errorf("%s: canonical %v, want the page itself", path, m)
		}

		if m := h1Text.FindStringSubmatch(page.body); m == nil || untied(visible(m[1])) != "Is "+n.Name+" down right now?" {
			t.Errorf("%s: heading %v, want the alias's name %q", path, m, n.Name)
		}

		mustHave(t, path, page.body, "<title>Is "+n.Name+" down right now?")

		if unseen != nil {
			continue
		}

		v = view

		// The big answer is the provider's status, said of the alias.
		want := map[status.Status]string{
			status.Operational: "No, " + n.Name + " is working", status.Degraded: "Partly: " + n.Name + " is degraded",
			status.Partial: "Partly: " + n.Name + " has a partial outage", status.Major: "Yes, " + n.Name + " is down",
		}[v.Status]

		// Without enough calls of ours, all good, the word is the page's.
		if !working(v) && !ownSays(v) {
			want = v.Def.OfficialOwner() + "’s status page reports " + statusNoun(v.Status)
			want += forPart(v, "with", n.Name)

			switch {
			case v.Status == status.Major:
				want = "Yes, " + want
			case v.Status.Bad():
				want = "Partly: " + want
			}
		}

		if want == "" {
			t.Fatalf("%s: the fixture's %s has the status %v: the test proves nothing", path, v.Def.Slug, v.Status)
		}

		if m := answerText.FindStringSubmatch(page.body); m == nil || visible(m[1]) != want {
			t.Errorf("%s: answer %v, want %q", path, m, want)
		}

		// One plain sentence says whose status this is.
		from := section(page.body, `id="named-from"`)
		if !strings.Contains(from, "This is "+v.Def.Name+"’s status") && !strings.Contains(from, "This is the "+v.Def.Name+"’s status") {
			t.Errorf("%s: the page does not say that this is the status of %s: %q", path, v.Def.Name, from)
		}

		if want := namedFrom(n, v); !strings.Contains(html.UnescapeString(from), want) {
			t.Errorf("%s: the page says %q, want %q", path, visible(from), want)
		}

		// Who asks about the app uses the app: the steps are an app's, and
		// say nothing of an API key.
		mustHave(t, path, page.body, "sign out and in again")
		mustLack(t, path, page.body, "Check your own API key")

		// The live refresh asks for this page, not the provider's.
		mustHave(t, path, page.body, `hx-get="`+path+`"`)

		// A report from this page comes back to it.
		back := do(t, w.reportProblem, in{method: "POST", path: map[string]string{"slug": n.Slug}, header: map[string]string{"Origin": "https://opensi.health"}, ip: "198.51.100.77"})
		if back.location != path+"?reported=1" {
			t.Errorf("a report from %s goes to %q", path, back.location)
		}

		// /status/<named alias> is the provider's page under another address.
		sh, sparams := route(w, "/status/"+n.Slug)
		st := do(t, sh, in{path: sparams})

		if m := canonicalLink.FindStringSubmatch(st.body); st.code != 200 || m == nil || m[1] != "https://opensi.health/status/"+v.Def.Slug {
			t.Errorf("/status/%s: %d, canonical %v, want the provider's page", n.Slug, st.code, m)
		}

		if own := do(t, sh, in{path: map[string]string{"slug": v.Def.Slug}}); own.body != st.body {
			t.Errorf("/status/%s is not the page of /status/%s", n.Slug, v.Def.Slug)
		}

		// The provider's page leads to the page of each of its names.
		if want := `<a href="` + path + `">Is ` + n.Name + ` down right now? →</a>`; !strings.Contains(st.body, want) {
			t.Errorf("/status/%s does not link to %s", v.Def.Slug, path)
		}
	}

	chatgpt, _ := route(w, "/is-chatgpt-down")

	// The provider's own page, and a plain alias of it, say nothing of the kind.
	for slug, canonical := range map[string]string{"openai": "/status/openai", "chat-gpt": "/status/openai", "openai-api": "/status/openai"} {
		own := do(t, chatgpt, in{path: map[string]string{"slug": slug}})

		if m := canonicalLink.FindStringSubmatch(own.body); own.code != 200 || m == nil || m[1] != "https://opensi.health"+canonical {
			t.Errorf("/is-%s-down: %d, canonical %v, want %s", slug, own.code, m, canonical)
		}

		mustLack(t, "/is-"+slug+"-down", own.body, `id="named-from"`, "ChatGPT is OpenAI’s app", "sign out and in again")
		mustHave(t, "/is-"+slug+"-down", own.body, "Check your own API key")
		mustHave(t, "/is-"+slug+"-down", own.body, "Is the OpenAI API down right now?")
	}
}

// The sentence says whose status the page of a named alias shows, and where
// it comes from. A product the provider's name holds is not called its app.
func TestNamedAliasPageSaysWhoseStatusItShows(t *testing.T) {
	t.Parallel()

	official := known(svc("openai", "OpenAI", "OpenAI API and ChatGPT", catalog.CatLLM, status.Operational), "chatgpt", "ChatGPT")
	same := known(svc("perplexity-api", "Perplexity", "Sonar API", catalog.CatLLM, status.Operational), "perplexity", "Perplexity")

	held := known(svc("gemini-api", "Google Gemini", "Gemini API", catalog.CatLLM, status.Operational), "gemini", "Gemini")
	held.Source, held.Measured, held.Official = engine.SourceMeasured, status.Operational, status.NoData
	held.Def.Specs = []catalog.MonitorSpec{{Kind: "llm.gemini", Models: []catalog.ModelSpec{{ID: "m"}}}}
	held.Models = []*engine.Model{{Name: "m"}}

	quiet := known(svc("acme", "Acme", "", catalog.CatLLM, status.NoData), "acmechat", "AcmeChat")
	quiet.Source = engine.SourceNone

	if measuredHow(held) != howCalls {
		t.Fatalf("the fixture's measured provider is known through %v, not calls: the test proves nothing", measuredHow(held))
	}

	for name, tc := range map[string]struct {
		v    *engine.Service
		want string
	}{
		"an app, official page":       {official, "ChatGPT is OpenAI’s app. This is OpenAI’s status, from its official status page."},
		"the provider's own name":     {same, "This is Perplexity’s status, from its official status page."},
		"a name the provider's holds": {held, "Gemini is part of Google Gemini. This is Google Gemini’s status, from our real calls to its API."},
		"no signal":                   {quiet, "AcmeChat is Acme’s app. This is Acme’s status."},
	} {
		if got := namedFrom(tc.v.Def.Also[0], tc.v); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// A named alias page is indexed; the provider's status page under the
// alias's address is not a second page.
func TestTheSitemapListsNamedAliasPages(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	n := map[string]int{}
	for _, p := range w.SitemapPaths(s) {
		n[p]++
	}

	for _, a := range namedOf(t, s) {
		if n["/is-"+a.Slug+"-down"] != 1 {
			t.Errorf("the sitemap lists /is-%s-down %d times, want 1", a.Slug, n["/is-"+a.Slug+"-down"])
		}

		if n["/status/"+a.Slug] != 0 {
			t.Errorf("the sitemap lists /status/%s, which is the page of /status/%s", a.Slug, a.Of.Slug)
		}

		if n["/status/"+a.Of.Slug] != 1 || n["/is-"+a.Of.Slug+"-down"] != 0 {
			t.Errorf("the sitemap does not list the status page of %s once, or lists the page that repeats it", a.Of.Slug)
		}
	}

	for p, c := range n {
		if c != 1 {
			t.Errorf("the sitemap lists %s %d times", p, c)
		}
	}
}

// The title and the popular checks of the footer use the names people
// search for. A provider gets one chip, under the app's name, which opens
// the page of that name.
func TestTheTitleAndPopularChecksUseTheNamesPeopleSearch(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	if got := heroTitle(s.Catalog().Asked); got != "AI services down? ChatGPT, Claude, Cursor" {
		t.Errorf("the title asks %q", got)
	}

	// A catalog without one of the three names nobody.
	if got := heroTitle(func(string) string { return "" }); got != heroHeadline {
		t.Errorf("with no names the headline is %q", got)
	}

	home := do(t, w.home, in{}).body
	mustHave(t, "home", home, "See which AI services are down")

	foot := footOf(t, do(t, w.tools, in{}).body)

	chips := quickChip.FindAllStringSubmatch(foot[strings.Index(foot, `aria-label="Footer, popular checks"`):], -1)
	if len(chips) != 5 {
		t.Fatalf("the footer has %d popular checks, want 5: %v", len(chips), chips)
	}

	var said []string

	providers := map[string]string{}

	for _, c := range chips {
		said = append(said, c[1]+"="+c[2])

		v := s.Service(c[1])
		if v == nil {
			t.Fatalf("the chip %q opens a page of no service", c[0])
		}

		if other := providers[v.Def.Slug]; other != "" {
			t.Errorf("%s is offered twice, as %s and as %s", v.Def.Slug, other, c[1])
		}

		providers[v.Def.Slug] = c[1]

		if want := "Is " + s.Catalog().Asked(c[1]) + " down?"; c[2] != want {
			t.Errorf("the chip of /is-%s-down says %q, want %q", c[1], c[2], want)
		}

		h, params := route(w, "/is-"+c[1]+"-down")
		canonical := "/is-" + c[1] + "-down"
		if s.Catalog().Named(c[1]) == nil {
			canonical = "/status/" + v.Def.Slug
		}

		if page := do(t, h, in{path: params}); page.code != 200 || !strings.Contains(page.body, `rel="canonical" href="https://opensi.health`+canonical+`"`) {
			t.Errorf("the chip %q does not open a page whose canonical is %s", c[2], canonical)
		}
	}

	want := "chatgpt=Is ChatGPT down?|claude=Is Claude down?|gemini=Is Gemini down?|github-copilot=Is GitHub Copilot down?|cursor=Is Cursor down?"
	if strings.Join(said, "|") != want {
		t.Errorf("popular checks:\n%s\nwant:\n%s", strings.Join(said, "|"), want)
	}
}

// A search for the app finds the provider, by slug, by name and by a slip.
func TestSearchFindsAProviderByItsAppsName(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	for q, slug := range map[string]string{"chatgpt": "openai", "ChatGPT": "openai", " chat gpt ": "openai", "claude": "anthropic", "Gemini": "gemini-api", "perplexity": "perplexity-api"} {
		if v := find(s, q); v == nil || v.Def.Slug != slug {
			t.Errorf("find(%q) = %v, want %s", q, v, slug)
		}
	}

	if v := nearest(s, "chatgtp"); v == nil || v.Def.Slug != "openai" {
		t.Errorf("nearest(chatgtp) = %v, want openai", v)
	}
}

// Our calls reach the API. A product line that also names the app must not
// make the "is it down" page say that we call the app.
func TestCallsAreSaidOfTheAPINotOfTheApp(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	checked := 0

	for _, v := range s.Services {
		if len(v.Def.Also) == 0 || measuredHow(v) != howCalls || v.Source != engine.SourceMeasured {
			continue
		}

		checked++

		// Where the official page is an app's, our calls are said of the API.
		reach := v.Def.ShortName()
		if v.Def.CallsName() != v.Def.Name {
			reach = v.Def.CallsName()
		}

		detail := answerDetail(v, now, false)
		if !strings.Contains(detail, "Our real calls to "+theName(reach)+" ") {
			t.Errorf("%s: %q does not say what our calls reach, %q", v.Def.Slug, detail, reach)
		}

		for _, n := range v.Def.Also {
			if strings.Contains(detail, "calls to "+v.Def.Product) && strings.Contains(v.Def.Product, n.Name) {
				t.Errorf("%s: %q says we call %s", v.Def.Slug, detail, n.Name)
			}
		}
	}

	if checked == 0 {
		t.Fatalf("the fixture has no provider with an app that we call: the test proves nothing")
	}

	_ = w
}
