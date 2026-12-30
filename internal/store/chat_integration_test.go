//go:build integration

package store

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var itChatDay = time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC)

func itSpent(t *testing.T, st *Store, day time.Time) (spent, free int64) {
	t.Helper()

	b, err := st.ChatSpent(context.Background(), day)
	if err != nil {
		t.Fatal(err)
	}

	return b.Day, b.Free
}

// Sixty callers side by side, on many connections, and room for seven of them:
// seven get a place, whichever they are, and the day never holds more.
func TestAC1TheChatsBudgetHoldsWithCallersSideBySide(t *testing.T) {
	st, db := itStore(t)
	db.SetMaxOpenConns(20)

	ctx := context.Background()

	const (
		most   = 2_400_000
		budget = 7*most + most/2
	)

	var (
		wg  sync.WaitGroup
		got atomic.Int64
		all = make(chan struct{})
	)

	for i := range 60 {
		wg.Add(1)

		go func() {
			defer wg.Done()
			<-all

			// The day's row is not there yet for the first of them.
			ok, err := st.HoldChat(ctx, ChatHold{Day: itChatDay, Amount: most, Free: i%2 == 0}, ChatBudget{budget, budget, budget})
			if err != nil {
				t.Error(err)
			}

			if ok {
				got.Add(1)
			}
		}()
	}

	close(all)
	wg.Wait()

	if spent, _ := itSpent(t, st, itChatDay); got.Load() != 7 || spent != 7*most {
		t.Errorf("%d callers got a place, and the day holds %d", got.Load(), spent)
	}
}

func TestAC1TwoCallersForTheLastPlace(t *testing.T) {
	st, _ := itStore(t)

	for range 25 {
		day := itChatDay.AddDate(0, 0, int(itSeq.Add(1)))

		var (
			wg  sync.WaitGroup
			got atomic.Int64
		)

		for range 2 {
			wg.Add(1)

			go func() {
				defer wg.Done()

				if ok, err := st.HoldChat(context.Background(), ChatHold{Day: day, Amount: 60}, ChatBudget{100, 40, 80}); err != nil {
					t.Error(err)
				} else if ok {
					got.Add(1)
				}
			}()
		}

		wg.Wait()

		if got.Load() != 1 {
			t.Fatalf("%d of two callers got the one place", got.Load())
		}
	}
}

func TestTheFreePartOfTheChatsBudget(t *testing.T) {
	st, _ := itStore(t)
	ctx := context.Background()

	hold := func(amount int64, free, want bool) {
		t.Helper()

		if ok, err := st.HoldChat(ctx, ChatHold{Day: itChatDay, Amount: amount, Free: free, Pro: !free}, ChatBudget{100, 40, 80}); err != nil || ok != want {
			t.Errorf("%d (free %v): %v %v, want %v", amount, free, ok, err, want)
		}
	}

	hold(41, true, false)
	hold(40, true, true)
	hold(1, true, false)
	hold(60, false, true) // the rest is there for who signed in
	hold(1, false, false)

	if spent, free := itSpent(t, st, itChatDay); spent != 100 || free != 40 {
		t.Errorf("the day holds %d, %d of it free", spent, free)
	}

	// The next UTC day starts at nothing.
	if ok, err := st.HoldChat(ctx, ChatHold{Day: itChatDay.Add(time.Hour), Amount: 100, Pro: true}, ChatBudget{100, 40, 80}); err != nil || !ok {
		t.Errorf("the next day: %v %v", ok, err)
	}
}

// Without an account and Free share 80 of 100, and the rest is for Pro.
func TestTheSharedPartOfTheChatsBudget(t *testing.T) {
	st, _ := itStore(t)
	ctx := context.Background()
	b := ChatBudget{100, 40, 80}

	for i, c := range []struct {
		h    ChatHold
		want bool
	}{
		{ChatHold{Amount: 30, Free: true}, true}, {ChatHold{Amount: 51}, false}, {ChatHold{Amount: 50}, true},
		{ChatHold{Amount: 1, Free: true}, false}, {ChatHold{Amount: 1}, false},
		{ChatHold{Amount: 5, Look: true}, true}, {ChatHold{Amount: 15, Pro: true}, true}, {ChatHold{Amount: 1, Pro: true}, false},
	} {
		c.h.Day = itChatDay
		if ok, err := st.HoldChat(ctx, c.h, b); err != nil || ok != c.want {
			t.Errorf("%d, %+v: %v %v", i, c.h, ok, err)
		}
	}

	if got, err := st.ChatSpent(ctx, itChatDay); err != nil || got != (ChatBudget{Day: 100, Free: 30, Shared: 80}) {
		t.Errorf("the day holds %+v: %v", got, err)
	}

	// Put right, both parts give back what was held too much.
	if err := st.SettleChat(ctx, ChatHold{Day: itChatDay, Amount: 30, Free: true}, 10, true); err != nil {
		t.Fatal(err)
	}

	if got, _ := st.ChatSpent(ctx, itChatDay); got != (ChatBudget{Day: 80, Free: 10, Shared: 60}) {
		t.Errorf("after one was put right: %+v", got)
	}
}

