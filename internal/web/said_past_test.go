package web

import (
	"slices"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// I94: a provider's page that quotes a company's notice of a past outage is
// offered to search engines. The page, the sitemap and what the page shows
// agree, for every provider of the shipped catalog.
func TestI94APageThatQuotesAPastNoticeIsOfferedToSearch(t *testing.T) {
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

		if got := w.lastChanges(s, []string{path})[path]; got != builtAt().UTC().Format(time.RFC3339) {
			t.Errorf("%s lastmod %q", u.Slug, got)
		}
	}

	t.Log("offered for a past notice:", offered)

	if len(offered) == 0 {
		t.Error("no page is offered for a past notice")
	}
}

// The page hides the past notices while a service names the provider or it is
// in trouble, and is then offered only for a cause we recorded.
func TestI94APageThatHidesItsPastNoticesIsNotOfferedForThem(t *testing.T) {
	w, _ := siteFrom(t, fixture{})
	s := *w.Engine.Snapshot().Public()
	s.Incidents = nil

	aws, _ := s.ImpactOf("aws")
	if !affectedIndexed(&s, aws) {
		t.Fatal("aws quotes a past notice and is not offered")
	}

	troubled := aws
	troubled.IncidentID = 7

	named := aws
	named.Links = append([]engine.ImpactLink{}, aws.Links...)
	named.Links[0].Claim = engine.ClaimNamed

	for name, u := range map[string]engine.Upstream{"in trouble": troubled, "named": named} {
		if affectedIndexed(&s, u) {
			t.Errorf("%s: offered", name)
		}
	}

	s.Incidents = []*incident.Incident{{ID: 1, Detail: incident.Detail{Cause: &incident.Cause{Upstream: "aws"}}}}
	if !affectedIndexed(&s, troubled) {
		t.Error("a recorded cause no longer offers the page")
	}
}
