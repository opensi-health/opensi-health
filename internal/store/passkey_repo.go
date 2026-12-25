package store

import (
	"context"
	"database/sql"
	"time"
)

// Passkey is one passkey of a person.
type Passkey struct {
	// ID is the SHA-256 of the ID its authenticator knows it by.
	ID     string
	UserID uint64
	// Handle is the random name of the person in their authenticators.
	Handle string
	Name   string
	// Record is what checks its signatures, as JSON.
	Record    string
	CreatedAt time.Time
	UsedAt    time.Time
	// Email is the person's; only PasskeyByID fills it in.
	Email string
}

const passkeyCols = `k.id, k.user_id, k.handle, k.name, k.record, k.created_at, k.used_at`

func scanPasskey(scan func(...any) error, more ...any) (Passkey, error) {
	var (
		k             Passkey
		created, used Time
	)

	err := scan(append([]any{&k.ID, &k.UserID, &k.Handle, &k.Name, &k.Record, &created, &used}, more...)...)
	k.CreatedAt, k.UsedAt = created.Time, used.Time

	return k, err
}

// Passkeys lists a person's passkeys, oldest first.
func (s *Store) Passkeys(ctx context.Context, userID uint64) ([]Passkey, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+passkeyCols+` FROM passkeys k WHERE k.user_id = ? ORDER BY k.created_at, k.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Passkey

	for rows.Next() {
		k, err := scanPasskey(rows.Scan)
		if err != nil {
			return nil, err
		}

		out = append(out, k)
	}

	return out, rows.Err()
}

// PasskeyByID finds a passkey and whose it is.
func (s *Store) PasskeyByID(ctx context.Context, id string) (Passkey, bool, error) {
	var email string

	k, err := scanPasskey(s.DB.QueryRowContext(ctx,
		`SELECT `+passkeyCols+`, u.email FROM passkeys k JOIN users u ON u.id = k.user_id WHERE k.id = ?`, id).Scan, &email)
	k.Email = email

	ok, err := found(err)

	return k, ok, err
}

// AddPasskey stores a new passkey, if the person has fewer than most. ok is
// false when they have not, when the passkey is there already, or when the
// session it was made in has ended.
func (s *Store) AddPasskey(ctx context.Context, k Passkey, session string, most int) (ok bool, err error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	// The person's row makes two additions of one person take turns.
	var id uint64
	if ok, err = found(tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = ? FOR UPDATE`, k.UserID).Scan(&id)); err != nil || !ok {
		return false, err
	}

	if ok, err = found(tx.QueryRowContext(ctx, `SELECT user_id FROM sessions WHERE id = ? AND user_id = ? FOR UPDATE`, session, k.UserID).Scan(&id)); err != nil || !ok {
		return false, err
	}

	var has int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM passkeys WHERE user_id = ?`, k.UserID).Scan(&has); err != nil || has >= most {
		return false, err
	}

	var res sql.Result
	if res, err = tx.ExecContext(ctx,
		`INSERT INTO passkeys (id, user_id, handle, name, record, created_at) VALUES (?, ?, ?, ?, ?, ?) ON DUPLICATE KEY UPDATE id = passkeys.id`,
		k.ID, k.UserID, k.Handle, k.Name, k.Record, T(k.CreatedAt)); err != nil {
		return false, err
	}

	if ok, err = affected(res, err); err != nil || !ok {
		return false, err
	}

	return true, tx.Commit()
}

// UsePasskey stores what a sign-in changed of a passkey: its counter and the
// time. Of two sign-ins that saw the same counter only one finds it still so.
func (s *Store) UsePasskey(ctx context.Context, id, was, record string, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE passkeys SET record = ?, used_at = ? WHERE id = ? AND record = ?`, record, T(now), id, was))
}

// DeletePasskey removes one of a person's passkeys.
func (s *Store) DeletePasskey(ctx context.Context, userID uint64, id string) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM passkeys WHERE user_id = ? AND id = ?`, userID, id))
}
