package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// What a person chose about their own account, the address their alerts go
// to, and deleting the account. The user ID always comes from the session,
// or from a confirmation link's own row, never from a form.

// Profile is what a person chose about their own account. TimeZone is ""
// for UTC and AlertEmail "" for Email.
type Profile struct {
	UserID     uint64
	Email      string
	TimeZone   string
	AlertEmail string
	// AlertEmailAt is when AlertEmail was confirmed, zero when that was not
	// kept.
	AlertEmailAt time.Time
	// Pending is an alert address that was asked for and not confirmed yet,
	// "" when there is none, and PendingUntil is when its link expires.
	Pending      string
	PendingUntil time.Time
}

// AlertEmailLink is a link that can still confirm an alert address: the
// address, and the one the account that asked signs in with.
type AlertEmailLink struct {
	Email   string
	Account string
}

// AlertEmailChange is a change of alert address that was made. Teams are the
// teams a channel of the person's went to the new address in.
type AlertEmailChange struct {
	UserID   uint64
	From, To string
	// SignIn is the address the person signs in with.
	SignIn string
	Teams  []uint64
}

// OwnedTeam is a team that goes with its owner's account. Others is how many
// people besides the owner are in it.
type OwnedTeam struct {
	ID       uint64
	Name     string
	Others   int
	Alerts   int
	Channels int
	Checks   int // of its own calls
	Services int // websites and endpoints under My services
	Keys     int
	// Sub is the team's subscription; HasSub is false when it never had one.
	Sub    Subscription
	HasSub bool
}

// Holdings is what an account holds: what goes when it is deleted.
type Holdings struct {
	Email      string
	AlertEmail string // "" when alerts go to Email
	Owned      []OwnedTeam
	// Member are the names of the teams of other people the person is in.
	Member []string
	// Apps is how many apps the person connected to the account.
	Apps int
	// Claims is how many services the person showed to be theirs.
	Claims int
	// Follows is how many doctors and specialties the person follows (/human).
	Follows int
}

// inTx runs do in one transaction: an error takes back all of it.
func (s *Store) inTx(ctx context.Context, do func(tx *sql.Tx) error) error {
	db, ok := s.DB.(beginner)
	if !ok {
		return errors.New("store: the database cannot open a transaction")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback() }() // nothing to undo once committed

	if err := do(tx); err != nil {
		return err
	}

	return tx.Commit()
}

// Profile reads a person's own settings.
func (s *Store) Profile(ctx context.Context, userID uint64, now time.Time) (Profile, bool, error) {
	var (
		p         Profile
		until, at Time
	)

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT u.id, u.email, u.time_zone, COALESCE(u.alert_email, ''), u.alert_email_at, COALESCE(l.email, ''), l.expires_at
		 FROM users u
		 LEFT JOIN alert_email_links l ON l.user_id = u.id AND l.used_at IS NULL AND l.expires_at > ?
		 WHERE u.id = ? ORDER BY l.created_at DESC LIMIT 1`, T(now), userID).
		Scan(&p.UserID, &p.Email, &p.TimeZone, &p.AlertEmail, &at, &p.Pending, &until))
	p.AlertEmailAt, p.PendingUntil = at.Time, until.Time

	return p, ok, err
}

// SetTimeZone stores the zone a person reads times in; "" is UTC.
func (s *Store) SetTimeZone(ctx context.Context, userID uint64, zone string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET time_zone = ? WHERE id = ?`, zone, userID)

	return err
}

// CreateAlertEmailLink stores the hash of a link that confirms an alert
// address. It takes the place of any earlier one: a person has one address
// waiting at a time, and an older email confirms nothing.
func (s *Store) CreateAlertEmailLink(ctx context.Context, tokenHash string, userID uint64, email string, now, expires time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Two requests at once are taken one after the other.
		var id uint64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = ? FOR UPDATE`, userID).Scan(&id); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM alert_email_links WHERE user_id = ?`, userID); err != nil {
			return err
		}

		_, err := tx.ExecContext(ctx,
			`INSERT INTO alert_email_links (token_hash, user_id, email, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			tokenHash, userID, email, T(now), T(expires))

		return err
	})
}

// CancelAlertEmailLink forgets the address that waits to be confirmed.
func (s *Store) CancelAlertEmailLink(ctx context.Context, userID uint64) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM alert_email_links WHERE user_id = ?`, userID)

	return err
}

