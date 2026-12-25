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

// officialOnlyView is a service known from its official page alone, as the
// advice and the answers read it.
func officialOnlyView(def *catalog.Service, st status.Status, title string) *engine.Service {
	v := &engine.Service{Def: def, Status: st, Official: st, Source: engine.SourceOfficial, HasO: true}
	v.OfficialMsg, v.OfficialTitle = title, title

	return v
}

func longEventIn(regions, title string) *incident.Incident {
	return &incident.Incident{
		ID: 77, StartedAt: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
		Detail: incident.Detail{
			Source: incident.SourceOfficial, AlreadyOpen: true, LongRunning: true, LongRegions: regions,
			VendorStarted: time.Date(2026, 3, 1, 12, 51, 0, 0, time.UTC), OfficialTitle: title,
		},
	}
}

const (
	awsTitle  = "Amazon EC2 in us-east-1: Increased Error Rates"
	longTitle = "Amazon EC2 in Bahrain: Connectivity"
)

// A cloud, data or developer platform runs no model a visitor picks: its
// advice, its answer and its error codes never speak of models.
func TestI48APlatformIsAdvisedAsAPlatform(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	c := w.Config.Get().Catalog

	for _, s := range c.Services {
		want := s.Category == catalog.CatInfra || s.Category == catalog.CatAgents || s.Slug == "github"
		v := &engine.Service{Def: s}

		if got := platform(v); got != want {
			t.Errorf("platform(%s) = %v, want %v", s.Slug, got, want)
		}

		if !want {
			continue
		}

		steps := strings.Join(isDownSteps(v, false), " ")
		if !strings.Contains(steps, "401, 403 or 429") || !strings.Contains(steps, "official status page") {
			t.Errorf("%s steps: %s", s.Slug, steps)
		}

		if low := strings.ToLower(steps); strings.Contains(low, "model") || strings.Contains(low, "gateway") || strings.Contains(low, "api key") {
			t.Errorf("%s steps speak of a model API: %s", s.Slug, steps)
		}

		if hasRegion := strings.Contains(steps, "region"); hasRegion != (s.Category != catalog.CatAgents) {
			t.Errorf("%s region advice = %v: %s", s.Slug, hasRegion, steps)
		}

		for _, code := range errorCodes(v) {
			low := strings.ToLower(code.Means + " " + code.Do)
			if strings.Contains(low, "model") || strings.Contains(low, "tokens") || strings.Contains(low, "streaming") {
				t.Errorf("%s error %s: %s %s", s.Slug, code.Code, code.Means, code.Do)
			}
		}
	}

	// A model API keeps the API advice, an app the app one.
	if got := strings.Join(isDownSteps(&engine.Service{Def: c.Service("openai")}, false), " "); !strings.Contains(got, "Try a different model") {
		t.Errorf("openai steps: %s", got)
	}

	if got := strings.Join(isDownSteps(&engine.Service{Def: c.Service("cursor")}, false), " "); !strings.Contains(got, "sign out") {
		t.Errorf("cursor steps: %s", got)
	}

	// The official page's title, which names the region, is in the answer
	// and in the advice.
	v := officialOnlyView(c.Service("aws"), status.Degraded, awsTitle)

	if got := Answer(v, false); got != "Partly: AWS’s status page reports a problem" {
		t.Errorf("answer %q", got)
	}

	want := "It lists “" + awsTitle + "”. We show it as degraded."
	if got := answerDetail(v, now, false); !strings.HasPrefix(got, want) {
		t.Errorf("detail %q", got)
	}

	if got := strings.Join(isDownSteps(v, false), " "); !strings.Contains(got, "“"+awsTitle+"”") {
		t.Errorf("steps do not name the incident: %s", got)
	}

	// A model API's page is quoted the same way.
	o := officialOnlyView(c.Service("openai"), status.Degraded, "Elevated errors")
	if got := answerDetail(o, now, false); !strings.HasPrefix(got, "It lists “Elevated errors”. We show it as degraded.") {
		t.Errorf("openai detail %q", got)
	}
}

