package store

import (
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"strings"
	"time"
)

// A guest is a set of alerts nobody signed in for: one Slack or Discord
// channel, or one webhook, and the services it hears about. It is a team with
// no owner and no member, so everything that sends alerts treats it as it
// treats any Free team, and no session can ever open on it. Whoever holds its
// link manages it; guest_links keeps only the link's hash.

// Guest is a guest's channel.
type Guest struct {
	TeamID    uint64
	ChannelID uint64
	Kind      string
	Target    string
	SecretEnc []byte
	Enabled   bool
	// Replaced is the sealed endpoint of the guest that CreateGuest replaced.
	Replaced []byte
}

// guestTeam is the name of a guest's team, for whoever reads the table.
const guestTeam = "Alerts without an account"

func (s *Store) begin(ctx context.Context) (*sql.Tx, error) {
	db, ok := s.DB.(beginner)
	if !ok {
		return nil, errors.New("store: the database cannot open a transaction")
	}

	return db.BeginTx(ctx, nil)
}

// guestTries is how often CreateGuest starts over. Two setups at the same
// moment can each hold what the other waits for, and MySQL then ends one. A
// short random wait, longer each time, keeps them from meeting again.
const guestTries = 7

// CreateGuest stores a guest: its team, channel, rules and link, all or
// nothing. whereHash names the place alerts go to. A guest that already
// sends there is replaced, so one place never hears the same thing twice.
func (s *Store) CreateGuest(ctx context.Context, tokenHash, whereHash string, c AlertChannel, services []uint32, sev uint8, now time.Time) (g Guest, err error) {
	for try := range guestTries {
		if try > 0 {
			select {
			case <-ctx.Done():
				return g, err
			case <-time.After(rand.N(5 * time.Millisecond << try)):
			}
		}

		if g, err = s.createGuest(ctx, tokenHash, whereHash, c, services, sev, now); err == nil {
			break
		}
	}

	return g, err
}

func (s *Store) createGuest(ctx context.Context, tokenHash, whereHash string, c AlertChannel, services []uint32, sev uint8, now time.Time) (Guest, error) {
	g := Guest{Kind: c.Kind, Target: c.Target, SecretEnc: c.SecretEnc, Enabled: true}

	tx, err := s.begin(ctx)
	if err != nil {
		return g, err
	}

	defer func() { _ = tx.Rollback() }() // nothing to undo once committed

	var old uint64

	switch err := tx.QueryRowContext(ctx,
		`SELECT g.team_id, c.secret_enc FROM guest_links g JOIN alert_channels c ON c.team_id = g.team_id
		 WHERE g.where_hash = ? ORDER BY c.id LIMIT 1 FOR UPDATE`, whereHash).Scan(&old, &g.Replaced); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return g, err
	default:
		if _, err := dropGuest(ctx, tx, old); err != nil {
			return g, err
		}
	}

	if g.TeamID, err = inserted(tx.ExecContext(ctx,
		`INSERT INTO teams (name, owner_id, created_at) VALUES (?, NULL, ?)`, guestTeam, T(now))); err != nil {
		return g, err
	}

	if g.ChannelID, err = inserted(tx.ExecContext(ctx,
		`INSERT INTO alert_channels (team_id, kind, target, secret_enc, created_at) VALUES (?, ?, ?, ?, ?)`,
		g.TeamID, c.Kind, c.Target, c.SecretEnc, T(now))); err != nil {
		return g, err
	}

	if err := addGuestRules(ctx, tx, g.TeamID, services, sev, now); err != nil {
		return g, err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO guest_links (token_hash, team_id, where_hash, created_at) VALUES (?, ?, ?, ?)`,
		tokenHash, g.TeamID, whereHash, T(now)); err != nil {
		return g, err
	}

	return g, tx.Commit()
}

func inserted(res sql.Result, err error) (uint64, error) {
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

func addGuestRules(ctx context.Context, tx *sql.Tx, team uint64, services []uint32, sev uint8, now time.Time) error {
	for _, id := range services {
		// user_id 0: nobody signed in made this rule.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO alert_rules (team_id, user_id, service_id, kind, min_severity, created_at) VALUES (?, 0, ?, ?, ?, ?)
			 ON DUPLICATE KEY UPDATE min_severity = VALUES(min_severity)`,
			team, id, RuleStatus, sev, T(now)); err != nil {
			return err
		}
	}

	return nil
}

