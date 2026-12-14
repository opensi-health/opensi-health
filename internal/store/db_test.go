package store

import (
	"testing"
	"time"
)

// The driver hands back DATETIME values labelled with the machine's zone
// (GoFr sets loc=Local). What was written is UTC, so the wall clock must
// survive the round trip unchanged, whatever zone the machine is in.
func TestTimeScanKeepsTheStoredWallClock(t *testing.T) {
	want := time.Date(2026, 10, 4, 17, 22, 5, 123_000_000, time.UTC)
	ist := time.FixedZone("IST", 5*3600+1800)

	tests := []struct {
		name string
		in   any
	}{
		{"driver value in a local zone", time.Date(2026, 10, 4, 17, 22, 5, 123_000_000, ist)},
		{"driver value in UTC", want},
		{"bytes", []byte("2026-10-04 17:22:05.123")},
		{"string", "2026-10-04 17:22:05.123"},
	}

	for _, tc := range tests {
		var got Time
		if err := got.Scan(tc.in); err != nil || !got.Valid || !got.Time.Equal(want) {
			t.Errorf("%s: got %v (valid %v, err %v), want %v", tc.name, got.Time, got.Valid, err, want)
		}
	}

	var null Time
	if err := null.Scan(nil); err != nil || null.Valid || !null.Time.IsZero() {
		t.Errorf("NULL: got %+v", null)
	}

	if got := T(want.In(ist)); got != "2026-10-04 17:22:05.123" {
		t.Errorf("T = %q", got)
	}
}
