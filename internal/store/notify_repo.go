package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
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
	// Channels are the channels chosen for the alert, by ID. Nil is every
	// channel; empty, or only channels that are gone, is none.
	Channels  []uint64
	Enabled   bool
	CreatedAt time.Time
}

// Kinds of alert rule.
const (
	RuleStatus = "status"
	RuleDrift  = "drift"
)

// AlertChannel is a row of alert_channels. SecretEnc is only filled by
// EnabledChannels, for sending; the listing the UI uses never reads it.
type AlertChannel struct {
	ID     uint64
	TeamID uint64
	Kind   string
	// Name is what the team calls the channel, "" when it gave it no name.
	Name      string
	Target    string
	SecretEnc []byte
	HasSecret bool
	Enabled   bool
	// Left is true for an email channel to someone who has left the team:
	// nothing is sent there, and the row stays for the team to remove.
	Left      bool
	CreatedAt time.Time
	// The channel's latest delivery, alert or test, as AlertChannels reads
	// it: its status ("" when nothing was sent yet), error and time.
	LastStatus string
	LastError  string
	LastAt     time.Time
	// Delivered: something has arrived there, at any time.
	Delivered bool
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
	// Channels is as in AlertRule.
	Channels []uint64
	// Guest: nobody has signed in to the team's account, or there is none. Its
	// webhooks are sent apart from everybody else's.
	Guest bool
	// Agent: an agent opened the account and nobody has taken it over.
	Agent bool
}

// Delivery is a row of alert_deliveries to insert.
type Delivery struct {
	TeamID     uint64
	RuleID     uint64
	ChannelID  uint64
	IncidentID uint64
	Event      string
	DedupeKey  string
	// What the history shows of it: the service (0 when it is about none),
	// the alert's heading and what the channel is called.
	ServiceID uint32
	Subject   string
	Channel   string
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
	// CappedKept is the error of a capped update that found only emails kept
	// for incidents that open or end.
	CappedKept = "the site's last alert emails for today are kept for new and resolved incidents"
	// CappedPaid is the error of one to a team whose Pro was given for free,
	// that found only emails kept for teams that pay.
	CappedPaid = "the site's last alert emails for today are kept for accounts that pay"
	// DeliveryLeft is an email alert not sent because its address belongs to
	// someone who has left the team.
	DeliveryLeft = "left"
	// DeliveryPaused is an alert that waited for a daily digest and was not
	// sent: its alert or its channel was paused.
	DeliveryPaused = "paused"
)

// The audit log's words for a seat given up and a seat taken away. The log
// is what tells an address of someone who has left from any other.
const (
	AuditLeft    = "team.leave"
	AuditRemoved = "team.remove"
)

// formerMember is true for an email channel c whose address is that of
// someone the audit log says left c's team or was removed from it, and of
// nobody who is in it now. An address the log does not name is never one.
const formerMember = `(c.kind = 'email' AND EXISTS (SELECT 1 FROM audit_log g JOIN users u ON u.id = CAST(g.target_id AS UNSIGNED)
	  WHERE g.team_id = c.team_id AND g.target_type = 'user' AND g.action IN ('` + AuditLeft + `', '` + AuditRemoved + `') AND g.outcome = 'ok'
	    AND c.target COLLATE utf8mb4_bin IN (u.email, u.alert_email))
	AND NOT EXISTS (SELECT 1 FROM team_members o JOIN users x ON x.id = o.user_id
	  WHERE o.team_id = c.team_id AND c.target COLLATE utf8mb4_bin IN (x.email, x.alert_email)))`

// DigestItem is an alert waiting for a daily digest, with the email channel
// it goes to.
type DigestItem struct {
	ID        uint64
	TeamID    uint64
	ChannelID uint64
	Plan      string // the team's
	To        string
	Left      bool // as in AlertChannel
	Line      string
	CreatedAt time.Time
}

// AlertRules lists a team's rules.
func (s *Store) AlertRules(ctx context.Context, teamID uint64) ([]AlertRule, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+ruleCols+` FROM alert_rules WHERE team_id = ? ORDER BY id`, teamID)
	if err != nil {
		return nil, err
	}

	return scanRules(rows)
}

