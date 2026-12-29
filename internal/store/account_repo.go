package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Every statement below that reads or changes a team's private data carries
// `team_id = ?` here, in the statement, rather than in the handler: a row ID
// taken from a URL can then never reach another team's row. The few
// statements without it are marked "system" and are only called from cron
// jobs or from authentication, never with an ID a visitor supplied.

// User is a row of users.
type User struct {
	ID        uint64
	Email     string
	Name      string
	GoogleSub string
}

// Team is a row of teams. Plan is the raw column value; only
// account/entitlements.go interprets it.
type Team struct {
	ID      uint64
	Name    string
	OwnerID uint64
	Plan    string
}

// Member is one seat of a team. Seat is the member's 1-based position in the
// team's seat order (see seatPosition).
type Member struct {
	UserID uint64
	Email  string
	Name   string
	Role   string
	Seat   int
}

// Membership is one team a user belongs to, with the seat they hold there.
// Plan is the raw column value.
type Membership struct {
	TeamID   uint64
	Name     string
	Plan     string
	Role     string
	JoinedAt time.Time
	Seat     int
	// Taken: an agent opened the account and the person took it over.
	Taken bool
}

// Roles of a team member.
const (
	RoleOwner  = "owner"
	RoleMember = "member"
)

// SessionRow is a session joined with the user and team it belongs to.
type SessionRow struct {
	ID        string
	UserID    uint64
	TeamID    uint64
	CSRF      string
	ExpiresAt time.Time
	Email     string
	Name      string
	TeamName  string
	Plan      string
	Role      string
	// Seat is the user's position in the team's seat order.
	Seat int
	// TimeZone is the zone the person reads times in, "" for UTC, and
	// AlertEmail the address they confirmed for alerts, "" for Email.
	TimeZone   string
	AlertEmail string
}

// Subscription is a row of subscriptions.
type Subscription struct {
	TeamID           uint64
	Provider         string
	ExternalID       string
	CustomerID       string
	Plan             string
	Status           string
	CurrentPeriodEnd time.Time // zero when unknown
	// CancelAtPeriodEnd: the buyer cancelled, and the subscription runs
	// until CurrentPeriodEnd and is not renewed.
	CancelAtPeriodEnd bool
	UpdatedAt         time.Time
}

// APIKey is a row of api_keys without the hash.
type APIKey struct {
	ID         uint64
	Name       string
	Prefix     string
	CreatedAt  time.Time
	LastUsedAt time.Time // zero if never used
	RevokedAt  time.Time // zero while active
}

// APIKeyOwner is what authenticating an API key yields.
type APIKeyOwner struct {
	KeyID  uint64
	TeamID uint64
	Plan   string
}

// PrivateTarget is a row of private_targets.
type PrivateTarget struct {
	ID             uint64
	TeamID         uint64
	Name           string
	Kind           string
	BaseURL        string
	Model          string
	CredentialsEnc []byte
	// ReportHash is the SHA-256 of a reported check's token. It is set only
	// when the target is created; a row read back carries Reported instead.
	ReportHash string
	// Reported marks a check the customer runs and reports: it has no
	// credentials and our cron never runs it.
	Reported bool
	// ServiceID is the catalog service whose official status is shown
	// beside the target; zero when it names none.
	ServiceID     uint32
	EveryS        uint32
	Enabled       bool
	LastClass     int // -1 until the first check
	LastTTFTMS    int // -1 when not measured
	LastCheckedAt time.Time
	// FailStreak counts the checks in a row that failed, and FailingSince
	// is when the first of them ran (zero while the streak is zero).
	FailStreak   int
	FailingSince time.Time
	CreatedAt    time.Time
	// Service marks a website or endpoint added under My services, which
	// has a runner of its own (services_repo.go).
	Service bool
}

// DueTarget is a private target that should run now, with what the
// entitlement check needs.
type DueTarget struct {
	PrivateTarget
	Plan string
	// Position is the 1-based rank of the target among its team's targets,
	// oldest first. A team that downgraded keeps its rows; only the first
	// N the plan allows still run.
	Position int
}

// NewsletterSub is a row of newsletter_subscribers.
type NewsletterSub struct {
	Email        string
	Confirmed    bool
	Unsubscribed bool
}

