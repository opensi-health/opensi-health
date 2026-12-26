package web

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The end of an incident can be our own reading because the page gave none,
// or because the one it gave was not taken. The page says only what is true of
// both (I36).
func TestI36OurOwnEndSaysNothingOfWhatThePageGave(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	id := w.Config.Get().Catalog.Service("aws").ID

	w.Engine.LoadIncidents([]incident.Incident{{
		ID: 4242, ServiceID: id, Service: "aws", ServiceName: "AWS", Severity: status.Degraded,
		StartedAt: now.Add(-time.Hour), ResolvedAt: now.Add(-30 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, DurationSource: incident.DurationRead},
	}})
	w.Engine.Build(now)

	body, code, _ := call(t, w.incident, map[string]string{"id": strconv.Itoa(4242)}, "")
	mustHave(t, "the incident page", pageText(t, body, code), "Start and end are our own readings.")
	if strings.Contains(body, "found no end time") {
		t.Error("the incident page says why the end is ours")
	}
}
