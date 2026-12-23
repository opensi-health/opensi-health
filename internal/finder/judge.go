package finder

import (
	"html"
	"regexp"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// The AI test. OpenSI Health watches a service when (A) AI is what it sells
// or its main feature, or (B) AI products run on it. A is read off how the
// company's own site introduces itself. B needs a fact that a home page does
// not state, so a person says it. That assistants can connect to a service is
// not a reason: they connect to most software.

var (
	titleRE = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	metaRE  = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	descRE  = regexp.MustCompile(`(?i)(?:name|property)\s*=\s*["'](?:og:)?(?:description|title)["']`)
	contRE  = regexp.MustCompile(`(?is)content\s*=\s*(?:"([^"]*)"|'([^']*)')`)

	aiRE = regexp.MustCompile(`\b(ai|a\.i\.|artificial intelligence|llms?|large language models?|generative|gpus?|chatbots?|copilot|text to speech|speech to text|ai agents?|voice agents?|embeddings?|vector (database|search)|machine learning|foundation models?|inference)\b`)
)

// kinds are the words that place a company, most telling first.
var kindWords = []struct {
	cat catalog.Category
	re  *regexp.Regexp
}{
	{catalog.CatGateway, regexp.MustCompile(`\b(ai|llm|model) (gateway|router)\b`)},
	{catalog.CatCoding, regexp.MustCompile(`\b(code|coding|developers? tools?|ide|pull requests?|app builder|vibe)\b`)},
	{catalog.CatMedia, regexp.MustCompile(`\b(text to speech|speech to text|voice|speech|video|images?|avatars?|music|3d|photos?|transcription api)\b`)},
	{catalog.CatInference, regexp.MustCompile(`\b(inference|gpus?|serverless models?|run models?|foundation models?|model api)\b`)},
	{catalog.CatAgents, regexp.MustCompile(`\b(agents?|automation|vector|search api|scrap(e|ing)|evaluation|observability|rag|mcp|support)\b`)},
	{catalog.CatApp, regexp.MustCompile(`\b(assistant|meetings?|notes?|writing|slides|email|calendar|chat|research|legal|app)\b`)},
}

// intro is how a site introduces itself: its title and descriptions.
func intro(home string) string {
	var out []string

	if m := titleRE.FindStringSubmatch(home); m != nil {
		out = append(out, m[1])
	}

	for _, tag := range metaRE.FindAllString(home, 60) {
		if !descRE.MatchString(tag) {
			continue
		}

		if m := contRE.FindStringSubmatch(tag); m != nil {
			out = append(out, m[1]+m[2])
		}
	}

	return strings.ToLower(html.UnescapeString(strings.Join(out, " \n ")))
}

// Judge places a company by how its site introduces itself. sure is true
// only when AI is named there twice or more, title and descriptions counted
// once each: one mention is what every software company writes today.
func Judge(home string) (cat catalog.Category, sure bool) {
	text := intro(home)
	said := map[string]bool{}

	for _, line := range strings.Split(text, "\n") {
		for _, m := range aiRE.FindAllString(line, -1) {
			said[strings.TrimSpace(line)+"|"+m] = true
		}
	}

	for _, k := range kindWords {
		if k.re.MatchString(text) {
			cat = k.cat

			break
		}
	}

	return cat, len(said) >= 2
}
