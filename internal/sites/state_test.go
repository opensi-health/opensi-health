package sites

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// "Not answering" needs three failures in a row, and two answers end it.
func TestThreeFailuresInARowBeginAndTwoAnswersEnd(t *testing.T) {
	h := health{State: Answering, Since: t0}
	at := t0

	step := func(r Reading, want Change, state State) {
		t.Helper()

		at = at.Add(h.wait(BusyEvery, at))

		if got, _ := h.see(r, at, true); got != want || h.State != state {
			t.Fatalf("at %s: change %d state %s, want %d %s", at.Sub(t0), got, h.State.Slug(), want, state.Slug())
		}
	}

	step(DidFail, NoChange, Answering)
	first := at

	if w := h.wait(BusyEvery, at); w != 30*time.Second {
		t.Errorf("after one failure the next check is in %s", w)
	}

	step(DidFail, NoChange, Answering)

	if w := h.wait(BusyEvery, at); w != time.Minute {
		t.Errorf("after two failures the next check is in %s", w)
	}

	step(DidFail, Began, NotAnswering)

	if !h.Since.Equal(first) || at.Sub(first) != 90*time.Second {
		t.Errorf("it began at the first failure: since %s, first %s, now %s", h.Since, first, at)
	}

	step(DidAnswer, NoChange, NotAnswering)
	up := at
	step(DidAnswer, Ended, Answering)

	if !h.Since.Equal(up) {
		t.Errorf("it ended with the first answer")
	}

	// A failure between two answers begins the count again.
	step(DidFail, NoChange, Answering)
	step(DidFail, NoChange, Answering)
	step(DidAnswer, NoChange, Answering)
	step(DidFail, NoChange, Answering)
	step(DidFail, NoChange, Answering)
	step(DidFail, Began, NotAnswering)
}

// No alert goes before 60 seconds after the first failure, however soon the
// checks came.
func TestNothingBeginsWithinAMinute(t *testing.T) {
	h := health{State: Answering, Since: t0}

	for i := range 5 {
		if c, _ := h.see(DidFail, t0.Add(time.Duration(i)*10*time.Second), true); c != NoChange {
			t.Fatalf("it began %d seconds after the first failure", i*10)
		}
	}

	if c, _ := h.see(DidFail, t0.Add(time.Minute), true); c != Began {
		t.Error("it did not begin after a minute")
	}
}

// Being turned away is no reading. It is never "not answering".
func TestBeingTurnedAwayIsNotAFailure(t *testing.T) {
	h := health{State: Answering, Since: t0}

	for i := range 20 {
		c, _ := h.see(NoReading, t0.Add(time.Duration(i)*time.Minute), true)

		if h.State == NotAnswering || c == Began {
			t.Fatal("a refusal was taken for a failure")
		}

		if i == 2 && (c != Moved || h.State != TurnedAway) {
			t.Errorf("after three refusals the state is %s", h.State.Slug())
		}
	}

	// A refusal while it does not answer: we can no longer tell.
	h = health{State: NotAnswering, Since: t0}
	h.see(NoReading, t0.Add(1*time.Minute), true)
	h.see(NoReading, t0.Add(2*time.Minute), true)

	if c, at := h.see(NoReading, t0.Add(3*time.Minute), true); c != EndedUnseen || !at.Equal(t0.Add(time.Minute)) {
		t.Errorf("change %d at %s", c, at)
	}
}

// While our own connection is in doubt nothing changes.
func TestNothingChangesWhileTheTroubleMayBeOurs(t *testing.T) {
	h := health{State: Answering, Since: t0}
	for i := range 10 {
		h.see(DidFail, t0.Add(time.Duration(i)*time.Minute), false)
	}

	if h.State != Answering || h.fails != 0 {
		t.Errorf("state %s, %d failures", h.State.Slug(), h.fails)
	}

	p := health{State: PageOperational, Since: t0}
	for i := range 10 {
		p.hear(PageUnread, t0.Add(time.Duration(i)*time.Minute), false)
	}

	if p.State != PageOperational {
		t.Errorf("state %s", p.State.Slug())
	}
}

func TestALongFailureIsAskedLessOften(t *testing.T) {
	h := health{State: NotAnswering, Since: t0}

	for _, tc := range []struct{ after, want time.Duration }{
		{10 * time.Minute, BusyEvery}, {time.Hour, 15 * time.Minute}, {23 * time.Hour, 15 * time.Minute}, {24 * time.Hour, time.Hour},
	} {
		if got := h.wait(BusyEvery, t0.Add(tc.after)); got != tc.want {
			t.Errorf("after %s: every %s, want %s", tc.after, got, tc.want)
		}
	}
}

// A status page's own words: it begins when they turn bad, is told again
// only when they get worse than ever, and ends when they are good.
func TestAStatusPageIsQuoted(t *testing.T) {
	h := health{State: PageOperational, Since: t0}

	for i, tc := range []struct {
		says State
		want Change
		is   State
	}{
		{PageDegraded, Began, PageDegraded}, {PageDegraded, NoChange, PageDegraded}, {PagePartial, Worsened, PagePartial},
		{PageDegraded, Moved, PageDegraded}, {PagePartial, Moved, PagePartial}, {PageMajor, Worsened, PageMajor},
		{PageUnread, NoChange, PageMajor}, {PageUnread, NoChange, PageMajor}, {PageMajor, NoChange, PageMajor},
		{PageOperational, Ended, PageOperational}, {PageMaintenance, Moved, PageMaintenance}, {PageDegraded, Began, PageDegraded},
		{PageUnread, NoChange, PageDegraded}, {PageUnread, NoChange, PageDegraded}, {PageUnread, EndedUnseen, PageUnread},
		{PageUnread, NoChange, PageUnread}, {PageOperational, Moved, PageOperational},
	} {
		if got, _ := h.hear(tc.says, t0.Add(time.Duration(i)*PageEvery), true); got != tc.want || h.State != tc.is {
			t.Fatalf("step %d: change %d state %s, want %d %s", i, got, h.State.Slug(), tc.want, tc.is.Slug())
		}
	}
}

func TestEveryStateHasWords(t *testing.T) {
	seen := map[string]bool{}

	for _, s := range States {
		if s.Label() == "" || s.Slug() == "" || seen[s.Slug()] || StateOf(s.Slug()) != s {
			t.Errorf("state %d: %q %q", s, s.Label(), s.Slug())
		}

		seen[s.Slug()] = true

		if s.Bad() && (s.Colour() == "operational" || s.Colour() == "no-data") {
			t.Errorf("%s is trouble and is shown as %s", s.Slug(), s.Colour())
		}
	}
}

// Visitors are counted by a sum that a new day makes useless.
func TestTheTallyForgetsAndTellsVisitorsApart(t *testing.T) {
	var y tally

	v6 := func(last string) string { return "2001:db8:1:2:" + last }

	for i := range VisitorHour {
		if !y.try(v6("0:0:0:1"), t0) {
			t.Fatalf("ask %d of the hour was refused", i+1)
		}
	}

	if y.try(v6("ffff:1:2:3"), t0) {
		t.Error("the same /64 network is another visitor")
	}

	if !y.try("2001:db8:1:3::1", t0) || !y.try("203.0.113.8", t0) {
		t.Error("another visitor was refused")
	}

	if !y.try(v6("0:0:0:1"), t0.Add(time.Hour)) {
		t.Error("the next hour does not begin again")
	}

	before := y.key("203.0.113.8", t0)
	if y.key("203.0.113.8", t0.Add(24*time.Hour)) == before {
		t.Error("the sum of an address is the same on another day")
	}
}
