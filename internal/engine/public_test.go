package engine

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

func TestPublicHidesWhatHasNoData(t *testing.T) {
	svc := func(slug string, st status.Status, models ...*Model) *Service {
		return &Service{Def: &catalog.Service{Slug: slug}, Status: st, Models: models}
	}

	live := &Model{Slug: "live", Status: status.Operational}
	unkeyed := &Model{Slug: "unkeyed", Status: status.NoData, NotMonitored: true}
	quiet := &Model{Slug: "quiet", Status: status.NoData}
	quiet.HasUptime = true

	history := svc("history", status.NoData)
	history.HasUptime = true

	scarred := svc("scarred", status.NoData)
	scarred.Recent = []*incident.Incident{{}}

	// blank has a status page that has not been read yet: it waits for its
	// first result. (A service with no source at all is another case: it is
	// shown as coming soon. See TestAProviderWithNoSourceIsAlwaysPresent.)
	blank := svc("blank", status.NoData, unkeyed)
	blank.HasO = true

	s := &Snapshot{
		Services: []*Service{
			svc("measured", status.Operational, live, unkeyed, quiet),
			blank,
			svc("down", status.Major),
			history,
			scarred,
		},
		Totals: Totals{Monitored: 4, NoData: 1},
		bySlug: map[string]*Service{},
	}
	for _, v := range s.Services {
		s.bySlug[v.Def.Slug] = v
	}

	p := s.Public()

	var got []string
	for _, v := range p.Services {
		got = append(got, v.Def.Slug)
	}

	if want := []string{"measured", "down", "history", "scarred"}; len(got) != len(want) {
		t.Fatalf("shown services = %v, want %v", got, want)
	}

	if p.Service("blank") != nil {
		t.Error("a service with no data must not be found by slug")
	}

	if p.Totals.NoData != 0 {
		t.Errorf("Totals.NoData = %d, want 0", p.Totals.NoData)
	}

	models := p.Service("measured").Models
	if len(models) != 2 || models[0].Slug != "live" || models[1].Slug != "quiet" {
		t.Errorf("shown models = %v, want live and quiet", models)
	}

	// The full snapshot is what the engine and the data API keep using.
	if len(s.Services) != 5 || len(s.Service("measured").Models) != 3 || s.Service("blank") == nil {
		t.Error("Public changed the snapshot it was built from")
	}

	if p.Public() != p {
		t.Error("the public view of a public view is itself")
	}
}

func TestAServiceAppearsWithItsFirstResult(t *testing.T) {
	// late has a status page that we have not read yet.
	v := &Service{Def: &catalog.Service{Slug: "late"}, Status: status.NoData, HasO: true}
	s := &Snapshot{Services: []*Service{v}, bySlug: map[string]*Service{"late": v}}

	if n := len(s.Public().Services); n != 0 {
		t.Fatalf("before any result: %d services shown, want 0", n)
	}

	v.Status = status.Operational
	next := &Snapshot{Services: []*Service{v}, bySlug: map[string]*Service{"late": v}}

	if n := len(next.Public().Services); n != 1 {
		t.Fatalf("after the first result: %d services shown, want 1", n)
	}
}