// CountAlertServices counts the services a team has rules for, leaving out
// one service: a second rule for a service already covered uses no allowance.
func (s *Store) CountAlertServices(ctx context.Context, teamID uint64, except uint32) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT service_id) FROM alert_rules WHERE team_id = ? AND service_id <> ? AND enabled = 1`, teamID, except).Scan(&n)

	return n, err
}

// CreateAlertRule adds a rule. It reports false when the team already has
// that rule.
func (s *Store) CreateAlertRule(ctx context.Context, r AlertRule, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO alert_rules (team_id, user_id, service_id, kind, min_severity, channel_ids, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`, r.TeamID, r.UserID, r.ServiceID, r.Kind, r.MinSeverity, channelsArg(r.Channels), T(now)))
}

// DeleteAlertRule removes one of the team's rules.
func (s *Store) DeleteAlertRule(ctx context.Context, teamID, id uint64) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM alert_rules WHERE team_id = ? AND id = ?`, teamID, id))
}

// AlertLimitError is a pick that would take a team past its limit of
// services: Covered have alerts and the pick brings Adding more.
type AlertLimitError struct{ Covered, Adding int }

func (e *AlertLimitError) Error() string {
	return fmt.Sprintf("store: %d services have alerts and %d more are past the limit", e.Covered, e.Adding)
}

// beginner is a DB that can open a transaction: *sql.DB, and GoFr's SQL
// datasource, which embeds one.
type beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// placeholders is "?, ?, ?" for n values.
func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?, ", n), ", ") }

// CreateAlertRules adds the rules of one team and one kind with one INSERT,
// and returns those it added: a rule the team has is left as it is, and one
// that is paused starts again as given. limit is
// the most services the team may have rules for, negative for no limit; past
// it nothing is added and the error is an *AlertLimitError.
//
// The count and the insert are one transaction that locks the team's row
// first, so two requests at once are counted one after the other.
func (s *Store) CreateAlertRules(ctx context.Context, rules []AlertRule, limit int, now time.Time) ([]AlertRule, error) {
	if len(rules) == 0 {
		return nil, nil
	}

	db, ok := s.DB.(beginner)
	if !ok {
		return nil, errors.New("store: the database cannot open a transaction")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}

	defer func() { _ = tx.Rollback() }() // nothing to undo once committed

	team, kind := rules[0].TeamID, rules[0].Kind

	var locked uint64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM teams WHERE id = ? FOR UPDATE`, team).Scan(&locked); err != nil {
		return nil, err
	}

	// An alert that is paused uses none of the allowance, and adding it again
	// starts it again.
	covered, have, off := map[uint32]bool{}, map[uint32]bool{}, map[uint32]bool{}

	rows, err := tx.QueryContext(ctx, `SELECT service_id, kind, enabled FROM alert_rules WHERE team_id = ?`, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id uint32
			k  string
			on bool
		)

		if err := rows.Scan(&id, &k, &on); err != nil {
			return nil, err
		}

		if on {
			covered[id] = true
		}

		have[id] = have[id] || k == kind && on
		off[id] = off[id] || k == kind && !on
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	var (
		add, again []AlertRule
		adding     int
		args       []any
	)

	for _, r := range rules {
		if !covered[r.ServiceID] {
			adding++
		}

		if !have[r.ServiceID] {
			add = append(add, r)
			have[r.ServiceID] = true

			if off[r.ServiceID] {
				again = append(again, r)

				continue
			}

			args = append(args, team, r.UserID, r.ServiceID, kind, r.MinSeverity, channelsArg(r.Channels), T(now))
		}
	}

	if limit >= 0 && len(covered)+adding > limit {
		return nil, &AlertLimitError{Covered: len(covered), Adding: adding}
	}

	if len(add) == 0 {
		return nil, tx.Commit()
	}

	if n := len(add) - len(again); n > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT IGNORE INTO alert_rules (team_id, user_id, service_id, kind, min_severity, channel_ids, created_at) VALUES `+
				strings.TrimSuffix(strings.Repeat(`(?, ?, ?, ?, ?, ?, ?),`, n), `,`), args...); err != nil {
			return nil, err
		}
	}

	for _, r := range again {
		if _, err := tx.ExecContext(ctx,
			`UPDATE alert_rules SET enabled = 1, min_severity = ?, channel_ids = ? WHERE team_id = ? AND service_id = ? AND kind = ?`,
			r.MinSeverity, channelsArg(r.Channels), team, r.ServiceID, kind); err != nil {
			return nil, err
		}
	}

	ids, err := ruleIDs(ctx, tx, team, kind, add)
	if err != nil {
		return nil, err
	}

	for i := range add {
		add[i].ID, add[i].TeamID, add[i].Enabled, add[i].CreatedAt = ids[add[i].ServiceID], team, true, now
	}

	return add, tx.Commit()
}

// PauseAlertRules stops those of ids that are the team's alerts, or starts
// them again, all or none. Starting takes allowance, counted under the lock
// CreateAlertRules takes; past limit nothing changes and the error is an
// *AlertLimitError.
func (s *Store) PauseAlertRules(ctx context.Context, teamID uint64, ids []uint64, paused bool, limit int) error {
	if len(ids) == 0 {
		return nil
	}

	return s.inTx(ctx, func(tx *sql.Tx) error {
		var locked uint64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM teams WHERE id = ? FOR UPDATE`, teamID).Scan(&locked); err != nil {
			return err
		}

		in := placeholders(len(ids))

		if !paused && limit >= 0 {
			var before, after int

			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(DISTINCT IF(enabled = 1, service_id, NULL)), COUNT(DISTINCT IF(enabled = 1 OR id IN (`+in+`), service_id, NULL))
				 FROM alert_rules WHERE team_id = ?`, append(anys(ids), teamID)...).Scan(&before, &after); err != nil {
				return err
			}

			if after > before && after > limit {
				return &AlertLimitError{Covered: before, Adding: after - before}
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE alert_rules SET enabled = ? WHERE team_id = ? AND id IN (`+in+`)`, teamAndIDs(teamID, ids, !paused)...); err != nil || !paused {
			return err
		}

		_, err := tx.ExecContext(ctx, `UPDATE alert_deliveries SET status = ?, line = '', dedupe_key = `+freedKey+` WHERE status IN (?, ?) AND team_id = ? AND rule_id IN (`+in+`)`,
			append([]any{DeliveryPaused, DeliveryDigest, DeliveryPending}, teamAndIDs(teamID, ids)...)...)

		return err
	})
}

