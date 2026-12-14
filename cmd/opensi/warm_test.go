package main

import (
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// After a restart, a check that ran inside its own interval is not new. For a
// check set to once a day that is any result of the last day, not only of the
// last half hour: otherwise every restart and every deploy makes one more
// paid call, and the model shows no data until it does.
func TestARestartRemembersACheckThatRunsOnceADay(t *testing.T) {
	b, err := (&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds(), Intervals: "anthropic.inference=24h"}).Load()
	if err != nil {
		t.Fatal(err)
	}

	var daily, often *catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		switch {
		case m.Service == "anthropic" && m.Mode == catalog.ModeInference && m.Tier == catalog.TierCheap:
			daily = m
		case m.Service == "openai" && m.Mode == catalog.ModeInference && m.Tier == catalog.TierCheap:
			often = m
		}
	}

	if daily == nil || often == nil || !b.Sparse(daily) || b.Sparse(often) {
		t.Fatalf("fixture: daily %v, often %v", daily, often)
	}

	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration, m *catalog.Monitor) probe.Result {
		return probe.Result{MonitorID: m.ID, At: now.Add(-d), Class: probe.OK}
	}

	// Oldest first, as the store returns them.
	day := []probe.Result{
		ago(23*time.Hour, daily), ago(5*time.Hour, often), ago(35*time.Minute, daily),
		ago(31*time.Minute, often), ago(10*time.Minute, often),
	}

	old, recent := warm(day, b, now)

	in := func(rs []probe.Result, m *catalog.Monitor, d time.Duration) bool {
		for _, r := range rs {
			if r.MonitorID == m.ID && r.At.Equal(now.Add(-d)) {
				return true
			}
		}

		return false
	}

	// The daily check: both results of the last day warm the buffers.
	if !in(recent, daily, 35*time.Minute) || !in(recent, daily, 23*time.Hour) {
		t.Errorf("a daily check's results of the last day are not kept as recent: %+v", recent)
	}

	// A frequent check: only the last half hour, as before.
	if !in(recent, often, 10*time.Minute) || in(recent, often, 31*time.Minute) || in(recent, often, 5*time.Hour) {
		t.Errorf("a frequent check's recent results are not the last %s: %+v", engine.RingSpan, recent)
	}

	if !in(old, often, 31*time.Minute) || !in(old, often, 5*time.Hour) || len(old)+len(recent) != len(day) {
		t.Errorf("results were lost or doubled: %d old, %d recent of %d", len(old), len(recent), len(day))
	}

	// Each list keeps the store's order.
	for _, rs := range [][]probe.Result{old, recent} {
		for i := 1; i < len(rs); i++ {
			if rs[i].At.Before(rs[i-1].At) {
				t.Errorf("results are out of order: %+v", rs)
			}
		}
	}
}
