package store

import (
	"context"
	"time"
)

// The visitor chat's money and counts (package ask). The budget is held by the
// statements themselves: HoldChat takes the most a call can cost only while it
// still fits, so calls side by side, two instances during a deploy and a
// restart in the middle of a call can't pass it. What a stopped program held
// stays spent.
//
// Every statement here is system: the numbers are of the whole site, and
// chat_people is read by the account's own id.

// ChatHold is one call's place in a day's budget, in billionths of a dollar.
type ChatHold struct {
	Day    time.Time
	Amount int64
	Free   bool // asked without an account
	Pro    bool // asked on a paid plan or its trial
	// Look is a call of our own that asks whether the gateway answers.
	Look bool
}

// ChatDay is one day of the chat.
type ChatDay struct {
	Day string
	// SharedSpent is the part of Spent that visitors without an account and Free
	// accounts asked for, FreeSpent that of the first alone.
	Spent, FreeSpent, SharedSpent     int64
	Asked, FreeAsked, Answered, Looks int
}

// ChatBudget is what a day may cost, in billionths of a dollar: all of it, what
// visitors without an account can use of it, and those and Free accounts
// together.
type ChatBudget struct{ Day, Free, Shared int64 }

// shared is what of n counts against the part that Pro has no use of. A look of
// our own is nobody's.
func (h ChatHold) shared(n int64) int64 {
	if h.Pro || h.Look {
		return 0
	}

	return n
}

// HoldChat reserves h.Amount if the day's spend and each part of it that h counts
// against stay within b.
func (s *Store) HoldChat(ctx context.Context, h ChatHold, b ChatBudget) (bool, error) {
	day := h.Day.UTC().Format(dayLayout)

	if _, err := s.DB.ExecContext(ctx, `INSERT IGNORE INTO chat_days (day) VALUES (?)`, day); err != nil {
		return false, err
	}

	free, shared := int64(0), h.shared(h.Amount)
	if h.Free {
		free = h.Amount
	}

	res, err := s.DB.ExecContext(ctx, `UPDATE chat_days SET spent = spent + ?, free_spent = free_spent + ?, shared_spent = shared_spent + ?
		WHERE day = ? AND spent + ? <= ? AND (? = 0 OR free_spent + ? <= ?) AND (? = 0 OR shared_spent + ? <= ?)`,
		h.Amount, free, shared, day, h.Amount, b.Day, free, free, b.Free, shared, shared, b.Shared)
	if err != nil {
		return false, err
	}

	n, err := res.RowsAffected()

	return n == 1, err
}

// SettleChat puts what the call really cost in place of what was held for it,
// in the day it was held in.
func (s *Store) SettleChat(ctx context.Context, h ChatHold, cost int64, answered bool) error {
	over := h.Amount - cost
	freeOver, asked, freeAsked, got, looks := int64(0), 1, 0, 0, 0

	if h.Free {
		freeOver, freeAsked = over, 1
	}

	if answered {
		got = 1
	}

	if h.Look {
		asked, got, looks = 0, 0, 1
	}

	_, err := s.DB.ExecContext(ctx, `UPDATE chat_days SET spent = GREATEST(0, spent - ?), free_spent = GREATEST(0, free_spent - ?), shared_spent = GREATEST(0, shared_spent - ?),
		asked = asked + ?, free_asked = free_asked + ?, answered = answered + ?, looks = looks + ? WHERE day = ?`,
		over, freeOver, h.shared(over), asked, freeAsked, got, looks, h.Day.UTC().Format(dayLayout))

	return err
}

