package store

import (
	"context"
	"strings"
	"time"
)

// AlertRule is a row of alert_rules.
type AlertRule struct {
	ID          uint64
	TeamID      uint64
	UserID      uint64
	ServiceID   uint32
	Kind        string
	MinSeverity uint8
	Enabled     bool
	CreatedAt   time.Time
}

// Kinds of alert rule.
const (
	RuleStatus = "status"
	RuleDrift  = "drift"
)

// AlertChannel is a row of alert_channels. SecretEnc is only filled by
// EnabledChannels, for sending; the listing the UI uses never reads it.
type AlertChannel struct {
	ID        uint64
	TeamID    uint64
	Kind      string
	Target    string
	SecretEnc []byte
	HasSecret bool
	Enabled   bool
	CreatedAt time.Time
	// The channel's latest delivery, alert or test, as AlertChannels reads
	// it: its status ("" when nothing was sent yet), error and time.
	LastStatus string
	LastError  string
	LastAt     time.Time
}

// RuleMatch is a rule that fires for an event, with what the entitlement
// check needs.
type RuleMatch struct {
	RuleID uint64
	TeamID uint64
	Plan   string
	// Position is the 1-based rank of the rule's service among the services
	// the team has rules for, oldest first. A team that downgraded keeps its
	// rules; only the first N services the plan allows still alert.
	Position int
}

// Delivery is a row of alert_deliveries to insert.
type Delivery struct {
	TeamID     uint64
	RuleID     uint64
	ChannelID  uint64
	IncidentID uint64
	Event      string
	DedupeKey  string
}

// Delivery outcomes.
const (
	DeliveryPending = "pending"
	DeliverySent    = "sent"
	DeliveryFailed  = "failed"
	// DeliveryDigest is an email alert of a plan without instant email,
	// waiting for the team's daily digest; DeliveryDigested is one the
	// digest has carried.
	DeliveryDigest   = "digest"
	DeliveryDigested = "digested"
	// DeliveryCapped is an email alert not sent because the site's emails
	// for the day were used up. The team's other channels still had it.
	DeliveryCapped = "capped"
)

// DigestItem is an alert waiting for a daily digest, with the email channel
// it goes to.
type DigestItem struct {
	ID        uint64
	TeamID    uint64
	ChannelID uint64
	To        string
	Line      string
	CreatedAt time.Time
}

// AlertRules lists a team's rules.
func (s *Store) AlertRules(ctx context.Context, teamID uint64) ([]AlertRule, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, team_id, user_id, service_id, kind, min_severity, enabled, created_at
		 FROM alert_rules WHERE team_id = ? ORDER BY id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AlertRule

	for rows.Next() {
		var (
			r       AlertRule
			created Time
		)

		if err := rows.Scan(&r.ID, &r.TeamID, &r.UserID, &r.ServiceID, &r.Kind, &r.MinSeverity, &r.Enabled, &created); err != nil {
			return nil, err
		}

		r.CreatedAt = created.Time
		out = append(out, r)
	}

	return out, rows.Err()
}

// CountAlertServices counts the services a team has rules for, leaving out
// one service: a second rule for a service already covered uses no allowance.
func (s *Store) CountAlertServices(ctx context.Context, teamID uint64, except uint32) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT service_id) FROM alert_rules WHERE team_id = ? AND service_id <> ?`, teamID, except).Scan(&n)

	return n, err
}

// CreateAlertRule adds a rule. It reports false when the team already has
// that rule.
func (s *Store) CreateAlertRule(ctx context.Context, r AlertRule, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO alert_rules (team_id, user_id, service_id, kind, min_severity, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`, r.TeamID, r.UserID, r.ServiceID, r.Kind, r.MinSeverity, T(now)))
}

