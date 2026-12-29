package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// What a team does to its alerts and channels after they were added: which
// channels an alert goes to, a channel's name, taking back a removal, the
// history of what was sent, and sending a failed alert again. Every method
// takes the team's ID and touches only its rows.

// channelIDs reads alert_rules.channel_ids: nil for NULL, which is every
// channel, and otherwise the channels that were chosen, which may be none.
func channelIDs(raw []byte) []uint64 {
	if len(raw) == 0 {
		return nil
	}

	ids := []uint64{}
	if json.Unmarshal(raw, &ids) != nil || ids == nil {
		return []uint64{}
	}

	return ids
}

// channelsArg is channelIDs the other way. It is text: MySQL makes no JSON
// value from bytes.
func channelsArg(ids []uint64) any {
	if ids == nil {
		return nil
	}

	raw, _ := json.Marshal(ids)

	return string(raw)
}

// SetAlertRule sets what one of the team's alerts is sent from and to.
// channels nil is every channel. It reports false when the team has no such
// alert.
func (s *Store) SetAlertRule(ctx context.Context, teamID, id uint64, sev uint8, channels []uint64) (bool, error) {
	if _, err := s.DB.ExecContext(ctx, `UPDATE alert_rules SET min_severity = ?, channel_ids = ? WHERE team_id = ? AND id = ?`,
		sev, channelsArg(channels), teamID, id); err != nil {
		return false, err
	}

	// MySQL's count of an UPDATE leaves out a row that already had the
	// values, so whether there is such a row is asked.
	var n int

	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_rules WHERE team_id = ? AND id = ?`, teamID, id).Scan(&n)

	return n > 0, err
}

// RenameAlertChannel names one of the team's channels; "" takes its name
// away. It reports false when the team has no such channel.
func (s *Store) RenameAlertChannel(ctx context.Context, teamID, id uint64, name string) (bool, error) {
	if _, err := s.DB.ExecContext(ctx, `UPDATE alert_channels SET name = ? WHERE team_id = ? AND id = ?`, name, teamID, id); err != nil {
		return false, err
	}

	var n int

	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_channels WHERE team_id = ? AND id = ?`, teamID, id).Scan(&n)

	return n > 0, err
}

// ---- taking back a removal ----

// Removed is what was removed in one go and can still be put back: alerts,
// or one channel. A channel's secret is kept sealed, as it was stored.
type Removed struct {
	ID      uint64        `json:"-"`
	Rules   []AlertRule   `json:"rules,omitempty"`
	Channel *AlertChannel `json:"channel,omitempty"`
	// PickedBy are the team's own services whose alerts were sent to that
	// channel by choice. The choice goes with the channel, and comes back
	// with it.
	PickedBy []uint64 `json:"picked_by,omitempty"`
}

func keepRemoved(ctx context.Context, tx *sql.Tx, teamID uint64, r Removed, now time.Time) (uint64, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return 0, err
	}

	res, err := tx.ExecContext(ctx, `INSERT INTO removed_items (team_id, body, removed_at) VALUES (?, ?, ?)`, teamID, string(raw), T(now))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

const ruleCols = `id, team_id, user_id, service_id, kind, min_severity, channel_ids, enabled, created_at`

func scanRules(rows *sql.Rows) ([]AlertRule, error) {
	defer rows.Close()

	var out []AlertRule

	for rows.Next() {
		var (
			r        AlertRule
			channels []byte
			created  Time
		)

		if err := rows.Scan(&r.ID, &r.TeamID, &r.UserID, &r.ServiceID, &r.Kind, &r.MinSeverity, &channels, &r.Enabled, &created); err != nil {
			return nil, err
		}

		r.Channels, r.CreatedAt = channelIDs(channels), created.Time
		out = append(out, r)
	}

	return out, rows.Err()
}

