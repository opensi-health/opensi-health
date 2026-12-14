package catalog

import (
	"testing"
	"time"
)

// A provider has more models than a cheap one and a flagship one. A model in
// between is "standard": it is called as often as the cheap model, and it is
// named for what it is.
func TestAModelBetweenCheapAndFlagshipIsStandard(t *testing.T) {
	const y = `
- slug: acme
  name: Acme
  category: llm-api
  intervals: { inference: 24h, flagship: 12h }
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.test/v1
      key_env: ACME_KEY
      models:
        - { id: small, tier: cheap }
        - { id: middle, tier: standard, name: Middle }
        - { id: big, tier: flagship }
`

	c, err := Parse(map[string][]byte{"c.yaml": []byte(y)}, map[string]bool{"llm.openai": true})
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]*Monitor{}
	for _, m := range c.Monitors {
		if m.Mode == ModeInference {
			got[m.Target] = m
		}
	}

	if m := got["middle"]; m == nil || m.Tier != TierStandard || m.Every != 24*time.Hour || m.Name != "Middle" {
		t.Errorf("the standard model = %+v, want tier standard at the cheap model's interval", m)
	}

	if got["small"].Tier != TierCheap || got["big"].Tier != TierFlagship || got["big"].Every != 12*time.Hour {
		t.Errorf("the other tiers moved: small %q, big %q every %v", got["small"].Tier, got["big"].Tier, got["big"].Every)
	}

	if _, err := Parse(map[string][]byte{"c.yaml": []byte(`
- slug: acme
  name: Acme
  category: llm-api
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.test/v1
      key_env: ACME_KEY
      models: [{ id: small, tier: middling }]
`)}, map[string]bool{"llm.openai": true}); err == nil {
		t.Error("an unknown tier was accepted")
	}
}
