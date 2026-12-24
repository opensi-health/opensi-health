package main

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I28 in docs/INVARIANTS.md: a figure of checks that a service's API server
// answers is not uptime. The weekly email's "Uptime over the week" and the
// dashboard's SLA rows leave such a service out; a service whose figures
// come from model calls stays in.
func TestI28AReachabilityFigureIsNotUptimeInTheDigestOrTheSLARows(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

	var days []engine.Day
	for d := 7; d >= 1; d-- {
		days = append(days, engine.Day{Date: now.Truncate(24 * time.Hour).Add(-time.Duration(d) * 24 * time.Hour), Status: status.Operational, Uptime: 1, Measured: true})
	}

	svc := func(slug, name string, reach bool) *engine.Service {
		v := &engine.Service{Def: &catalog.Service{Slug: slug, Name: name}, HasM: true}
		v.Days, v.Reach = days, reach

		return v
	}

	snap := &engine.Snapshot{Services: []*engine.Service{
		svc("reached", "Reached", true), svc("called", "Called", false), svc("other", "Other", false),
	}}

	f := digestFacts(snap, now.Add(-7*24*time.Hour), now, false)
	if f.Services != 2 {
		t.Errorf("the digest counts %d services with uptime; want the two we call, not the one we only reach", f.Services)
	}

	for _, u := range []any{f.Lowest, f.Highest} {
		if u == nil {
			t.Fatal("no lowest or highest")
		}
	}

	if f.Lowest.Service == "Reached" || f.Highest.Service == "Reached" {
		t.Errorf("the digest gives Reached an uptime: %+v %+v", *f.Lowest, *f.Highest)
	}

	for _, r := range slaRows(snap, "https://health.example") {
		if r.Service == "Reached" {
			t.Errorf("the SLA rows give Reached an uptime of %s", r.Uptime)
		}
	}
}
