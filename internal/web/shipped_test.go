package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/sched"
)

// I32: as shipped, the pages say exactly which model calls run. The shipped
// budget pays for one model, Claude Haiku 5.5, at the interval the catalog
// gives it, with its retries; the guard never starts a call to the other
// Anthropic models. Every page that states model calls names that one model
// and that interval, read from the catalog, and nothing more.
func TestI32AsShippedThePagesNameTheOneModelCalledAndItsInterval(t *testing.T) {
	w, _ := seoSiteFrom(t, fixture{shipped: true})
	b := w.Config.Get()
	s := w.Engine.Snapshot().Public()

	var haiku *catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		if m.Service != "anthropic" || m.Mode != catalog.ModeInference {
			continue
		}

		if m.Target == "claude-haiku-5-5" {
			haiku = m

			continue
		}

		if sched.Affordable(m, b.Cost) {
			t.Errorf("the shipped budget pays for %s too: the pages would leave it out", m.Target)
		}
	}

	if haiku == nil {
		t.Fatal("the catalog has no Claude Haiku 5.5 check")
	}

	every, ok := sched.Interval(haiku, b, sched.GuardNormal, false)
	if !ok || every != haiku.Every || every < sched.SparseFrom {
		t.Fatalf("Claude Haiku 5.5 runs every %s (catalog %s): not a sparse check", every, haiku.Every)
	}

	// A day of it, retries and all, fits the shipped budget.
	if day := sched.Ceiling(haiku, b.Cost) * float64(1+len(sched.RetryAfter)); day > b.Cost.Cost.DailyBudgetUSD {
		t.Fatalf("one call and its retries cost up to $%g, over the shipped $%g", day, b.Cost.Cost.DailyBudgetUSD)
	}

	sentence := "We call Anthropic’s " + haiku.Name + " " + Every(haiku.Every) + "."
	cadence := "model calls " + Every(haiku.Every)

	for name, text := range map[string]string{
		"sentence":     w.whatWeDo(s),
		"first answer": homeFAQ(s, b.Cost, w.whatWeDo(s))[0].A,
		"home page":    squeeze(do(t, w.home, in{}).body),
		"methodology":  squeeze(do(t, w.static_("methodology"), in{}).body),
		"llms.txt":     do(t, w.llms, in{}).body,
	} {
		if !strings.Contains(text, sentence) {
			t.Errorf("the %s does not say %q", name, sentence)
		}

		for _, never := range []string{"We call the models of", "model calls every 5 min", "every 5 to 15 min"} {
			if strings.Contains(text, never) {
				t.Errorf("the %s says %q", name, never)
			}
		}
	}

	if got := checksNow(s, b.Cost, "bom"); !strings.Contains(got, cadence) {
		t.Errorf("the line under the hero is %q, not %q", got, cadence)
	}

	meth := squeeze(do(t, w.static_("methodology"), in{}).body)
	if small := "a small model " + Every(haiku.Every); !strings.Contains(meth, small) || strings.Contains(meth, "a flagship model every") {
		t.Errorf("the methodology's schedule does not say only %q", small)
	}

	if n := calledCount(s, b.Cost); n != 1 {
		t.Errorf("%d providers counted as called, not 1", n)
	}
}