func found(err error) (bool, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	return err == nil, err
}

func affected(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}

	n, err := res.RowsAffected()

	return n > 0, err
}

// ---- users and teams ----

const userCols = `id, email, name, COALESCE(google_sub, '')`

// UserByEmail is system: it is how sign-in finds the account.
func (s *Store) UserByEmail(ctx context.Context, email string) (User, bool, error) {
	var u User

	ok, err := found(s.DB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE email = ?`, email).
		Scan(&u.ID, &u.Email, &u.Name, &u.GoogleSub))

	return u, ok, err
}

// UserByGoogleSub is system: it is how Google sign-in finds the account.
func (s *Store) UserByGoogleSub(ctx context.Context, sub string) (User, bool, error) {
	var u User

	ok, err := found(s.DB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE google_sub = ?`, sub).
		Scan(&u.ID, &u.Email, &u.Name, &u.GoogleSub))

	return u, ok, err
}

// CreateUser inserts a user. An empty googleSub is stored as NULL so the
// unique index does not see it.
func (s *Store) CreateUser(ctx context.Context, email, name, googleSub string, now time.Time) (uint64, error) {
	var sub any
	if googleSub != "" {
		sub = googleSub
	}

	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO users (email, name, google_sub, created_at) VALUES (?, ?, ?, ?)`, email, name, sub, T(now))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

// LinkGoogle records the Google subject on an account found by email.
func (s *Store) LinkGoogle(ctx context.Context, userID uint64, sub, name string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE users SET google_sub = ?, name = IF(name = '', ?, name) WHERE id = ?`, sub, name, userID)

	return err
}

// TouchLogin stamps last_login_at.
func (s *Store) TouchLogin(ctx context.Context, userID uint64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, T(now), userID)

	return err
}

// CreateTeam inserts a team and its owner's seat.
func (s *Store) CreateTeam(ctx context.Context, name string, ownerID uint64, now time.Time) (uint64, error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO teams (name, owner_id, created_at) VALUES (?, ?, ?)`, name, ownerID, T(now))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	_, err = s.AddMember(ctx, uint64(id), ownerID, RoleOwner, now)

	return uint64(id), err
}

// seatPosition is the 1-based seat of membership m in its team: the members
// of that team that sort at or before it, the owner first, then by the time
// they joined, then by user ID. A team that downgraded keeps its rows; only
// the first N seats the plan includes can still act in it, and which N is
// decided in account/entitlements.go, never here. It is one expression so
// that the session lookup, the member list and the list of a user's teams
// cannot disagree.
const seatPosition = `(SELECT COUNT(*) FROM team_members o WHERE o.team_id = m.team_id AND (
	(o.role = 'owner') > (m.role = 'owner')
	OR ((o.role = 'owner') = (m.role = 'owner')
	  AND (o.created_at < m.created_at OR (o.created_at = m.created_at AND o.user_id <= m.user_id)))))`

// Memberships is system: it lists every team of the signing-in or signed-in
// user, their own first, with the seat they hold in each. Which of them a
// session opens on is decided by the caller.
func (s *Store) Memberships(ctx context.Context, userID uint64) ([]Membership, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT t.id, t.name, t.plan, m.role, m.created_at, `+seatPosition+`,
		   EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = t.id)
		 FROM team_members m JOIN teams t ON t.id = m.team_id
		 WHERE m.user_id = ? ORDER BY (m.role = 'owner') DESC, m.created_at, m.team_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Membership

	for rows.Next() {
		var (
			m      Membership
			joined Time
		)

		if err := rows.Scan(&m.TeamID, &m.Name, &m.Plan, &m.Role, &joined, &m.Seat, &m.Taken); err != nil {
			return nil, err
		}

		m.JoinedAt = joined.Time
		out = append(out, m)
	}

	return out, rows.Err()
}

// TeamByID returns the caller's own team.
func (s *Store) TeamByID(ctx context.Context, teamID uint64) (Team, bool, error) {
	var t Team

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT id, name, COALESCE(owner_id, 0), plan FROM teams WHERE id = ?`, teamID).Scan(&t.ID, &t.Name, &t.OwnerID, &t.Plan))

	return t, ok, err
}