// ChatSpent is what a day has cost so far, with what is held.
func (s *Store) ChatSpent(ctx context.Context, day time.Time) (b ChatBudget, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(spent), 0), COALESCE(SUM(free_spent), 0), COALESCE(SUM(shared_spent), 0) FROM chat_days WHERE day = ?`, day.UTC().Format(dayLayout)).Scan(&b.Day, &b.Free, &b.Shared)

	return b, err
}

// TakeChatTurn counts one question of an account, if it has asked fewer than
// most on that day. It gives how many it has asked with this one.
func (s *Store) TakeChatTurn(ctx context.Context, user uint64, day time.Time, most int) (n int, ok bool, err error) {
	d := day.UTC().Format(dayLayout)

	if _, err = s.DB.ExecContext(ctx, `INSERT IGNORE INTO chat_people (day, user_id) VALUES (?, ?)`, d, user); err != nil {
		return 0, false, err
	}

	res, err := s.DB.ExecContext(ctx, `UPDATE chat_people SET n = n + 1 WHERE day = ? AND user_id = ? AND n < ?`, d, user, most)
	if err != nil {
		return 0, false, err
	}

	took, err := res.RowsAffected()
	if err != nil {
		return 0, false, err
	}

	n, err = s.ChatTurns(ctx, user, day)

	return n, took == 1, err
}

// GiveChatTurn takes one back: the question got no answer.
func (s *Store) GiveChatTurn(ctx context.Context, user uint64, day time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE chat_people SET n = n - 1 WHERE day = ? AND user_id = ? AND n > 0`, day.UTC().Format(dayLayout), user)

	return err
}

// ChatTurns is how many questions an account asked on a day.
func (s *Store) ChatTurns(ctx context.Context, user uint64, day time.Time) (n int, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(n), 0) FROM chat_people WHERE day = ? AND user_id = ?`, day.UTC().Format(dayLayout), user).Scan(&n)

	return n, err
}

// AddChatRefusals adds to a day's count of questions turned down.
func (s *Store) AddChatRefusals(ctx context.Context, day time.Time, byWhy map[string]int) error {
	args := make([]any, 0, len(byWhy)*3)
	for why, n := range byWhy {
		args = append(args, day.UTC().Format(dayLayout), why, n)
	}

	if len(args) == 0 {
		return nil
	}

	return s.bulk(ctx, `INSERT INTO chat_refusals (day, why, n) VALUES`, `(?,?,?)`,
		`AS new ON DUPLICATE KEY UPDATE n = chat_refusals.n + new.n`, args, 3)
}

// ChatDays is the chat's days from one on, newest first, and why questions
// were turned down in them.
func (s *Store) ChatDays(ctx context.Context, from time.Time) (days []ChatDay, refused map[string]map[string]int, err error) {
	since := from.UTC().Format(dayLayout)

	rows, err := s.DB.QueryContext(ctx, `SELECT DATE_FORMAT(day, '%Y-%m-%d'), spent, free_spent, shared_spent, asked, free_asked, answered, looks
		FROM chat_days WHERE day >= ? ORDER BY day DESC`, since)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var d ChatDay
		if err = rows.Scan(&d.Day, &d.Spent, &d.FreeSpent, &d.SharedSpent, &d.Asked, &d.FreeAsked, &d.Answered, &d.Looks); err != nil {
			return nil, nil, err
		}

		days = append(days, d)
	}

	if err = rows.Err(); err != nil {
		return nil, nil, err
	}

	why, err := s.DB.QueryContext(ctx, `SELECT DATE_FORMAT(day, '%Y-%m-%d'), why, n FROM chat_refusals WHERE day >= ?`, since)
	if err != nil {
		return nil, nil, err
	}
	defer why.Close()

	refused = map[string]map[string]int{}

	for why.Next() {
		var (
			day, w string
			n      int
		)

		if err = why.Scan(&day, &w, &n); err != nil {
			return nil, nil, err
		}

		if refused[day] == nil {
			refused[day] = map[string]int{}
		}

		refused[day][w] = n
	}

	return days, refused, why.Err()
}

// chatKept is how many days the site's own numbers are kept.
const chatKept = 400

// PruneChat deletes what is past its time: an account's count after two days,
// the day it is about and the next.
func (s *Store) PruneChat(ctx context.Context, now time.Time) error {
	for _, q := range []struct {
		stmt string
		days int
	}{
		{`DELETE FROM chat_people WHERE day < ?`, 1},
		{`DELETE FROM chat_refusals WHERE day < ?`, chatKept},
		{`DELETE FROM chat_days WHERE day < ?`, chatKept},
	} {
		if _, err := s.DB.ExecContext(ctx, q.stmt, now.UTC().AddDate(0, 0, -q.days).Format(dayLayout)); err != nil {
			return err
		}
	}

	return nil
}
