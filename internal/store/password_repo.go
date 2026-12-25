package store

import (
	"context"
	"time"
)

// Passwords: the hash of a person's own, and of one typed to open an account
// until the address is proved. Nothing here ever holds a password itself.

// PasswordOf is the hash of a person's password and when it was set. ok is
// false for somebody who has none.
func (s *Store) PasswordOf(ctx context.Context, userID uint64) (hash string, setAt time.Time, ok bool, err error) {
	var at Time

	ok, err = found(s.DB.QueryRowContext(ctx, `SELECT hash, set_at FROM passwords WHERE user_id = ?`, userID).Scan(&hash, &at))

	return hash, at.Time, ok, err
}

// PasswordIs reports whether hash is still a person's. It waits for a change
// that is under way.
func (s *Store) PasswordIs(ctx context.Context, userID uint64, hash string) (bool, error) {
	var now string

	ok, err := found(s.DB.QueryRowContext(ctx, `SELECT hash FROM passwords WHERE user_id = ? FOR SHARE`, userID).Scan(&now))

	return ok && now == hash, err
}

// SetPassword stores a person's new password in place of was ("" for none),
// signs them out everywhere but in the session keep, which gets the ID fresh,
// and uses up the sign-in links sent to them. ok is false, and nothing is
// changed, when the password is another by now or that session has ended.
func (s *Store) SetPassword(ctx context.Context, userID uint64, was, hash, keep, fresh string, now time.Time) (ok bool, err error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	// The person's row first: two changes of one person come one after the
	// other, also when there is no password yet to hold on to.
	var email, stored string
	if ok, err = found(tx.QueryRowContext(ctx, `SELECT email FROM users WHERE id = ? FOR UPDATE`, userID).Scan(&email)); err != nil || !ok {
		return false, err
	}

	if _, err = found(tx.QueryRowContext(ctx, `SELECT hash FROM passwords WHERE user_id = ? FOR UPDATE`, userID).Scan(&stored)); err != nil || stored != was {
		return false, err
	}

	var one int
	if ok, err = found(tx.QueryRowContext(ctx,
		`SELECT 1 FROM sessions WHERE id = ? AND user_id = ? AND expires_at > ? FOR UPDATE`, keep, userID, T(now)).Scan(&one)); err != nil || !ok {
		return false, err
	}

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO passwords (user_id, hash, set_at) VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE hash = VALUES(hash), set_at = VALUES(set_at)`, []any{userID, hash, T(now)}},
		{`DELETE FROM sessions WHERE user_id = ? AND id <> ?`, []any{userID, keep}},
		{`UPDATE sessions SET id = ? WHERE id = ?`, []any{fresh, keep}},
		{`UPDATE magic_links SET used_at = ? WHERE email = ? AND used_at IS NULL`, []any{T(now), email}},
	} {
		if _, err = tx.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			return false, err
		}
	}

	return true, tx.Commit()
}

// RehashPassword replaces the hash of an unchanged password by one of today's
// cost, unless the password was changed meanwhile.
func (s *Store) RehashPassword(ctx context.Context, userID uint64, was, hash string) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE passwords SET hash = ? WHERE user_id = ? AND hash = ?`, hash, userID, was))
}

// SavePendingPassword keeps the hash of a password typed for an address that
// is not proved yet.
func (s *Store) SavePendingPassword(ctx context.Context, id, email, hash string, expires time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO pending_passwords (id, email, hash, expires_at) VALUES (?, ?, ?, ?)`, id, email, hash, T(expires))

	return err
}

// TakePendingPassword returns such a hash and deletes it. Of two requests only
// one gets it, and an address other than the one it was typed for gets none.
func (s *Store) TakePendingPassword(ctx context.Context, id, email string, now time.Time) (string, bool, error) {
	var hash string

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT hash FROM pending_passwords WHERE id = ? AND email = ? AND expires_at > ?`, id, email, T(now)).Scan(&hash))
	if err != nil || !ok {
		return "", false, err
	}

	if ok, err = affected(s.DB.ExecContext(ctx, `DELETE FROM pending_passwords WHERE id = ?`, id)); err != nil || !ok {
		return "", false, err
	}

	return hash, true, nil
}