// SetTeamPlan is system: only the billing webhooks call it.
func (s *Store) SetTeamPlan(ctx context.Context, teamID uint64, plan string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE teams SET plan = ? WHERE id = ?`, plan, teamID)

	return err
}

// Members lists the seats of a team, in seat order.
func (s *Store) Members(ctx context.Context, teamID uint64) ([]Member, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT u.id, u.email, u.name, m.role, `+seatPosition+` AS seat
		 FROM team_members m JOIN users u ON u.id = m.user_id
		 WHERE m.team_id = ? ORDER BY seat`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Member

	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.UserID, &m.Email, &m.Name, &m.Role, &m.Seat); err != nil {
			return nil, err
		}

		out = append(out, m)
	}

	return out, rows.Err()
}

// CountMembers counts the seats in use.
func (s *Store) CountMembers(ctx context.Context, teamID uint64) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM team_members WHERE team_id = ?`, teamID).Scan(&n)

	return n, err
}

// AddMember gives a user a seat. It reports false when they already had one.
func (s *Store) AddMember(ctx context.Context, teamID, userID uint64, role string, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO team_members (team_id, user_id, role, created_at) VALUES (?, ?, ?, ?)`,
		teamID, userID, role, T(now)))
}

// RemoveMember takes a seat away. The owner's is never taken: a team with no
// owner has nobody who can bill it, invite to it or be asked about it, and
// the statement says so rather than the caller having to remember. It
// reports false when there was no such seat.
//
// The person's email channel in the team goes with the seat, in the same
// transaction: left behind, it would keep mailing them the team's alerts.
func (s *Store) RemoveMember(ctx context.Context, teamID, userID uint64) (bool, error) {
	gone := false

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		ok, err := affected(tx.ExecContext(ctx,
			`DELETE FROM team_members WHERE team_id = ? AND user_id = ? AND role <> ?`, teamID, userID, RoleOwner))
		if err != nil || !ok {
			return err
		}

		gone = true

		return dropEmailChannels(ctx, tx, teamID, userID)
	})

	return gone && err == nil, err
}

// DropSessionsIn signs out the sessions a user holds in one team. Without
// their seat row SessionByID no longer finds them, so this only clears rows
// the sweep would otherwise keep until they expire.
func (s *Store) DropSessionsIn(ctx context.Context, teamID, userID uint64) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE team_id = ? AND user_id = ?`, teamID, userID); err != nil {
		return err
	}

	// The apps they connected in that team end too: a person who comes back
	// is asked again.
	_, err := s.DB.ExecContext(ctx, `DELETE FROM app_grants WHERE team_id = ? AND user_id = ?`, teamID, userID)

	return err
}

// ---- sessions and magic links ----

// CreateSession stores a session under the hash of its cookie value.
func (s *Store) CreateSession(ctx context.Context, id string, userID, teamID uint64, csrf string, now, expires time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO sessions (id, user_id, team_id, csrf, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, userID, teamID, csrf, T(now), T(expires))

	return err
}

// SessionByID returns a live session. The join on team_members means a user
// removed from a team loses the session with the seat row. The seat's
// position is read in the same statement, so a plan change is seen by the
// very next request.
func (s *Store) SessionByID(ctx context.Context, id string, now time.Time) (SessionRow, bool, error) {
	var (
		r   SessionRow
		exp Time
	)

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT s.id, s.user_id, s.team_id, s.csrf, s.expires_at, u.email, u.name, t.name, t.plan, m.role, `+seatPosition+`,
		   u.time_zone, COALESCE(u.alert_email, '')
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 JOIN teams t ON t.id = s.team_id
		 JOIN team_members m ON m.team_id = s.team_id AND m.user_id = s.user_id
		 WHERE s.id = ? AND s.expires_at > ?`, id, T(now)).
		Scan(&r.ID, &r.UserID, &r.TeamID, &r.CSRF, &exp, &r.Email, &r.Name, &r.TeamName, &r.Plan, &r.Role, &r.Seat,
			&r.TimeZone, &r.AlertEmail))
	r.ExpiresAt = exp.Time

	return r, ok, err
}