// RemoveAlertRules removes those of ids that are the team's alerts, and
// keeps them so that RestoreAlertRules can put them back. It returns how many
// it removed and what to restore them by, 0 when there were none.
func (s *Store) RemoveAlertRules(ctx context.Context, teamID uint64, ids []uint64, now time.Time) (n int, undo uint64, err error) {
	if len(ids) == 0 {
		return 0, 0, nil
	}

	in := placeholders(len(ids))

	err = s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+ruleCols+` FROM alert_rules WHERE team_id = ? AND id IN (`+in+`) ORDER BY id FOR UPDATE`,
			teamAndIDs(teamID, ids)...)
		if err != nil {
			return err
		}

		rules, err := scanRules(rows)
		if err != nil || len(rules) == 0 {
			return err
		}

		if undo, err = keepRemoved(ctx, tx, teamID, Removed{Rules: rules}, now); err != nil {
			return err
		}

		n = len(rules)

		_, err = tx.ExecContext(ctx, `DELETE FROM alert_rules WHERE team_id = ? AND id IN (`+in+`)`, teamAndIDs(teamID, ids)...)

		return err
	})
	if err != nil {
		return 0, 0, err
	}

	return n, undo, nil
}

// RemoveAlertChannel removes one of the team's channels and keeps it as
// RemoveAlertRules keeps alerts. undo is 0 when the team has no such channel.
func (s *Store) RemoveAlertChannel(ctx context.Context, teamID, id uint64, now time.Time) (undo uint64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		c := AlertChannel{ID: id, TeamID: teamID}

		var created Time

		ok, err := found(tx.QueryRowContext(ctx,
			`SELECT kind, name, target, secret_enc, enabled, created_at FROM alert_channels WHERE team_id = ? AND id = ? FOR UPDATE`, teamID, id).
			Scan(&c.Kind, &c.Name, &c.Target, &c.SecretEnc, &c.Enabled, &created))
		if err != nil || !ok {
			return err
		}

		c.CreatedAt = created.Time

		by, err := pickedBy(ctx, tx, teamID, id)
		if err != nil {
			return err
		}

		if undo, err = keepRemoved(ctx, tx, teamID, Removed{Channel: &c, PickedBy: by}, now); err != nil {
			return err
		}

		_, err = tx.ExecContext(ctx, `DELETE FROM alert_channels WHERE team_id = ? AND id = ?`, teamID, id)

		return err
	})
	if err != nil {
		return 0, err
	}

	return undo, nil
}

// pickedBy lists the team's own services that send to a channel by choice.
func pickedBy(ctx context.Context, tx *sql.Tx, teamID, channelID uint64) ([]uint64, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT c.target_id FROM private_channels c JOIN private_targets p ON p.id = c.target_id
		 WHERE p.team_id = ? AND c.channel_id = ? ORDER BY c.target_id`, teamID, channelID)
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

// RemovedItem reads what the team removed under id, if it did so at since or
// later and has not put it back.
func (s *Store) RemovedItem(ctx context.Context, teamID, id uint64, since time.Time) (Removed, bool, error) {
	return removedItem(ctx, s.DB, teamID, id, since, "")
}

func removedItem(ctx context.Context, db DB, teamID, id uint64, since time.Time, lock string) (Removed, bool, error) {
	var (
		raw []byte
		r   Removed
	)

	ok, err := found(db.QueryRowContext(ctx,
		`SELECT body FROM removed_items WHERE id = ? AND team_id = ? AND removed_at >= ?`+lock, id, teamID, T(since)).Scan(&raw))
	if err != nil || !ok {
		return r, false, err
	}

	if err := json.Unmarshal(raw, &r); err != nil {
		return r, false, err
	}

	r.ID = id

	return r, true, nil
}

// RestoreAlertRules puts back the alerts removed under id, each with the ID
// it had. An alert the team has added again in between is left as it is.
// limit is as in CreateAlertRules. It returns those it put back; ok is false
// when there is nothing under id.
func (s *Store) RestoreAlertRules(ctx context.Context, teamID, id uint64, since time.Time, limit int) (back []AlertRule, ok bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// The team's row first, as CreateAlertRules does: two requests at
		// once are counted one after the other.
		var locked uint64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM teams WHERE id = ? FOR UPDATE`, teamID).Scan(&locked); err != nil {
			return err
		}

		r, there, err := removedItem(ctx, tx, teamID, id, since, " FOR UPDATE")
		if err != nil || !there || len(r.Rules) == 0 {
			return err
		}

		rows, err := tx.QueryContext(ctx, `SELECT `+ruleCols+` FROM alert_rules WHERE team_id = ?`, teamID)
		if err != nil {
			return err
		}

		has, err := scanRules(rows)
		if err != nil {
			return err
		}

		type key struct {
			service uint32
			kind    string
		}

		covered, have, added := map[uint32]bool{}, map[key]bool{}, map[uint32]bool{}
		for _, h := range has {
			have[key{h.ServiceID, h.Kind}] = true

			if h.Enabled {
				covered[h.ServiceID] = true
			}
		}

		for _, b := range r.Rules {
			if have[key{b.ServiceID, b.Kind}] {
				continue
			}

			if b.Enabled && !covered[b.ServiceID] {
				added[b.ServiceID] = true
			}

			back = append(back, b)
		}

		if limit >= 0 && len(added) > 0 && len(covered)+len(added) > limit {
			return &AlertLimitError{Covered: len(covered), Adding: len(added)}
		}

		for _, b := range back {
			if _, err := tx.ExecContext(ctx, `INSERT INTO alert_rules (`+ruleCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				b.ID, teamID, b.UserID, b.ServiceID, b.Kind, b.MinSeverity, channelsArg(b.Channels), b.Enabled, T(b.CreatedAt)); err != nil {
				return err
			}
		}

		ok = true

		return dropRemoved(ctx, tx, teamID, id)
	})
	if err != nil {
		return nil, false, err
	}

	return back, ok, nil
}

