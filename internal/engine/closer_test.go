package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
)

// The closer interval a page speaks of is the one the schedule keeps: whole
// minutes, rounded up, and none where that is no closer than the check's own.
func TestTheCloserIntervalIsTheOneTheScheduleKeeps(t *testing.T) {
	for _, c := range []struct{ every, burst, want time.Duration }{
		{5 * time.Minute, time.Minute, time.Minute},
		{5 * time.Minute, 90 * time.Second, 2 * time.Minute},
		{3 * time.Minute, 150 * time.Second, 0},
		{150 * time.Second, 2 * time.Minute, 2 * time.Minute},
		{2 * time.Minute, 90 * time.Second, 0},
		{time.Minute, 30 * time.Second, 30 * time.Second},
	} {
		b := &config.Bundle{Cost: &config.Cost{Adaptive: config.Adaptive{Enabled: true, BurstEvery: catalog.Duration(c.burst)}}}
		m := &catalog.Monitor{Mode: catalog.ModeInference, Every: c.every}

		if got := closer(b, m); got != c.want {
			t.Errorf("every %s, burst %s: %s, want %s", c.every, c.burst, got, c.want)
		}
	}
}