// A long-running regional event alone leaves the service working, except in its
// regions, and the answer says both that and the event.
func TestI48ALongRunningEventIsSaidInTheAnswer(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	def := w.Config.Get().Catalog.Service("aws")

	v := officialOnlyView(def, status.Operational, "")
	v.LongRunning, v.LongRunningMsg = longEventIn("Bahrain and UAE", longTitle), longTitle

	if got := Answer(v, false); got != "AWS’s status page reports no problem, except in Bahrain and UAE" {
		t.Errorf("answer %q", got)
	}

	open := "A long-running event is still open: “" + longTitle + "”, since 1 Mar 2026."
	detail := answerDetail(v, now, false)

	if !strings.Contains(detail, open) || !strings.Contains(detail, "reports no other incident.") || strings.Contains(detail, "reports no incidents") {
		t.Errorf("detail %q", detail)
	}

	steps := strings.Join(isDownSteps(v, false), " ")
	if !strings.Contains(steps, "Bahrain and UAE") || !strings.Contains(steps, "“"+longTitle+"”") {
		t.Errorf("steps %q", steps)
	}

	for _, regions := range []string{"", "Bahrain, UAE and 2 more regions"} {
		v.LongRunning = longEventIn(regions, longTitle)
		if got := Answer(v, false); got != "AWS’s status page reports no problem, except in a few regions" {
			t.Errorf("answer for %q: %q", regions, got)
		}
	}

	both := officialOnlyView(def, status.Degraded, awsTitle)
	both.LongRunning, both.LongRunningMsg = longEventIn("Bahrain and UAE", longTitle), longTitle

	if got := answerDetail(both, now, false); !strings.Contains(got, "“"+awsTitle+"”") || !strings.Contains(got, open) {
		t.Errorf("detail with both %q", got)
	}
}

// The pages carry those words: the answer page, its official card, and the
// errors page with its questions read from the same rows as its table.
func TestI48ThePlatformPagesSayIt(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	v := s.Service("aws")
	if v == nil {
		t.Fatal("no aws")
	}

	v.Status, v.Official, v.Source, v.OfficialMsg, v.OfficialTitle = status.Operational, status.Operational, engine.SourceOfficial, "", ""
	v.LongRunning, v.LongRunningMsg = longEventIn("Bahrain and UAE", longTitle), longTitle

	down := squeeze(page(t, w, "/is-aws-down"))
	mustHave(t, "/is-aws-down", down, "AWS’s status page reports no problem, except in Bahrain and UAE", "A long-running event is still open", "Long-running event open")

	if strings.Contains(down, "No open incidents") {
		t.Error("the official card says there are no open incidents")
	}

	for _, slug := range []string{"aws", "github"} {
		body := page(t, w, "/errors/"+slug)
		text := squeeze(body)
		mustHave(t, "/errors/"+slug, text, "the resource named in the request, does not exist or this account cannot see it.", "a quota of the account or region")

		if strings.Contains(text, "model") || strings.Contains(text, "tokens") {
			t.Errorf("/errors/%s speaks of models or tokens", slug)
		}

		if n := strings.Count(body, "a quota of the account or region."); n < 3 { // table, FAQ, structured data
			t.Errorf("/errors/%s says the 429 row %d times", slug, n)
		}
	}
}

// A headline's own "in" is not a place.
func TestI48OnlyTheTitlesPlaceIsARegion(t *testing.T) {
	t.Parallel()

	aws := &catalog.Service{Official: &catalog.OfficialSpec{Format: "awshealth"}}
	gcp := &catalog.Service{Official: &catalog.OfficialSpec{Format: "gcloud"}}

	for _, c := range []struct {
		s     *catalog.Service
		title string
		want  bool
	}{
		{aws, awsTitle, true},
		{aws, "Amazon EC2 in Global: Errors", false},
		{gcp, "Errors in the API (Compute Engine in Iowa (us-central1))", true},
		{gcp, "Slow calls (Compute Engine in Mumbai)", true},
		{gcp, "Errors in the API (Compute Engine)", false},
		{gcp, "Errors in the API", false},
	} {
		if got := namesRegion(c.s, c.title); got != c.want {
			t.Errorf("namesRegion(%q) = %v", c.title, got)
		}
	}
}
