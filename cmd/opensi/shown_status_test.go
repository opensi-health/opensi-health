package main

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The overview counts a service by the status its page shows. One known from
// our own calls alone has a status too, and is not "with no data".
func TestShownStatusIsTheOneOnTheServicesPage(t *testing.T) {
	s := &engine.Snapshot{Services: []*engine.Service{
		{Def: &catalog.Service{ID: 1}, Status: status.Degraded, Official: status.NoData},
		{Def: &catalog.Service{ID: 2}, Status: status.Major, HasO: true, Official: status.Operational},
		{Def: &catalog.Service{ID: 3}, Status: status.NoData, HasO: true, Official: status.NoData},
		{Def: &catalog.Service{ID: 4}, Status: status.NoData},
	}}

	for id, want := range map[uint32]struct {
		st status.Status
		ok bool
	}{1: {status.Degraded, true}, 2: {status.Major, true}, 3: {status.NoData, true}, 4: {status.NoData, false}, 9: {status.NoData, false}} {
		if st, ok := shownStatus(s, id); st != want.st || ok != want.ok {
			t.Errorf("service %d: %v, %v, want %v, %v", id, st, ok, want.st, want.ok)
		}
	}
}