// GuestByToken is the guest a link opens.
func (s *Store) GuestByToken(ctx context.Context, tokenHash string) (Guest, bool, error) {
	var g Guest

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT c.team_id, c.id, c.kind, c.target, c.secret_enc, c.enabled
		 FROM guest_links g JOIN alert_channels c ON c.team_id = g.team_id
		 WHERE g.token_hash = ? ORDER BY c.id LIMIT 1`, tokenHash).
		Scan(&g.TeamID, &g.ChannelID, &g.Kind, &g.Target, &g.SecretEnc, &g.Enabled))

	return g, ok, err
}

// SetGuestRules makes services, from sev up, all that a guest hears about.
func (s *Store) SetGuestRules(ctx context.Context, teamID uint64, services []uint32, sev uint8, now time.Time) error {
	if len(services) == 0 {
		return errors.New("store: a guest needs a service")
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback() }()

	// The team's row is locked first, so that two saves at once leave the
	// picks of one of them and never more than one of them holds.
	var locked uint64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM teams WHERE id = ? AND owner_id IS NULL FOR UPDATE`, teamID).Scan(&locked); err != nil {
		return err
	}

	args := []any{teamID}
	for _, id := range services {
		args = append(args, id)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM alert_rules WHERE team_id = ? AND service_id NOT IN (`+placeholders(len(services))+`)`, args...); err != nil {
		return err
	}

	if err := addGuestRules(ctx, tx, teamID, services, sev, now); err != nil {
		return err
	}

	return tx.Commit()
}

// DeleteGuest removes a guest with its channel, rules, link and the record of
// what it was sent.
func (s *Store) DeleteGuest(ctx context.Context, teamID uint64) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}

	defer func() { _ = tx.Rollback() }()

	gone, err := dropGuest(ctx, tx, teamID)
	if err != nil {
		return false, err
	}

	return gone, tx.Commit()
}

// dropGuest deletes a team that has no owner. The record of what was sent has
// no foreign key, so it goes by itself, and first. A send under way can still
// add a row to it: PruneDeliveries takes those.
func dropGuest(ctx context.Context, tx *sql.Tx, teamID uint64) (bool, error) {
	if _, err := tx.ExecContext(ctx,
		`DELETE d FROM alert_deliveries d JOIN teams t ON t.id = d.team_id WHERE d.team_id = ? AND t.owner_id IS NULL`, teamID); err != nil {
		return false, err
	}

	return affected(tx.ExecContext(ctx, `DELETE FROM teams WHERE id = ? AND owner_id IS NULL`, teamID))
}

// pruneBatch is how many rows PruneDeliveries deletes at a time.
const pruneBatch = 1000

// PruneDeliveries deletes the record of alerts sent to teams that are gone.
// Rows of team 0 belong to no team: they are how a social post goes out once,
// and they stay. The rows are found first and then deleted by their ids, a
// batch at a time, so the table is not held locked while they are looked for.
func (s *Store) PruneDeliveries(ctx context.Context) error {
	for {
		ids, err := s.ids(ctx,
			`SELECT d.id FROM alert_deliveries d LEFT JOIN teams t ON t.id = d.team_id
			 WHERE t.id IS NULL AND d.team_id <> 0 LIMIT ?`, pruneBatch)
		if err != nil || len(ids) == 0 {
			return err
		}

		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}

		if _, err := s.DB.ExecContext(ctx,
			`DELETE FROM alert_deliveries WHERE id IN (`+placeholders(len(ids))+`)`, args...); err != nil {
			return err
		}

		if len(ids) < pruneBatch {
			return nil
		}
	}
}

// GuestKept is how long a stopped guest is kept after the last send to it.
const GuestKept = 90 * 24 * time.Hour

// PruneGuests deletes the guests that are stopped and have had nothing sent
// to them for GuestKept, with all that DeleteGuest removes. A channel is
// stopped right after a send that failed, so this is that long after it
// stopped, or after the last test of it that failed.
func (s *Store) PruneGuests(ctx context.Context, now time.Time) error {
	before := T(now.Add(-GuestKept))

	teams, err := s.ids(ctx,
		`SELECT g.team_id FROM guest_links g JOIN alert_channels c ON c.team_id = g.team_id
		 WHERE c.enabled = 0 AND c.created_at < ?
		   AND NOT EXISTS (SELECT 1 FROM alert_deliveries d WHERE d.team_id = g.team_id AND d.created_at >= ?)`,
		before, before)
	if err != nil {
		return err
	}

	for _, id := range teams {
		if _, err := s.DeleteGuest(ctx, id); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) ids(ctx context.Context, query string, args ...any) ([]uint64, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []uint64

	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}

		out = append(out, id)
	}

	return out, rows.Err()
}

// GuestsAt is how many guests send to an address of one's own on host, not
// counting the one of the place named by exceptWhere or those that are
// stopped. A webhook's target starts with its host and a space.
func (s *Store) GuestsAt(ctx context.Context, host, exceptWhere string) (int, error) {
	var n int

	like := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(host) + " %"
	err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM guest_links g JOIN alert_channels c ON c.team_id = g.team_id
		 WHERE c.kind = 'webhook' AND c.enabled = 1 AND c.target LIKE ? AND g.where_hash <> ?`, like, exceptWhere).Scan(&n)

	return n, err
}