// SwitchSessionTeam moves one session to another team of the same user and
// replaces its CSRF token. The membership is checked by the join, against the
// session's own user, in the statement that moves it: a team ID the user has
// no seat row in changes nothing and is reported as false. Other sessions of
// the user are not touched. The new token means a form rendered for the old
// team cannot be submitted into the new one.
func (s *Store) SwitchSessionTeam(ctx context.Context, id string, teamID uint64, csrf string, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE sessions s JOIN team_members m ON m.user_id = s.user_id AND m.team_id = ?
		 SET s.team_id = m.team_id, s.csrf = ? WHERE s.id = ? AND s.expires_at > ?`, teamID, csrf, id, T(now)))
}

// DeleteSession signs a session out.
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)

	return err
}

// DeleteOtherSessions signs a person out everywhere but in the session with
// this id.
func (s *Store) DeleteOtherSessions(ctx context.Context, userID uint64, keep string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id <> ?`, userID, keep)

	return err
}

// SweepAuth is system: it drops expired sessions, magic links, links that
// were to confirm an alert address and passwords nobody proved an address for.
func (s *Store) SweepAuth(ctx context.Context, now time.Time) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, T(now)); err != nil {
		return err
	}

	if _, err := s.DB.ExecContext(ctx, `DELETE FROM magic_links WHERE expires_at <= ?`, T(now)); err != nil {
		return err
	}

	if _, err := s.DB.ExecContext(ctx, `DELETE FROM pending_passwords WHERE expires_at <= ?`, T(now)); err != nil {
		return err
	}

	_, err := s.DB.ExecContext(ctx, `DELETE FROM alert_email_links WHERE expires_at <= ?`, T(now))

	return err
}

// CreateMagicLink stores the hash of a sign-in token.
func (s *Store) CreateMagicLink(ctx context.Context, tokenHash, email string, now, expires time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO magic_links (token_hash, email, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		tokenHash, email, T(now), T(expires))

	return err
}

// MagicLinkUsable reports whether a sign-in link is unused and unexpired,
// without using it up. Opening the link only looks; pressing "Sign in" on the
// page it leads to is what uses it, so a mail scanner that opens every link
// first does not spend it.
func (s *Store) MagicLinkUsable(ctx context.Context, tokenHash string, now time.Time) (bool, error) {
	var one int

	return found(s.DB.QueryRowContext(ctx,
		`SELECT 1 FROM magic_links WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`,
		tokenHash, T(now)).Scan(&one))
}

// ConsumeMagicLink marks a token used and returns its email. The UPDATE is
// the single-use check: of two concurrent requests only one changes the row.
func (s *Store) ConsumeMagicLink(ctx context.Context, tokenHash string, now time.Time) (string, bool, error) {
	ok, err := affected(s.DB.ExecContext(ctx,
		`UPDATE magic_links SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`,
		T(now), tokenHash, T(now)))
	if err != nil || !ok {
		return "", false, err
	}

	var (
		email string
		made  Time
	)

	ok, err = found(s.DB.QueryRowContext(ctx,
		`SELECT email, created_at FROM magic_links WHERE token_hash = ?`, tokenHash).Scan(&email, &made))
	if err != nil || !ok {
		return email, ok, err
	}

	// The link and the code of one email: with one, the other is used too.
	_, err = s.DB.ExecContext(ctx,
		`UPDATE magic_links SET used_at = ? WHERE email = ? AND created_at = ? AND used_at IS NULL`, T(now), email, T(made.Time))

	return email, err == nil, err
}

// ---- billing ----

// InsertBillingEvent records a webhook event. It reports false when the
// event was already recorded, which is the idempotency check. A duplicate
// key changes nothing and affects no row; any other problem with the row,
// such as a provider the column does not take, is an error. INSERT IGNORE
// would make that a warning, store the row with an empty provider and
// report it as new.
func (s *Store) InsertBillingEvent(ctx context.Context, provider, eventID string, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`INSERT INTO billing_events (provider, event_id, received_at) VALUES (?, ?, ?)
		 ON DUPLICATE KEY UPDATE event_id = event_id`,
		provider, eventID, T(now)))
}

