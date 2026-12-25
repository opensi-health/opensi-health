package web

import (
	"regexp"
	"strings"
	"testing"
)

// /llms.txt follows llmstxt.org: one H1, a block-quote summary, H2 sections
// of links. Every service with a source has one line with its answer at this
// moment, even while the sitemap leaves its status page out (index_rules.go).
// Every other address in the file is one the sitemap lists or a feed, so an
// assistant is never sent to a page that does not exist.
func TestLLMSTxtListsEveryServiceWithItsAnswer(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	got := do(t, w.llms, in{})
	if got.code != 200 {
		t.Fatalf("status %d", got.code)
	}

	body := got.body

	lines := strings.Split(body, "\n")
	if lines[0] != "# OpenSI Health" || !strings.HasPrefix(lines[2], "> ") {
		t.Fatalf("the file starts %q / %q, want the H1 and then the summary in a block quote", lines[0], lines[2])
	}

	if n := len(regexp.MustCompile(`(?m)^# `).FindAllString(body, -1)); n != 1 {
		t.Errorf("%d H1 lines, want 1", n)
	}

	s := w.Engine.Snapshot().Public()

	listed := map[string]bool{"/rss/incidents.xml": true, "/sitemap.xml": true, "/is-chatgpt-down": true}

	offered := map[string]bool{}
	for _, p := range w.SitemapPaths(s) {
		listed[p] = true
		offered[p] = true
	}

	indexed, waiting := 0, 0

	for _, v := range s.Services {
		p := "/status/" + v.Def.Slug
		line := regexp.MustCompile(`(?m)^- \[[^\]]+ status\]\(` + regexp.QuoteMeta(w.BaseURL+p) + `\): (.+)$`).FindStringSubmatch(body)

		if !present(v) || noSource(v) {
			if line != nil {
				t.Errorf("a line for %s, which has nothing to answer with", p)
			}

			continue
		}

		if offered[p] != statusIndexed(s, v) {
			t.Errorf("%s: in the sitemap is %t, statusIndexed says %t", p, offered[p], statusIndexed(s, v))
		}

		if offered[p] {
			indexed++
		} else {
			waiting++
			listed[p] = true
		}

		if line == nil {
			t.Errorf("no line for %s", p)

			continue
		}

		if !strings.Contains(line[1], ". Source: ") || len(line[1]) < 30 {
			t.Errorf("%s: the line gives no answer and source: %q", p, line[1])
		}
	}

	if indexed < 3 || waiting < 1 {
		t.Fatalf("the fixture has %d services in the sitemap and %d waiting; the test proves nothing", indexed, waiting)
	}

	// The code samples and the MCP address are what a program calls, not
	// pages a sitemap lists.
	prose := regexp.MustCompile("(?s)```.*?```").ReplaceAllString(body, "")
	prose = strings.ReplaceAll(prose, w.BaseURL+MCPPath, "")

	for _, m := range regexp.MustCompile(regexp.QuoteMeta(w.BaseURL)+`(/[^)\s]*)?`).FindAllStringSubmatch(prose, -1) {
		path := m[1]
		if path == "" {
			path = "/"
		}

		if !listed[path] {
			t.Errorf("the file names %s, which the sitemap does not list", path)
		}
	}

	// Our own text follows the wording rules. A service line holds the
	// provider's own name, which may contain the word ("Mistral AI").
	var ours []string

	for _, l := range lines {
		if !strings.Contains(l, " status](") {
			ours = append(ours, l)
		}
	}

	text := strings.Replace(strings.Join(ours, "\n"), "Super Intelligence (AI)", "", 1)
	if strings.Contains(body, "calm") || regexp.MustCompile(`\bAI\b`).MatchString(text) {
		t.Error("the file breaks the wording rules (the word AI stands alone, or a banned word)")
	}
}

