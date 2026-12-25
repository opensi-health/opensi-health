package official

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// modelOf is the model an incident title is about, on a page that files an
// incident per model: the words after its last " for " or " on ", as in
// "Service Degradation for DeepSeek V4.1 Flash 1017 Flex". It is "" when the
// title names no one model. A model's name carries a version number, so words
// with no digit are not one ("the dashboard"), and words that speak of models
// ("multiple models") are more than one.
func modelOf(title string) string {
	title = strings.TrimSpace(title)
	lower := strings.ToLower(title)

	at, sep := -1, ""

	for _, s := range []string{" for ", " on "} {
		if i := strings.LastIndex(lower, s); i > at {
			at, sep = i, s
		}
	}

	if at < 0 {
		return ""
	}

	name := strings.TrimRight(strings.TrimSpace(title[at+len(sep):]), ".")
	if l := strings.ToLower(name); strings.HasPrefix(l, "the ") {
		name = strings.TrimSpace(name[len("the "):])
	}

	if name == "" || !strings.ContainsFunc(name, unicode.IsDigit) || strings.Contains(strings.ToLower(name), "model") {
		return ""
	}

	return name
}

// routeRE finds the one upstream provider a gateway's incident title is
// about: "Elevated errors on Meta Provider", "Increased latency for the
// DeepInfra provider"; leadRouteRE one named first, "Anthropic provider
// degraded". "providers" is more than one route and matches neither.
var (
	routeRE = regexp.MustCompile(`(?i)\b(?:on|for|from|via|with|affecting|in)\s+(?:the\s+)?([a-z0-9][\w.\-]*(?:\s+[a-z0-9][\w.\-]*){0,2}?)\s+(?:provider|upstream)\b`)
	// "Errors on some requests routed to DeepSeek's own API", and
	// "Microsoft Azure is down on OpenRouter".
	routedRE = regexp.MustCompile(`(?i)\brouted to\s+(?:the\s+)?([a-z0-9][\w.\-]*(?:\s+[a-z0-9][\w.\-]*){0,2}?)(?:['’]s(?:\s+own)?\s+api)?\.?$`)
	downOnRE = regexp.MustCompile(`(?i)^(?:the\s+)?([a-z0-9][\w.\-]*(?:\s+[a-z0-9][\w.\-]*){0,2}?)\s+is\s+(?:down|unavailable|failing|degraded)\s+on\s+\S+$`)

	leadRouteRE = regexp.MustCompile(`(?i)^(?:the\s+)?([a-z0-9][\w.\-]*)\s+(?:provider|upstream)\b`)
)

// upstreams are the providers a gateway routes to, with the other names they
// go by. A title names a route only when it is one of them.
var upstreams = func() map[string]bool {
	const names = `openai, anthropic, google, google vertex, vertex, vertex ai, google ai studio, google gemini, gemini,
azure, microsoft azure, azure openai, amazon, amazon bedrock, aws bedrock, bedrock, meta, mistral, mistral ai,
cohere, deepseek, xai, x.ai, groq, cerebras, sambanova, together, together ai, fireworks, fireworks ai,
deepinfra, replicate, perplexity, cloudflare, cloudflare workers ai, novita, novita ai, novitaai, nebius,
hyperbolic, lepton, parasail, friendli, friendliai, chutes, featherless, inference.net, avian, atlascloud,
atlas cloud, baseten, nvidia, moonshot, moonshot ai, minimax, z.ai, zhipu, alibaba, alibaba cloud,
siliconflow, inflection, ai21, reka, lambda, crusoe, gmicloud, phala, targon, venice, kluster, nscale,
ncompass, digitalocean, databricks, oracle, tencent, baidu, xiaomi, stepfun`

	out := map[string]bool{}
	for _, n := range strings.Split(names, ",") {
		out[strings.Join(strings.Fields(n), " ")] = true
	}

	return out
}()

// routeOf is the one upstream provider a gateway's incident title names, ""
// when it names none we know, or more than one: the words stand as well for a
// part of the gateway ("Login upstream is failing").
func routeOf(title string) string {
	title = strings.TrimSpace(title)

	for _, re := range []*regexp.Regexp{routeRE, leadRouteRE, routedRE, downOnRE} {
		if m := re.FindStringSubmatch(title); m != nil {
			if !upstreams[strings.ToLower(strings.Join(strings.Fields(m[1]), " "))] {
				return ""
			}

			return m[1]
		}
	}

	return ""
}

// capNarrow applies the per-model and per-route rules to a reading of a
// format that gives only its latest incident (a feed, Instatus): a page that
// files an incident per model, or a gateway's page that files one per route,
// says nothing more than degraded service while that incident is about one
// model or route.
func capNarrow(state *probe.OfficialState, sc scope) {
	if state.State == probe.OfficialMaintenance || !sc.narrow(state.IncidentTitle) {
		return
	}

	state.IncidentModel = modelOf(state.IncidentTitle)
	state.State = atMost(state.State, probe.OfficialDegraded)
}

// narrowNotices applies the same rules to each open incident of the list.
func narrowNotices(state *probe.OfficialState, sc scope) {
	list := probe.UnpackNotices(state.Notices)

	for i := range list {
		if sc.narrow(list[i].Title) {
			list[i].Model, list[i].State = modelOf(list[i].Title), atMost(list[i].State, probe.OfficialDegraded)
		}
	}

	state.Notices = probe.PackNotices(list)
}
