package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// As the site ships: most services are known from their status page alone. A
// title promises an uptime figure only where there is one, and no description
// is cut in the middle of a phrase.
func TestTitlesAndDescriptionsPromiseWhatThePagesHold(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{shipped: true})
	s := w.Engine.Snapshot().Public()
	paths, read := w.pagePaths(s), 0

	for _, p := range paths {
		if !strings.HasPrefix(p, "/status/") && !strings.HasPrefix(p, "/outages/") && !strings.HasPrefix(p, "/is-") {
			continue
		}

		body := page(t, w, p)
		title, desc := meta(body, `<title>([^<]*)</title>`), meta(body, `<meta name="description" content="([^"]*)"`)

		if strings.HasSuffix(desc, "…") {
			t.Errorf("%s: the description is cut: %q", p, desc)
		}

		slug, own := strings.CutPrefix(p, "/status/")
		if v := s.Service(slug); own && v != nil && !v.HasUptime && !v.Has90d && !reachOnly(v) {
			read++

			if strings.Contains(title, "uptime") {
				t.Errorf("%s has no uptime figure and the title %q", p, title)
			}
		}
	}

	if read == 0 {
		t.Fatal("no status page without a figure: the test proves nothing")
	}

	if body := page(t, w, "/contribute"); !strings.Contains(body, "we measure only the providers") || !strings.Contains(body, ">Gemini API</a>") {
		t.Error("/contribute does not say what we call, or asks for a key for an app")
	}

	// With no budget no call is made, and the page says so.
	w, _ = siteFrom(t, fixture{shipped: true})
	w.Config.Get().Cost.Cost.DailyBudgetUSD = 0

	if body := page(t, w, "/contribute"); strings.Contains(body, "we measure only the providers") || !strings.Contains(body, "we don’t call any yet") {
		t.Error("/contribute speaks of calls we do not make")
	}
}

// A family with no page is not offered to a search engine, and says what it
// waits for.
func TestAnEmptyHubIsNotIndexed(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{shipped: true})
	s, empty := w.Engine.Snapshot().Public(), 0

	for _, h := range hubs {
		body := do(t, w.hubPage(h), in{}).body
		none := len(w.hubLinks(s, h)) == 0

		if has := regexp.MustCompile(`<meta name="robots" content="[^"]*noindex`).MatchString(body); has != none {
			t.Errorf("%s: noindex %v, empty %v", h.Path, has, none)
		}

		if none {
			empty++

			if h.Calls && !strings.Contains(body, "this needs our own model calls") {
				t.Errorf("%s does not say what it waits for", h.Path)
			}
		}
	}

	if empty == 0 {
		t.Fatal("no empty hub: the test proves nothing")
	}
}

// The time of a check of ours is never the time the status page was read.
func TestTheLastCheckIsOurOwn(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{})
	pages, both := 0, 0

	for _, v := range w.Engine.Snapshot().Services {
		if v.Measured == status.NoData {
			if !v.MeasuredAt.IsZero() {
				t.Errorf("%s has no result of ours and a time for it", v.Def.Slug)
			}

			pages++

			continue
		}

		if v.MeasuredAt.IsZero() || v.MeasuredAt.After(v.LastCheck) {
			t.Errorf("%s: our check at %v, the newest reading at %v", v.Def.Slug, v.MeasuredAt, v.LastCheck)
		}

		if v.Source == engine.SourceMeasured && !readAt(v).Equal(v.MeasuredAt) {
			t.Errorf("%s: the page gives %v for our check of %v", v.Def.Slug, readAt(v), v.MeasuredAt)
		}

		both++
	}

	if pages == 0 || both == 0 {
		t.Fatal("the fixture needs services with and without a result of ours")
	}
}
