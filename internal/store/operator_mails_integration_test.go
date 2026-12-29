//go:build integration

package store

import (
	"testing"
	"time"
)

func TestITOperatorMails(t *testing.T) {
	s, _ := itStore(t)
	at := time.Date(2026, 12, 27, 9, 0, 0, 123e6, time.UTC)

	last := func(want time.Time) {
		t.Helper()

		if got, _, err := s.OperatorMailAt(itCtx, "sites"); err != nil || !got.Equal(want) {
			t.Fatalf("last at %v, %v; want %v", got, err, want)
		}
	}

	take := func(last, now time.Time, want bool) {
		t.Helper()

		if won, err := s.TakeOperatorMail(itCtx, "sites", last, now); err != nil || won != want {
			t.Fatalf("taken %v, %v; want %v", won, err, want)
		}
	}

	last(time.Time{})
	take(time.Time{}, at, true)
	take(time.Time{}, at.Add(time.Second), false)

	// One that did not go out is given back.
	if err := s.ReleaseOperatorMail(itCtx, "sites", time.Time{}, at, 0); err != nil {
		t.Fatal(err)
	}

	last(time.Time{})
	take(time.Time{}, at, true)
	last(at)

	// What went is kept, and counts among the day's emails.
	sent := func(n int) {
		t.Helper()

		if _, got, err := s.OperatorMailAt(itCtx, "sites"); err != nil || got != n {
			t.Fatalf("%d sent, %v; want %d", got, err, n)
		}
	}
	counted := func(want int) {
		t.Helper()

		if got, err := s.AlertEmailsSince(itCtx, at.Add(-time.Hour)); err != nil || got != want {
			t.Fatalf("%d counted, %v; want %d", got, err, want)
		}
	}

	sent(0)
	counted(0)

	if err := s.SentOperatorMail(itCtx, "sites", at, 2); err != nil {
		t.Fatal(err)
	}

	sent(2)
	counted(2)

	next := at.Add(24 * time.Hour)
	take(at, next, true)
	sent(0)
	take(at, next.Add(time.Second), false)

	if err := s.ReleaseOperatorMail(itCtx, "sites", at, next, 2); err != nil {
		t.Fatal(err)
	}

	last(at)
	sent(2)
}
