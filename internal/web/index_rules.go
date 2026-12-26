package web

import (
	"slices"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// This file is the one place that says which generated pages a search engine
// is offered: those that hold a fact of their own, such as an incident, a
// figure or a company's own words. A page that is its neighbours' sentences
// with another name in them still answers a visitor and keeps its links. It
// says noindex, or names the page it repeats as its canonical, and is not in
// the sitemap. The pages and the sitemap both ask here (I19).

// indexedFromStart is the catalog of v0.1.9, whose status pages were indexed
// before the rule. Nothing is added to it: a later service gets in by what its
// page holds (statusIndexed). Grok is no addition: its answer page was indexed
// then too, as a name of xAI, and now leads to its own status page.
var indexedFromStart = slugSet(`
	amp-code anthropic anyscale arize assemblyai aws azure azure-openai baseten bedrock bolt braintrust browserbase
	canva cartesia cerebras chroma claude-code cloudflare cloudflare-ai-gateway coderabbit cohere composio crewai
	cursor deepgram deepseek descript digitalocean e2b elevenlabs exa fal firecrawl fireflies fireworks gamma
	gemini-api github github-copilot google-cloud grammarly grok groq helicone heygen higgsfield huggingface ideogram
	jasper jina kimi langfuse langsmith letta livekit lovable luma manus midjourney mintlify mistral modal neon
	netlify notebooklm notion openai openai-codex openrouter otter perplexity-api pinecone poe portkey qdrant qwen
	relevance-ai replicate replit retell runpod runway smithery sourcegraph stability-ai supabase synthesia tabnine
	tavily together upstash v0 vapi veed vercel-ai-gateway warp windsurf writer xai zapier zilliz zopdev`)

// errorPagesKept are the errors pages a search engine is offered: those that
// quote the provider's own error names (ownErrors). Any other holds only the
// general table of codes.
var errorPagesKept = func() map[string]bool {
	out := map[string]bool{}
	for slug := range ownErrors {
		out[slug] = true
	}

	return out
}()

func slugSet(list string) map[string]bool {
	out := map[string]bool{}
	for _, slug := range strings.Fields(list) {
		out[slug] = true
	}

	return out
}

// statusIndexed: the page was indexed before the rule, or holds an incident, a
// check of our own, or a quoted source for what the service runs on.
func statusIndexed(s *engine.Snapshot, v *engine.Service) bool {
	return indexedFromStart[v.Def.Slug] || v.HasUptime || measuredByUs(v) || hasIncident(s, v) ||
		slices.ContainsFunc(s.Catalog().Links, func(l *catalog.Link) bool { return l.Service == v.Def.Slug && l.Quote != "" })
}

// hasIncident reports whether the history we keep has an incident of a service.
func hasIncident(s *engine.Snapshot, v *engine.Service) bool {
	return slices.ContainsFunc(s.Incidents, func(inc *incident.Incident) bool { return inc.ServiceID == v.Def.ID })
}

// affectedIndexed: enough services say that they use the provider, and a
// company's notice names it as the cause: one of a past outage that the page
// quotes when nothing is going on (pastNotices), or one in the history we keep.
// Trouble of the minute changes neither.
func affectedIndexed(s *engine.Snapshot, u engine.Upstream) bool {
	if listedLinks(u) < impactMin {
		return false
	}

	return len(pastNotices(s, u.Slug)) > 0 || slices.ContainsFunc(s.Incidents, func(inc *incident.Incident) bool {
		c := inc.Detail.Cause

		return c != nil && !c.Hidden && c.Upstream == u.Slug
	})
}

// SitemapPaths is every page that a search engine is offered.
func (w *Web) SitemapPaths(s *engine.Snapshot) []string {
	months := map[string]*Report{}

	return slices.DeleteFunc(w.pagePaths(s), func(path string) bool {
		seg := strings.Split(strings.TrimPrefix(path, "/"), "/")
		slug, _, _ := strings.Cut(seg[len(seg)-1], "?")

		switch {
		case len(seg) == 1 && strings.HasPrefix(slug, "is-"):
			// A named product's page is a search of its own. For any other
			// name the status page gives the same answer.
			return s.Catalog().Named(strings.TrimSuffix(strings.TrimPrefix(slug, "is-"), "-down")) == nil
		case seg[0] == "status" && len(seg) == 2:
			return !statusIndexed(s, s.Service(slug))
		case seg[0] == "outages" && len(seg) == 2:
			// "None in 7 days" is the same page for every quiet service.
			o, _ := outagesOf(s, s.Service(slug), w.Now().UTC())

			return len(o.List) == 0
		case seg[0] == "errors" && len(seg) == 2:
			return !errorPagesKept[slug]
		case seg[0] == "affected-by" && len(seg) == 2:
			u, _ := s.ImpactOf(slug)

			return !affectedIndexed(s, u)
		case seg[0] == "uptime" && len(seg) == 3:
			// Checks that the API server answers are no uptime figure.
			if months[slug] == nil {
				months[slug] = w.Reports.Get(s, slug, w.Now().UTC())
			}

			return !months[slug].hasFigure(seg[1])
		}

		return false
	})
}

// hasFigure reports whether a month's report has an uptime figure of a service.
func (r *Report) hasFigure(slug string) bool {
	return r != nil && slices.ContainsFunc(r.Rows, func(row ReportRow) bool { return row.Slug == slug && row.HasUptime() })
}
