package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/go-sql-driver/mysql"
)

// An account an agent opened by itself: a team like any other, whose owner is
// a placeholder until a person takes it over. The placeholder has no mailbox,
// no session and no way to sign in.

// AgentEmailDomain is the domain of a placeholder's address. No mail can be
// sent to .invalid (RFC 2606), and none is tried.
const AgentEmailDomain = "agents.invalid"

// AppKey is the kind of the token such an account is used with. It works
// until it has not been used for a long time, and has no refresh token.
const AppKey = "key"

// NewAgentAccount is what an agent's account starts with.
type NewAgentAccount struct {
	Email, Team string // of the placeholder owner, and the team's name
	Agent       string // what the agent calls itself
	ClaimHash   string // SHA-256 of the claim link's token
	KeyHash     string // SHA-256 of the key
	Host, Scope string // of the connection the key belongs to
	KeyUntil    time.Time
}

// AgentAccount is the record of one, with the signs that it is in use.
type AgentAccount struct {
	TeamID, UserID uint64
	Agent          string
	CreatedAt      time.Time
	WarnedAt       time.Time // zero: its places were not told that it ends
	ClaimedAt      time.Time // zero: nobody took it over
	// Places is how many places it has, paused ones included. UsedAt is the
	// last call with its key, and DeliveredAt the last alert that arrived.
	Places              int
	UsedAt, DeliveredAt time.Time
}

// CreateAgentAccount stores one, whole or not at all.
func (s *Store) CreateAgentAccount(ctx context.Context, n NewAgentAccount, now time.Time) (teamID, userID uint64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		insert := func(q string, args ...any) (uint64, error) {
			res, err := tx.ExecContext(ctx, q, args...)
			if err != nil {
				return 0, err
			}

			id, err := res.LastInsertId()

			return uint64(id), err
		}

		var err error

		if userID, err = insert(`INSERT INTO users (email, name, created_at) VALUES (?, '', ?)`, n.Email, T(now)); err != nil {
			return err
		}

		if teamID, err = insert(`INSERT INTO teams (name, owner_id, created_at) VALUES (?, ?, ?)`, n.Team, userID, T(now)); err != nil {
			return err
		}

		if _, err = tx.ExecContext(ctx, `INSERT INTO team_members (team_id, user_id, role, created_at) VALUES (?, ?, 'owner', ?)`,
			teamID, userID, T(now)); err != nil {
			return err
		}

		if _, err = tx.ExecContext(ctx, `INSERT INTO agent_accounts (team_id, user_id, agent, claim_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
			teamID, userID, n.Agent, n.ClaimHash, T(now)); err != nil {
			return err
		}

		// The connection has no registered client, so nothing but the key
		// opens it: a client ID is a SHA-256, never the empty text.
		grant, err := insert(`INSERT INTO app_grants (user_id, team_id, client, name, host, scope, created_at) VALUES (?, ?, '', ?, ?, ?, ?)`,
			userID, teamID, n.Agent, n.Host, n.Scope, T(now))
		if err != nil {
			return err
		}

		_, err = insert(`INSERT INTO app_tokens (hash, grant_id, kind, created_at, expires_at) VALUES (?, ?, '`+AppKey+`', ?, ?)`,
			n.KeyHash, grant, T(now), T(n.KeyUntil))

		return err
	})

	return teamID, userID, err
}

const agentCols = `a.team_id, a.user_id, a.agent, a.created_at, a.warned_at, a.claimed_at,
	(SELECT COUNT(*) FROM alert_channels c WHERE c.team_id = a.team_id),
	(SELECT MAX(g.used_at) FROM app_grants g WHERE g.team_id = a.team_id),
	(SELECT MAX(d.sent_at) FROM alert_deliveries d WHERE d.team_id = a.team_id AND d.status = 'sent')`

func scanAgent(scan func(...any) error) (AgentAccount, error) {
	var (
		a                                         AgentAccount
		created, warned, claimed, used, delivered Time
	)

	err := scan(&a.TeamID, &a.UserID, &a.Agent, &created, &warned, &claimed, &a.Places, &used, &delivered)
	a.CreatedAt, a.WarnedAt, a.ClaimedAt, a.UsedAt, a.DeliveredAt = created.Time, warned.Time, claimed.Time, used.Time, delivered.Time

	return a, err
}

// UnclaimedAgentAccount returns a team's record while nobody has taken the
// team over. ok is false for any other team.
func (s *Store) UnclaimedAgentAccount(ctx context.Context, teamID uint64) (AgentAccount, bool, error) {
	a, err := scanAgent(s.DB.QueryRowContext(ctx,
		`SELECT `+agentCols+` FROM agent_accounts a WHERE a.team_id = ? AND a.claimed_at IS NULL`, teamID).Scan)
	ok, err := found(err)

	return a, ok, err
}

// AgentAccountByClaim is system: the hash of the claim link is the credential.
func (s *Store) AgentAccountByClaim(ctx context.Context, hash string) (AgentAccount, bool, error) {
	a, err := scanAgent(s.DB.QueryRowContext(ctx,
		`SELECT `+agentCols+` FROM agent_accounts a WHERE a.claim_hash = ? AND a.claimed_at IS NULL`, hash).Scan)
	ok, err := found(err)

	return a, ok, err
}

// UnclaimedAgentAccounts is system: the hourly job reads every account that
// nobody has taken over.
func (s *Store) UnclaimedAgentAccounts(ctx context.Context) ([]AgentAccount, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+agentCols+` FROM agent_accounts a WHERE a.claimed_at IS NULL ORDER BY a.team_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AgentAccount

	for rows.Next() {
		a, err := scanAgent(rows.Scan)
		if err != nil {
			return nil, err
		}

		out = append(out, a)
	}

	return out, rows.Err()
}

// CountAgentAccounts is system: how many accounts nobody has taken over, and
// how many agents opened since a time, taken over or not.
func (s *Store) CountAgentAccounts(ctx context.Context, since time.Time) (unclaimed, recent int, err error) {
	err = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(claimed_at IS NULL), 0), COALESCE(SUM(created_at >= ?), 0) FROM agent_accounts`, T(since)).Scan(&unclaimed, &recent)

	return unclaimed, recent, err
}

// MarkAgentWarned is system: it records that an account's places were told
// when it ends.
func (s *Store) MarkAgentWarned(ctx context.Context, teamID uint64, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE agent_accounts SET warned_at = ? WHERE team_id = ?`, T(at), teamID)

	return err
}