// freedKey is the key of a row that was held and will not be sent, so that
// what it was about can be told later.
const freedKey = `SHA2(CONCAT('unsent:', id), 256)`

// PauseAlertChannel stops sending to one of the team's channels, or starts
// again.
func (s *Store) PauseAlertChannel(ctx context.Context, teamID, id uint64, paused bool) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE alert_channels SET enabled = ? WHERE team_id = ? AND id = ?`, !paused, teamID, id)
	if err != nil || !paused {
		return err
	}

	// What waited, for its daily digest or to be sent, is not kept for later.
	_, err = s.DB.ExecContext(ctx, `UPDATE alert_deliveries SET status = ?, line = '', dedupe_key = `+freedKey+` WHERE status IN (?, ?) AND team_id = ? AND channel_id = ?`,
		DeliveryPaused, DeliveryDigest, DeliveryPending, teamID, id)

	return err
}

// ruleIDs reads the IDs of the team's rules of a kind for the services of
// rules, by service.
func ruleIDs(ctx context.Context, tx *sql.Tx, team uint64, kind string, rules []AlertRule) (map[uint32]uint64, error) {
	args := []any{team, kind}
	for _, r := range rules {
		args = append(args, r.ServiceID)
	}

	rows, err := tx.QueryContext(ctx, `SELECT service_id, id FROM alert_rules WHERE team_id = ? AND kind = ? AND service_id IN (`+
		placeholders(len(rules))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[uint32]uint64{}

	for rows.Next() {
		var (
			service uint32
			id      uint64
		)

		if err := rows.Scan(&service, &id); err != nil {
			return nil, err
		}

		out[service] = id
	}

	return out, rows.Err()
}

// teamAndIDs are the arguments of a statement on some of a team's rules.
func teamAndIDs(teamID uint64, ids []uint64, before ...any) []any {
	args := append(before, teamID)
	for _, id := range ids {
		args = append(args, id)
	}

	return args
}

// DeleteAlertRules removes those of ids that are the team's rules and says
// how many it removed.
func (s *Store) DeleteAlertRules(ctx context.Context, teamID uint64, ids []uint64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	res, err := s.DB.ExecContext(ctx, `DELETE FROM alert_rules WHERE team_id = ? AND id IN (`+placeholders(len(ids))+`)`,
		teamAndIDs(teamID, ids)...)
	if err != nil {
		return 0, err
	}

	n, err := res.RowsAffected()

	return int(n), err
}

// SetAlertRulesSeverity sets what those of ids that are the team's rules alert
// from, and returns how many they are. MySQL's count of an UPDATE leaves out
// a row that already had the value, so they are counted afterwards.
func (s *Store) SetAlertRulesSeverity(ctx context.Context, teamID uint64, ids []uint64, sev uint8) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	in := placeholders(len(ids))
	if _, err := s.DB.ExecContext(ctx, `UPDATE alert_rules SET min_severity = ? WHERE team_id = ? AND id IN (`+in+`)`,
		teamAndIDs(teamID, ids, sev)...); err != nil {
		return 0, err
	}

	var n int

	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_rules WHERE team_id = ? AND id IN (`+in+`)`,
		teamAndIDs(teamID, ids)...).Scan(&n)

	return n, err
}