// RestoreAlertChannel puts back the channel removed under id, with the ID it
// had, so the alerts that chose it go there again. It reports false when
// there is nothing under id.
func (s *Store) RestoreAlertChannel(ctx context.Context, teamID, id uint64, since time.Time) (ok bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		r, there, err := removedItem(ctx, tx, teamID, id, since, " FOR UPDATE")
		if err != nil || !there || r.Channel == nil {
			return err
		}

		c := r.Channel

		var secret any
		if len(c.SecretEnc) > 0 {
			secret = c.SecretEnc
		}

		if _, err := tx.ExecContext(ctx,
			`INSERT INTO alert_channels (id, team_id, kind, name, target, secret_enc, enabled, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, teamID, c.Kind, c.Name, c.Target, secret, c.Enabled, T(c.CreatedAt)); err != nil {
			return err
		}

		// A service that is gone since, or has the channel again, is left out.
		if n := len(r.PickedBy); n > 0 {
			if _, err := tx.ExecContext(ctx,
				`INSERT IGNORE INTO private_channels (target_id, channel_id)
				 SELECT id, ? FROM private_targets WHERE team_id = ? AND id IN (`+placeholders(n)+`)`,
				append([]any{c.ID, teamID}, anys(r.PickedBy)...)...); err != nil {
				return err
			}
		}

		ok = true

		return dropRemoved(ctx, tx, teamID, id)
	})

	return ok && err == nil, err
}

func dropRemoved(ctx context.Context, tx *sql.Tx, teamID, id uint64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM removed_items WHERE id = ? AND team_id = ?`, id, teamID)

	return err
}

