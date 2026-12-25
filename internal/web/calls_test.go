package web

import (
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// noCrowd is cost with user reports switched off.
func noCrowd(cost *config.Cost) *config.Cost {
	c := *cost
	c.Flags.Crowd = false

	return &c
}

// callingSite is site with calls of ours that really run (fixture.real).
func callingSite(t *testing.T) (*Web, time.Time) {
	t.Helper()

	return siteFrom(t, fixture{real: true})
}

// I29: a page says that model calls run only while they do. The latest
// results of the models it names come from calls that really ran, not from
// the simulator, and the daily budget holds a whole day of those calls at the
// interval the page states. The scheduler stops a call that does not fit, so
// with the shipped budget "every 5 to 15 min" would be false.
func TestI29APageSaysModelCallsRunOnlyWhileTheyDo(t *testing.T) {
	t.Parallel()

	w, _ := seoSiteFrom(t, fixture{real: true})
	s := w.Engine.Snapshot().Public()
	b := w.Config.Get()

	type said struct{ today, cadence, faq, llms, home, methodology string }

	read := func() said {
		forget(w)

		return said{
			today:       w.whatWeDo(s),
			cadence:     checksNow(s, b.Cost, "bom"),
			faq:         commonQuestions(s, b.Cost, w.whatWeDo(s))["methodology"][0].A,
			llms:        do(t, w.llms, in{}).body,
			home:        squeeze(do(t, w.home, in{}).body),
			methodology: squeeze(do(t, w.static_("methodology"), in{}).body),
		}
	}

	// Real calls, and a budget that holds a day of them: the pages say so.
	on := read()
	for name, ok := range map[string]bool{
		"sentence": strings.Contains(on.today, " We call the models of "), "line under the hero": strings.Contains(on.cadence, "model calls every"),
		"first answer": strings.Contains(on.faq, "tiny real request"),
		"llms.txt":     strings.Contains(on.llms, "uptime, time to first token"),
		"methodology":  strings.Contains(on.methodology, " We call the models of "),
	} {
		if !ok {
			t.Errorf("with real calls that the budget holds, the %s does not say that models are called", name)
		}
	}

	// The same calls on the shipped budget: it holds one small call a day,
	// not a day at these intervals. No page says that models are called.
	shipped, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	b.Cost.Cost.DailyBudgetUSD = shipped.Get().Cost.Cost.DailyBudgetUSD
	if budgetHolds(s, b.Cost) {
		t.Fatalf("the shipped budget of $%v holds a day of every model at its interval: the test proves nothing", b.Cost.Cost.DailyBudgetUSD)
	}

	// The home page names no call and no check of a service, whether they run
	// or not.
	for _, claim := range []string{"Measured, not reported", "call the models", "We check", "API reachability"} {
		if strings.Contains(on.home, claim) {
			t.Errorf("the home page says %q", claim)
		}
	}

	none := func(why string, got said) {
		t.Helper()

		if !strings.HasSuffix(got.today, " We don’t run model calls yet.") {
			t.Errorf("%s: the sentence is %q", why, got.today)
		}

		for name, text := range map[string]string{"line under the hero": got.cadence, "first answer": got.faq, "home page": got.home, "methodology": got.methodology, "llms.txt": got.llms} {
			for _, claim := range []string{"We call the models of", "model calls every", "tiny real request"} {
				if strings.Contains(text, claim) {
					t.Errorf("%s: the %s says %q", why, name, claim)
				}
			}
		}

		// Time to first token is a figure of model calls: /llms.txt offers
		// it only while they run, and the methodology files the model
		// schedule under "Planned".
		if strings.Contains(got.llms, "uptime, time to first token") {
			t.Errorf("%s: /llms.txt offers time to first token", why)
		}

		small := "a small model is called " + Every(b.Cost.Active().Inference.D())
		if at, plan := strings.Index(got.methodology, small), strings.Index(got.methodology, "Planned"); plan < 0 || at < plan || !strings.Contains(got.methodology, "No model calls run today.") {
			t.Errorf("%s: the methodology does not put the model schedule under Planned", why)
		}

		if n := calledCount(s, b.Cost); n != 0 {
			t.Errorf("%s: %d providers counted as called", why, n)
		}
	}

	none("the shipped budget", read())

	// A budget of 0 makes no call at all.
	b.Cost.Cost.DailyBudgetUSD = 0
	none("a budget of 0", read())

	// Sample data is not a call, whatever the budget.
	b.Cost.Cost.DailyBudgetUSD = 1e6
	sample := *s
	sample.Services = nil

	for _, v := range s.Services {
		c := *v
		c.Models = nil

		for _, m := range v.Models {
			mc := *m
			mc.Sample = true
			c.Models = append(c.Models, &mc)
		}

		sample.Services = append(sample.Services, &c)
	}

	if got := todayLine(&sample, b.Cost); !strings.HasSuffix(got, " We don’t run model calls yet.") {
		t.Errorf("with sample data only the sentence is %q", got)
	}

	if got := checksNow(&sample, b.Cost, "bom"); strings.Contains(got, "model calls") {
		t.Errorf("with sample data only the line under the hero is %q", got)
	}

	// The shipped budget does hold Claude Haiku 5.5 once a day, the interval
	// the catalog gives it: a page may say that (I32).
	var haiku *catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		if m.Mode == catalog.ModeInference && m.Target == "claude-haiku-5-5" {
			haiku = m
		}
	}

	if haiku == nil {
		t.Fatal("the catalog has no Claude Haiku 5.5 check")
	}

	b.Cost.Cost.DailyBudgetUSD = shipped.Get().Cost.Cost.DailyBudgetUSD
	daily := &engine.Snapshot{Services: []*engine.Service{svc("anthropic", "Anthropic", "Claude API", catalog.CatLLM, status.Operational)}}
	daily.Services[0].Measured = status.Operational
	daily.Services[0].Models = []*engine.Model{{Monitor: haiku, Status: status.Operational}}

	if got := todayLine(daily, b.Cost); !strings.HasSuffix(got, " We call Anthropic’s Claude Haiku 5.5 every 24 h.") {
		t.Errorf("with one small call a day on the shipped budget the sentence is %q", got)
	}
}