// AlertEmailLink is system: the token hash is the credential. It reads a
// link that is unused and unexpired, without using it up: mail scanners open
// links before the person does.
func (s *Store) AlertEmailLink(ctx context.Context, tokenHash string, now time.Time) (AlertEmailLink, bool, error) {
	var l AlertEmailLink

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT l.email, u.email FROM alert_email_links l JOIN users u ON u.id = l.user_id
		 WHERE l.token_hash = ? AND l.used_at IS NULL AND l.expires_at > ?`, tokenHash, T(now)).Scan(&l.Email, &l.Account))

	return l, ok, err
}

// ConfirmAlertEmail is system: the token hash is the credential. It uses a
// link once, makes its address the person's alert address and moves their own
// email channels to it, all or nothing. It reports false for a link that is
// unknown, used or expired.
func (s *Store) ConfirmAlertEmail(ctx context.Context, tokenHash string, now time.Time) (AlertEmailChange, bool, error) {
	var (
		c    AlertEmailChange
		used bool
	)

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		// The UPDATE is the single-use check: of two requests at once only
		// one changes the row.
		ok, err := affected(tx.ExecContext(ctx,
			`UPDATE alert_email_links SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`,
			T(now), tokenHash, T(now)))
		if err != nil || !ok {
			return err
		}

		var email string
		if err := tx.QueryRowContext(ctx,
			`SELECT user_id, email FROM alert_email_links WHERE token_hash = ?`, tokenHash).Scan(&c.UserID, &email); err != nil {
			return err
		}

		used = true
		c, err = setAlertEmail(ctx, tx, c.UserID, email, now)

		return err
	})

	return c, used && err == nil, err
}

// AlertEmailUsers is system: the people whose alerts go to an address they
// confirmed for alerts, the latest to confirm last.
func (s *Store) AlertEmailUsers(ctx context.Context, email string) (out []uint64, err error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM users WHERE alert_email = ? ORDER BY alert_email_at, id`, email)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}

		out = append(out, id)
	}

	return out, rows.Err()
}

// ResetAlertEmail sends a person's alerts to their sign-in address again and
// forgets an address that waits to be confirmed.
func (s *Store) ResetAlertEmail(ctx context.Context, userID uint64, now time.Time) (AlertEmailChange, error) {
	var c AlertEmailChange

	err := s.inTx(ctx, func(tx *sql.Tx) (err error) {
		if c, err = setAlertEmail(ctx, tx, userID, "", now); err != nil {
			return err
		}

		_, err = tx.ExecContext(ctx, `DELETE FROM alert_email_links WHERE user_id = ?`, userID)

		return err
	})

	return c, err
}

// setAlertEmail makes to the person's alert address, "" for the one they
// sign in with, and moves their email channels along.
func setAlertEmail(ctx context.Context, tx *sql.Tx, userID uint64, to string, now time.Time) (AlertEmailChange, error) {
	c := AlertEmailChange{UserID: userID, To: to}

	if err := tx.QueryRowContext(ctx,
		`SELECT email, COALESCE(alert_email, email) FROM users WHERE id = ? FOR UPDATE`, userID).Scan(&c.SignIn, &c.From); err != nil {
		return c, err
	}

	// NULL means "the sign-in address", so that is never stored twice.
	var stored, at any = to, T(now)
	if to == "" || to == c.SignIn {
		c.To, stored, at = c.SignIn, nil, nil
	}

	if _, err := tx.ExecContext(ctx, `UPDATE users SET alert_email = ?, alert_email_at = ? WHERE id = ?`, stored, at, userID); err != nil {
		return c, err
	}

	if c.From == c.To {
		return c, nil
	}

	var err error
	c.Teams, err = moveEmailChannels(ctx, tx, c, now)

	return c, err
}

