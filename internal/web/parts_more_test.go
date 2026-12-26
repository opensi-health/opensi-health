package web

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/incident"
)

// Names past the limit are counted, not dropped in silence.
func TestThePartsNotNamedAreCounted(t *testing.T) {
	inc := &incident.Incident{Detail: incident.Detail{Parts: []string{"API", "Web"}, MoreParts: 3}}

	if got := affectedParts(inc); got != "API, Web and 3 more" {
		t.Errorf("affected = %q", got)
	}
}