// ExtendAppKey moves the day a key ends if it is not used.
func (s *Store) ExtendAppKey(ctx context.Context, hash string, until time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE app_tokens SET expires_at = ? WHERE hash = ? AND kind = '`+AppKey+`'`, T(until), hash)

	return err
}

// ErrOwnsMany: the person owns as many accounts as one may.
var ErrOwnsMany = errors.New("this person owns as many accounts as one may")

// ErrClaimChanged: the account has more or fewer places than the person saw.
var ErrClaimChanged = errors.New("the account changed after it was shown")

// StillUnclaimed reports whether nobody has taken a team over. It waits for a
// person who is taking it over at this moment.
func (s *Store) StillUnclaimed(ctx context.Context, teamID uint64) (bool, error) {
	return found(s.DB.QueryRowContext(ctx, `SELECT team_id FROM agent_accounts WHERE team_id = ? AND claimed_at IS NULL FOR SHARE`, teamID).Scan(new(uint64)))
}

// ClaimAgentAccount gives an account to the person with the claim link: they
// become its owner in place of the placeholder, and what is set up stays as
// it is. scope is what the agent may do from then on, in the person's name;
// with "" its connection ends. ok is false when the link does not claim, or
// no longer. A person who owns most accounts already gets ErrOwnsMany, and
// places is how many they were shown: with another number nothing changes.
func (s *Store) ClaimAgentAccount(ctx context.Context, hash string, userID uint64, team, scope string, most, places int, now time.Time) (teamID uint64, ok bool, err error) {
	// The hourly job may remove an account at the same moment, and MySQL then
	// ends one of the two. Once more, and it is there or it is gone.
	for range 2 {
		if teamID, ok, err = s.claimAgentAccount(ctx, hash, userID, team, scope, most, places, now); !deadlock(err) {
			break
		}
	}

	return teamID, ok, err
}

func deadlock(err error) bool {
	var e *mysql.MySQLError

	return errors.As(err, &e) && e.Number == 1213
}

func (s *Store) claimAgentAccount(ctx context.Context, hash string, userID uint64, team, scope string, most, places int, now time.Time) (teamID uint64, ok bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// One claim of a person at a time, so that two do not each find room.
		var owned int

		if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = ? FOR UPDATE`, userID).Scan(new(uint64)); err != nil {
			return err
		}

		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM teams WHERE owner_id = ? FOR SHARE`, userID).Scan(&owned); err != nil {
			return err
		}

		if owned >= most {
			return ErrOwnsMany
		}

		var old uint64

		err := tx.QueryRowContext(ctx,
			`SELECT team_id, user_id FROM agent_accounts WHERE claim_hash = ? AND claimed_at IS NULL FOR UPDATE`, hash).Scan(&teamID, &old)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}

		if err != nil {
			return err
		}

		var has int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_channels WHERE team_id = ? FOR SHARE`, teamID).Scan(&has); err != nil {
			return err
		}

		if has != places {
			return ErrClaimChanged
		}

		type stmt struct {
			sql  string
			args []any
		}

		agent := stmt{`UPDATE app_grants SET user_id = ?, scope = ? WHERE team_id = ?`, []any{userID, scope, teamID}}
		if scope == "" {
			agent = stmt{`DELETE FROM app_grants WHERE team_id = ?`, []any{teamID}}
		}

		for _, q := range []stmt{
			{`UPDATE teams SET owner_id = ?, name = ? WHERE id = ?`, []any{userID, team, teamID}},
			{`DELETE FROM team_members WHERE team_id = ? AND user_id = ?`, []any{teamID, old}},
			{`INSERT INTO team_members (team_id, user_id, role, created_at) VALUES (?, ?, 'owner', ?)`, []any{teamID, userID, T(now)}},
			{`UPDATE alert_rules SET user_id = ? WHERE team_id = ?`, []any{userID, teamID}},
			agent,
			{`UPDATE agent_accounts SET claimed_at = ?, claim_hash = NULL WHERE team_id = ?`, []any{T(now), teamID}},
			{`DELETE FROM users WHERE id = ? AND email LIKE '%@` + AgentEmailDomain + `'`, []any{old}},
		} {
			if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
				return err
			}
		}

		ok = true

		return nil
	})

	return teamID, ok, err
}

