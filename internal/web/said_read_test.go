package web

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An answer is "working" only on enough successful calls of ours; otherwise
// it is the page's word, and an unread page is never called fine.
func TestI98AnAnswerSaysNoMoreThanWasRead(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	def := w.Config.Get().Catalog.Service("openai")

	v := officialOnlyView(def, status.Operational, "All good")
	if got := readingClause(v, def.Name); got != "OpenAI’s status page reports no problem" {
		t.Errorf("page only: %q", got)
	}

	v.Official, v.Status, v.Source = status.NoData, status.NoData, engine.SourceNone
	if got := readingClause(v, def.Name); got != "we couldn’t read OpenAI’s status page" {
		t.Errorf("unread: %q", got)
	}

	calls := &engine.Service{Def: def, Status: status.Operational, Measured: status.Operational, Source: engine.SourceMeasured,
		Models: w.Engine.Snapshot().Service("openai").Models}
	calls.HasUptime, calls.Uptime24h = true, 0.99

	if working(calls) {
		t.Error("a failed call, and still working")
	}

	calls.Uptime24h = 1
	if got := readingClause(calls, "OpenAI"); got != "OpenAI is working" {
		t.Errorf("every call succeeded: %q", got)
	}

	calls.HasUptime = false // fewer calls than a figure needs
	if working(calls) {
		t.Error("too few calls, and still working")
	}
}

// Our status words are never put in the provider's mouth.
func TestI108APagesProblemIsQuotedThenNamedByUs(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	def := w.Config.Get().Catalog.Service("openai")

	v := officialOnlyView(def, status.Partial, "Elevated errors.")
	if got, want := v.PageReport(), "OpenAI’s status page reports “Elevated errors”. We show it as a partial outage."; got != want {
		t.Errorf("titled: %q", got)
	}

	v.OfficialTitle, v.OfficialMsg = "", "api: partial outage"
	if got, want := v.OfficialDetail(), "OpenAI’s status page reports a problem. We show it as a partial outage."; got != want {
		t.Errorf("untitled: %q", got)
	}

	// A title a reader made up is not quoted.
	zop := *def
	official := *def.Official
	official.Format = "rhealth"
	zop.Official = &official
	v.Def, v.OfficialTitle = &zop, "Every part is down"

	if got := v.PageReport(); strings.Contains(got, "Every part") {
		t.Errorf("made-up title quoted: %q", got)
	}
}

// A search for what we do not track says so, and suggests no unrelated name.
func TestI99ASearchForWhatWeDoNotTrackSaysSo(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	if exact, matches, _ := matchServices(s, "sora"); exact != nil || len(matches) != 0 {
		names := []string{}
		for _, v := range matches {
			names = append(names, v.Def.Name)
		}

		t.Errorf("sora: exact %v, matches %v", exact, names)
	}

	body, _, _ := call(t, w.tools, nil, "q=sora")
	if !strings.Contains(body, "We don’t track “sora”.") {
		t.Errorf("the directory does not say we don’t track it")
	}

	_, matches, guessed := matchServices(s, "antropic")
	if !guessed || len(matches) != 1 || matches[0].Def.Slug != "anthropic" {
		t.Errorf("antropic: %d matches, guessed %v", len(matches), guessed)
	}
}

// A page that lists more or less than the product says so.
func TestAPageSaysWhatItsStatusPageCovers(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	c := w.Config.Get().Catalog

	if got := c.Service("huggingface").Name; got != "Hugging Face" {
		t.Errorf("name %q", got)
	}

	for _, slug := range []string{"huggingface", "anthropic", "fireworks", "windsurf", "grammarly", "writer",
		"relevance-ai", "vapi", "livekit", "arize", "descript"} {
		body, _, _ := call(t, w.status, map[string]string{"slug": slug}, "")
		if s := c.Service(slug); s.Official.Covers == "" || !strings.Contains(body, strings.ReplaceAll(s.Official.Covers, "’", "’")) {
			t.Errorf("%s: the page does not say what its status page covers", slug)
		}
	}
}

// The history line of a plan is dated while we hold less than the window.
func TestTheHistoryLineSaysSinceWhen(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	features := []string{"Data API history from our first reading, up to 90 days"}

	if got := account.WithHistorySince(features, since, since.AddDate(0, 0, 10)); !slices.Contains(got, "Data API history since 1 Oct 2026, up to 90 days") {
		t.Errorf("young: %q", got)
	}

	if got := account.WithHistorySince(features, since, since.AddDate(1, 0, 0)); !slices.Contains(got, "90 days of history in the data API") {
		t.Errorf("old: %q", got)
	}
}

// The home page, the methodology and the alert pages say what happens.
func TestTheWordsSayWhatHappens(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	home, _, _ := call(t, w.home, nil, "")
	if docs := do(t, w.static_("docs_api"), in{}).body; !strings.Contains(docs, "so your users can see its status:") {
		t.Error("the API page does not say what the badge is for")
	}

	for _, not := range []string{"All systems operational", "What is down right now", "Know before your users do", "updates every minute", "user reports, "} {
		if strings.Contains(home, not) {
			t.Errorf("home says %q", not)
		}
	}

	method, _, _ := call(t, w.static_("methodology"), nil, "")
	page, ours := strings.Index(method, "From a provider’s status page"), strings.Index(method, "From our calls, for a service we call")

	if page < 0 || ours < page {
		t.Errorf("methodology: the page’s mark (%d) comes before our calls (%d)", page, ours)
	}
}

// One model of several, or one called once a day, is named with its interval:
// it is not "real API calls" to the service.
func TestADailyCallIsCalledByItsInterval(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{shipped: true})

	v := *w.Engine.Snapshot().Service("anthropic")

	if got := loneCalls(&v); got != "one small call to Claude Haiku 5.5 every 5 min"+duringProblem(time.Minute) {
		t.Errorf("anthropic: %q", got)
	}

	v.OneModel, v.Models = false, slices.Clone(v.Models)
	if got := loneCalls(&v); got != "" {
		t.Errorf("a service whose models are all called: %q", got)
	}

	for i, m := range v.Models {
		c := *m
		c.Every, v.Models[i] = 24*time.Hour, &c
	}

	if got := loneCalls(&v); got != "one small call to Claude Haiku 5.5 every 24 h" {
		t.Errorf("called once a day: %q", got)
	}
}
