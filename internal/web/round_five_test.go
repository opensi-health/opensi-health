package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A quote that its page left without a full stop is ended here, so that two
// sentences never run together.
func TestAQuoteEndsBeforeTheNextSentence(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{"It failed": "“It failed”.", "It failed.": "“It failed.”", "Why?": "“Why?”"} {
		if got := quoted(in); got != want {
			t.Errorf("quoted(%q) = %q, want %q", in, got, want)
		}
	}
}

// A service we track but have no source for has no family page, and waiting
// does not change that: the answer is a 404 that says why, not a 503.
func TestAPageOfAServiceWithoutASourceDoesNotAskToWait(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	n := 0

	for _, v := range w.Engine.Snapshot().Services {
		if !noSource(v) {
			continue
		}

		n++

		if err := w.unknown(v.Def.Slug); strings.Contains(err.Error(), "Try again") || !strings.Contains(err.Error(), "status source") {
			t.Errorf("%s: %v", v.Def.Slug, err)
		}
	}

	if n == 0 {
		t.Skip("the fixture has no such service")
	}
}

// What an old source shows is told with its month on the service's own page,
// as on the map.
func TestWhatAServiceUsesIsToldWithItsMonth(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	for _, u := range s.Impact() {
		for _, l := range u.Links {
			v := s.Service(l.Service)
			if l.SeenIn == "" || v == nil {
				continue
			}

			found := false
			for _, r := range runsOn(s, v).List {
				found = found || r.Name == u.Name && r.Seen == monthOf(l.SeenIn)
			}

			if !found {
				t.Errorf("%s uses %s: its page does not say that this is of %s", l.Service, u.Name, l.SeenIn)
			}
		}
	}
}

// Where a model is called once a day beside a check of the API server every
// minute, the newest time is not told as that of a real call.
func TestADailyCallIsNotGivenTheTimeOfTheServerCheck(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{shipped: true})
	s := w.Engine.Snapshot()

	r := ReadingOf(s.Catalog(), s.Service("anthropic"), "", w.Now(), false)
	if r.Ours != "" && r.Ours != "that its API server answers, and one small call to Claude Haiku 5.5 every 5 min"+duringProblem(time.Minute) {
		t.Errorf("our checks of anthropic: %q", r.Ours)
	}

	// A page that is not for exactly the service says so beside the answer.
	if got := ReadingOf(s.Catalog(), s.Service("huggingface"), "", w.Now(), false).Covers; !strings.Contains(got, "not the inference API") {
		t.Errorf("huggingface: covers = %q", got)
	}
}

// "Why is it not working?" gives what is reported now before it sends the
// reader to their own key.
func TestWhyNotWorkingNamesTheProblemFirst(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{shipped: true})
	s := w.Engine.Snapshot()

	v := *s.Service("openai")
	v.HasO, v.Official, v.Status, v.Source = true, status.Partial, status.Partial, engine.SourceOfficial

	got := whyNot(&v, v.Def.Name, false)
	if !strings.HasPrefix(got, "OpenAI’s status page reports a problem") || !strings.Contains(got, "If yours is another problem: ") {
		t.Errorf("in trouble: %q", got)
	}

	v.Official, v.Status = status.Operational, status.Operational
	if got := whyNot(&v, v.Def.Name, false); strings.Contains(got, "another problem") {
		t.Errorf("with no problem: %q", got)
	}
}
