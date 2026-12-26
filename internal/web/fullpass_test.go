package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Somebody who types an error into the search is led to the page that reads
// errors. The name of a service never is.
func TestASearchForAnErrorLeadsToErrorHelp(t *testing.T) {
	for q, want := range map[string]bool{
		"gpt 429": true, "529 overloaded": true, "rate limit reached": true, "HTTP 503": true, "I got a 429.": true, "request timed out": true,
		"overloaded_error": true, "insufficient_quota": true, "rate_limit_exceeded": true, "context_length_exceeded": true, "invalid_api_key": true, "ECONNRESET": true,
		"chatgpt": false, "gpt-5.5": false, "11labs": false, "claude 4.5": false, "llama 3.3 70b": false, "gpt-4096": false, "llama 405b": false, "llama-3.1-405b-instruct": false, "gpt-500": false, "": false,
	} {
		if got := errorLike(q); got != want {
			t.Errorf("%q reads as an error: %v, want %v", q, got, want)
		}
	}

	w, _ := site(t)

	body := do(t, w.tools, in{query: map[string]string{"q": "gpt 429"}}).body
	mustHave(t, "an error", body, `id="error-like"`, `href="/down-or-me">See what it likely means →`)
	mustLack(t, "an error", body, "We don’t track “gpt 429”")
	mustHave(t, "a word alone", do(t, w.tools, in{query: map[string]string{"q": "zzq error tracking"}}).body, `id="error-like"`, "We don’t track")
	mustLack(t, "a name", do(t, w.tools, in{query: map[string]string{"q": "claud"}}).body, `id="error-like"`)

	for _, v := range w.Engine.Snapshot().Public().Services {
		for _, name := range searchNames(v.Def) {
			if errorLike(name) {
				t.Errorf("the service name %q reads as an error message", name)
			}
		}
	}
}

// An incident of a service that is fine again is called one that is ending.
func TestTheHomeLineSaysThatAnIncidentIsEnding(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	over, on := &incident.Incident{ID: 1}, &incident.Incident{ID: 2}
	over.Detail.RecoveringSince = now.Add(-time.Minute)

	for want, incs := range map[string][]*incident.Incident{
		"1 incident just ending": {over}, "2 open incidents": {over, on}, "1 open incident": {on},
	} {
		s := &engine.Snapshot{Incidents: incs}
		s.Totals.Monitored = 1

		n, ending := openBeside(s, nil)
		if got := nowOf(s, Hero{Status: status.Operational}, homeBoard{StillAll: n, Ending: ending}, now).Rest; got != want {
			t.Errorf("the line says %q, want %q", got, want)
		}
	}
}

// The ranking is of APIs we call, so each has its API's name.
func TestTheRankingNamesTheAPI(t *testing.T) {
	w, _ := site(t)

	v := w.Engine.Snapshot().Public().Service("gemini-api")
	if v == nil || v.Def.CallsName() == v.Def.Name {
		t.Fatal("the fixture has no service whose API has a name of its own: the test proves nothing")
	}

	ranking, _, _ := strings.Cut(mainOf(t, do(t, w.fastest, in{}).body), "Measured by us")
	mustHave(t, "the ranking", ranking, ">"+v.Def.CallsName()+"</a>")

	if strings.Contains(ranking, ">"+v.Def.Name+"</a>") {
		t.Errorf("the ranking calls the %s %q", v.Def.CallsName(), v.Def.Name)
	}
}

// Google's page is of the Gemini app. What it posts is never said of the
// Gemini API, which is what stands in a comparison.
func TestAComparisonIsOfWhatWeCall(t *testing.T) {
	v := numbered(1, "gemini-api", status.Partial)
	v.Def.Name = "Gemini app"
	v.Def.Official = &catalog.OfficialSpec{Excludes: &catalog.Excluded{Name: "Gemini API", Slugs: []string{"gemini-api"}, Called: true}}
	v.Measured, v.Official, v.HasO, v.HasM = status.Operational, status.Partial, true, true
	v.Open = &incident.Incident{ID: 1}

	got := compared(v)
	if got.Def.Name != "Gemini API" || got.Status != status.Operational || got.HasO || got.Open != nil {
		t.Errorf("beside another it is %q, %v, official page %v, incident %v", got.Def.Name, got.Status, got.HasO, got.Open)
	}

	// The figures of yesterday's calls are still the API's: no status, then,
	// and never the app's.
	v.Measured = status.NoData
	if got := compared(v); got.Def.Name != "Gemini API" || got.Status != status.NoData {
		t.Errorf("with no fresh call it is %q, %v", got.Def.Name, got.Status)
	}

	// The app's own tile says what our calls reach.
	v.Source, v.Status = engine.SourceMeasured, status.Operational
	if got := sourceLine(v); got != "measured with real calls to the Gemini API" {
		t.Errorf("under the app's name the source reads %q", got)
	}

	// The model we call is the API's too.
	v.Models = []*engine.Model{{Monitor: &catalog.Monitor{ID: 7, Name: "Gemini Flash", Kind: "llm"}, Status: status.Operational}}
	if got := calledModels(&engine.Snapshot{Services: []*engine.Service{v}}, map[*engine.Service]bool{v: true}); len(got) != 1 || got[0] != "Gemini API’s Gemini Flash" {
		t.Errorf("we say that we call %q", got)
	}

	other := numbered(2, "beta", status.Partial)
	if compared(other) != other {
		t.Error("a service whose page is its own is changed")
	}
}

// The whole page, with the app in trouble and the API fine.
func TestTheAppsOutageIsNotTheAPIs(t *testing.T) {
	w, _ := site(t)

	path := map[string]string{"a": "openai", "b": "gemini-api"}
	body := mainOf(t, do(t, w.compare, in{path: path}).body)
	mustHave(t, "the comparison", body, "Gemini API")

	if n := strings.Count(body, "<dt>Incidents in our own checks"); n != 2 {
		t.Errorf("%d of the two sides say that they count our own checks alone", n)
	}

	mustLack(t, "the comparison", body, "Gemini app", "See the days as a list")

	body = do(t, w.alternatives, in{path: map[string]string{"slug": "gemini-api"}}).body
	mustHave(t, "its alternatives", body, "Gemini API alternatives", "Gemini app status")
	mustLack(t, "its alternatives", body, "/og/gemini-api.png")

	// Nor is the app what our own calls are of.
	s := w.Engine.Snapshot().Public()
	_, reached, called := signalsOf(s, callers(s, w.Config.Get().Cost))
	mustHave(t, "our own checks", strings.Join(append(reached, called...), ", "), "Gemini API")
	mustLack(t, "our own checks", strings.Join(append(reached, called...), ", "), "Gemini app")
	mustLack(t, "the ranking", mainOf(t, do(t, w.fastest, in{}).body), "Gemini app")

	v := s.Service("gemini-api")
	if !w.ranked(v) {
		t.Fatal("the fixture does not rank it: the test proves nothing")
	}

	through := *v
	if through.MeasuredVia = "openrouter"; w.ranked(&through) {
		t.Error("figures through a gateway are ranked as the API's own")
	}
}