// AlertChannels lists a team's channels without their secrets.
func (s *Store) AlertChannels(ctx context.Context, teamID uint64) ([]AlertChannel, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, c.team_id, c.kind, c.name, c.target, c.secret_enc IS NOT NULL, c.enabled, `+formerMember+`, c.created_at,
		   COALESCE(d.status, ''), COALESCE(d.error, ''), COALESCE(d.sent_at, d.created_at),
		   EXISTS (SELECT 1 FROM alert_deliveries o WHERE o.team_id = c.team_id AND o.channel_id = c.id AND o.status IN ('sent','digested'))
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

		if err := rows.Scan(&c.ID, &c.TeamID, &c.Kind, &c.Name, &c.Target, &c.HasSecret, &c.Enabled, &c.Left, &created,
			&c.LastStatus, &c.LastError, &last, &c.Delivered); err != nil {
			return nil, err
		}

		c.CreatedAt = created.Time
		c.LastAt = last.Time
		out = append(out, c)
	}

	return out, rows.Err()
}

// SealedChannels returns every channel of a team with its encrypted secret,
// those that are paused too: whether an address is there already can be told
// only from what is sealed.
func (s *Store) SealedChannels(ctx context.Context, teamID uint64) ([]AlertChannel, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, team_id, kind, name, target, secret_enc, enabled FROM alert_channels WHERE team_id = ? ORDER BY id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AlertChannel

	for rows.Next() {
		var c AlertChannel
		if err := rows.Scan(&c.ID, &c.TeamID, &c.Kind, &c.Name, &c.Target, &c.SecretEnc, &c.Enabled); err != nil {
			return nil, err
		}

		c.HasSecret = len(c.SecretEnc) > 0
		out = append(out, c)
	}

	return out, rows.Err()
}