// othersUse is true for an email channel c that is also another member's:
// someone else in its team signs in with that address or gets alerts there,
// as people who share a mailbox do. Its argument is the user it asks about.
const othersUse = `EXISTS (SELECT 1 FROM team_members o JOIN users x ON x.id = o.user_id
	WHERE o.team_id = c.team_id AND o.user_id <> ? AND (x.email = c.target OR x.alert_email = c.target))`

// moveEmailChannels points the person's email channels, in every team they
// are in, at their new address, and returns the teams it did so in. A team
// that has a channel to the new address already loses the old one instead of
// getting a second, and a channel another member uses too stays for them,
// with one to the new address beside it.
func moveEmailChannels(ctx context.Context, tx *sql.Tx, change AlertEmailChange, now time.Time) ([]uint64, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT c.id, c.team_id, c.target, c.enabled, `+othersUse+`
		 FROM alert_channels c JOIN team_members m ON m.team_id = c.team_id AND m.user_id = ?
		 WHERE c.kind = 'email' AND c.target IN (?, ?) ORDER BY c.team_id, c.id FOR UPDATE OF c`,
		change.UserID, change.UserID, change.From, change.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type channel struct {
		id, team uint64
		on       bool
		shared   bool
	}

	var old []channel

	there := map[uint64]uint64{} // a team's channel to the new address
	off := map[uint64]bool{}     // and whether that one is paused

	for rows.Next() {
		var (
			c      channel
			target string
		)

		if err := rows.Scan(&c.id, &c.team, &target, &c.on, &c.shared); err != nil {
			return nil, err
		}

		// The column compares without case and accents; an address is exact.
		switch target {
		case change.To:
			there[c.team], off[c.team] = c.id, !c.on
		case change.From:
			old = append(old, c)
		}
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	_ = rows.Close() // one connection: the statements below need it

	var teams []uint64

	for _, c := range old {
		if len(teams) == 0 || teams[len(teams)-1] != c.team {
			teams = append(teams, c.team)
		}

		if there[c.team] == 0 && !c.shared {
			if _, err := tx.ExecContext(ctx, `UPDATE alert_channels SET target = ? WHERE team_id = ? AND id = ?`, change.To, c.team, c.id); err != nil {
				return nil, err
			}

			there[c.team] = c.id

			continue
		}

		if there[c.team] == 0 {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO alert_channels (team_id, kind, target, created_at) VALUES (?, 'email', ?, ?)`, c.team, change.To, T(now))
			if err != nil {
				return nil, err
			}

			id, err := res.LastInsertId()
			if err != nil {
				return nil, err
			}

			there[c.team] = uint64(id)
		}

		// A channel that works is not given up for one that is paused.
		if c.on && off[c.team] {
			if _, err := tx.ExecContext(ctx, `UPDATE alert_channels SET enabled = 1 WHERE team_id = ? AND id = ?`, c.team, there[c.team]); err != nil {
				return nil, err
			}

			off[c.team] = false
		}

		// An alert sent only to the old channel goes to the new one.
		if err := chosenToo(ctx, tx, c.team, c.id, there[c.team]); err != nil {
			return nil, err
		}

		if !c.shared {
			// What waits, for the daily email or to be sent, goes with the
			// address, unless the new one has it already.
			if _, err := tx.ExecContext(ctx, `UPDATE alert_deliveries d
				 LEFT JOIN alert_deliveries n ON n.team_id = d.team_id AND n.channel_id = ? AND n.rule_id = d.rule_id
				   AND n.incident_id = d.incident_id AND n.service_id = d.service_id AND n.subject = d.subject AND n.event = d.event AND n.status <> ?
				 SET d.channel_id = ? WHERE d.team_id = ? AND d.channel_id = ? AND d.status IN (?, ?) AND n.id IS NULL`,
				there[c.team], DeliveryPaused, there[c.team], c.team, c.id, DeliveryDigest, DeliveryPending); err != nil {
				return nil, err
			}

			if _, err := tx.ExecContext(ctx, `DELETE FROM alert_channels WHERE team_id = ? AND id = ?`, c.team, c.id); err != nil {
				return nil, err
			}
		}
	}

	// A channel to the old address that was just removed is not to come back
	// with it.
	_, err = tx.ExecContext(ctx, `DELETE r FROM removed_items r JOIN team_members m ON m.team_id = r.team_id WHERE m.user_id = ?`, change.UserID)

	return teams, err
}