// DeleteBillingEvent forgets an event whose processing failed, so that the
// provider's retry is processed rather than acknowledged as a duplicate.
func (s *Store) DeleteBillingEvent(ctx context.Context, provider, eventID string) error {
	_, err := s.DB.ExecContext(ctx,
		`DELETE FROM billing_events WHERE provider = ? AND event_id = ?`, provider, eventID)

	return err
}

// UpsertSubscription writes the team's one subscription row.
func (s *Store) UpsertSubscription(ctx context.Context, sub Subscription) error {
	end := NT(sub.CurrentPeriodEnd)
	at := T(sub.UpdatedAt)

	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO subscriptions (team_id, provider, external_id, customer_id, plan, status, current_period_end, cancel_at_period_end, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE provider = ?, external_id = ?, customer_id = IF(? = '', customer_id, ?),
		   plan = ?, status = ?, current_period_end = ?, cancel_at_period_end = ?, updated_at = ?`,
		sub.TeamID, sub.Provider, sub.ExternalID, sub.CustomerID, sub.Plan, sub.Status, end, sub.CancelAtPeriodEnd, at,
		sub.Provider, sub.ExternalID, sub.CustomerID, sub.CustomerID, sub.Plan, sub.Status, end, sub.CancelAtPeriodEnd, at)

	return err
}

// UpdateSubscriptionIf sets the status of a subscription and whether it ends
// with its period, only while the row is still as was read: the same team and
// subscription, the same status, and not written since. It reports whether it
// changed the row.
func (s *Store) UpdateSubscriptionIf(ctx context.Context, was Subscription, status string, cancelAtEnd bool, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE subscriptions SET status = ?, cancel_at_period_end = ?, updated_at = ?
		 WHERE team_id = ? AND external_id = ? AND status = ? AND updated_at = ?`,
		status, cancelAtEnd, T(now), was.TeamID, was.ExternalID, was.Status, T(was.UpdatedAt)))
}

const subCols = `team_id, provider, external_id, customer_id, plan, status, current_period_end, cancel_at_period_end, updated_at`

func scanSub(row *sql.Row) (Subscription, bool, error) {
	var (
		sub      Subscription
		end, upd Time
	)

	ok, err := found(row.Scan(&sub.TeamID, &sub.Provider, &sub.ExternalID, &sub.CustomerID, &sub.Plan, &sub.Status, &end, &sub.CancelAtPeriodEnd, &upd))
	sub.CurrentPeriodEnd, sub.UpdatedAt = end.Time, upd.Time

	return sub, ok, err
}

// SubscriptionByTeam returns the caller's own subscription.
func (s *Store) SubscriptionByTeam(ctx context.Context, teamID uint64) (Subscription, bool, error) {
	return scanSub(s.DB.QueryRowContext(ctx, `SELECT `+subCols+` FROM subscriptions WHERE team_id = ?`, teamID))
}

// SubscriptionByExternal is system: a webhook that carries no team finds it
// through the provider's subscription ID.
func (s *Store) SubscriptionByExternal(ctx context.Context, provider, externalID string) (Subscription, bool, error) {
	return scanSub(s.DB.QueryRowContext(ctx,
		`SELECT `+subCols+` FROM subscriptions WHERE provider = ? AND external_id = ?`, provider, externalID))
}

// ---- API keys ----

// CreateAPIKey stores the hash and display prefix of a new key.
func (s *Store) CreateAPIKey(ctx context.Context, teamID uint64, name, keyHash, prefix string, now time.Time) (uint64, error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO api_keys (team_id, name, key_hash, prefix, created_at) VALUES (?, ?, ?, ?, ?)`,
		teamID, name, keyHash, prefix, T(now))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

// APIKeys lists a team's keys, newest first.
func (s *Store) APIKeys(ctx context.Context, teamID uint64) ([]APIKey, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, name, prefix, created_at, last_used_at, revoked_at FROM api_keys
		 WHERE team_id = ? ORDER BY id DESC`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []APIKey

	for rows.Next() {
		var (
			k                APIKey
			created, used, r Time
		)

		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &created, &used, &r); err != nil {
			return nil, err
		}

		k.CreatedAt, k.LastUsedAt, k.RevokedAt = created.Time, used.Time, r.Time
		out = append(out, k)
	}

	return out, rows.Err()
}

