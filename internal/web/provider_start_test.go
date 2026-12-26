package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// An incident read from the provider's page is shown from the provider's
// start, with when we first read it beside it; two side by side are one time
// in a total.
func TestI101AProvidersStartIsShownWithOurFirstReading(t *testing.T) {
	t.Parallel()

	read := time.Date(2026, 10, 4, 15, 30, 0, 0, time.UTC)
	inc := &incident.Incident{StartedAt: read, ResolvedAt: read.Add(time.Hour), Detail: incident.Detail{
		Source: incident.SourceOfficial, VendorStarted: read.Add(-30 * time.Minute), DurationSource: incident.DurationRead,
	}}

	if got := startedLine(inc); got != "started 4 Oct 2026, 15:00 UTC · we first read it at 15:30 UTC" {
		t.Errorf("started line = %q", got)
	}

	if !fromVendor(inc) || shownDuration(inc, read) != "1 h 30 min" {
		t.Errorf("from the provider's start %v, duration %q", fromVendor(inc), shownDuration(inc, read))
	}

	spans := append(inc.CountedSpans(read), inc.CountedSpans(read)...)
	if d := incident.CoveredAll(spans); d != 90*time.Minute {
		t.Errorf("two at once count %v", d)
	}
}

// A service whose feed never says when an incident ends says so.
func TestI105AFeedThatNeverEndsIsSaid(t *testing.T) {
	t.Parallel()

	v := &engine.Service{Def: &catalog.Service{Name: "Acme", Official: &catalog.OfficialSpec{NoEnds: true}}, HasO: true}

	if _, official, _ := signalText(v, time.Time{}); !strings.Contains(official, "its feed never says when one ends") {
		t.Errorf("official = %q", official)
	}

	// The site has no status source for it, and says so with the reason.
	if v.HasO = false; !noSource(v) || !strings.Contains(liveDetail(v, time.Time{}), "its feed never says when one ends") {
		t.Errorf("detail = %q", liveDetail(v, time.Time{}))
	}
}