// chosenToo adds the channel to of a team to each alert, and each service of
// its own, that chose the channel from.
func chosenToo(ctx context.Context, tx *sql.Tx, teamID, from, to uint64) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+ruleCols+` FROM alert_rules WHERE team_id = ? AND channel_ids IS NOT NULL FOR UPDATE`, teamID)
	if err != nil {
		return err
	}

	rules, err := scanRules(rows)
	if err != nil {
		return err
	}

	for _, r := range rules {
		if !slices.Contains(r.Channels, from) || slices.Contains(r.Channels, to) {
			continue
		}

		if _, err := tx.ExecContext(ctx, `UPDATE alert_rules SET channel_ids = ? WHERE team_id = ? AND id = ?`,
			channelsArg(append(r.Channels, to)), teamID, r.ID); err != nil {
			return err
		}
	}

	_, err = tx.ExecContext(ctx,
		`INSERT IGNORE INTO private_channels (target_id, channel_id)
		 SELECT c.target_id, ? FROM private_channels c JOIN private_targets p ON p.id = c.target_id
		 WHERE p.team_id = ? AND c.channel_id = ?`, to, teamID, from)

	return err
}

// dropEmailChannels removes the email channels of a team that go to someone
// who has just left it. A channel another member uses too stays.
func dropEmailChannels(ctx context.Context, tx *sql.Tx, teamID, userID uint64) error {
	_, err := tx.ExecContext(ctx,
		`DELETE c FROM alert_channels c JOIN users u ON u.id = ?
		 WHERE c.team_id = ? AND c.kind = 'email' AND (c.target = u.email OR c.target = u.alert_email) AND NOT `+othersUse,
		userID, teamID, userID)
	if err != nil {
		return err
	}

	// Nor does one that was removed a moment ago come back to mail them.
	_, err = tx.ExecContext(ctx, `DELETE FROM removed_items WHERE team_id = ?`, teamID)

	return err
}

// ---- deleting an account ----

// Holdings reads what an account holds, for the page that asks before
// deleting it.
func (s *Store) Holdings(ctx context.Context, userID uint64) (Holdings, bool, error) {
	return holdings(ctx, s.DB, userID, "", "")
}

// holdings reads what an account holds. The two arguments at the end lock
// what is read, inside the transaction that deletes it.
func holdings(ctx context.Context, db DB, userID uint64, forUpdate, forShare string) (Holdings, bool, error) {
	var h Holdings

	ok, err := found(db.QueryRowContext(ctx,
		`SELECT email, COALESCE(alert_email, '') FROM users WHERE id = ?`+forUpdate, userID).Scan(&h.Email, &h.AlertEmail))
	if err != nil || !ok {
		return h, false, err
	}

	rows, err := db.QueryContext(ctx, `SELECT id, name FROM teams WHERE owner_id = ? ORDER BY id`+forUpdate, userID)
	if err != nil {
		return h, false, err
	}
	defer rows.Close()

	for rows.Next() {
		var t OwnedTeam
		if err := rows.Scan(&t.ID, &t.Name); err != nil {
			return h, false, err
		}

		h.Owned = append(h.Owned, t)
	}

	if err := rows.Err(); err != nil {
		return h, false, err
	}

	_ = rows.Close() // a transaction has one connection

	for i := range h.Owned {
		t := &h.Owned[i]

		for _, n := range []struct {
			into *int
			stmt string
			args []any
		}{
			{&t.Others, `SELECT COUNT(*) FROM team_members WHERE team_id = ? AND user_id <> ?`, []any{t.ID, userID}},
			{&t.Alerts, `SELECT COUNT(*) FROM alert_rules WHERE team_id = ?`, []any{t.ID}},
			{&t.Channels, `SELECT COUNT(*) FROM alert_channels WHERE team_id = ?`, []any{t.ID}},
			{&t.Checks, `SELECT COUNT(*) FROM private_targets WHERE team_id = ? AND service = 0`, []any{t.ID}},
			{&t.Services, `SELECT COUNT(*) FROM private_targets WHERE team_id = ? AND service = 1`, []any{t.ID}},
			{&t.Keys, `SELECT COUNT(*) FROM api_keys WHERE team_id = ? AND revoked_at IS NULL`, []any{t.ID}},
		} {
			if err := db.QueryRowContext(ctx, n.stmt+forShare, n.args...).Scan(n.into); err != nil {
				return h, false, err
			}
		}

		if t.Sub, t.HasSub, err = scanSub(db.QueryRowContext(ctx,
			`SELECT `+subCols+` FROM subscriptions WHERE team_id = ?`+forUpdate, t.ID)); err != nil {
			return h, false, err
		}
	}

	return memberOf(ctx, db, h, userID)
}