// EnabledChannels returns a team's enabled channels with their encrypted
// secrets. Only the dispatcher calls it, with a team ID taken from a rule.
func (s *Store) EnabledChannels(ctx context.Context, teamID uint64) ([]AlertChannel, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, c.team_id, c.kind, c.name, c.target, c.secret_enc, `+formerMember+` FROM alert_channels c
		 WHERE c.team_id = ? AND c.enabled = 1 ORDER BY c.id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AlertChannel

	for rows.Next() {
		c := AlertChannel{Enabled: true}
		if err := rows.Scan(&c.ID, &c.TeamID, &c.Kind, &c.Name, &c.Target, &c.SecretEnc, &c.Left); err != nil {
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
			`SELECT c.id, c.team_id, c.kind, c.name, c.target, c.secret_enc, `+formerMember+` FROM alert_channels c
			 WHERE c.team_id IN (?`+strings.Repeat(", ?", len(chunk)-1)+`) AND c.enabled = 1 ORDER BY c.team_id, c.id`, args...)
		if err != nil {
			return nil, err
		}

		for rows.Next() {
			c := AlertChannel{Enabled: true}
			if err := rows.Scan(&c.ID, &c.TeamID, &c.Kind, &c.Name, &c.Target, &c.SecretEnc, &c.Left); err != nil {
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
		`INSERT INTO alert_channels (team_id, kind, name, target, secret_enc, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		c.TeamID, c.Kind, c.Name, c.Target, secret, T(now))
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
		   (SELECT COUNT(DISTINCT o.service_id) FROM alert_rules o WHERE o.team_id = r.team_id AND o.enabled = 1 AND o.id <=
		     (SELECT MIN(f.id) FROM alert_rules f WHERE f.team_id = r.team_id AND f.service_id = r.service_id AND f.enabled = 1)),
		   r.channel_ids, t.owner_id IS NULL, EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = t.id AND a.claimed_at IS NULL)
		 FROM alert_rules r JOIN teams t ON t.id = r.team_id
		 WHERE r.service_id = ? AND r.enabled = 1 AND r.kind = ? AND r.min_severity <= ?`+where+`
		 ORDER BY r.id`, append([]any{serviceID, kind, severity}, more...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []RuleMatch

	for rows.Next() {
		var (
			m        RuleMatch
			channels []byte
		)

		if err := rows.Scan(&m.RuleID, &m.TeamID, &m.Plan, &m.Position, &channels, &m.Guest, &m.Agent); err != nil {
			return nil, err
		}

		m.Channels = channelIDs(channels)
		m.Guest = m.Guest || m.Agent

		out = append(out, m)
	}

	return out, rows.Err()
}

// LastSaid is the subject of the latest alert of an incident to a channel,
// however its sending went, and "" where there is none. before, when not 0,
// looks only at what was claimed before that delivery. A delivery left pending
// since before abandoned was never sent, and is passed over.
func (s *Store) LastSaid(ctx context.Context, teamID, channelID, incidentID, before uint64, abandoned time.Time) (string, error) {
	var subject string

	err := s.DB.QueryRowContext(ctx,
		`SELECT subject FROM alert_deliveries
		  WHERE team_id = ? AND channel_id = ? AND incident_id = ? AND event IN ('opened', 'updated', 'resolved', 'ongoing')
		    AND status <> ? AND (status <> ? OR created_at >= ?) AND (? = 0 OR id < ?)
		  ORDER BY id DESC LIMIT 1`, teamID, channelID, incidentID, DeliveryPaused, DeliveryPending, T(abandoned), before, before).Scan(&subject)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	return subject, err
}

// TeamChannel names a channel with its team.
type TeamChannel struct{ Team, Channel uint64 }

// askedAtOnce is how many channels one query of LastSaidAll asks about.
const askedAtOnce = 500

// LastSaidAll is LastSaid of many channels at once, by the channel. One
// without an alert of the incident is left out.
func (s *Store) LastSaidAll(ctx context.Context, incidentID uint64, to []TeamChannel, abandoned time.Time) (map[uint64]string, error) {
	out := map[uint64]string{}

	for part := range slices.Chunk(to, askedAtOnce) {
		args := make([]any, 0, 2*len(part)+3)
		for _, c := range part {
			args = append(args, c.Team, c.Channel)
		}

		rows, err := s.DB.QueryContext(ctx,
			`SELECT channel_id, subject FROM alert_deliveries
			  WHERE (team_id, channel_id) IN (`+strings.TrimSuffix(strings.Repeat("(?,?),", len(part)), ",")+`)
			    AND incident_id = ? AND event IN ('opened', 'updated', 'resolved', 'ongoing') AND status <> ? AND (status <> ? OR created_at >= ?)
			  ORDER BY id DESC`, append(args, incidentID, DeliveryPaused, DeliveryPending, T(abandoned))...)
		if err != nil {
			return out, err
		}

		if err := firstSubjects(rows, out); err != nil {
			return out, err
		}
	}

	return out, nil
}

// firstSubjects takes each channel's first subject of rows, and closes them.
func firstSubjects(rows *sql.Rows, into map[uint64]string) error {
	defer rows.Close()

	for rows.Next() {
		var (
			channel uint64
			subject string
		)

		if err := rows.Scan(&channel, &subject); err != nil {
			return err
		}

		if _, seen := into[channel]; !seen {
			into[channel] = subject
		}
	}

	return rows.Err()
}

// Unsent is a delivery about an incident that was claimed and not sent.
type Unsent struct {
	ID, RuleID, ChannelID, IncidentID uint64
	Event, Key, Subject               string
}

// Unsent is system: the pending deliveries about incidents that were claimed
// from from on and before before, each the latest of its channel about its
// incident, the oldest first.
func (s *Store) Unsent(ctx context.Context, from, before time.Time) ([]Unsent, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT d.id, d.rule_id, d.channel_id, d.incident_id, d.event, d.dedupe_key, d.subject FROM alert_deliveries d
		  WHERE d.status = ? AND d.created_at >= ? AND d.created_at < ? AND d.event IN ('opened', 'updated', 'resolved', 'ongoing')
		    AND NOT EXISTS (SELECT 1 FROM alert_deliveries n WHERE n.team_id = d.team_id AND n.channel_id = d.channel_id
		          AND n.incident_id = d.incident_id AND n.event IN ('opened', 'updated', 'resolved', 'ongoing') AND n.id > d.id)
		  ORDER BY d.id`, DeliveryPending, T(from), T(before))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Unsent

	for rows.Next() {
		var u Unsent
		if err := rows.Scan(&u.ID, &u.RuleID, &u.ChannelID, &u.IncidentID, &u.Event, &u.Key, &u.Subject); err != nil {
			return nil, err
		}

		out = append(out, u)
	}

	return out, rows.Err()
}

// Retake is system: it claims a delivery of Unsent again, with what it now
// tells and the key of that. As in ReclaimDelivery one update decides, so of
// two servers one has it.
func (s *Store) Retake(ctx context.Context, id uint64, key, newKey, event, subject string, stale, now time.Time) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE IGNORE alert_deliveries SET created_at = ?, dedupe_key = ?, event = ?, subject = ?
		  WHERE id = ? AND dedupe_key = ? AND status = ? AND created_at < ?`,
		T(now), newKey, event, clip(subject, 255), id, key, DeliveryPending, T(stale))
	if err != nil {
		return false, err
	}

	n, err := res.RowsAffected()

	return n == 1, err
}

// FreeSuperseded is system: a delivery of the key, about an incident, whose
// channel has a later one about it gives the key up. A later one that was not
// sent, being pending from before stale, or failed, is not one.
func (s *Store) FreeSuperseded(ctx context.Context, key string, stale time.Time) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE alert_deliveries d JOIN alert_deliveries n ON n.team_id = d.team_id AND n.channel_id = d.channel_id
		    AND n.incident_id = d.incident_id AND n.id > d.id AND n.event IN ('opened', 'updated', 'resolved', 'ongoing')
		    AND n.status NOT IN (?, ?, ?, ?) AND (n.status <> ? OR n.created_at >= ?)
		    SET d.dedupe_key = SHA2(CONCAT(d.dedupe_key, '/', d.id), 256)
		  WHERE d.dedupe_key = ?`, DeliveryFailed, DeliveryCapped, DeliveryLeft, DeliveryPaused, DeliveryPending, T(stale), key)
	if err != nil {
		return false, err
	}

	n, err := res.RowsAffected()

	return n > 0, err
}

// RetakeDelivery is system: it claims again a delivery of the key that is still
// pending from before stale, and returns it.
func (s *Store) RetakeDelivery(ctx context.Context, key string, stale, now time.Time) (uint64, bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE alert_deliveries SET id = LAST_INSERT_ID(id), created_at = ?
		  WHERE dedupe_key = ? AND status = ? AND created_at < ?`, T(now), key, DeliveryPending, T(stale))
	if err != nil {
		return 0, false, err
	}

	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return 0, false, err
	}

	id, err := res.LastInsertId()

	return uint64(id), true, err
}

