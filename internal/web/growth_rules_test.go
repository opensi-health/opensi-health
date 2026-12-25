package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// A page with no status is not offered to a search engine: it has nothing to
// answer with. It still answers a visitor, and says "coming soon".
func TestAComingSoonPageAnswersAndIsNotOfferedToSearch(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()

	listed := map[string]bool{}
	for _, p := range w.SitemapPaths(s) {
		listed[p] = true
	}

	soon := 0

	for _, v := range s.Services {
		paths := []string{"/status/" + v.Def.Slug, "/is-" + v.Def.Slug + "-down"}
		for _, n := range v.Def.Also {
			paths = append(paths, "/is-"+n.Slug+"-down")
		}

		for _, path := range paths {
			res := fetch(t, w, path)
			hidden := strings.Contains(res.body, `name="robots" content="noindex"`)

			if !present(v) {
				continue
			}

			if res.code != 200 {
				t.Errorf("%s answers %d, want 200", path, res.code)
			}

			// "/is-{slug}-down" under a service's own slug is answered by its
			// status page, which is its canonical (index_rules.go).
			repeats := path == "/is-"+v.Def.Slug+"-down" || !statusIndexed(s, v)

			if want := noSource(v); hidden && !want && !repeats || !hidden && want || listed[path] != (!want && !repeats) {
				t.Errorf("%s: coming soon %t, noindex %t, in the sitemap %t", path, want, hidden, listed[path])
			}
		}

		if noSource(v) {
			soon++
		}
	}

	if soon == 0 {
		t.Fatal("the fixture has no service that is coming soon: the test proves nothing")
	}
}

// While this instance calls no provider, no page says that it does.
func TestNoPageClaimsCallsThatDoNotRun(t *testing.T) {
	t.Parallel()

	w, _ := seoSiteFrom(t, fixture{real: true})

	if n := calledCount(w.Engine.Snapshot().Public(), w.Config.Get().Cost); n == 0 {
		t.Fatal("the fixture calls no provider: the first half proves nothing")
	}

	today := func(s *engine.Snapshot) string {
		return commonQuestions(s, w.Config.Get().Cost, w.whatWeDo(s))["methodology"][0].A
	}

	calling := w.Engine.Snapshot().Public()
	if got := today(calling); !strings.Contains(got, w.whatWeDo(calling)) || !strings.Contains(got, "tiny real request") {
		t.Errorf("with calls: %q", got)
	}

	none := &engine.Snapshot{}
	if got := today(none); !strings.Contains(got, "We don’t run model calls yet.") || strings.Contains(got, "tiny real request") {
		t.Errorf("with no calls: %q", got)
	}

	for _, path := range []string{"/", "/about", "/methodology", "/llms.txt"} {
		body := fetch(t, w, path).body
		for _, claim := range []string{"Independent measurements", "quality, measured with real calls", "to each model on a schedule", "built on our own measurements", "We make small real calls"} {
			if strings.Contains(body, claim) {
				t.Errorf("%s says %q whatever this instance does", path, claim)
			}
		}
	}
}
