package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ClaimHumanScan uses the database clock so every replica observes one cooldown.
// The lease outlasts the hard scan deadline even when a worker crashes. Two
// clocks have to agree: next_at, which is the provider's (a pause it asked for, or
// one after a failure), and the minutes that an admin chose, from the start of one
// reading to the start of the next. The job runs at each minute, give or take, so
// a few seconds are let off. With 0 minutes nothing is read.
func (s *Store) ClaimHumanScan(ctx context.Context) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE human_feed SET next_at=UTC_TIMESTAMP(3)+INTERVAL 3 MINUTE,read_at=UTC_TIMESTAMP(3)
 WHERE id=1 AND minutes>0 AND next_at<=UTC_TIMESTAMP(3) AND (read_at IS NULL OR read_at<=UTC_TIMESTAMP(3)-INTERVAL minutes*60-5 SECOND)`))
}

// HumanReader is how the times are read: every how many minutes (0 is off), how
// many readings in a row failed, and before when the provider is not asked again.
type HumanReader struct {
	Minutes, Failures int
	Next              time.Time
}

func (s *Store) HumanReader(ctx context.Context) (r HumanReader, err error) {
	var next Time
	err = s.DB.QueryRowContext(ctx, `SELECT minutes,failures,next_at FROM human_feed WHERE id=1`).Scan(&r.Minutes, &r.Failures, &next)
	r.Next = next.Time
	return
}

// SetHumanMinutes counts from the next minute on, on every replica.
func (s *Store) SetHumanMinutes(ctx context.Context, minutes int) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE human_feed SET minutes=? WHERE id=1`, minutes)
	return err
}

func (s *Store) HumanFeed(ctx context.Context) (raw []byte, failures, minutes int, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT snapshot,failures,minutes FROM human_feed WHERE id=1`).Scan(&raw, &failures, &minutes)
	return
}

// FinishHumanScan keeps what the page shows from now on. After a try that failed
// that is the reading before it.
func (s *Store) FinishHumanScan(ctx context.Context, raw []byte, failed bool, delay time.Duration) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE human_feed SET snapshot=?,
 failures=IF(?,LEAST(10,failures+1),0),next_at=UTC_TIMESTAMP(3)+INTERVAL ? SECOND WHERE id=1`, raw, failed, int64(delay/time.Second)+1)
	return err
}

type HumanWatch struct {
	UserID                  uint64
	Email, Target, Schedule string
	Since                   time.Time // what was listed then is not news; zero: unknown
}

// HumanWatches reads the login mailbox only. A team channel can be shared.
func (s *Store) HumanWatches(ctx context.Context, user uint64) ([]HumanWatch, error) {
	return s.humanRules(ctx, " WHERE w.user_id=?", user)
}

// HumanAudience keeps an exhausted watchlist from generating upstream traffic.
// Check again immediately before delivery, since a scan can cross midnight.
func (s *Store) HumanAudience(ctx context.Context, test bool, now time.Time, today string) ([]HumanWatch, error) {
	return s.humanRules(ctx, ` WHERE IF(
		EXISTS (SELECT 1 FROM human_passes p WHERE p.user_id=w.user_id AND p.test_mode=? AND p.revoked=0 AND p.expires_at>?),
		(SELECT COUNT(*) FROM human_deliveries d WHERE d.user_id=w.user_id AND d.bucket=?)<10,
		NOT EXISTS (SELECT 1 FROM human_deliveries f WHERE f.user_id=w.user_id AND f.bucket='free'))`, test, T(now), today)
}