// RevokeAPIKey revokes one of the team's keys.
func (s *Store) RevokeAPIKey(ctx context.Context, teamID, id uint64, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE api_keys SET revoked_at = ? WHERE team_id = ? AND id = ? AND revoked_at IS NULL`, T(now), teamID, id))
}

// APIKeyByHash is system: it is how an API request finds its team.
func (s *Store) APIKeyByHash(ctx context.Context, keyHash string) (APIKeyOwner, bool, error) {
	var o APIKeyOwner

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT k.id, k.team_id, t.plan FROM api_keys k JOIN teams t ON t.id = k.team_id
		 WHERE k.key_hash = ? AND k.revoked_at IS NULL`, keyHash).Scan(&o.KeyID, &o.TeamID, &o.Plan))

	return o, ok, err
}

// TouchAPIKey is system: the usage flush stamps last_used_at.
func (s *Store) TouchAPIKey(ctx context.Context, id uint64, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, T(at), id)

	return err
}

// AddAPIUsage is system: it adds calls to a team's month.
func (s *Store) AddAPIUsage(ctx context.Context, teamID uint64, month string, calls int64) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO api_usage (team_id, month, calls) VALUES (?, ?, ?)
		 ON DUPLICATE KEY UPDATE calls = calls + ?`, teamID, month, calls, calls)

	return err
}

// APIUsage is system: it loads every team's count for a month at boot.
func (s *Store) APIUsage(ctx context.Context, month string) (map[uint64]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT team_id, calls FROM api_usage WHERE month = ?`, month)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[uint64]int64{}

	for rows.Next() {
		var (
			id uint64
			n  int64
		)

		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}

		out[id] = n
	}

	return out, rows.Err()
}

// ---- private probe targets ----

const targetCols = `p.id, p.team_id, p.name, p.kind, p.base_url, p.model, p.credentials_enc, p.report_hash IS NOT NULL, COALESCE(p.service_id, 0), p.every_s, p.enabled,
	p.last_class, p.last_ttft_ms, p.last_checked_at, p.fail_streak, p.failing_since, p.created_at, p.service`

func scanTarget(rows *sql.Rows, extra ...any) (PrivateTarget, error) {
	var (
		t                         PrivateTarget
		class, ttft               sql.NullInt64
		checked, failing, created Time
	)

	dest := append([]any{&t.ID, &t.TeamID, &t.Name, &t.Kind, &t.BaseURL, &t.Model, &t.CredentialsEnc, &t.Reported, &t.ServiceID, &t.EveryS, &t.Enabled,
		&class, &ttft, &checked, &t.FailStreak, &failing, &created, &t.Service}, extra...)
	if err := rows.Scan(dest...); err != nil {
		return t, err
	}

	t.LastClass, t.LastTTFTMS = -1, -1
	if class.Valid {
		t.LastClass = int(class.Int64)
	}

	if ttft.Valid {
		t.LastTTFTMS = int(ttft.Int64)
	}

	t.LastCheckedAt, t.FailingSince, t.CreatedAt = checked.Time, failing.Time, created.Time

	return t, nil
}

// CreatePrivateTarget stores a target: one we run with its encrypted
// credentials, or one the customer reports with its token's hash.
func (s *Store) CreatePrivateTarget(ctx context.Context, t PrivateTarget, now time.Time) (uint64, error) {
	var report, service any
	if t.ReportHash != "" {
		report = t.ReportHash
	}

	if t.ServiceID != 0 {
		service = t.ServiceID
	}

	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO private_targets (team_id, name, kind, base_url, model, credentials_enc, report_hash, service_id, every_s, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.TeamID, t.Name, t.Kind, t.BaseURL, t.Model, t.CredentialsEnc, report, service, t.EveryS, T(now))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

// PrivateTargets lists a team's targets, oldest first.
func (s *Store) PrivateTargets(ctx context.Context, teamID uint64) ([]PrivateTarget, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+targetCols+` FROM private_targets p WHERE p.team_id = ? ORDER BY p.id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PrivateTarget

	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}

		out = append(out, t)
	}

	return out, rows.Err()
}

// CountPrivateTargets counts a team's targets.
func (s *Store) CountPrivateTargets(ctx context.Context, teamID uint64) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM private_targets WHERE team_id = ?`, teamID).Scan(&n)

	return n, err
}

