package main

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I46: the weekly email dates an incident that was already open from the
// provider, and gives no time counted from our own reading.
func TestI46TheWeeklyEmailGivesTheProvidersStart(t *testing.T) {
	seen := digestTo.Add(-50 * time.Hour)

	for name, vendor := range map[string]time.Time{"given": digestTo.AddDate(0, -9, 0), "none": {}} {
		inc := &incident.Incident{ID: 1, Service: "aws", ServiceName: "AWS", Severity: status.Degraded, StartedAt: seen,
			ResolvedAt: seen.Add(40 * time.Minute),
			Detail:     incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: vendor}}

		f := digestFacts(&engine.Snapshot{Incidents: []*incident.Incident{inc}}, digestFrom, digestTo, false)
		_, body := account.DigestText(f, "https://health.example")

		if !strings.Contains(body, "Already open when we started watching on "+seen.Format("2 Jan")) ||
			strings.Contains(body, "Started "+seen.Format("2 Jan 15:04")) || strings.Contains(body, "40 min") {
			t.Errorf("%s:\n%s", name, body)
		}

		if vendor.IsZero() != !strings.Contains(body, "as the start") || (vendor.IsZero() && strings.Contains(body, "lasted")) {
			t.Errorf("%s:\n%s", name, body)
		}
	}
}