// PausedDelivery is system: whether a pause took a delivery before it was sent.
func (s *Store) PausedDelivery(ctx context.Context, id uint64) (bool, error) {
	return found(s.DB.QueryRowContext(ctx, `SELECT 1 FROM alert_deliveries WHERE id = ? AND status = ?`, id, DeliveryPaused).Scan(new(int)))
}

// NotDue is system: the alerts and places that are owed nothing of a change of
// an incident made at a time: those set up after it, and the channels that have
// a delivery about the incident from since.
func (s *Store) NotDue(ctx context.Context, incidentID uint64, since time.Time) (rules, channels []uint64, err error) {
	// Times are stored no finer than this.
	since = since.Truncate(time.Second)

	rows, err := s.DB.QueryContext(ctx,
		`SELECT 1, id FROM alert_rules WHERE created_at > ?
		 UNION ALL SELECT 0, id FROM alert_channels WHERE created_at > ?
		 UNION ALL SELECT 0, channel_id FROM alert_deliveries WHERE incident_id = ? AND created_at >= ?`,
		T(since), T(since), incidentID, T(since))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			rule bool
			id   uint64
		)

		if err := rows.Scan(&rule, &id); err != nil {
			return nil, nil, err
		}

		if rule {
			rules = append(rules, id)
		} else {
			channels = append(channels, id)
		}
	}

	return rules, channels, rows.Err()
}