// DeletePrivateTarget removes one of the team's targets.
func (s *Store) DeletePrivateTarget(ctx context.Context, teamID, id uint64) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM private_targets WHERE team_id = ? AND id = ?`, teamID, id))
}

// DuePrivateTargets is system: the probe cron reads every target whose
// interval has elapsed.
func (s *Store) DuePrivateTargets(ctx context.Context, now time.Time) ([]DueTarget, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+targetCols+`, t.plan,
		   (SELECT COUNT(*) FROM private_targets o WHERE o.team_id = p.team_id AND o.id <= p.id)
		 FROM private_targets p JOIN teams t ON t.id = p.team_id
		 WHERE p.enabled = 1 AND p.report_hash IS NULL
		   AND (p.last_checked_at IS NULL OR p.last_checked_at <= DATE_SUB(?, INTERVAL p.every_s SECOND))
		 ORDER BY p.id`, T(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DueTarget

	for rows.Next() {
		var d DueTarget

		t, err := scanTarget(rows, &d.Plan, &d.Position)
		if err != nil {
			return nil, err
		}

		d.PrivateTarget = t
		out = append(out, d)
	}

	return out, rows.Err()
}

// ReportedTarget is system: the report endpoint finds the check a token
// belongs to, with what the entitlement check needs.
func (s *Store) ReportedTarget(ctx context.Context, reportHash string) (DueTarget, bool, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+targetCols+`, t.plan,
		   (SELECT COUNT(*) FROM private_targets o WHERE o.team_id = p.team_id AND o.id <= p.id)
		 FROM private_targets p JOIN teams t ON t.id = p.team_id
		 WHERE p.report_hash = ?`, reportHash)
	if err != nil {
		return DueTarget{}, false, err
	}
	defer rows.Close()

	if !rows.Next() {
		return DueTarget{}, false, rows.Err()
	}

	var d DueTarget

	t, err := scanTarget(rows, &d.Plan, &d.Position)
	if err != nil {
		return DueTarget{}, false, err
	}

	d.PrivateTarget = t

	return d, true, rows.Err()
}

// PrivateResult is the outcome of one private probe, with the failure streak
// it leaves the target in.
type PrivateResult struct {
	Class  uint8
	TTFTMS int // below zero is stored as NULL
	At     time.Time
	Streak int
	// FailingSince is stored as NULL when zero.
	FailingSince time.Time
}

// SavePrivateResult stores the outcome of a private probe.
func (s *Store) SavePrivateResult(ctx context.Context, teamID, id uint64, r PrivateResult) error {
	var ttft, since any
	if r.TTFTMS >= 0 {
		ttft = r.TTFTMS
	}

	if !r.FailingSince.IsZero() {
		since = T(r.FailingSince)
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE private_targets SET last_class = ?, last_ttft_ms = ?, last_checked_at = ?, fail_streak = ?, failing_since = ?
		  WHERE team_id = ? AND id = ?`,
		r.Class, ttft, T(r.At), r.Streak, since, teamID, id)

	return err
}

// ---- newsletter ----

// NewsletterByEmail returns the state of a subscriber.
func (s *Store) NewsletterByEmail(ctx context.Context, email string) (NewsletterSub, bool, error) {
	var (
		n         NewsletterSub
		conf, uns Time
	)

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT email, confirmed_at, unsubscribed_at FROM newsletter_subscribers WHERE email = ?`, email).
		Scan(&n.Email, &conf, &uns))
	n.Confirmed, n.Unsubscribed = conf.Valid, uns.Valid

	return n, ok, err
}

// NewsletterByToken returns the state of the subscriber a link's token
// stands for.
func (s *Store) NewsletterByToken(ctx context.Context, tokenHash string) (NewsletterSub, bool, error) {
	var (
		n         NewsletterSub
		conf, uns Time
	)

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT email, confirmed_at, unsubscribed_at FROM newsletter_subscribers WHERE token_hash = ?`, tokenHash).
		Scan(&n.Email, &conf, &uns))
	n.Confirmed, n.Unsubscribed = conf.Valid, uns.Valid

	return n, ok, err
}

