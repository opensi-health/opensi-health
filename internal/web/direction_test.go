package web

import (
	"html"
	"regexp"
	"strings"
	"testing"
)

// The same floor is right only for these: one cloud or platform using another,
// and one router using another.
var sameFloor = map[[2]string]bool{
	{"github", "azure"}:           true,
	{"neon", "aws"}:               true,
	{"supabase", "aws"}:           true,
	{"supabase", "cloudflare"}:    true,
	{"vercel", "aws"}:             true,
	{"huggingface", "openrouter"}: true,
}

// I109: no service stands below one it uses, and it stands level with one only
// where named here.
func TestNoLinkPointsUpTheFloors(t *testing.T) {
	w, _ := siteFrom(t, fixture{})
	c := w.Engine.Snapshot().Catalog()
	level := 0

	for _, l := range c.Links {
		pair := [2]string{l.Service, l.Uses}
		user, used := floorOf(c, l.Service), floorOf(c, l.Uses)

		switch {
		case user < used:
			t.Errorf("%v: floor %d is below floor %d", pair, user, used)
		case user == used && !sameFloor[pair]:
			t.Errorf("%v: both on floor %d", pair, user)
		case user == used:
			level++
		}
	}

	if level != len(sameFloor) {
		t.Errorf("%d links are level, %d are named as such", level, len(sameFloor))
	}

	for slug, want := range map[string]int{"aws": 0, "anthropic": 1, "vercel-ai-gateway": 2, "openrouter": 2, "cursor": 3} {
		if got := floorOf(c, slug); got != want {
			t.Errorf("%s stands on floor %d, not %d", slug, got, want)
		}
	}
}

var (
	summaryRe  = regexp.MustCompile(`(?s)<summary><span>(.*?)</span>`)
	titleTagRe = regexp.MustCompile(`<[^>]*>`)
)

// I110: every row's title names both ends, the user first, and says no more
// than its link.
func TestARowSaysWhoUsesWhom(t *testing.T) {
	w, _ := siteFrom(t, fixture{})
	c := w.Engine.Snapshot().Catalog()
	titles := map[[2]string]string{}

	for key, row := range rows3D(t, "/map", mapPage(t, w)) {
		m := summaryRe.FindStringSubmatch(row.html)
		if m == nil {
			t.Fatalf("%v: no title", key)
		}

		title := html.UnescapeString(titleTagRe.ReplaceAllString(m[1], ""))
		titles[key] = title

		i := strings.Index(title, c.NameOf(key[0]))
		if i < 0 || !strings.Contains(title[i+len(c.NameOf(key[0])):], c.NameOf(key[1])) {
			t.Errorf("%v: %q does not go from the user to what it uses", key, title)
		}
	}

	for key, want := range map[[2]string]string{
		{"vercel-ai-gateway", "anthropic"}:    "Vercel AI Gateway can send some Claude requests to Anthropic",
		{"vercel-ai-gateway", "bedrock"}:      "Vercel AI Gateway can send some Claude requests to AWS Bedrock",
		{"vercel-ai-gateway", "google-cloud"}: "Vercel AI Gateway can send some Claude requests to Google Cloud",
		{"notion", "anthropic"}:               "Part of Notion uses Anthropic",
		{"pinecone", "aws"}:                   "Pinecone uses AWS among others",
		{"cursor", "openai"}:                  "Cursor can use OpenAI among others",
		{"huggingface", "cerebras"}:           "Hugging Face can use Cerebras among others",
		{"bedrock", "aws"}:                    "AWS Bedrock uses AWS",
	} {
		if titles[key] != want {
			t.Errorf("%v: %q, want %q", key, titles[key], want)
		}
	}

	// The lists say it the same way, from both ends.
	mustHave(t, "anthropic", affected(t, w, "anthropic").body, "Vercel AI Gateway</a> can send some Claude requests to <")
	mustHave(t, "vercel-ai-gateway", affected(t, w, "google-cloud").body,
		"Vertex AI is Google Cloud’s service.", "can use: Claude models")
}