// ToldOfIncident lists the team's channels whose last word of an incident is
// that it is open: an alert that arrived, is being sent, or waits for the
// daily email. A channel that was told that it is over, or that no alert
// reached, is not among them.
func (s *Store) ToldOfIncident(ctx context.Context, teamID, incidentID uint64, abandoned time.Time) ([]uint64, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT channel_id, event FROM alert_deliveries
		  WHERE team_id = ? AND incident_id = ? AND event IN ('opened', 'updated', 'resolved', 'ongoing') AND status NOT IN (?, ?, ?, ?)
		    AND (status <> ? OR created_at >= ?)
		  ORDER BY id DESC`, teamID, incidentID, DeliveryFailed, DeliveryCapped, DeliveryLeft, DeliveryPaused, DeliveryPending, T(abandoned))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var (
		out  []uint64
		seen = map[uint64]bool{}
	)

	for rows.Next() {
		var (
			channel uint64
			event   string
		)

		if err := rows.Scan(&channel, &event); err != nil {
			return nil, err
		}

		if !seen[channel] && event != "resolved" {
			out = append(out, channel)
		}

		seen[channel] = true
	}

	return out, rows.Err()
}

// InsertDelivery claims a delivery. The unique dedupe key makes the insert
// the "has this been sent" check: fresh is false when another attempt, on
// this instance or any other, already claimed it.
func (s *Store) InsertDelivery(ctx context.Context, d Delivery, now time.Time) (id uint64, fresh bool, err error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO alert_deliveries (team_id, rule_id, channel_id, incident_id, event, dedupe_key, status, created_at, service_id, subject, channel)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.TeamID, d.RuleID, d.ChannelID, d.IncidentID, d.Event, d.DedupeKey, DeliveryPending, T(now), d.ServiceID, clip(d.Subject, 255), clip(d.Channel, 64))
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

// ReclaimDelivery is system: it claims again a delivery that failed, or that
// has been pending since before stale, as when a process ended while it sent.
// ok is false when the delivery is in any other state.
func (s *Store) ReclaimDelivery(ctx context.Context, key string, stale, now time.Time) (id uint64, ok bool, err error) {
	// LAST_INSERT_ID(id) hands the row's ID back with the update.
	res, err := s.DB.ExecContext(ctx,
		`UPDATE alert_deliveries SET id = LAST_INSERT_ID(id), status = ?, error = '', created_at = ?
		 WHERE dedupe_key = ? AND (status = ? OR (status = ? AND created_at < ?))`,
		DeliveryPending, T(now), key, DeliveryFailed, DeliveryPending, T(stale))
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

// DeliveryStatus is system: the status of the delivery with a dedupe key, and
// "" when there is none.
func (s *Store) DeliveryStatus(ctx context.Context, key string) (string, error) {
	var status string

	err := s.DB.QueryRowContext(ctx, `SELECT status FROM alert_deliveries WHERE dedupe_key = ?`, key).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	return status, err
}

// clip cuts a text to the characters its column holds.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}

	return s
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
// the line the digest gives it. One that had failed before is no longer a
// failure.
func (s *Store) HoldForDigest(ctx context.Context, id uint64, line string) error {
	if len(line) > 512 {
		line = strings.ToValidUTF8(line[:512], "")
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE alert_deliveries SET status = ?, line = ?, error = '' WHERE id = ? AND status <> ?`, DeliveryDigest, line, id, DeliveryPaused)

	return err
}