// NoteCheckout records that a payment page opens for a team, before it does.
// It reports false when the team is gone: nothing may be sold for it then.
func (s *Store) NoteCheckout(ctx context.Context, teamID uint64, now time.Time) (bool, error) {
	there, err := affected(s.DB.ExecContext(ctx, `UPDATE teams SET checkout_at = ? WHERE id = ?`, T(now), teamID))
	if err != nil || there {
		return there, err
	}

	// MySQL counts no row where the time was this one already.
	return found(s.DB.QueryRowContext(ctx, `SELECT id FROM teams WHERE id = ?`, teamID).Scan(new(uint64)))
}

// moveSessions moves a person's sessions from one team to another. A form that
// was rendered for the first can't be sent to the second.
func moveSessions(ctx context.Context, tx *sql.Tx, userID, from, to uint64, salt string) error {
	_, err := tx.ExecContext(ctx, `UPDATE sessions SET team_id = ?, csrf = SHA2(CONCAT(?, id), 256) WHERE user_id = ? AND team_id = ?`, to, salt, userID, from)

	return err
}

// ReplaceEmptyTeam moves a person's sessions from a team that was made for
// them at sign-in and never used to the team they took over, and removes the
// empty one. It changes nothing, and reports false, when the team holds
// anything, has another member, was ever paid for, or opened a checkout since
// a time: a payment that comes in later must still find its team.
func (s *Store) ReplaceEmptyTeam(ctx context.Context, userID, emptyID, teamID uint64, salt string, since time.Time) (bool, error) {
	done := false

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var n int

		if err := tx.QueryRowContext(ctx, emptyTeamSQL, T(since), emptyID, userID).Scan(&n); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}

			return err
		}

		if n != 0 || emptyID == teamID {
			return nil
		}

		if err := moveSessions(ctx, tx, userID, emptyID, teamID, salt); err != nil {
			return err
		}

		// What they did so far stays in their log.
		if _, err := tx.ExecContext(ctx, `UPDATE audit_log SET team_id = ? WHERE team_id = ?`, teamID, emptyID); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM teams WHERE id = ?`, emptyID); err != nil {
			return err
		}

		done = true

		return nil
	})

	return done, err
}

// emptyTeamSQL counts what a team holds. Every table with a team_id is in it
// or is named in the test that reads the schema (TestITEmptyTeamLooksEverywhere).
const emptyTeamSQL = `SELECT (SELECT COUNT(*) FROM alert_rules WHERE team_id = t.id) + (SELECT COUNT(*) FROM alert_channels WHERE team_id = t.id) +
	   (SELECT COUNT(*) FROM api_keys WHERE team_id = t.id) + (SELECT COUNT(*) FROM private_targets WHERE team_id = t.id) +
	   (SELECT COUNT(*) FROM subscriptions WHERE team_id = t.id) + (SELECT COUNT(*) FROM agent_accounts WHERE team_id = t.id) +
	   (SELECT COUNT(*) FROM free_pro WHERE team_id = t.id) + (SELECT COUNT(*) FROM team_domains WHERE team_id = t.id) +
	   (SELECT COUNT(*) FROM app_grants WHERE team_id = t.id) + (SELECT COUNT(*) FROM guest_links WHERE team_id = t.id) +
	   (SELECT COUNT(*) FROM removed_items WHERE team_id = t.id) + (SELECT COUNT(*) FROM alert_messages WHERE team_id = t.id) +
	   (SELECT COUNT(*) FROM alert_deliveries WHERE team_id = t.id) + (SELECT COUNT(*) FROM api_usage WHERE team_id = t.id) +
	   (SELECT COUNT(*) FROM team_members WHERE team_id = t.id AND user_id <> t.owner_id) + (t.plan <> 'free') +
	   (SELECT COUNT(*) FROM audit_log WHERE team_id = t.id AND action LIKE 'billing.%') + COALESCE(t.checkout_at >= ?, 0)
	 FROM teams t WHERE t.id = ? AND t.owner_id = ? FOR UPDATE`

// DeleteUnclaimed is system: the hourly job, or an operator, removes an
// account that nobody has taken over. may is asked once more, of the record
// as it is when the account goes: it may have been used in the meantime.
func (s *Store) DeleteUnclaimed(ctx context.Context, teamID uint64, may func(AgentAccount) bool) (bool, error) {
	gone := false

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		// The row is locked before the rest is read, so that a person who
		// takes the account over at this moment gets it or finds it gone.
		if err := tx.QueryRowContext(ctx,
			`SELECT team_id FROM agent_accounts WHERE team_id = ? AND claimed_at IS NULL FOR UPDATE`, teamID).Scan(new(uint64)); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}

			return err
		}

		a, err := scanAgent(tx.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agent_accounts a WHERE a.team_id = ?`, teamID).Scan)
		if err != nil {
			return err
		}

		if !may(a) {
			return nil
		}

		if err := deleteTeam(ctx, tx, teamID); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND email LIKE '%@`+AgentEmailDomain+`'`, a.UserID); err != nil {
			return err
		}

		gone = true

		return nil
	})

	return gone, err
}

// deleteTeam removes a team that was never paid for. It takes its alerts,
// places, keys and record with it; the first three have no foreign key.
func deleteTeam(ctx context.Context, tx *sql.Tx, teamID uint64) error {
	for _, q := range []string{
		`DELETE FROM alert_deliveries WHERE team_id = ?`,
		`DELETE FROM api_usage WHERE team_id = ?`,
		`DELETE FROM audit_log WHERE team_id = ?`,
		`DELETE FROM teams WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, teamID); err != nil {
			return err
		}
	}

	return nil
}