// memberOf adds the teams of other people the person is in.
func memberOf(ctx context.Context, db DB, h Holdings, userID uint64) (Holdings, bool, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT t.name FROM team_members m JOIN teams t ON t.id = m.team_id
		 WHERE m.user_id = ? AND t.owner_id <> ? ORDER BY t.id`, userID, userID)
	if err != nil {
		return h, false, err
	}
	defer rows.Close()

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return h, false, err
		}

		h.Member = append(h.Member, name)
	}

	if err := rows.Err(); err != nil {
		return h, false, err
	}

	_ = rows.Close()

	return h, true, db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM app_grants WHERE user_id = ?),
		(SELECT COUNT(*) FROM owner_claims WHERE user_id = ?),
		(SELECT COUNT(*) FROM human_watches WHERE user_id = ?)`, userID, userID, userID).Scan(&h.Apps, &h.Claims, &h.Follows)
}

// DeleteAccount deletes a person and everything that is theirs in one
// transaction. may is asked first, with what the account holds read under
// lock, so nobody can join a team or start paying for it between the answer
// and the delete; its error stops the delete and is returned as it is. The
// table by table decisions are in docs/DECISIONS-accounts.md, section 13.
func (s *Store) DeleteAccount(ctx context.Context, userID uint64, may func(Holdings) error) (Holdings, bool, error) {
	var (
		h    Holdings
		gone bool
	)

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var (
			ok  bool
			err error
		)

		if h, ok, err = holdings(ctx, tx, userID, " FOR UPDATE", " FOR SHARE"); err != nil || !ok {
			return err
		}

		if err := may(h); err != nil {
			return err
		}

		if err := deleteChannelsElsewhere(ctx, tx, userID, h); err != nil {
			return err
		}

		// These three have no foreign key, so the team does not take them
		// with it.
		for _, t := range h.Owned {
			for _, stmt := range []string{
				`DELETE FROM alert_deliveries WHERE team_id = ?`,
				`DELETE FROM api_usage WHERE team_id = ?`,
				`DELETE FROM audit_log WHERE team_id = ?`,
				// Read through the team's subscription, so before the team goes.
				`DELETE p FROM subscription_prices p JOIN subscriptions b ON b.provider = p.provider AND b.external_id = p.external_id WHERE b.team_id = ?`,
			} {
				if _, err := tx.ExecContext(ctx, stmt, t.ID); err != nil {
					return err
				}
			}
		}

		if err := deleteByAddress(ctx, tx, userID, h); err != nil {
			return err
		}

		// The teams first: they name their owner. Members, subscriptions,
		// alerts, channels, checks and keys go with a team, and sessions,
		// seats and confirmation links with the person.
		for _, stmt := range []string{
			`DELETE FROM audit_log WHERE team_id = 0 AND actor_user_id = ?`,
			`DELETE FROM teams WHERE owner_id = ?`,
			`DELETE FROM users WHERE id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, stmt, userID); err != nil {
				return err
			}
		}

		gone = true

		return nil
	})

	return h, gone && err == nil, err
}

// deleteChannelsElsewhere removes the email channels, in teams of other
// people, that go to the person who is leaving, with the record of what was
// sent there. That includes a team they left before leaving took the channel
// along.
func deleteChannelsElsewhere(ctx context.Context, tx *sql.Tx, userID uint64, h Holdings) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT c.id, c.team_id FROM alert_channels c JOIN teams t ON t.id = c.team_id
		 WHERE t.owner_id <> ? AND c.kind = 'email' AND c.target IN (?, ?) AND NOT `+othersUse,
		userID, h.Email, cmp.Or(h.AlertEmail, h.Email), userID)
	if err != nil {
		return err
	}
	defer rows.Close()

	var theirs [][2]uint64

	for rows.Next() {
		var c [2]uint64
		if err := rows.Scan(&c[0], &c[1]); err != nil {
			return err
		}

		theirs = append(theirs, c)
	}

	if err := rows.Err(); err != nil {
		return err
	}

	_ = rows.Close() // a transaction has one connection

	for _, c := range theirs {
		// The kept text of an alert that did not arrive names its delivery.
		if _, err := tx.ExecContext(ctx, `DELETE m FROM alert_messages m JOIN alert_deliveries d ON d.id = m.delivery_id
			WHERE d.team_id = ? AND d.channel_id = ?`, c[1], c[0]); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM alert_deliveries WHERE team_id = ? AND channel_id = ?`, c[1], c[0]); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM alert_channels WHERE team_id = ? AND id = ?`, c[1], c[0]); err != nil {
			return err
		}
	}

	// A channel to them that was removed a moment ago holds their address,
	// and could still be put back.
	_, err = tx.ExecContext(ctx,
		`DELETE FROM removed_items WHERE JSON_UNQUOTE(JSON_EXTRACT(body, '$.channel.Target')) IN (?, ?)`,
		h.Email, cmp.Or(h.AlertEmail, h.Email))

	return err
}

