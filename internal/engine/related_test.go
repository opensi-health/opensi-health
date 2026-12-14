package engine

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A related service is one a visitor can check: a service that is coming
// soon (no status source) has nothing to answer with and is never linked. A
// category with fewer than three live services is filled from the others,
// to three and no more.
func TestRelatedLinksOnlyLiveServices(t *testing.T) {
	svc := func(slug string, cat catalog.Category, live bool) *Service {
		v := &Service{Def: &catalog.Service{Slug: slug, Name: slug, Category: cat}}
		if live {
			v.HasO, v.Status = true, status.Operational
		}

		return v
	}

	snap := &Snapshot{Services: []*Service{
		svc("a", "api", true), svc("b", "api", true), svc("soon", "api", false),
		svc("g1", "gateway", true), svc("g2", "gateway", true), svc("g3", "gateway", true), svc("g4", "gateway", true),
		svc("soon2", "gateway", false),
	}}

	(&Engine{}).related(snap)

	slugs := func(v *Service) []string {
		var out []string
		for _, d := range v.Related {
			out = append(out, d.Slug)
		}

		return out
	}

	for _, v := range snap.Services {
		for _, s := range slugs(v) {
			if s == "soon" || s == "soon2" {
				t.Errorf("%s links %q, a service that is coming soon", v.Def.Slug, s)
			}
		}
	}

	// "a" has one live neighbour in its category, so two from elsewhere.
	if got := slugs(snap.Services[0]); len(got) != 3 || got[0] != "b" {
		t.Errorf("a's related = %v, want b first and three in all", got)
	}

	// "g1" has three live neighbours in its category: no filling.
	if got := slugs(snap.Services[3]); len(got) != 3 || got[0] != "g2" || got[2] != "g4" {
		t.Errorf("g1's related = %v, want g2 g3 g4", got)
	}
}
