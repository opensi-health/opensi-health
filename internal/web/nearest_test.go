package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A search is compared with the names up to the length a name may have, and
// every name we have is well within it.
func TestASearchIsComparedUpToTheLengthOfAName(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, v := range w.Engine.Snapshot().Public().Services {
		for _, name := range searchNames(v.Def) {
			if n := len(plainName(name)); n > nearestMax-2 {
				t.Errorf("%q has %d letters: raise nearestMax", name, n)
			}
		}
	}

	for n, found := range map[int]bool{nearestMax: true, nearestMax + 1: false} {
		v := svc("long", strings.Repeat("a", nearestMax), "", catalog.CatApp, status.Operational)
		s := &engine.Snapshot{Services: []*engine.Service{v}}

		if got := nearest(s, strings.Repeat("a", n-1)+"b"); (got != nil) != found {
			t.Errorf("%d letters: found %v, want %v", n, got != nil, found)
		}
	}
}
