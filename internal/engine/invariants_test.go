package engine

import (
	"testing"
	"time"
)

// I1 in docs/INVARIANTS.md: a page reads the status without waiting on the
// engine. Probe results, official checks and Build all hold e.mu; a page that
// took it would stall behind a slow step. Snapshot must not take it.
func TestI1ReadingTheStatusNeverWaitsOnTheEngineLock(t *testing.T) {
	e := New(Options{})
	want := &Snapshot{}
	e.snap.Store(want)

	e.mu.Lock()
	defer e.mu.Unlock()

	got := make(chan *Snapshot, 1)

	go func() { got <- e.Snapshot() }()

	select {
	case s := <-got:
		if s != want {
			t.Errorf("Snapshot = %p, want the stored %p", s, want)
		}
	case <-time.After(time.Second):
		t.Fatal("Snapshot waited on the engine lock")
	}
}
