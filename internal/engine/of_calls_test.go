package engine

import "testing"

// The checks of a model are calls, and its days say so.
func TestTheDaysOfAModelSpeakOfCalls(t *testing.T) {
	days := []Day{{Tip: "24 Dec · Operational · no failed check"}, {Tip: "23 Dec · Operational · 1 of 3 checks failed"}, {Tip: "22 Dec · No data"}}
	ofCalls(days)

	for i, want := range []string{"24 Dec · Operational · no failed call", "23 Dec · Operational · 1 of 3 calls failed", "22 Dec · No data"} {
		if days[i].Tip != want {
			t.Errorf("day %d: %q, want %q", i, days[i].Tip, want)
		}
	}
}
