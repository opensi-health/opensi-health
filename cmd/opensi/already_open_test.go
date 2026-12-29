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

// L1: beside how long an incident lasted the weekly email says "at its worst"
// of one that was not that bad all along.
func TestL1TheWeeklyEmailDoesNotGiveTheWorstLevelTheWholeTime(t *testing.T) {
	from := digestTo.Add(-50 * time.Hour)

	for source, want := range map[string]string{"": "Major outage at its worst, found by our own checks", incident.SourceOfficial: "We showed it as a major outage at its worst"} {
		inc := &incident.Incident{ID: 1, Service: "aws", ServiceName: "AWS", Severity: status.Major, StartedAt: from, ResolvedAt: from.Add(4 * time.Hour),
			Detail: incident.Detail{Source: source, OfficialTitle: "Errors", VendorStarted: from, OpenedLevel: "major-outage", Timeline: []incident.Entry{
				{At: from, Text: "Our probes see most requests failing."}, {At: from.Add(time.Hour), Text: "Status changed to degraded."}}}}

		_, body := account.DigestText(digestFacts(&engine.Snapshot{Incidents: []*incident.Incident{inc}}, digestFrom, digestTo, false), "https://health.example")
		if !strings.Contains(strings.Join(strings.Fields(body), " "), want) {
			t.Errorf("%q lacks %q:\n%s", source, want, body)
		}
	}
}