func (s *Store) humanRules(ctx context.Context, where string, args ...any) ([]HumanWatch, error) {
	q := `SELECT w.user_id,u.email,w.target,w.schedule,w.since FROM human_watches w JOIN users u ON w.user_id=u.id` + where
	rows, err := s.DB.QueryContext(ctx, q+" ORDER BY w.user_id,w.target", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HumanWatch
	for rows.Next() {
		var w HumanWatch
		var since Time
		if err := rows.Scan(&w.UserID, &w.Email, &w.Target, &w.Schedule, &since); err != nil {
			return nil, err
		}
		w.Since = since.Time
		out = append(out, w)
	}
	return out, rows.Err()
}

// SaveHumanWatch follows a target from since on, or stops with no schedule.
func (s *Store) SaveHumanWatch(ctx context.Context, user uint64, target, schedule string, since time.Time) error {
	if schedule == "" {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM human_watches WHERE user_id=? AND target=?`, user, target)
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO human_watches(user_id,target,schedule,since) VALUES (?,?,?,?) ON DUPLICATE KEY UPDATE schedule=?,since=?`, user, target, schedule, NT(since), schedule, NT(since))
	return err
}

func (s *Store) HumanExpiry(ctx context.Context, user uint64, test bool) (time.Time, error) {
	var t Time
	err := s.DB.QueryRowContext(ctx, `SELECT MAX(expires_at) FROM human_passes WHERE user_id=? AND test_mode=? AND revoked=0`, user, test).Scan(&t)
	return t.Time, err
}

// HumanUsed are the places of a day's allowance, from 1, that are taken.
func (s *Store) HumanUsed(ctx context.Context, user uint64, bucket string) ([]int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT ordinal FROM human_deliveries WHERE user_id=? AND bucket=?`, user, bucket)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var used []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		used = append(used, n)
	}
	return used, rows.Err()
}

// ClaimHumanMail arbitrates overlapping rules, reopened slots and the last
// available place in the account's daily allowance in a single statement. It
// claims nothing for a watch that was stopped or saved again, or an account that was deleted,
// since the scan began, and nothing once the reading was turned off.
func (s *Store) ClaimHumanMail(ctx context.Context, w HumanWatch, key [32]byte, bucket string, ordinal int, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `INSERT IGNORE INTO human_deliveries(user_id,opening,bucket,ordinal,claimed_at)
 SELECT w.user_id,?,?,?,? FROM human_watches w JOIN users u ON w.user_id=u.id JOIN human_feed f ON f.id=1 AND f.minutes>0
 WHERE w.user_id=? AND w.target=? AND w.schedule=? AND w.since<=>? AND u.email=?`, key[:], bucket, ordinal, T(now), w.UserID, w.Target, w.Schedule, NT(w.Since), w.Email))
}

// SentHumanMail says that the one email about these openings went out. They
// share one time, which is how HumanEmailsSince counts emails.
func (s *Store) SentHumanMail(ctx context.Context, user uint64, keys [][32]byte, at time.Time) error {
	in, args := openings(keys)
	_, err := s.DB.ExecContext(ctx, `UPDATE human_deliveries SET sent_at=? WHERE user_id=? AND opening IN (`+in+`)`, append([]any{T(at), user}, args...)...)
	return err
}

// ReleaseHumanMail takes back the claims of an email that did not go out.
func (s *Store) ReleaseHumanMail(ctx context.Context, user uint64, keys [][32]byte) error {
	in, args := openings(keys)
	_, err := s.DB.ExecContext(ctx, `DELETE FROM human_deliveries WHERE user_id=? AND sent_at IS NULL AND opening IN (`+in+`)`, append([]any{user}, args...)...)
	return err
}

func openings(keys [][32]byte) (string, []any) {
	args := make([]any, len(keys))
	for i := range keys {
		args[i] = keys[i][:]
	}
	return strings.TrimPrefix(strings.Repeat(",?", len(keys)), ","), args
}

// HumanKept is how many days an opening that was emailed is remembered. None is
// listed more than 14 days ahead, so an older one can't come again.
const HumanKept = 30

// TidyHuman gives back what a server that was killed had claimed and not sent,
// and forgets the openings of days long gone. That an account had its free email
// stays: there is one, ever. What it was about does not.
func (s *Store) TidyHuman(ctx context.Context, now time.Time) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM human_deliveries WHERE sent_at IS NULL AND claimed_at<?`, T(now.Add(-10*time.Minute))); err != nil {
		return err
	}
	old := T(now.AddDate(0, 0, -HumanKept))
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM human_deliveries WHERE sent_at<? AND bucket<>'free'`, old); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE human_deliveries SET opening=REPEAT(CHAR(0),32) WHERE sent_at<? AND bucket='free' AND opening<>REPEAT(CHAR(0),32)`, old)
	return err
}

// HumanEmailsSince counts the appointment emails sent since a time. One email
// can hold several openings.
func (s *Store) HumanEmailsSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(DISTINCT user_id,sent_at) FROM human_deliveries WHERE sent_at>=?`, T(since)).Scan(&n)
	return n, err
}

func (s *Store) OpenHumanCheckout(ctx context.Context, user uint64, test bool, id, product string, now time.Time) error {
	// Only one unexpired checkout may reach a buyer, even on two replicas.
	db, ok := s.DB.(beginner)
	if !ok {
		return errors.New("database cannot lock the buyer")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked uint64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=? FOR UPDATE`, user).Scan(&locked); err != nil {
		return err
	}
	var pending int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM human_passes WHERE user_id=? AND test_mode=? AND revoked=0
		AND (expires_at>? OR (payment_id IS NULL AND opened_at>?))`, user, test, T(now), T(now.Add(-15*time.Minute))).Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return errors.New("appointment checkout or pass still active")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO human_passes(checkout_id,user_id,test_mode,product,opened_at) VALUES (?,?,?,?,?)`, id, user, test, product, T(now)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) HumanProduct(ctx context.Context, id string, test bool) (string, error) {
	var product string
	err := s.DB.QueryRowContext(ctx, `SELECT product FROM human_passes WHERE checkout_id=? AND test_mode=?`, id, test).Scan(&product)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return product, err
}

func (s *Store) PayHuman(ctx context.Context, id, payment string, until time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE human_passes SET payment_id=?,expires_at=? WHERE checkout_id=? AND payment_id IS NULL AND revoked=0`, payment, T(until), id)
	return err
}

func (s *Store) RevokeHuman(ctx context.Context, payment string, test bool) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE human_passes SET revoked=1 WHERE payment_id=? AND test_mode=?`, payment, test))
}