// deleteByAddress removes what is kept under the person's addresses alone:
// sign-in links, a password typed for one of them, the weekly email, the waitlist, Pro given for free, offers made on
// /contribute, reports written to us and what operators wrote to them. An alert address that is also another account's is that
// account's, and its rows stay.
func deleteByAddress(ctx context.Context, tx *sql.Tx, userID uint64, h Holdings) error {
	mine := []string{h.Email, h.Email}

	if h.AlertEmail != "" {
		var others int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE id <> ? AND (email = ? OR alert_email = ?)`,
			userID, h.AlertEmail, h.AlertEmail).Scan(&others); err != nil {
			return err
		}

		if others == 0 {
			mine[1] = h.AlertEmail
		}
	}

	// The columns compare without accents, so that ada@éxample.com finds the
	// row of ada@example.com. The second test is exact.
	const theirs = `email IN (?, ?) AND email COLLATE utf8mb4_bin IN (?, ?)`

	for _, stmt := range []string{
		`DELETE FROM magic_links WHERE ` + theirs,
		`DELETE FROM pending_passwords WHERE ` + theirs,
		`DELETE FROM digest_sends WHERE subscriber_id IN (SELECT id FROM newsletter_subscribers WHERE ` + theirs + `)`,
		`DELETE FROM newsletter_subscribers WHERE ` + theirs,
		`DELETE FROM waitlist WHERE ` + theirs,
		`DELETE FROM free_pro WHERE ` + theirs,
		`DELETE FROM contributions WHERE ` + theirs,
		`DELETE FROM issue_reports WHERE ` + theirs,
	} {
		if _, err := tx.ExecContext(ctx, stmt, mine[0], mine[1], mine[0], mine[1]); err != nil {
			return err
		}
	}

	for _, email := range slices.Compact(mine) {
		if err := forgetWritten(ctx, tx, email, false); err != nil {
			return err
		}
	}

	return nil
}
