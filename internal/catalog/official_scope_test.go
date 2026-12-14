package catalog

import "testing"

// The catalog says which pages need I20's allow-list and I21's per-model
// rule, and the official monitor carries both to the prober.
func TestI20AndI21TheEmbeddedCatalogScopesItsPages(t *testing.T) {
	c := embedded(t)

	official := func(slug string) *Monitor {
		for _, m := range c.Service(slug).Monitors {
			if m.Mode == ModeOfficial {
				return m
			}
		}

		t.Fatalf("%s has no official monitor", slug)

		return nil
	}

	if m := official("anthropic"); len(m.Components) != 2 || m.Components[0] != "Claude API (api.anthropic.com)" || m.Components[1] != "claude.ai" {
		t.Errorf("anthropic counts components %q, want the Claude API and claude.ai", m.Components)
	}

	if m := official("claude-code"); len(m.Components) != 0 || m.Target != "https://status.claude.com/api/v2/summary.json#component=Claude%20Code" {
		t.Errorf("claude-code reads %s with %q; want its one component, from the URL", m.Target, m.Components)
	}

	if m := official("fireworks"); !m.PerModel {
		t.Error("fireworks files an incident per model and is not flagged")
	}

	if m := official("openai"); m.PerModel || len(m.Components) != 0 {
		t.Errorf("openai = %+v; a page is read whole unless the catalog says otherwise", m)
	}

	if m := official("openrouter"); !m.PerRoute {
		t.Error("openrouter files an incident per upstream route and is not flagged per_route_incidents")
	}
}
