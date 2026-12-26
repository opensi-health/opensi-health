package all

import (
	"io/fs"
	"testing"

	"github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

func TestEveryKindIsRegistered(t *testing.T) {
	want := []string{"http", "llm.anthropic", "llm.bedrock", "llm.gemini", "llm.openai", "official"}

	got := probe.KindNames()
	if len(got) != len(want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("kinds = %v, want %v", got, want)
		}
	}

	for kind, p := range probe.Build(probe.Deps{}) {
		if p.Kind() != kind {
			t.Errorf("prober registered as %q calls itself %q", kind, p.Kind())
		}
	}
}

// The catalog compiled into the binary must parse against the real kinds.
func TestEmbeddedCatalog(t *testing.T) {
	names, err := fs.Glob(opensi.ConfigFS, "catalog/*.yaml")
	if err != nil || len(names) == 0 {
		t.Fatalf("catalog files: %v, %v", names, err)
	}

	files := map[string][]byte{}

	for _, name := range names {
		b, err := fs.ReadFile(opensi.ConfigFS, name)
		if err != nil {
			t.Fatal(err)
		}

		files[name] = b
	}

	c, err := catalog.Parse(files, probe.Kinds())
	if err != nil {
		t.Fatalf("catalog does not parse:\n%v", err)
	}

	// No two services end their IDs alike: an incident ID keeps the last
	// five digits of its service's, and an old incident link finds its
	// service by them.
	suffix := map[uint32]string{}

	for _, v := range c.Services {
		if other, ok := suffix[v.ID%100000]; ok {
			t.Errorf("%s and %s both end their IDs with %05d: an old incident link of either finds neither", other, v.Slug, v.ID%100000)
		}

		suffix[v.ID%100000] = v.Slug
	}

	// One service per provider: an app of a provider in llm.yaml is a name
	// of that service, not a service. Claude Code is the exception with a
	// reason: it is a component of its own on Anthropic's status page, with
	// a state of its own, and so are Codex on OpenAI's and
	// the Grok app on xAI's.
	if len(c.Services) != 200 {
		t.Errorf("services = %d, want 200", len(c.Services))
	}

	perCategory := map[catalog.Category]int{}
	for _, s := range c.Services {
		perCategory[s.Category]++

		if s.Product == "" || s.Short == "" {
			t.Errorf("%s: product and short are required", s.Slug)
		}

		if len(s.Monitors) == 0 {
			t.Errorf("%s: nothing is monitored", s.Slug)
		}
	}

	want := map[catalog.Category]int{
		catalog.CatLLM: 16, catalog.CatGateway: 6, catalog.CatInference: 37, catalog.CatCoding: 18,
		catalog.CatApp: 26, catalog.CatMedia: 26, catalog.CatAgents: 47, catalog.CatInfra: 24,
	}

	for cat, n := range want {
		if perCategory[cat] != n {
			t.Errorf("%s: %d services, want %d", cat, perCategory[cat], n)
		}
	}

	// Every LLM API has one cheap and one flagship model of its own.
	for _, s := range c.Services {
		if s.Category != catalog.CatLLM {
			continue
		}

		tiers := map[string]int{}

		for _, m := range s.Monitors {
			if m.Mode == catalog.ModeInference {
				tiers[m.Tier]++
			}
		}

		if tiers[catalog.TierCheap] != 1 || tiers[catalog.TierFlagship] != 1 {
			t.Errorf("%s: tiers = %v, want one cheap and one flagship", s.Slug, tiers)
		}
	}

	// With only an OpenRouter key, the major providers still have measured
	// rows: one cheap and one flagship model each, routed through OpenRouter.
	via := map[string]map[string]bool{}

	for _, m := range c.Service("openrouter").Monitors {
		if m.Provider == "" {
			continue
		}

		if via[m.Provider] == nil {
			via[m.Provider] = map[string]bool{}
		}

		via[m.Provider][m.Tier] = true
	}

	for _, slug := range []string{"anthropic", "openai", "gemini-api", "mistral", "deepseek", "xai"} {
		if !via[slug][catalog.TierCheap] || !via[slug][catalog.TierFlagship] {
			t.Errorf("openrouter: %s needs a cheap and a flagship model, has %v", slug, via[slug])
		}
	}

	// Key names are fixed by the deployment's environment.
	allowed := map[string]bool{}
	for _, k := range []string{
		"OPENROUTER_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "AZURE_OPENAI_API_KEY",
		"AWS_ACCESS_KEY_ID", "MISTRAL_API_KEY", "GROQ_API_KEY", "DEEPSEEK_API_KEY", "XAI_API_KEY", "COHERE_API_KEY",
		"TOGETHER_API_KEY", "FIREWORKS_API_KEY", "CEREBRAS_API_KEY", "PERPLEXITY_API_KEY", "DASHSCOPE_API_KEY",
		"MOONSHOT_API_KEY", "VERCEL_AI_GATEWAY_KEY", "HF_TOKEN", "REPLICATE_API_TOKEN", "FAL_KEY",
	} {
		allowed[k] = true
	}

	for _, m := range c.Monitors {
		if m.KeyEnv != "" && !allowed[m.KeyEnv] {
			t.Errorf("%s: unexpected key_env %q", m.Service, m.KeyEnv)
		}

		if m.Mode == catalog.ModeLiveness || m.Mode == catalog.ModeInference {
			if m.KeyEnv == "" {
				t.Errorf("%s: %s monitor without a key_env", m.Service, m.Kind)
			}
		}
	}
}
