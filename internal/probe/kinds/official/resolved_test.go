package official

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

const summaryOpen = `{"page":{"id":"p","name":"Acme"},"components":[{"name":"Qwen","status":"degraded_performance"}],
"incidents":[{"name":"Service Degradation for Qwen 3.8 Max","status":"investigating","impact":"minor","created_at":"2026-10-04T11:02:40Z"}],
"status":{"indicator":"minor","description":"Minor Service Outage"}}`

const incidentsList = `{"page":{"id":"p"},"incidents":[
{"name":"Service Degradation for Qwen 3.8 Max","status":"resolved","impact":"minor","created_at":"2026-10-04T11:02:40Z","resolved_at":"2026-10-04T11:13:40Z"},
{"name":"Service Degradation for Qwen 3.8 Max","status":"resolved","impact":"minor","created_at":"2026-10-02T14:32:40Z","resolved_at":"2026-10-02T14:33:59Z"},
{"name":"Service Degradation for GLM 5.3 Flash","status":"resolved","impact":"minor","created_at":"2026-10-04T10:16:37Z","resolved_at":"2026-10-03T15:26:00Z"}]}`

// When a provider's page closes an incident, the page's own list says when
// it ended. The reading after the close carries that time, so an incident
// nobody measured ends when the provider says it did.
func TestTheReadingAfterACloseCarriesTheProvidersEndTime(t *testing.T) {
	var phase atomic.Int32 // 0: incident open, 1: closed

	var listHits atomic.Int32

	srv, _ := kittest.Server(t, func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/incidents.json"):
			listHits.Add(1)
			_, _ = w.Write([]byte(incidentsList))
		case phase.Load() == 0:
			_, _ = w.Write([]byte(summaryOpen))
		default:
			_, _ = w.Write([]byte(statuspageOK))
		}
	})

	m := &catalog.Monitor{ID: 9, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL + "/api/v2/summary.json", Format: "incidentio"}
	p := New(kittest.Deps(nil))

	open := p.Probe(context.Background(), m)
	if open.Official == nil || open.Official.IncidentTitle != "Service Degradation for Qwen 3.8 Max" || !open.Official.ResolvedAt.IsZero() {
		t.Fatalf("reading with the incident open = %+v", open.Official)
	}

	if listHits.Load() != 1 {
		t.Fatalf("the incident list was read %d times when the incident appeared, want 1 (its words)", listHits.Load())
	}

	phase.Store(1)

	closed := p.Probe(context.Background(), m)
	if closed.Class != probe.OK || closed.Official == nil {
		t.Fatalf("reading after the close = %+v", closed)
	}

	got := closed.Official
	if got.State != probe.OfficialOperational {
		t.Errorf("state = %q, want operational", got.State)
	}

	// The entry of the same name from two days before is not the one.
	if got.ResolvedTitle != "Service Degradation for Qwen 3.8 Max" || !got.ResolvedStarted.Equal(ts("2026-10-04T11:02:40Z")) || !got.ResolvedAt.Equal(ts("2026-10-04T11:13:40Z")) {
		t.Errorf("resolved = %q from %v to %v", got.ResolvedTitle, got.ResolvedStarted, got.ResolvedAt)
	}

	// The next readings repeat it and do not ask the list again.
	again := p.Probe(context.Background(), m)
	if again.Official == nil || !again.Official.ResolvedAt.Equal(ts("2026-10-04T11:13:40Z")) {
		t.Errorf("the next reading lost the end time: %+v", again.Official)
	}

	if listHits.Load() != 2 {
		t.Errorf("the incident list was read %d times, want 2", listHits.Load())
	}
}

// A provider's list can carry times that cannot be true. An end before its
// own start is not an end time.
func TestAnEndBeforeItsStartIsNotAnEndTime(t *testing.T) {
	_, _, _, ok := resolvedIn([]byte(incidentsList), "Service Degradation for GLM 5.3 Flash", ts("2026-10-04T10:16:37Z"))
	if ok {
		t.Error("an incident resolved a day before it was created gave an end time")
	}

	if _, _, _, ok := resolvedIn([]byte(incidentsList), "No such incident", ts("2026-10-04T11:02:40Z")); ok {
		t.Error("an incident that is not in the list gave an end time")
	}

	if _, _, _, ok := resolvedIn([]byte(`not json`), "x", now); ok {
		t.Error("a document that is not a list gave an end time")
	}
}
