package web

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/sched"
)

// I32: as shipped, the pages say exactly which model calls run. The shipped
// budget pays for one model, Claude Haiku 5.5, at the interval the catalog
// gives it; the limit of one call lets no other
// Anthropic model start. Every page that states model calls names that one
// model and that interval, read from the catalog, and nothing more.
func TestI32AsShippedThePagesNameTheOneModelCalledAndItsInterval(t *testing.T) {
	t.Parallel()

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
	if !ok || every != haiku.Every || every != 5*time.Minute {
		t.Fatalf("Claude Haiku 5.5 runs every %s (catalog %s)", every, haiku.Every)
	}

	sentence := "We call Anthropic’s " + haiku.Name + " " + Every(haiku.Every) + duringProblem(time.Minute) + "."
	cadence := "model calls " + Every(haiku.Every)

	for name, text := range map[string]string{
		"sentence":     w.whatWeDo(s),
		"first answer": commonQuestions(s, b.Cost, w.whatWeDo(s))["methodology"][0].A,
		"methodology":  squeeze(do(t, w.static_("methodology"), in{}).body),
		"llms.txt":     do(t, w.llms, in{}).body,
	} {
		if !strings.Contains(text, sentence) {
			t.Errorf("the %s does not say %q", name, sentence)
		}

		for _, never := range []string{"We call the models of", "every 24 h", "every 5 to 15 min"} {
			if strings.Contains(text, never) {
				t.Errorf("the %s says %q", name, never)
			}
		}
	}

	slug := map[string]string{"slug": "anthropic"}
	for name, text := range map[string]string{
		"status page": squeeze(do(t, w.status, in{path: slug}).body),
		"model page":  squeeze(do(t, w.model, in{path: map[string]string{"slug": "anthropic", "model": "claude-haiku-5-5"}}).body),
	} {
		if !strings.Contains(text, strings.TrimSpace(duringProblem(time.Minute))) {
			t.Errorf("the %s does not say the call is closer during a problem", name)
		}
	}

	// The words are the burst interval of cost.yaml.
	for every, want := range map[time.Duration]string{
		0: "", 30 * time.Second: " (up to every 30 s during a problem)", 2 * time.Minute: " (up to every 2 min during a problem)",
	} {
		if got := duringProblem(every); got != want {
			t.Errorf("closer calls every %v: %q", every, got)
		}
	}

	if got := checksNow(s, b.Cost, "bom"); !strings.Contains(got, cadence+duringProblem(time.Minute)) {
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

// I167: one model of several speaks for itself. As shipped no page says that
// Claude or Anthropic is working, or how long it was up, on the word of our
// calls to one model; the pages of the service and of the model say what a
// call is.
func TestI167OneModelIsNotTheWholeOfClaude(t *testing.T) {
	t.Parallel()

	w, _ := seoSiteFrom(t, fixture{shipped: true})

	for path, says := range map[string][]string{
		"/status/anthropic":                  {"This is the only Anthropic model we call. Each call is one small request from one server", "API endpoint answered"},
		"/is-claude-down":                    {"Anthropic’s status page reports no problem", "one small call to Claude Haiku 5.5 every 5 min"},
		"/status/anthropic/claude-haiku-5-5": {"Each call is one small request from one server. One failed or slow call alone does not change the status."},
		"/methodology": {
			"Every call comes from one server, in Mumbai", "our calls speak for that model and not for the provider", "it takes 2 slow calls to show Degraded",
			"We do so only while the day’s budget also covers the regular calls that are left.",
		},
	} {
		text := squeeze(html.UnescapeString(fetch(t, w, path).body))
		mustHave(t, path, text, says...)
		mustLack(t, path, text, "Claude is working", "Anthropic is working", "the Claude API is working", "Our real calls to", "model calls every 24 h", "one call every 24 h")
	}
}
