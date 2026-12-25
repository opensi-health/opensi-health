package web

import (
	"slices"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// I94: a provider's page that quotes a company's notice of a past outage is
// offered to search engines. The page, the sitemap and what the page shows
// agree, for every provider of the shipped catalog.
func TestI94APageThatQuotesAPastNoticeIsOfferedToSearch(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{})
	s := w.Engine.Snapshot().Public()
	paths := w.SitemapPaths(s)

	var offered []string

	for _, u := range s.Impact() {
		p, ok := ImpactPageOf(s, u.Slug, w.Now())
		if !ok {
			t.Fatalf("no page for %s", u.Slug)
		}

		want := len(p.Past) > 0 && listedLinks(u) >= impactMin
		path := "/affected-by/" + u.Slug

		if got := slices.Contains(paths, path); got != want {
			t.Errorf("%s in the sitemap: %t, want %t", u.Slug, got, want)
		}

		if !want {
			continue
		}

		offered = append(offered, u.Slug)

		mustLack(t, u.Slug, affected(t, w, u.Slug).body, `name="robots" content="noindex"`)

		// The day the quoted words were last checked, or now when the clock
		// here is behind it.
		s := *s
		s.Incidents = nil

		if got := w.lastChanges(&s, []string{path})[path]; got != min(pastChecked, w.Now().UTC().Format(time.RFC3339)) {
			t.Errorf("%s lastmod %q", u.Slug, got)
		}
	}

	t.Log("offered for a past notice:", offered)

	if len(offered) == 0 {
		t.Error("no page is offered for a past notice")
	}
}

// The rule does not turn on the minute: while the provider is in trouble, or a
// service names it, the page hides its past notices and is still offered, with
// the same last change.
func TestI94ATroubledProvidersPageStaysOffered(t *testing.T) {
	t.Parallel()

	for name, trouble := range map[string]func(u *engine.Upstream){
		"in trouble": func(u *engine.Upstream) { u.IncidentID = 7 },
		"named":      func(u *engine.Upstream) { u.Links[0].Claim = engine.ClaimNamed },
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := siteFrom(t, fixture{})
			s := w.Engine.Snapshot().Public()
			s.Incidents = nil

			const path = "/affected-by/aws"

			before := w.lastChanges(s, []string{path})[path]

			for i := range s.Impact() {
				if u := &s.Impact()[i]; u.Slug == "aws" {
					trouble(u)
				}
			}

			p, _ := ImpactPageOf(s, "aws", w.Now())
			if len(p.Past) != 0 {
				t.Fatal("the page still shows its past notices")
			}

			aws, _ := s.ImpactOf("aws")
			if !affectedIndexed(s, aws) || !slices.Contains(w.SitemapPaths(s), path) {
				t.Error("the page is no longer offered")
			}

			if got := w.lastChanges(s, []string{path})[path]; got != before {
				t.Errorf("lastmod moved from %s to %s", before, got)
			}
		})
	}
}

// pastChecked is the day the shipped catalog's past notices were last checked.
const pastChecked = "2026-12-22T00:00:00Z"

// A new build or a restart changes no past notice: the last change stays.
func TestI94ARestartDoesNotMoveTheLastChangeOfAPastNotice(t *testing.T) {
	// Not in parallel: it sets when the program was built.
	w, _ := siteFrom(t, fixture{})
	s := *w.Engine.Snapshot().Public()
	s.Incidents = nil

	const path = "/affected-by/aws"

	real := builtAt()
	defer func() { built = real }()

	w.Now = func() time.Time { return time.Date(2027, 1, 9, 0, 0, 0, 0, time.UTC) }

	for _, at := range []time.Time{real, time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC)} {
		built = at

		if got := w.lastChanges(&s, []string{path})[path]; got != pastChecked {
			t.Errorf("built %s: lastmod %s", at, got)
		}
	}

	w.Now = func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }

	if got := w.lastChanges(&s, []string{path})[path]; got != "2026-12-01T00:00:00Z" {
		t.Errorf("a date ahead of the clock: lastmod %s", got)
	}
}