// robots.txt welcomes the crawlers of answer engines by name, each in a group
// of its own. A crawler that finds its own group does not read the general
// one, so every named group must carry every rule the general group has.
func TestRobotsNamesTheAnswerCrawlersWithEveryRule(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	body := do(t, w.robots, in{}).body

	bots := []string{"GPTBot", "OAI-SearchBot", "ChatGPT-User", "ClaudeBot", "Claude-SearchBot", "Claude-User", "PerplexityBot", "Perplexity-User", "Google-Extended"}

	groups := strings.Split(strings.TrimSpace(strings.Split(body, "\nSitemap:")[0]), "\n\n")
	if len(groups) != 1+len(bots) {
		t.Fatalf("%d groups, want the general one and one per crawler:\n%s", len(groups), body)
	}

	rules := func(g string) string {
		var out []string

		for _, l := range strings.Split(g, "\n") {
			if !strings.HasPrefix(l, "User-agent: ") {
				out = append(out, l)
			}
		}

		return strings.Join(out, "\n")
	}

	for i, bot := range bots {
		g := groups[1+i]
		if !strings.HasPrefix(g, "User-agent: "+bot+"\n") || strings.Count(g, "User-agent:") != 1 {
			t.Errorf("group %d is not %s's own:\n%s", 1+i, bot, g)
		}

		if rules(g) != rules(groups[0]) || !strings.Contains(rules(g), "Disallow: /admin") {
			t.Errorf("%s's group does not carry the rules of the general one:\n%s", bot, g)
		}
	}

	if !strings.HasPrefix(groups[0], "User-agent: *\nAllow: /\n") || !strings.HasSuffix(body, "Sitemap: "+w.BaseURL+"/sitemap.xml\n") {
		t.Errorf("the general group or the sitemap line changed:\n%s", body)
	}
}

// With INDEXNOW_KEY set, the site serves the key as a text file that holds
// the key and nothing else, which is what the protocol asks for.
func TestIndexNowKeyFileHoldsTheKeyOnly(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	w.IndexNowKey = "0123456789abcdef0123456789abcdef"

	got := do(t, w.indexNowKey, in{})
	if got.code != 200 || got.body != w.IndexNowKey {
		t.Errorf("the key file answers %d with %q", got.code, got.body)
	}
}

// A directory asks for its token and nothing else.
func TestAProofHoldsTheTokenOnly(t *testing.T) {
	t.Parallel()

	if got := do(t, siteProof("a-token"), in{}); got.code != 200 || got.body != "a-token" {
		t.Errorf("the proof answers %d with %q", got.code, got.body)
	}
}

// A status page that belongs to another company is named as that company's:
// Claude Code is a component of Anthropic's page, Copilot of GitHub's.
func TestAComponentIsCheckedOnItsOwnersStatusPage(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	want := map[string]string{"claude-code": "Anthropic", "github-copilot": "GitHub", "vercel-ai-gateway": "Vercel", "cloudflare-ai-gateway": "Cloudflare", "replicate": "Cloudflare", "openai": "OpenAI"}

	seen := 0

	for _, v := range s.Services {
		owner, ok := want[v.Def.Slug]
		if !ok {
			continue
		}

		seen++

		if got := v.Def.OfficialOwner(); got != owner {
			t.Errorf("%s: the status page is %s’s, got %q", v.Def.Slug, owner, got)
		}

		if v.HasO && !strings.Contains(checkedBy(v), owner+"’s official status page") {
			t.Errorf("%s is described as checked by %q", v.Def.Slug, checkedBy(v))
		}
	}

	if seen != len(want) {
		t.Fatalf("the catalog holds %d of the %d services this test names", seen, len(want))
	}
}

// "is grok down" is a search of its own: Grok has an answer page that is its
// own canonical page, listed in the sitemap, and it speaks of Grok.
func TestGrokHasItsOwnAnswerPage(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	listed := false
	for _, p := range w.SitemapPaths(s) {
		listed = listed || p == "/is-grok-down"
	}

	if !listed {
		t.Fatal("the sitemap does not list /is-grok-down")
	}

	h, params := route(w, "/is-grok-down")
	body := with(t, w, capsNone, h, params)

	if canon := meta(body, `<link rel="canonical" href="([^"]*)"`); canon != w.BaseURL+"/is-grok-down" {
		t.Errorf("its canonical page is %q", canon)
	}

	if h1 := strings.Join(strings.Fields(visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`))), " "); h1 != "Is Grok down right now?" {
		t.Errorf("its heading is %q", h1)
	}
}

// Where the official page reports on something else than exactly the service,
// the service's line in llms.txt says so, as its page does.
func TestLLMSTxtSaysWhatAnOfficialPageCovers(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	body := do(t, w.llms, in{}).body
	n := 0

	for _, v := range w.Engine.Snapshot().Public().Services {
		if !Listed(v) || v.Def.Official == nil || v.Def.Official.Covers == "" {
			continue
		}

		n++

		line := regexp.MustCompile(`(?m)^- .*/status/` + regexp.QuoteMeta(v.Def.Slug) + `\): .+$`).FindString(body)
		// The answer may name the part itself; it is then not said again.
		said := strings.Count(line, "The official page we read is for "+v.Def.Official.Covers+". Source: ")
		if part := v.Def.OfficialPart(); part != "" && strings.Contains(line, " with "+part) {
			said++
		}

		if said != 1 {
			t.Errorf("%s: %q", v.Def.Slug, line)
		}
	}

	if n == 0 {
		t.Fatal("no service with a note of what its page covers: the test proves nothing")
	}
}