// takenSQL is what keeps an account a person took over from being removed by
// itself: a plan, a payment, or somebody else in it.
const takenSQL = `SELECT (t.plan <> 'free') + (SELECT COUNT(*) FROM subscriptions WHERE team_id = t.id) + (SELECT COUNT(*) FROM free_pro WHERE team_id = t.id) +
	   (SELECT COUNT(*) FROM team_members WHERE team_id = t.id AND user_id <> t.owner_id) +
	   (SELECT COUNT(*) FROM audit_log WHERE team_id = t.id AND action LIKE 'billing.%') + COALESCE(t.checkout_at >= ?, 0)
	 FROM teams t JOIN agent_accounts a ON a.team_id = t.id WHERE t.id = ? AND t.owner_id = ? AND a.claimed_at IS NOT NULL FOR UPDATE`

// RemoveTaken removes an account its owner took over from an agent, with
// everything in it, and moves their sessions to toID, a team of theirs that
// stays, or with 0 to a new one called fresh. It returns the one they are in. It reports false, and changes nothing, when the account was not taken
// over, is not theirs, was ever paid for, opened a checkout since a time, or
// has somebody else in it.
func (s *Store) RemoveTaken(ctx context.Context, userID, teamID, toID uint64, fresh, salt string, now, since time.Time) (to uint64, gone bool, err error) {
	to = toID

	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var n int

		type check struct {
			sql  string
			args []any
		}

		checks := []check{{takenSQL, []any{T(since), teamID, userID}}}
		if toID != 0 {
			checks = append(checks, check{`SELECT 0 FROM team_members WHERE team_id = ? AND user_id = ? AND team_id <> ? FOR SHARE`, []any{toID, userID, teamID}})
		}

		for _, q := range checks {
			if err := tx.QueryRowContext(ctx, q.sql, q.args...).Scan(&n); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}

				return err
			}

			if n != 0 {
				return nil
			}
		}

		if toID == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO teams (name, owner_id, created_at) VALUES (?, ?, ?)`, fresh, userID, T(now))
			if err != nil {
				return err
			}

			id, err := res.LastInsertId()
			if err != nil {
				return err
			}

			to = uint64(id)

			if _, err := tx.ExecContext(ctx, `INSERT INTO team_members (team_id, user_id, role, created_at) VALUES (?, ?, 'owner', ?)`, to, userID, T(now)); err != nil {
				return err
			}
		}

		if err := moveSessions(ctx, tx, userID, teamID, to, salt); err != nil {
			return err
		}

		if err := deleteTeam(ctx, tx, teamID); err != nil {
			return err
		}

		gone = true

		return nil
	})

	return to, gone, err
}
