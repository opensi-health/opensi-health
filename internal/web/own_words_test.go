package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// What a page says of a service fits that service, as the site ships.
func TestEachServiceIsSpokenOfAsWhatItIs(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{shipped: true})
	s := w.Engine.Snapshot().Public()

	// A feed names the sources the service has.
	for _, v := range s.Services {
		about := feedAbout(v)

		switch {
		case noSource(v):
			if strings.Contains(about, "official status page and our") || !strings.Contains(about, noSourceWhy(v)) {
				t.Errorf("%s has no source and its feed says %q", v.Def.Slug, about)
			}
		case measuredHow(v) == howNone:
			if strings.Contains(about, "our own") || !strings.Contains(about, v.Def.OfficialOwner()+"’s official status page") {
				t.Errorf("%s: we make no check of it and its feed says %q", v.Def.Slug, about)
			}
		}
	}

	for slug, want := range map[string]string{"minimax": "Model maker", "voyage-ai": "Model maker", "crusoe": "Inference platform", "gemini-api": "App"} {
		v := s.Service(slug)
		if v == nil {
			t.Fatalf("no %s in the catalog", slug)
		}

		if got := tileOf(v, w.Now(), "").Line; !strings.HasPrefix(got, want+" · ") {
			t.Errorf("%s: the row says %q, want %q", slug, got, want)
		}
	}

	// A media tool is not advised to go through a gateway.
	for _, step := range isDownSteps(s.Service("descript"), false) {
		if strings.Contains(step, "gateway") {
			t.Errorf("descript: %q", step)
		}
	}

	// The line under a name does not repeat it.
	if line := squeeze(page(t, w, "/status/inngest")); strings.Contains(line, "service · Inngest ·") {
		t.Error("/status/inngest says the name again as its product")
	}

	if body := squeeze(page(t, w, "/status/minimax")); !strings.Contains(body, "· MiniMax models and API ·") {
		t.Error("/status/minimax lost its product line")
	}

	if body := visible(page(t, w, "/is-picsart-api-down")); !strings.Contains(body, "Picsart’s status page") || strings.Contains(body, "Picsart API’s status page") {
		t.Error("/is-picsart-api-down does not name the page's owner")
	}
}

// One or two services make no ranking: no link, no sitemap line, and a page
// that ranks nothing and asks not to be listed by a search engine.
func TestNoSpeedRankingOfFewProviders(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()
	region := s.Regions[0]
	all := s.Fastest[region]

	for _, n := range []int{1, FastestMin - 1, FastestMin} {
		if len(all) < n {
			t.Fatalf("the fixture ranks %d providers", len(all))
		}

		s.Fastest = map[string][]engine.Fast{region: all[:n]}
		w.cache = map[string]cached{}

		offered := false
		for _, p := range w.pagePaths(s) {
			offered = offered || p == "/fastest-llm-api"
		}

		o := do(t, w.fastest, in{})

		want := n >= FastestMin
		if o.code == 200 && !want && !strings.Contains(o.body, `content="noindex`) {
			t.Errorf("%d services: the page without a ranking is offered to search engines", n)
		}

		if offered != want || strings.Contains(o.body, `lined ranked"`) != want || strings.Contains(page(t, w, "/"), ">Fastest API</a>") != want {
			t.Errorf("%d providers: in the sitemap's list %v, page %d", n, offered, o.code)
		}
	}
}