// DeleteAlertRule removes one of the team's rules.
func (s *Store) DeleteAlertRule(ctx context.Context, teamID, id uint64) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM alert_rules WHERE team_id = ? AND id = ?`, teamID, id))
}

// AlertChannels lists a team's channels without their secrets.
func (s *Store) AlertChannels(ctx context.Context, teamID uint64) ([]AlertChannel, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, c.team_id, c.kind, c.target, c.secret_enc IS NOT NULL, c.enabled, c.created_at,
		   COALESCE(d.status, ''), COALESCE(d.error, ''), COALESCE(d.sent_at, d.created_at)
		 FROM alert_channels c
		 LEFT JOIN alert_deliveries d ON d.id =
		   (SELECT MAX(x.id) FROM alert_deliveries x WHERE x.team_id = c.team_id AND x.channel_id = c.id)
		 WHERE c.team_id = ? ORDER BY c.id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AlertChannel

	for rows.Next() {
		var (
			c       AlertChannel
			created Time
			last    Time
		)

		if err := rows.Scan(&c.ID, &c.TeamID, &c.Kind, &c.Target, &c.HasSecret, &c.Enabled, &created,
			&c.LastStatus, &c.LastError, &last); err != nil {
			return nil, err
		}

		c.CreatedAt = created.Time
		c.LastAt = last.Time
		out = append(out, c)
	}

	return out, rows.Err()
}

// EnabledChannels returns a team's enabled channels with their encrypted
// secrets. Only the dispatcher calls it, with a team ID taken from a rule.
func (s *Store) EnabledChannels(ctx context.Context, teamID uint64) ([]AlertChannel, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, team_id, kind, target, secret_enc FROM alert_channels
		 WHERE team_id = ? AND enabled = 1 ORDER BY id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AlertChannel

	for rows.Next() {
		c := AlertChannel{Enabled: true}
		if err := rows.Scan(&c.ID, &c.TeamID, &c.Kind, &c.Target, &c.SecretEnc); err != nil {
			return nil, err
		}

		c.HasSecret = len(c.SecretEnc) > 0
		out = append(out, c)
	}

	return out, rows.Err()
}

// ChannelsOfTeams is EnabledChannels for many teams in one query per
// teamsChunk teams: the channels of every team a rule matched, for one
// event. A team with no enabled channel has no entry.
func (s *Store) ChannelsOfTeams(ctx context.Context, teamIDs []uint64) (map[uint64][]AlertChannel, error) {
	out := map[uint64][]AlertChannel{}

	for start := 0; start < len(teamIDs); start += teamsChunk {
		chunk := teamIDs[start:min(start+teamsChunk, len(teamIDs))]
		args := make([]any, len(chunk))

		for i, id := range chunk {
			args[i] = id
		}

		rows, err := s.DB.QueryContext(ctx,
			`SELECT id, team_id, kind, target, secret_enc FROM alert_channels
			 WHERE team_id IN (?`+strings.Repeat(", ?", len(chunk)-1)+`) AND enabled = 1 ORDER BY team_id, id`, args...)
		if err != nil {
			return nil, err
		}

		for rows.Next() {
			c := AlertChannel{Enabled: true}
			if err := rows.Scan(&c.ID, &c.TeamID, &c.Kind, &c.Target, &c.SecretEnc); err != nil {
				rows.Close()

				return nil, err
			}

			c.HasSecret = len(c.SecretEnc) > 0
			out[c.TeamID] = append(out[c.TeamID], c)
		}

		err = rows.Err()
		rows.Close()

		if err != nil {
			return nil, err
		}
	}

	return out, nil
}

// teamsChunk is how many team IDs one ChannelsOfTeams query names.
const teamsChunk = 500

// CreateAlertChannel adds a channel. secretEnc may be nil (email).
func (s *Store) CreateAlertChannel(ctx context.Context, c AlertChannel, now time.Time) (uint64, error) {
	var secret any
	if len(c.SecretEnc) > 0 {
		secret = c.SecretEnc
	}

	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO alert_channels (team_id, kind, target, secret_enc, created_at) VALUES (?, ?, ?, ?, ?)`,
		c.TeamID, c.Kind, c.Target, secret, T(now))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

// DeleteAlertChannel removes one of the team's channels.
func (s *Store) DeleteAlertChannel(ctx context.Context, teamID, id uint64) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM alert_channels WHERE team_id = ? AND id = ?`, teamID, id))
}

// MatchingRules is system: the dispatcher asks which rules, of any team,
// fire for an event on a service at a severity.
//
// The position is that of the rule's service, not of the rule: a service is
// as old as its first rule. Counting the services with a rule up to this one
// instead put a later rule for the team's oldest service behind every
// service added in between, and after a downgrade that rule went quiet while
// the allowance was not used up.
func (s *Store) MatchingRules(ctx context.Context, serviceID uint32, kind string, severity uint8) ([]RuleMatch, error) {
	return s.matchingRules(ctx, "", serviceID, kind, severity)
}

// TeamMatchingRules is MatchingRules for one team: its rules that fire for
// an event on a service, with the same positions.
func (s *Store) TeamMatchingRules(ctx context.Context, teamID uint64, serviceID uint32, kind string, severity uint8) ([]RuleMatch, error) {
	return s.matchingRules(ctx, " AND r.team_id = ?", serviceID, kind, severity, teamID)
}

func (s *Store) matchingRules(ctx context.Context, where string, serviceID uint32, kind string, severity uint8, more ...any) ([]RuleMatch, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT r.id, r.team_id, t.plan,
		   (SELECT COUNT(DISTINCT o.service_id) FROM alert_rules o WHERE o.team_id = r.team_id AND o.id <=
		     (SELECT MIN(f.id) FROM alert_rules f WHERE f.team_id = r.team_id AND f.service_id = r.service_id))
		 FROM alert_rules r JOIN teams t ON t.id = r.team_id
		 WHERE r.service_id = ? AND r.enabled = 1 AND r.kind = ? AND r.min_severity <= ?`+where+`
		 ORDER BY r.id`, append([]any{serviceID, kind, severity}, more...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []RuleMatch

	for rows.Next() {
		var m RuleMatch
		if err := rows.Scan(&m.RuleID, &m.TeamID, &m.Plan, &m.Position); err != nil {
			return nil, err
		}

		out = append(out, m)
	}

	return out, rows.Err()
}

