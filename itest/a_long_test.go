//go:build integration

package itest

import "testing"

// I166, for an incident that ends: a server killed in the middle of its alerts
// leaves nobody untold. An end takes a quarter of an hour to see, so one way of
// it is enough. It is in the first file by name: the tests that run at the same
// time start in that order, and one that starts last makes the whole run longer
// by its own length.
func TestI166AnEndIsToldByTheNextServer(t *testing.T) {
	t.Parallel()
	stoppedMidway(t, "resolved", "kill")
}
