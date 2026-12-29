package drift

import (
	"sort"
	"testing"
	"testing/fstest"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
)

// A model that is checked once a day still gets the eval set: the set runs
// on its own cadence. A model whose checks are switched off gets nothing.
func TestTheEvalSetRunsForADailyModelAndNotForOneThatIsOff(t *testing.T) {
	const cat = `
- slug: daily
  name: Daily
  category: llm-api
  intervals: { inference: 24h }
  monitors:
    - kind: llm.openai
      base_url: https://api.daily.test/v1
      key_env: DAILY_KEY
      models: [{ id: small, tier: cheap }]
- slug: often
  name: Often
  category: llm-api
  monitors:
    - kind: llm.openai
      base_url: https://api.often.test/v1
      key_env: OFTEN_KEY
      models: [{ id: small, tier: cheap }]
`

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(costYAML)}, "catalog/c.yaml": {Data: []byte(cat)},
	}, Kinds: map[string]bool{"llm.openai": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	env := func(string) string { return "k" }

	names := func() []string {
		var got []string
		for _, m := range Due(b, nil, env, now) {
			got = append(got, m.Service)
		}

		sort.Strings(got)

		return got
	}

	if got := names(); len(got) != 2 || got[0] != "daily" || got[1] != "often" {
		t.Errorf("due for the eval set = %v, want [daily often]", got)
	}

	// Switched off: no call of any kind.
	for _, m := range b.Catalog.Monitors {
		if m.Service == "daily" {
			m.Every = catalog.Off
		}
	}

	if got := names(); len(got) != 1 || got[0] != "often" {
		t.Errorf("due for the eval set with daily switched off = %v, want [often]", got)
	}
}

// The weekly evaluation asks for longer answers than a check. As shipped the
// budget would hold one of the cheapest model, and the limit of one call is what
// keeps it from starting, whatever keys are set.
func TestI167NoEvaluationRunsAsShipped(t *testing.T) {
	h, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: map[string]bool{
		"llm.openai": true, "llm.anthropic": true, "llm.gemini": true, "llm.bedrock": true, "official": true, "http": true,
	}})
	if err != nil {
		t.Fatal(err)
	}

	b, now := h.Get(), time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	env := func(string) string { return "k" }

	if due, offered := Due(b, nil, env, now), Services(b, env); len(due) != 0 || len(offered) != 0 {
		t.Errorf("%d evaluations due, %d services offered", len(due), len(offered))
	}

	// The test sees one that is let through.
	b.Cost.Cost.MaxCallUSD = 0
	if len(Due(b, nil, env, now)) == 0 {
		t.Error("nothing is due without the limit either")
	}
}
