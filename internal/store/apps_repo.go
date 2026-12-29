package store

import (
	"context"
	"time"
)

// AppGrant is one app a person connected: Claude, or a coding tool. It acts
// for that person, in the team they were in when they allowed it.
type AppGrant struct {
	ID     uint64
	UserID uint64
	TeamID uint64
	// Client is the SHA-256 of the app's client ID, Name what the app calls
	// itself, and Host where it was sent back to.
	Client string
	Name   string
	Host   string
	// Scope is what the person allowed, in words with a space between.
	Scope     string
	CreatedAt time.Time
	UsedAt    time.Time // zero if never used
}

// Kinds of an app's token.
const (
	AppCode    = "code"
	AppAccess  = "access"
	AppRefresh = "refresh"
)

// AppToken is what an app was given, by its hash alone. Redirect and
// Challenge are set for a code.
type AppToken struct {
	Hash      string
	GrantID   uint64
	Kind      string
	Redirect  string
	Challenge string
	ExpiresAt time.Time
	SpentAt   time.Time // zero while unspent
}

// AppCaller is a token with the connection it belongs to and the address the
// person signs in with.
type AppCaller struct {
	Token AppToken
	Grant AppGrant
	Email string
	Name  string
	// Unclaimed: an agent opened the account, and nobody has taken it over.
	Unclaimed bool
}

// CreateAppGrant stores a connection with its first token, and keeps the
// newest keep connections of the person, so that an app connected again and
// again does not pile up. A connection whose token could not be stored is
// swept like any other with none left.
func (s *Store) CreateAppGrant(ctx context.Context, g AppGrant, t AppToken, keep int, now time.Time) (uint64, error) {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO app_grants (user_id, team_id, client, name, host, scope, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		g.UserID, g.TeamID, g.Client, g.Name, g.Host, g.Scope, T(now))
	if err != nil {
		return 0, err
	}

	last, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	t.GrantID = uint64(last)

	if err := s.AddAppTokens(ctx, []AppToken{t}, now); err != nil {
		return 0, err
	}

	var old uint64

	ok, err := found(s.DB.QueryRowContext(ctx, `SELECT id FROM app_grants WHERE user_id = ? ORDER BY id DESC LIMIT 1 OFFSET ?`, g.UserID, keep).Scan(&old))
	if ok {
		_, err = s.DB.ExecContext(ctx, `DELETE FROM app_grants WHERE user_id = ? AND id <= ?`, g.UserID, old)
	}

	return uint64(last), err
}

// AddAppTokens stores what an app was just given.
func (s *Store) AddAppTokens(ctx context.Context, list []AppToken, now time.Time) error {
	for _, t := range list {
		if _, err := s.DB.ExecContext(ctx,
			`INSERT INTO app_tokens (hash, grant_id, kind, redirect, challenge, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			t.Hash, t.GrantID, t.Kind, t.Redirect, t.Challenge, T(now), T(t.ExpiresAt)); err != nil {
			return err
		}
	}

	return nil
}

// AppTokenByHash is authentication: the token with its connection, spent or
// not, while it has not expired.
func (s *Store) AppTokenByHash(ctx context.Context, hash string, now time.Time) (AppCaller, bool, error) {
	var (
		c                             AppCaller
		expires, spent, created, used Time
	)

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT t.hash, t.grant_id, t.kind, t.redirect, t.challenge, t.expires_at, t.spent_at,
			g.id, g.user_id, g.team_id, g.client, g.name, g.host, g.scope, g.created_at, g.used_at, u.email, u.name,
			EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = g.team_id AND a.claimed_at IS NULL)
		 FROM app_tokens t JOIN app_grants g ON g.id = t.grant_id JOIN users u ON u.id = g.user_id
		 WHERE t.hash = ? AND t.expires_at > ?`, hash, T(now)).Scan(
		&c.Token.Hash, &c.Token.GrantID, &c.Token.Kind, &c.Token.Redirect, &c.Token.Challenge, &expires, &spent,
		&c.Grant.ID, &c.Grant.UserID, &c.Grant.TeamID, &c.Grant.Client, &c.Grant.Name, &c.Grant.Host, &c.Grant.Scope, &created, &used, &c.Email, &c.Name, &c.Unclaimed))

	c.Token.ExpiresAt, c.Token.SpentAt, c.Grant.CreatedAt, c.Grant.UsedAt = expires.Time, spent.Time, created.Time, used.Time

	return c, ok, err
}

// SpendAppToken marks a code or a refresh token used. The UPDATE is the
// single-use check: of two requests at once only one changes the row.
func (s *Store) SpendAppToken(ctx context.Context, hash string, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE app_tokens SET spent_at = ? WHERE hash = ? AND spent_at IS NULL AND expires_at > ?`, T(now), hash, T(now)))
}

// TouchAppGrant notes that a connection was used.
func (s *Store) TouchAppGrant(ctx context.Context, id uint64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE app_grants SET used_at = ? WHERE id = ?`, T(now), id)

	return err
}

// AppGrants lists the connections of one person that still work, newest
// first. They are the person's own: a team's owner does not see them.
func (s *Store) AppGrants(ctx context.Context, userID uint64, now time.Time) ([]AppGrant, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, user_id, team_id, client, name, host, scope, created_at, used_at FROM app_grants g
		 WHERE user_id = ? AND EXISTS (SELECT 1 FROM app_tokens t WHERE t.grant_id = g.id AND t.kind <> 'code' AND t.spent_at IS NULL AND t.expires_at > ?)
		 ORDER BY id DESC`, userID, T(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AppGrant

	for rows.Next() {
		var (
			g             AppGrant
			created, used Time
		)

		if err := rows.Scan(&g.ID, &g.UserID, &g.TeamID, &g.Client, &g.Name, &g.Host, &g.Scope, &created, &used); err != nil {
			return nil, err
		}

		g.CreatedAt, g.UsedAt = created.Time, used.Time
		out = append(out, g)
	}

	return out, rows.Err()
}

// DeleteAppGrant ends one connection of a person, and what it was given with
// it.
func (s *Store) DeleteAppGrant(ctx context.Context, userID, id uint64) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM app_grants WHERE id = ? AND user_id = ?`, id, userID))
}

// SweepApps is system: it drops tokens that expired, and connections that
// have none left.
func (s *Store) SweepApps(ctx context.Context, now time.Time) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM app_tokens WHERE expires_at <= ?`, T(now)); err != nil {
		return err
	}

	_, err := s.DB.ExecContext(ctx,
		`DELETE g FROM app_grants g LEFT JOIN app_tokens t ON t.grant_id = g.id WHERE t.hash IS NULL AND g.created_at <= ?`, T(now.Add(-time.Hour)))

	return err
}
