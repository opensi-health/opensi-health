package account

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// share is a budget that counts what was spent and given back.
type share struct{ spent, back int }

func (s *share) take(context.Context) (func(), bool) {
	s.spent++

	return func() { s.back++ }, true
}

// The email's unit comes back only when the provider answered with an error
// status: after a timeout the mail may have gone.
func TestAWeeklySendThatSurelyDidNotGoGivesItsUnitBack(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		back int
	}{
		"refused": {&Refused{Status: 422, Body: "invalid address"}, 1},
		"timeout": {context.DeadlineExceeded, 0},
		"broken":  {errors.New("read: connection reset by peer"), 0},
	} {
		r := newDigestRig(mailOn)
		r.subscribers(1)
		r.mail.failing(func(Message) error { return c.err })

		s := &share{}
		j := r.job()
		j.Budget = s.take

		if _, err := j.Run(context.Background(), nil); err != nil {
			t.Fatal(err)
		}

		if s.spent != 1 || s.back != c.back {
			t.Errorf("%s: %d spent, %d given back; want 1 and %d", name, s.spent, s.back, c.back)
		}
	}
}

// After a failed send the run ends, and the next try waits 5, 10, 20, 40 and
// then 60 minutes; a success starts that again.
func TestTheWeeklyEmailWaitsLongerAfterEachFailure(t *testing.T) {
	r := newDigestRig(mailOn)
	r.subscribers(3)

	var (
		tries []time.Duration
		down  = true
	)

	start := r.clk.now()

	r.mail.failing(func(Message) error {
		tries = append(tries, r.clk.now().Sub(start))

		if down {
			return errors.New("timeout")
		}

		return nil
	})

	j := r.job()
	run := func(minutes int) {
		for range minutes {
			if _, err := j.Run(context.Background(), nil); err != nil {
				t.Fatal(err)
			}

			r.clk.add(time.Minute)
		}
	}

	run(200)

	want := []time.Duration{0, 5 * time.Minute, 15 * time.Minute, 35 * time.Minute, 75 * time.Minute,
		135 * time.Minute, 195 * time.Minute}
	if !slices.Equal(tries, want) {
		t.Fatalf("tried at %v, want %v", tries, want)
	}

	// The provider is back: the next try, and everybody else, then a new
	// failure waits 5 minutes again.
	down = false

	run(61)

	if sent := len(r.mail.to()); sent != 3 {
		t.Fatalf("%d sent after the provider came back", sent)
	}

	r.repo.subscribe("late@example.com")
	down, tries = true, nil

	run(16)

	if len(tries) != 3 || tries[1]-tries[0] != 5*time.Minute || tries[2]-tries[1] != 10*time.Minute {
		t.Fatalf("after a success, tried at %v", tries)
	}
}

// One address the provider always refuses holds the others up by one wait,
// and nobody gets the email twice.
func TestARefusedAddressDoesNotHoldUpTheOthers(t *testing.T) {
	r := newDigestRig(mailOn)
	want := r.subscribers(10)

	var refused int

	r.mail.failing(func(m Message) error {
		if m.To == "s002@example.com" {
			refused++

			return &Refused{Status: 422, Body: "no"}
		}

		return nil
	})

	j := r.job()

	for range 8 {
		_, _ = j.Run(context.Background(), nil)
		r.clk.add(time.Minute)
	}

	got := sorted(r.mail.to())
	if !slices.Equal(got, slices.Delete(want, 2, 3)) {
		t.Fatalf("after one wait, sent to %v", got)
	}

	for range 12 * 60 {
		_, _ = j.Run(context.Background(), nil)
		r.clk.add(time.Minute)
	}

	if len(r.mail.to()) != 9 || refused > 16 {
		t.Fatalf("%d mails, the refused address tried %d times in 12 hours", len(r.mail.to()), refused)
	}
}

// The note says who gets none, and goes once the rest has been sent.
func TestTheNoteAtTheLimitSaysWhoGetsNone(t *testing.T) {
	r := newDigestRig(mailOn)
	r.subscribers(3)

	left := 1
	j := r.job()
	j.Budget = func(context.Context) (func(), bool) {
		if left == 0 {
			return nil, false
		}

		left--

		return func() {}, true
	}

	_, _ = j.Run(context.Background(), nil)

	st, _ := j.Status(context.Background(), "2026-W41")
	if note := lastSlot(st, false); !strings.Contains(note, "gets none this week") || len(st.Note) > 255 {
		t.Errorf("at the limit the page says %q", note)
	}

	left = 10

	r.clk.add(time.Minute)
	_, _ = j.Run(context.Background(), nil)

	if st, _ := j.Status(context.Background(), "2026-W41"); st.Note != "" {
		t.Errorf("after the rest went out the note is still %q", st.Note)
	}
}