func TestACallIsPutRightInItsOwnDay(t *testing.T) {
	st, _ := itStore(t)
	ctx := context.Background()

	for _, h := range []ChatHold{{Day: itChatDay, Amount: 50, Free: true}, {Day: itChatDay, Amount: 50}, {Day: itChatDay, Amount: 10, Look: true}, {Day: itChatDay, Amount: 50}} {
		if ok, err := st.HoldChat(ctx, h, ChatBudget{1000, 400, 800}); err != nil || !ok {
			t.Fatal(ok, err)
		}

		// The last one is never put right: the program stopped. It stays spent.
		if h.Amount == 50 && !h.Free {
			continue
		}

		if err := st.SettleChat(ctx, h, 7, true); err != nil {
			t.Fatal(err)
		}
	}

	if err := st.SettleChat(ctx, ChatHold{Day: itChatDay, Amount: 50}, 0, false); err != nil {
		t.Fatal(err)
	}

	if err := st.AddChatRefusals(ctx, itChatDay, map[string]int{"signin": 2, "day": 1}); err != nil {
		t.Fatal(err)
	}

	if err := st.AddChatRefusals(ctx, itChatDay, map[string]int{"signin": 3}); err != nil {
		t.Fatal(err)
	}

	if err := st.AddChatRefusals(ctx, itChatDay, nil); err != nil {
		t.Fatal(err)
	}

	days, refused, err := st.ChatDays(ctx, itChatDay.AddDate(0, 0, -6))
	if err != nil {
		t.Fatal(err)
	}

	want := ChatDay{Day: "2026-12-31", Spent: 7 + 7 + 50, FreeSpent: 7, SharedSpent: 7 + 50, Asked: 2, FreeAsked: 1, Answered: 1, Looks: 1}
	if len(days) != 1 || days[0] != want {
		t.Errorf("the days are %+v, want %+v", days, want)
	}

	if r := refused["2026-12-31"]; r["signin"] != 5 || r["day"] != 1 {
		t.Errorf("refused: %v", refused)
	}
}

func TestAC2AnAccountHasItsQuestionsOfADayAndNoMore(t *testing.T) {
	st, db := itStore(t)
	db.SetMaxOpenConns(20)

	ctx := context.Background()
	ada, _ := itPerson(t, st, "ada@example.com", itChatDay)
	bob, _ := itPerson(t, st, "bob@example.com", itChatDay)

	var (
		wg  sync.WaitGroup
		got atomic.Int64
	)

	for range 50 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, ok, err := st.TakeChatTurn(ctx, ada, itChatDay, 20); err != nil {
				t.Error(err)
			} else if ok {
				got.Add(1)
			}
		}()
	}

	wg.Wait()

	if n, err := st.ChatTurns(ctx, ada, itChatDay); err != nil || n != 20 || got.Load() != 20 {
		t.Errorf("%d were let through and %d are counted: %v", got.Load(), n, err)
	}

	if n, ok, err := st.TakeChatTurn(ctx, bob, itChatDay, 20); err != nil || !ok || n != 1 {
		t.Errorf("somebody else: %d %v %v", n, ok, err)
	}

	if err := st.GiveChatTurn(ctx, ada, itChatDay); err != nil {
		t.Fatal(err)
	}

	if n, ok, err := st.TakeChatTurn(ctx, ada, itChatDay, 20); err != nil || !ok || n != 20 {
		t.Errorf("one given back: %d %v %v", n, ok, err)
	}

	if n, ok, err := st.TakeChatTurn(ctx, ada, itChatDay.Add(time.Hour), 20); err != nil || !ok || n != 1 {
		t.Errorf("the next day: %d %v %v", n, ok, err)
	}

	// An account's counts go after the next day.
	if err := st.PruneChat(ctx, itChatDay.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM chat_people WHERE user_id = ?`, ada); n != 2 {
		t.Errorf("%d days are kept on the next day, want 2", n)
	}

	if err := st.PruneChat(ctx, itChatDay.Add(49*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM chat_people`); n != 0 {
		t.Errorf("%d counts are kept after that", n)
	}
}

// AC5: no column could hold what somebody asked.
func TestAC5TheChatHasNoPlaceForWords(t *testing.T) {
	_, db := itStore(t)

	if n := itCount(t, db, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name LIKE 'chat\_%'
		AND data_type NOT IN ('date', 'int', 'bigint') AND NOT (table_name = 'chat_refusals' AND column_name = 'why' AND character_maximum_length = 24)`); n != 0 {
		t.Errorf("%d columns of the chat could hold words", n)
	}
}
