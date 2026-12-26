package main

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// After a restart a long-running event does not come back as the service's
// status, and a rebuilt state says it was rebuilt.
func TestTheStateRebuiltAtBoot(t *testing.T) {
	aws := &catalog.Service{Slug: "aws", Official: &catalog.OfficialSpec{Format: "awshealth"}}
	acme := &catalog.Service{Slug: "acme", Official: &catalog.OfficialSpec{Format: "statuspage"}}
	old := probe.OfficialState{State: probe.OfficialDegraded, IncidentTitle: "Bahrain", IncidentStarted: testNow.Add(-200 * 24 * time.Hour)}
	open := map[string]probe.OfficialState{"aws": old, "acme": old}

	for name, c := range map[string]struct {
		s    *catalog.Service
		open map[string]probe.OfficialState
		want string
	}{
		"a long-running event":      {aws, open, probe.OfficialUnknown},
		"an old incident elsewhere": {acme, open, probe.OfficialDegraded},
		"a recent event":            {aws, map[string]probe.OfficialState{"aws": {State: probe.OfficialDegraded, IncidentStarted: testNow.Add(-time.Hour)}}, probe.OfficialDegraded},
		"nothing open":              {aws, nil, probe.OfficialOperational},
	} {
		got := restoredState(c.open, c.s, &catalog.Monitor{Service: c.s.Slug}, testNow)
		if got.State != c.want || !got.Restored {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Our word for a page that named no incident is stored where a title would be.
// It does not come back as a title that the page gave.
func TestAStoredStateIsNoTitle(t *testing.T) {
	vapi := &catalog.Service{Slug: "vapi", Official: &catalog.OfficialSpec{Format: "betterstack"}}

	for stored, want := range map[string]string{probe.OwnPartial: "", "Calls fail": "Calls fail"} {
		open := map[string]probe.OfficialState{"vapi": {State: probe.OfficialPartial, Description: stored, IncidentTitle: stored, IncidentStarted: testNow.Add(-time.Hour)}}

		got := restoredState(open, vapi, &catalog.Monitor{Service: "vapi"}, testNow)
		if got.IncidentTitle != want || got.State != probe.OfficialPartial || got.Description != stored {
			t.Errorf("%q came back as %+v", stored, got)
		}
	}
}
