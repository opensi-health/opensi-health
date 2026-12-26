package web

import (
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// A page says noindex, or names another page as its canonical, exactly when
// the sitemap leaves it out.
func TestAPageAndTheSitemapAgreeOnWhetherItIsOffered(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := w.Engine.Snapshot().Public()
	listed := w.SitemapPaths(s)
	in, out := map[string]int{}, map[string]int{}

	for _, path := range w.pagePaths(s) {
		res := fetch(t, w, path)
		self := strings.Contains(res.body, `<link rel="canonical" href="https://opensi.health`+path+`">`)
		offered := self && !strings.Contains(res.body, `name="robots" content="noindex"`)
		family := strings.Split(path, "/")[1]

		if has := slices.Contains(listed, path); res.code != 200 || offered != has {
			t.Errorf("%s: %d, offered %t, in the sitemap %t", path, res.code, offered, has)
		}

		if strings.HasPrefix(family, "is-") {
			family = "is-down"
		}

		if offered {
			in[family]++
		} else {
			out[family]++
		}
	}

	for _, family := range []string{"is-down", "errors", "outages"} {
		if in[family] == 0 || out[family] == 0 {
			t.Errorf("%s: %d in and %d out: the fixture does not show both", family, in[family], out[family])
		}
	}

	if body := visible(fetch(t, w, "/status/openai").body); !strings.Contains(body, "Is OpenAI down right now?") {
		t.Error("the status page does not answer the question of the pages that name it as their canonical")
	}
}

// A service added after v0.1.9 is offered by a fact: an incident, a figure of
// ours or a quoted source. One of v0.1.9 stays.
func TestAnAddedServiceIsOfferedOnlyWithAFactOfItsOwn(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	s := *w.Engine.Snapshot().Public()

	def := *s.Service("vercel").Def
	def.ID, def.Slug = 99999, "added-later"
	bare, measured := engine.Service{Def: &def}, engine.Service{Def: &def}
	measured.HasUptime = true

	for name, tc := range map[string]struct {
		v    *engine.Service
		incs []*incident.Incident
		want bool
	}{
		"nothing":     {&bare, nil, false},
		"an incident": {&bare, []*incident.Incident{{ID: 1, ServiceID: def.ID}}, true},
		"a figure":    {&measured, nil, true},
		"of v0.1.9":   {&engine.Service{Def: s.Service("openai").Def}, nil, true},
	} {
		s.Incidents = tc.incs
		if got := statusIndexed(&s, tc.v); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}

	c := w.Config.Get().Catalog

	for _, list := range []map[string]bool{indexedFromStart, errorPagesKept} {
		for slug := range list {
			if d := c.Service(slug); d == nil || d.Slug != slug {
				t.Errorf("%s is not a service of the catalog", slug)
			}
		}
	}
}

// What a cloud affects is offered once a company's notice names it as the
// cause, and stays so when that incident ends.
func TestAnAffectedByPageIsOfferedByANamedCause(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{})
	s := *w.Engine.Snapshot().Public()
	aws, _ := s.ImpactOf("aws")

	// The catalog quotes a past notice naming AWS, which offers the page by
	// itself (TestI94APageThatQuotesAPastNoticeIsOfferedToSearch).
	s.Catalog().Past = nil

	for name, tc := range map[string]struct {
		cause *incident.Cause
		want  bool
	}{
		"no cause":    {nil, false},
		"named":       {&incident.Cause{Upstream: "aws"}, true},
		"hidden":      {&incident.Cause{Upstream: "aws", Hidden: true}, false},
		"another one": {&incident.Cause{Upstream: "azure"}, false},
	} {
		s.Incidents = []*incident.Incident{{ID: 1, StartedAt: w.Now().Add(-48 * 3600e9), ResolvedAt: w.Now().Add(-47 * 3600e9), Detail: incident.Detail{Cause: tc.cause}}}
		if got := affectedIndexed(&s, aws); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}
