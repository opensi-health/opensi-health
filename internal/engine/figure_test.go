package engine

import "testing"

// No uptime figure comes from fewer calls than MinFigureCalls.
func TestI107AFigureNeedsEnoughCalls(t *testing.T) {
	day := func(n int) Day { return Day{Measured: true, Checks: n, Few: n < MinFigureCalls} }

	if !TooFewCalls([]Day{day(1), day(MinFigureCalls - 2)}) {
		t.Errorf("%d calls make a figure", MinFigureCalls-1)
	}

	if TooFewCalls([]Day{day(1), day(MinFigureCalls - 1)}) {
		t.Errorf("%d calls make no figure", MinFigureCalls)
	}

	if MinFigureCalls != 100 {
		t.Errorf("MinFigureCalls = %d", MinFigureCalls)
	}
}