// InsertDelivery claims a delivery. The unique dedupe key makes the insert
// the "has this been sent" check: fresh is false when another attempt, on
// this instance or any other, already claimed it.
func (s *Store) InsertDelivery(ctx context.Context, d Delivery, now time.Time) (id uint64, fresh bool, err error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO alert_deliveries (team_id, rule_id, channel_id, incident_id, event, dedupe_key, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.TeamID, d.RuleID, d.ChannelID, d.IncidentID, d.Event, d.DedupeKey, DeliveryPending, T(now))
	if err != nil {
		return 0, false, err
	}

	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return 0, false, err
	}

	last, err := res.LastInsertId()

	return uint64(last), true, err
}

// FinishDelivery records how a claimed delivery ended.
func (s *Store) FinishDelivery(ctx context.Context, id uint64, status, errText string, at time.Time) error {
	if len(errText) > 255 {
		// Cutting bytes can split a character; MySQL refuses invalid UTF-8.
		errText = strings.ToValidUTF8(errText[:255], "")
	}

	var sent any
	if status == DeliverySent {
		sent = T(at)
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE alert_deliveries SET status = ?, error = ?, sent_at = ? WHERE id = ?`, status, errText, sent, id)

	return err
}

// HoldForDigest keeps a claimed email delivery for the daily digest, with
// the line the digest gives it.
func (s *Store) HoldForDigest(ctx context.Context, id uint64, line string) error {
	if len(line) > 512 {
		line = strings.ToValidUTF8(line[:512], "")
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE alert_deliveries SET status = ?, line = ? WHERE id = ?`, DeliveryDigest, line, id)

	return err
}

// DigestDue lists the alerts waiting for a digest that were held before
// until, oldest first, for email channels that are still on.
func (s *Store) DigestDue(ctx context.Context, until time.Time) ([]DigestItem, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT d.id, d.team_id, d.channel_id, c.target, d.line, d.created_at
		 FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id
		 WHERE d.status = ? AND d.created_at < ? AND c.kind = 'email' AND c.enabled = 1
		 ORDER BY d.channel_id, d.created_at, d.id LIMIT 5000`, DeliveryDigest, T(until))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DigestItem

	for rows.Next() {
		var it DigestItem
		if err := rows.Scan(&it.ID, &it.TeamID, &it.ChannelID, &it.To, &it.Line, &it.CreatedAt); err != nil {
			return nil, err
		}

		out = append(out, it)
	}

	return out, rows.Err()
}

// FinishDigest records that a digest carried these deliveries.
func (s *Store) FinishDigest(ctx context.Context, ids []uint64, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}

	args := []any{DeliveryDigested, T(at)}
	for _, id := range ids {
		args = append(args, id)
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE alert_deliveries SET status = ?, sent_at = ? WHERE id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, args...)

	return err
}

// AlertEmailsSince counts the emails the site's daily cap covers, sent
// since a time: each email alert sent on its own, each alert digest (one per
// channel and send) and each weekly email.
func (s *Store) AlertEmailsSince(ctx context.Context, since time.Time) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx,
		`SELECT
		   (SELECT COUNT(*) FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id
		    WHERE d.status = ? AND d.sent_at >= ? AND c.kind = 'email') +
		   (SELECT COUNT(DISTINCT channel_id, sent_at) FROM alert_deliveries
		    WHERE status = ? AND sent_at >= ?) +
		   (SELECT COUNT(*) FROM digest_sends WHERE sent_at >= ?)`,
		DeliverySent, T(since), DeliveryDigested, T(since), T(since)).Scan(&n)

	return n, err
}
