package web

import (
	"strings"
	"testing"
)

// I29, I32: while the daily budget does not hold a day of the calls, no page
// says how often a model is called.
func TestI32NoIntervalIsSaidWhileTheBudgetDoesNotHoldTheCalls(t *testing.T) {
	t.Parallel()

	w, _ := seoSiteFrom(t, fixture{shipped: true})
	cost := w.Config.Get().Cost
	old := cost.Cost.DailyBudgetUSD
	cost.Cost.DailyBudgetUSD = 0

	defer func() { cost.Cost.DailyBudgetUSD = old }()

	s := w.Engine.Build(w.Engine.Snapshot().At)
	v := s.Public().Service("anthropic")

	if got := callsPhrase(v); got != "" {
		t.Errorf("says %q", got)
	}

	if got := sourceLine(v) + checkedBy(v); strings.Contains(got, "every 24 h") {
		t.Errorf("says %q", got)
	}
}
