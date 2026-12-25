package store

import (
	"context"
	"database/sql"
	"time"
)

// EmailByGitHub is the address of the account that a GitHub account signs in
// to.
func (s *Store) EmailByGitHub(ctx context.Context, githubID uint64) (email string, ok bool, err error) {
	ok, err = found(s.DB.QueryRowContext(ctx,
		`SELECT u.email FROM github_accounts g JOIN users u ON u.id = g.user_id WHERE g.github_id = ?`, githubID).Scan(&email))

	return email, ok, err
}

// LinkGitHub makes a GitHub account sign in to the account with this address.
// One that signs in to an account already stays with it. A mark that this one
// was removed from the account goes: whoever asks for the link means it.
func (s *Store) LinkGitHub(ctx context.Context, githubID uint64, email string, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE r FROM github_removals r JOIN users u ON u.id = r.user_id WHERE r.github_id = ? AND u.email = ?`, githubID, email); err != nil {
			return err
		}

		_, err := tx.ExecContext(ctx,
			`INSERT INTO github_accounts (github_id, user_id, created_at) SELECT ?, id, ? FROM users WHERE email = ?
			 ON DUPLICATE KEY UPDATE github_id = github_accounts.github_id`, githubID, T(now), email)

		return err
	})
}

// GitHubRemoved reports whether the person with this address took this GitHub
// account off their account.
func (s *Store) GitHubRemoved(ctx context.Context, githubID uint64, email string) (bool, error) {
	var id uint64

	return found(s.DB.QueryRowContext(ctx,
		`SELECT r.github_id FROM github_removals r JOIN users u ON u.id = r.user_id WHERE r.github_id = ? AND u.email = ?`, githubID, email).Scan(&id))
}

// GitHubLink is a GitHub account that signs in to somebody's account here.
type GitHubLink struct {
	ID        uint64
	CreatedAt time.Time
}

// GitHubLinks lists the GitHub accounts that sign in to one person's account.
func (s *Store) GitHubLinks(ctx context.Context, userID uint64) ([]GitHubLink, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT github_id, created_at FROM github_accounts WHERE user_id = ? ORDER BY created_at, github_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []GitHubLink

	for rows.Next() {
		var (
			l  GitHubLink
			at Time
		)

		if err := rows.Scan(&l.ID, &at); err != nil {
			return nil, err
		}

		l.CreatedAt = at.Time
		out = append(out, l)
	}

	return out, rows.Err()
}

// UnlinkGitHub ends one of a person's own, and marks it as removed.
func (s *Store) UnlinkGitHub(ctx context.Context, userID, githubID uint64, now time.Time) (ok bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if ok, err = affected(tx.ExecContext(ctx, `DELETE FROM github_accounts WHERE user_id = ? AND github_id = ?`, userID, githubID)); err != nil || !ok {
			return err
		}

		_, err = tx.ExecContext(ctx,
			`INSERT INTO github_removals (github_id, user_id, removed_at) VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE removed_at = ?`,
			githubID, userID, T(now), T(now))

		return err
	})

	return ok && err == nil, err
}