// GuestAnnounced lists the incidents still open that the guest of a place was
// told are under way.
func (s *Store) GuestAnnounced(ctx context.Context, whereHash string) ([]uint64, error) {
	return s.ids(ctx,
		`SELECT DISTINCT d.incident_id FROM guest_links g JOIN alert_deliveries d ON d.team_id = g.team_id
		 JOIN incidents i ON i.id = d.incident_id AND i.resolved_at IS NULL
		 WHERE g.where_hash = ? AND d.status = ? AND d.event IN ('opened', 'updated', 'ongoing')`,
		whereHash, DeliverySent)
}

// When a guest's channel is stopped: GuestGone answers in a row that the
// address is gone, or GuestFails failures in a row of which the last came at
// least GuestFailSpan after the first.
const (
	GuestGone     = 2
	GuestFails    = 5
	GuestFailSpan = 24 * time.Hour
)

// AnsweredError starts the stored error of a send that was answered with a
// status other than success; the status follows. It is how an answer that
// the address is gone, 404 or 410, is told from other failures.
const AnsweredError = "endpoint answered "

// SilenceGuest stops a guest's channel when its last sends say so. A send
// under way does not count. A channel of a signed-in team is left alone: its
// owner sees the failure on the dashboard.
func (s *Store) SilenceGuest(ctx context.Context, teamID, channelID uint64) error {
	var gone int

	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(l.status = ? AND (l.error LIKE ? OR l.error LIKE ?)), 0) FROM
		   (SELECT status, error FROM alert_deliveries WHERE team_id = ? AND channel_id = ? AND status <> ? ORDER BY id DESC LIMIT ?) l`,
		DeliveryFailed, AnsweredError+"404 %", AnsweredError+"410 %", teamID, channelID, DeliveryPending, GuestGone).Scan(&gone); err != nil {
		return err
	}

	if gone < GuestGone {
		var long bool

		// The failures since the last send that arrived.
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) >= ? AND COALESCE(TIMESTAMPDIFF(SECOND, MIN(created_at), MAX(created_at)), 0) >= ?
			 FROM alert_deliveries WHERE team_id = ? AND channel_id = ? AND status = ? AND id > COALESCE(
			   (SELECT MAX(id) FROM alert_deliveries WHERE team_id = ? AND channel_id = ? AND status = ?), 0)`,
			GuestFails, int(GuestFailSpan/time.Second), teamID, channelID, DeliveryFailed,
			teamID, channelID, DeliverySent).Scan(&long); err != nil || !long {
			return err
		}
	}

	return s.StopGuest(ctx, channelID)
}

// StopGuest stops a guest's channel, or one of an account that an agent
// opened and nobody has taken over.
func (s *Store) StopGuest(ctx context.Context, channelID uint64) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE alert_channels c SET c.enabled = 0 WHERE c.id = ? AND (EXISTS (SELECT 1 FROM guest_links g WHERE g.team_id = c.team_id) OR
		   EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = c.team_id AND a.claimed_at IS NULL))`, channelID)

	return err
}

// WakeGuest starts it again, once a test has reached it.
func (s *Store) WakeGuest(ctx context.Context, channelID uint64) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE alert_channels c JOIN guest_links g ON g.team_id = c.team_id SET c.enabled = 1 WHERE c.id = ?`, channelID)

	return err
}
