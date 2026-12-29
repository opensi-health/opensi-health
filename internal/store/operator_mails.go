package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// OperatorMailAt is when the operators were last written to of a kind, or
// zero, and how many emails then went. None went where the send has not ended.
func (s *Store) OperatorMailAt(ctx context.Context, kind string) (time.Time, int, error) {
	var (
		at Time
		n  int
	)

	err := s.DB.QueryRowContext(ctx, `SELECT sent_at, n FROM operator_mails WHERE kind = ?`, kind).Scan(&at, &n)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, 0, nil
	}

	return at.Time, n, err
}

// TakeOperatorMail claims the next email of a kind, given when the last one
// went. Of any number of callers one gets it.
func (s *Store) TakeOperatorMail(ctx context.Context, kind string, last, now time.Time) (bool, error) {
	if last.IsZero() {
		return affected(s.DB.ExecContext(ctx, `INSERT IGNORE INTO operator_mails (kind, sent_at) VALUES (?, ?)`, kind, T(now)))
	}

	return affected(s.DB.ExecContext(ctx, `UPDATE operator_mails SET sent_at = ?, n = 0 WHERE kind = ? AND sent_at = ?`, T(now), kind, T(last)))
}

// SentOperatorMail keeps how many emails a claim sent.
func (s *Store) SentOperatorMail(ctx context.Context, kind string, now time.Time, n int) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE operator_mails SET n = ? WHERE kind = ? AND sent_at = ?`, n, kind, T(now))

	return err
}

// ReleaseOperatorMail gives back a claim whose email did not go out. lastN is
// what OperatorMailAt said of the one before.
func (s *Store) ReleaseOperatorMail(ctx context.Context, kind string, last, now time.Time, lastN int) error {
	if last.IsZero() {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM operator_mails WHERE kind = ? AND sent_at = ?`, kind, T(now))

		return err
	}

	_, err := s.DB.ExecContext(ctx, `UPDATE operator_mails SET sent_at = ?, n = ? WHERE kind = ? AND sent_at = ?`, T(last), lastN, kind, T(now))

	return err
}