// DigestDue lists the alerts waiting for a digest that were held before
// until, oldest first, for email channels that are still on.
func (s *Store) DigestDue(ctx context.Context, until time.Time) ([]DigestItem, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT d.id, d.team_id, d.channel_id, t.plan, c.target, `+formerMember+`, d.line, d.created_at
		 FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id JOIN teams t ON t.id = d.team_id
		 WHERE d.status = ? AND d.created_at < ? AND c.kind = 'email' AND c.enabled = 1
		   AND NOT EXISTS (SELECT 1 FROM alert_rules r WHERE r.id = d.rule_id AND r.team_id = d.team_id AND r.enabled = 0)
		 ORDER BY d.channel_id, d.created_at, d.id LIMIT 5000`, DeliveryDigest, T(until))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DigestItem

	for rows.Next() {
		var it DigestItem
		if err := rows.Scan(&it.ID, &it.TeamID, &it.ChannelID, &it.Plan, &it.To, &it.Left, &it.Line, &it.CreatedAt); err != nil {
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

// listEmails counts what operators wrote to a waitlist, sent since a time.
const listEmails = `SELECT COUNT(*) FROM written_mails r JOIN written_messages m ON m.id = r.message_id WHERE r.sent_at >= ? AND m.issue_id IS NULL`

// ListEmailsSince counts what operators wrote to a waitlist, sent since a time.
func (s *Store) ListEmailsSince(ctx context.Context, since time.Time) (n int, err error) {
	err = s.DB.QueryRowContext(ctx, listEmails, T(since)).Scan(&n)

	return n, err
}

// WeeklyEmailsSince counts the emails that may use only a part of the daily
// cap, sent since a time: the weekly email, those to owners and those to a
// waitlist.
func (s *Store) WeeklyEmailsSince(ctx context.Context, since time.Time) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM digest_sends WHERE sent_at >= ?) + (SELECT COUNT(*) FROM owner_mails WHERE sent_at >= ?) +
		   (`+listEmails+`)`,
		T(since), T(since), T(since)).Scan(&n)

	return n, err
}

// AlertEmailsSince counts the emails the site's daily cap covers, sent
// since a time: each email alert sent on its own, each alert digest (one per
// channel and send), each weekly email, each email to an owner, each one
// about what visitors wrote to us, each one that an operator wrote, each one
// about the sponsor's sign, each one about open appointments and each one that
// tells the operator what waits.
func (s *Store) AlertEmailsSince(ctx context.Context, since time.Time) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx,
		`SELECT
		   (SELECT COUNT(*) FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id
		    WHERE d.status = ? AND d.sent_at >= ? AND c.kind = 'email') +
		   (SELECT COUNT(DISTINCT channel_id, sent_at) FROM alert_deliveries
		    WHERE status = ? AND sent_at >= ?) +
		   (SELECT COUNT(*) FROM digest_sends WHERE sent_at >= ?) +
		   (SELECT COUNT(*) FROM owner_mails WHERE sent_at >= ?) +
		   (SELECT COUNT(*) FROM issue_mails WHERE sent_at >= ?) +
		   (SELECT COUNT(*) FROM written_mails WHERE sent_at >= ?) +
		   (SELECT COUNT(*) FROM sponsor_mails WHERE taken_at >= ?) +
		   (SELECT COUNT(DISTINCT user_id, sent_at) FROM human_deliveries WHERE sent_at >= ?) +
		   (SELECT COALESCE(SUM(n), 0) FROM operator_mails WHERE sent_at >= ?)`,
		DeliverySent, T(since), DeliveryDigested, T(since), T(since), T(since), T(since), T(since), T(since), T(since),
		T(since)).Scan(&n)

	return n, err
}