// SweepAlerts is system: it forgets what was removed before undo, and the
// text of failed alerts tried before retry. After that neither can be used.
func (s *Store) SweepAlerts(ctx context.Context, undo, retry time.Time) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM removed_items WHERE removed_at < ?`, T(undo)); err != nil {
		return err
	}

	_, err := s.DB.ExecContext(ctx, `DELETE FROM alert_messages WHERE created_at < ?`, T(retry))

	return err
}

// ---- the history of what was sent ----

// SentAlert is one delivery as the history shows it.
type SentAlert struct {
	ID         uint64
	ChannelID  uint64
	IncidentID uint64
	// ServiceID is 0 for a test and for an alert about the team's own check.
	ServiceID uint32
	Event     string
	// Subject is the alert's heading; "" for one sent before it was kept.
	Subject string
	// Channel is what the channel was called when it was sent, "" for one
	// sent before that was kept. The next four are the channel as it is now;
	// Kind is "" when it has been removed.
	Channel, Kind, Name, Target string
	Status, Error               string
	CreatedAt, SentAt           time.Time
	// CanRetry: it failed and its text is still kept.
	CanRetry bool
}

// SentFilter narrows the history. Failed is the alerts that did not arrive;
// Channel is one channel's, 0 for all.
type SentFilter struct {
	Failed  bool
	Channel uint64
}

// SentAlerts lists a team's deliveries, newest first: those before the
// delivery before, 0 for the newest. more says that older ones follow.
func (s *Store) SentAlerts(ctx context.Context, teamID uint64, f SentFilter, before uint64, limit int) (out []SentAlert, more bool, err error) {
	where, args := `d.team_id = ?`, []any{teamID}

	if f.Failed {
		where += ` AND d.status IN (?, ?)`
		args = append(args, DeliveryFailed, DeliveryCapped)
	}

	if f.Channel != 0 {
		where += ` AND d.channel_id = ?`
		args = append(args, f.Channel)
	}

	if before != 0 {
		where += ` AND d.id < ?`
		args = append(args, before)
	}

	// A delivery from before the service was kept with it finds its service
	// through its alert, while the team still has that.
	rows, err := s.DB.QueryContext(ctx,
		`SELECT d.id, d.channel_id, d.incident_id, IF(d.service_id <> 0, d.service_id, COALESCE(r.service_id, 0)), d.event, d.subject, d.channel,
		   COALESCE(c.kind, ''), COALESCE(c.name, ''), COALESCE(c.target, ''), d.status, d.error, d.created_at, d.sent_at,
		   m.delivery_id IS NOT NULL AND NOT COALESCE(`+formerMember+`, FALSE)
		 FROM alert_deliveries d
		 LEFT JOIN alert_channels c ON c.id = d.channel_id AND c.team_id = d.team_id
		 LEFT JOIN alert_rules r ON r.id = d.rule_id AND r.team_id = d.team_id
		 LEFT JOIN alert_messages m ON m.delivery_id = d.id
		 WHERE `+where+` ORDER BY d.id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			a             SentAlert
			created, sent Time
		)

		if err := rows.Scan(&a.ID, &a.ChannelID, &a.IncidentID, &a.ServiceID, &a.Event, &a.Subject, &a.Channel, &a.Kind, &a.Name, &a.Target,
			&a.Status, &a.Error, &created, &sent, &a.CanRetry); err != nil {
			return nil, false, err
		}

		a.CreatedAt, a.SentAt = created.Time, sent.Time
		a.CanRetry = a.CanRetry && a.Kind != "" && (a.Status == DeliveryFailed || a.Status == DeliveryCapped)
		out = append(out, a)
	}

	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	if len(out) > limit {
		return out[:limit], true, nil
	}

	return out, false, nil
}

// SaveMessage keeps the text of an alert that did not arrive, so that it can
// be sent again.
func (s *Store) SaveMessage(ctx context.Context, teamID, deliveryID uint64, body string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO alert_messages (delivery_id, team_id, body, created_at) VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE body = body`,
		deliveryID, teamID, body, T(now))

	return err
}

// Failed is a delivery that did not arrive, taken to be tried again.
type Failed struct {
	ChannelID uint64
	Plan      string
	Body      string
	// Status and Error are what it was before, to go back to.
	Status, Error string
	// Key is its dedupe key.
	Key        string
	Event      string
	IncidentID uint64
	CreatedAt  time.Time
}

// TakeFailed takes one of the team's deliveries that did not arrive to try it
// again: it is pending from then on, so two requests at once send it once.
// ok is false when it is not there, arrived, is being sent, or its text is no
// longer kept.
func (s *Store) TakeFailed(ctx context.Context, teamID, id uint64) (f Failed, ok bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var created Time

		there, err := found(tx.QueryRowContext(ctx,
			`SELECT d.channel_id, t.plan, m.body, d.status, d.error, d.dedupe_key, d.event, d.incident_id, d.created_at
			 FROM alert_deliveries d JOIN alert_messages m ON m.delivery_id = d.id JOIN teams t ON t.id = d.team_id
			 WHERE d.id = ? AND d.team_id = ? AND d.status IN (?, ?) FOR UPDATE OF d`, id, teamID, DeliveryFailed, DeliveryCapped).
			Scan(&f.ChannelID, &f.Plan, &f.Body, &f.Status, &f.Error, &f.Key, &f.Event, &f.IncidentID, &created))
		if err != nil || !there {
			return err
		}

		f.CreatedAt, ok = created.Time, true

		_, err = tx.ExecContext(ctx, `UPDATE alert_deliveries SET status = ? WHERE id = ?`, DeliveryPending, id)

		return err
	})
	if err != nil {
		return Failed{}, false, err
	}

	return f, ok, nil
}

// DropMessage forgets the text of an alert that has arrived after all.
func (s *Store) DropMessage(ctx context.Context, deliveryID uint64) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM alert_messages WHERE delivery_id = ?`, deliveryID)

	return err
}