// InsertNewsletter adds an unconfirmed subscriber.
func (s *Store) InsertNewsletter(ctx context.Context, email, tokenHash string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO newsletter_subscribers (email, token_hash, created_at) VALUES (?, ?, ?)`,
		email, tokenHash, T(now))

	return err
}

// ResetNewsletter starts the double opt-in again for an address that never
// confirmed or that unsubscribed.
func (s *Store) ResetNewsletter(ctx context.Context, email, tokenHash string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE newsletter_subscribers SET token_hash = ?, confirmed_at = NULL, unsubscribed_at = NULL WHERE email = ?`,
		tokenHash, email)

	return err
}

// JoinNewsletter subscribes an address that its owner signed in with, so no
// confirmation mail is needed. It is the same row the home page's form and the
// unsubscribe link use: there is one answer per address, the latest.
func (s *Store) JoinNewsletter(ctx context.Context, email, tokenHash string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO newsletter_subscribers (email, token_hash, created_at, confirmed_at) VALUES (?, ?, ?, ?) AS new
		 ON DUPLICATE KEY UPDATE token_hash = new.token_hash,
		 confirmed_at = COALESCE(newsletter_subscribers.confirmed_at, new.confirmed_at), unsubscribed_at = NULL`,
		email, tokenHash, T(now), T(now))

	return err
}

// LeaveNewsletter stops the weekly email for an address. An address that is
// not on the list stays off it.
func (s *Store) LeaveNewsletter(ctx context.Context, email string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE newsletter_subscribers SET unsubscribed_at = COALESCE(unsubscribed_at, ?) WHERE email = ?`, T(now), email)

	return err
}

// WeeklyAsked reports whether a user has answered the offer of the weekly
// email.
func (s *Store) WeeklyAsked(ctx context.Context, userID uint64) (bool, error) {
	var at Time

	_, err := found(s.DB.QueryRowContext(ctx, `SELECT weekly_asked_at FROM users WHERE id = ?`, userID).Scan(&at))

	return at.Valid, err
}

// MarkWeeklyAsked records that a user answered the offer.
func (s *Store) MarkWeeklyAsked(ctx context.Context, userID uint64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE users SET weekly_asked_at = COALESCE(weekly_asked_at, ?) WHERE id = ?`, T(now), userID)

	return err
}

// ConfirmNewsletter completes the double opt-in. The token of an address
// that unsubscribed confirms nothing: the confirm link carries the same token
// as the unsubscribe link and outlives it, and coming back takes a new signup
// (ResetNewsletter).
func (s *Store) ConfirmNewsletter(ctx context.Context, tokenHash string, now time.Time) (bool, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM newsletter_subscribers WHERE token_hash = ? AND unsubscribed_at IS NULL`, tokenHash).Scan(&n); err != nil || n == 0 {
		return false, err
	}

	// A second click on the link changes no row and is still a success.
	_, err := s.DB.ExecContext(ctx,
		`UPDATE newsletter_subscribers SET confirmed_at = COALESCE(confirmed_at, ?)
		 WHERE token_hash = ? AND unsubscribed_at IS NULL`, T(now), tokenHash)

	return err == nil, err
}

// UnsubscribeNewsletter stops the digest for the holder of a token.
func (s *Store) UnsubscribeNewsletter(ctx context.Context, tokenHash string, now time.Time) (bool, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM newsletter_subscribers WHERE token_hash = ?`, tokenHash).Scan(&n); err != nil || n == 0 {
		return false, err
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE newsletter_subscribers SET unsubscribed_at = COALESCE(unsubscribed_at, ?) WHERE token_hash = ?`,
		T(now), tokenHash)

	return err == nil, err
}

// NewsletterRecipients is system: the weekly digest reads who confirmed.
func (s *Store) NewsletterRecipients(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT email FROM newsletter_subscribers WHERE confirmed_at IS NOT NULL AND unsubscribed_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string

	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}

		out = append(out, e)
	}

	return out, rows.Err()
}
