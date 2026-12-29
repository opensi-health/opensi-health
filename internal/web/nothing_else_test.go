package web

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

func TestNothingElseIsSaidOnlyWhereThereIsNothing(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		change func(*engine.Snapshot, *engine.Service)
		want   bool
	}{
		"a quiet service":  {func(*engine.Snapshot, *engine.Service) {}, true},
		"an open incident": {func(_ *engine.Snapshot, v *engine.Service) { v.Open = &incident.Incident{} }, false},
		"one of another product on its page": {func(s *engine.Snapshot, v *engine.Service) {
			s.Others = []*incident.Incident{{ServiceID: v.Def.ID}}
		}, false},
		"planned work": {func(_ *engine.Snapshot, v *engine.Service) { v.Maintenance = true }, false},
	} {
		v := svc("acme", "Acme", "", catalog.CatApp, status.Operational)
		v.Def.ID = 3
		s := &engine.Snapshot{}

		if c.change(s, v); NothingElse(s, v) != c.want {
			t.Errorf("%s: want %v", name, c.want)
		}
	}
}
