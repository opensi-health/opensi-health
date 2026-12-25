package store

import (
	"context"
	"time"
)

// Owners: who proved that a service's domain is theirs, what they asked us to
// correct, and the emails they asked for. Nothing here touches a status: the
// tables of the engine are never read or written by these statements.

// States of a request. The strings are stored.
const (
	RequestOpen = "open"
	RequestDone = "done"
	RequestNo   = "no"
)

// OwnerClaim is one person's claim to one service. A time is zero while its
// column is NULL. Email is the person's address.
type OwnerClaim struct {
	ID        uint64
	UserID    uint64
	Email     string
	ServiceID uint32
	Domain    string
	Token     string
	Stop      string
	ProvedAt  time.Time
	ProvedBy  string
	CodeAsked time.Time
	CodeSent  time.Time
	RemindAt  time.Time
	Reminded  time.Time
	MailOff   bool
}

// OwnerRequest is a correction somebody asked for. ServiceID, Domain, Email,
// Stop and MailOff are those of its claim.
type OwnerRequest struct {
	ID        uint64
	ServiceID uint32
	Domain    string
	Email     string
	Stop      string
	MailOff   bool
	Field     string
	Value     string
	Source    string
	State     string
	Answer    string
	CreatedAt time.Time
	Answered  time.Time
	Told      time.Time
}

// ProvedOwner is the first proof of a service on a domain.
type ProvedOwner struct {
	ServiceID uint32
	Domain    string
	At        time.Time
}

const claimCols = `c.id, c.user_id, u.email, c.service_id, c.domain, c.token, c.stop, c.proved_at, c.proved_by, ` +
	`c.code_asked_at, c.code_sent_at, c.remind_at, c.reminded_at, c.mail_off`

const claimFrom = ` FROM owner_claims c JOIN users u ON u.id = c.user_id`

type scanner interface{ Scan(dest ...any) error }

func scanClaim(row scanner) (OwnerClaim, error) {
	var (
		c                                     OwnerClaim
		proved, asked, sent, remind, reminded Time
	)

	err := row.Scan(&c.ID, &c.UserID, &c.Email, &c.ServiceID, &c.Domain, &c.Token, &c.Stop, &proved, &c.ProvedBy,
		&asked, &sent, &remind, &reminded, &c.MailOff)
	c.ProvedAt, c.CodeAsked, c.CodeSent, c.RemindAt, c.Reminded = proved.Time, asked.Time, sent.Time, remind.Time, reminded.Time

	return c, err
}

// OwnerClaimOf is a person's claim to a service.
func (s *Store) OwnerClaimOf(ctx context.Context, userID uint64, serviceID uint32) (OwnerClaim, bool, error) {
	c, err := scanClaim(s.DB.QueryRowContext(ctx,
		`SELECT `+claimCols+claimFrom+` WHERE c.user_id = ? AND c.service_id = ?`, userID, serviceID))
	ok, err := found(err)

	return c, ok, err
}

// OwnerClaimByStop is the claim that a link in an email is about.
func (s *Store) OwnerClaimByStop(ctx context.Context, stop string) (OwnerClaim, bool, error) {
	c, err := scanClaim(s.DB.QueryRowContext(ctx, `SELECT `+claimCols+claimFrom+` WHERE c.stop = ?`, stop))
	ok, err := found(err)

	return c, ok, err
}

// StartOwnerClaim stores the token a person is given for a service. One they
// have already stays as it is, so the value on their domain keeps working; a
// claim that is not proven follows the domain the service has now.
func (s *Store) StartOwnerClaim(ctx context.Context, userID uint64, serviceID uint32, domain, token, stop string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO owner_claims (user_id, service_id, domain, token, stop, created_at) VALUES (?, ?, ?, ?, ?, ?) `+
			`ON DUPLICATE KEY UPDATE domain = IF(proved_at IS NULL, VALUES(domain), domain)`,
		userID, serviceID, domain, token, stop, T(now))

	return err
}

// ProveOwner records that the token was found. The first time is kept.
func (s *Store) ProveOwner(ctx context.Context, id uint64, by string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE owner_claims SET proved_at = ?, proved_by = ? WHERE id = ? AND proved_at IS NULL`, T(now), by, id)

	return err
}

// DropOwnerClaim deletes a person's claim to a service, with what they asked
// for under it.
func (s *Store) DropOwnerClaim(ctx context.Context, userID uint64, serviceID uint32) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM owner_claims WHERE user_id = ? AND service_id = ?`, userID, serviceID))
}

// ProvedOwners is the first proof of each service on each domain: its status
// page may have moved, and then only the proof on the new one counts.
func (s *Store) ProvedOwners(ctx context.Context) ([]ProvedOwner, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT service_id, domain, proved_at FROM owner_claims WHERE proved_at IS NOT NULL ORDER BY service_id, domain, proved_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ProvedOwner

	for rows.Next() {
		var (
			p  ProvedOwner
			at Time
		)

		if err := rows.Scan(&p.ServiceID, &p.Domain, &at); err != nil {
			return nil, err
		}

		if p.At = at.Time; len(out) == 0 || out[len(out)-1].ServiceID != p.ServiceID || out[len(out)-1].Domain != p.Domain {
			out = append(out, p)
		}
	}

	return out, rows.Err()
}

// AskOwnerCode notes that a person asked for the badge code by email, once,
// and for a reminder at remind, unless that is zero.
func (s *Store) AskOwnerCode(ctx context.Context, id uint64, remind, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE owner_claims SET code_asked_at = ?, remind_at = ?, mail_off = 0 WHERE id = ? AND proved_at IS NOT NULL AND code_asked_at IS NULL`,
		T(now), NT(remind), id))
}

// StopOwnerMail ends the emails about one claim. Answers that wait are never
// emailed: asking for the badge code later starts with the next one.
func (s *Store) StopOwnerMail(ctx context.Context, stop string) (bool, error) {
	if _, err := s.DB.ExecContext(ctx, `UPDATE owner_claims SET mail_off = 1, remind_at = NULL WHERE stop = ?`, stop); err != nil {
		return false, err
	}

	c, ok, err := s.OwnerClaimByStop(ctx, stop)
	if err != nil || !ok {
		return false, err
	}

	_, err = s.DB.ExecContext(ctx,
		`UPDATE owner_requests SET mailed_at = answered_at WHERE claim_id = ? AND state <> 'open' AND mailed_at IS NULL`, c.ID)

	return err == nil, err
}

// OwnerCodesDue are the claims whose badge code was asked for and not sent,
// and OwnerRemindersDue those whose reminder is due.
func (s *Store) OwnerCodesDue(ctx context.Context, limit int) ([]OwnerClaim, error) {
	return s.ownerClaims(ctx, ` WHERE c.code_asked_at IS NOT NULL AND c.code_sent_at IS NULL AND c.mail_off = 0 ORDER BY c.id LIMIT ?`, limit)
}

// OwnerRemindersDue: see OwnerCodesDue.
func (s *Store) OwnerRemindersDue(ctx context.Context, now time.Time, limit int) ([]OwnerClaim, error) {
	return s.ownerClaims(ctx,
		` WHERE c.remind_at <= ? AND c.reminded_at IS NULL AND c.code_sent_at IS NOT NULL AND c.mail_off = 0 ORDER BY c.id LIMIT ?`, T(now), limit)
}

func (s *Store) ownerClaims(ctx context.Context, where string, args ...any) ([]OwnerClaim, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+claimCols+claimFrom+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []OwnerClaim

	for rows.Next() {
		c, err := scanClaim(rows)
		if err != nil {
			return nil, err
		}

		out = append(out, c)
	}

	return out, rows.Err()
}

// The three emails, as TakeOwnerMail and its siblings name them.
const (
	OwnerCode     = "code"
	OwnerReminder = "reminder"
	OwnerAnswer   = "answer"
)

// ownerMails is the column that says an email of a kind went out.
var ownerMails = map[string]struct{ table, column string }{
	OwnerCode:     {"owner_claims", "code_sent_at"},
	OwnerReminder: {"owner_claims", "reminded_at"},
	OwnerAnswer:   {"owner_requests", "mailed_at"},
}

// TakeOwnerMail claims one email before it is sent. Of any number of callers
// exactly one is told true, so nobody gets it twice.
func (s *Store) TakeOwnerMail(ctx context.Context, kind string, id uint64, now time.Time) (bool, error) {
	m := ownerMails[kind]

	return affected(s.DB.ExecContext(ctx,
		`UPDATE `+m.table+` SET `+m.column+` = ? WHERE id = ? AND `+m.column+` IS NULL`, T(now), id))
}

// ReleaseOwnerMail gives the email back after a send that failed.
func (s *Store) ReleaseOwnerMail(ctx context.Context, kind string, id uint64) error {
	m := ownerMails[kind]

	_, err := s.DB.ExecContext(ctx, `UPDATE `+m.table+` SET `+m.column+` = NULL WHERE id = ?`, id)

	return err
}

// ForgetOwnerCode takes back that the badge code was asked for, after every
// try to send it failed: the person can then ask again.
func (s *Store) ForgetOwnerCode(ctx context.Context, id uint64) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE owner_claims SET code_asked_at = NULL, code_sent_at = NULL, remind_at = NULL WHERE id = ?`, id)

	return err
}

// LogOwnerMail counts an email that is about to go out. UnlogOwnerMail takes
// one back that surely did not.
func (s *Store) LogOwnerMail(ctx context.Context, now time.Time) (uint64, error) {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO owner_mails (sent_at) VALUES (?)`, T(now))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

// UnlogOwnerMail: see LogOwnerMail.
func (s *Store) UnlogOwnerMail(ctx context.Context, id uint64) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM owner_mails WHERE id = ?`, id)

	return err
}

// OwnerMailsSince counts the emails sent since a time, whatever became of the
// claims they were about.
func (s *Store) OwnerMailsSince(ctx context.Context, since time.Time) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM owner_mails WHERE sent_at >= ?`, T(since)).Scan(&n)

	return n, err
}

// OwnersToldAt is when the operators were last written to about corrections,
// and TellOwnerRequests notes that they were, about those up to an ID.
func (s *Store) OwnersToldAt(ctx context.Context) (time.Time, error) {
	var at Time

	err := s.DB.QueryRowContext(ctx, `SELECT MAX(told_at) FROM owner_requests`).Scan(&at)

	return at.Time, err
}

// TellOwnerRequests: see OwnersToldAt.
func (s *Store) TellOwnerRequests(ctx context.Context, upTo uint64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE owner_requests SET told_at = ? WHERE id <= ? AND told_at IS NULL`, T(now), upTo)

	return err
}

// AddOwnerRequest stores a correction, unless the claim has limit open ones.
// Only a proven claim can ask.
func (s *Store) AddOwnerRequest(ctx context.Context, claimID uint64, field, value, source string, limit int, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`INSERT INTO owner_requests (claim_id, field, value, source_url, created_at) SELECT c.id, ?, ?, ?, ? FROM owner_claims c `+
			`WHERE c.id = ? AND c.proved_at IS NOT NULL AND (SELECT COUNT(*) FROM owner_requests r WHERE r.claim_id = c.id AND r.state = 'open') < ?`,
		field, value, source, T(now), claimID, limit))
}

const requestCols = `r.id, c.service_id, c.domain, u.email, c.stop, c.mail_off, r.field, r.value, r.source_url, r.state, r.answer, r.created_at, r.answered_at, r.told_at`

const requestFrom = ` FROM owner_requests r JOIN owner_claims c ON c.id = r.claim_id JOIN users u ON u.id = c.user_id`

// OwnerRequestsOf are the requests of one claim, newest first.
func (s *Store) OwnerRequestsOf(ctx context.Context, claimID uint64, limit int) ([]OwnerRequest, error) {
	return s.ownerRequests(ctx, ` WHERE r.claim_id = ? ORDER BY r.id DESC LIMIT ?`, claimID, limit)
}

// OwnerRequestsOpen are the requests nobody has answered. A reading that
// differs from the provider's page comes first, since the site may be saying
// something wrong at this moment; then the oldest.
func (s *Store) OwnerRequestsOpen(ctx context.Context, limit int) ([]OwnerRequest, error) {
	return s.ownerRequests(ctx, ` WHERE r.state = 'open' ORDER BY r.field <> 'reading', r.id LIMIT ?`, limit)
}

// OwnerAnswersDue are the answers that were not emailed yet.
func (s *Store) OwnerAnswersDue(ctx context.Context, limit int) ([]OwnerRequest, error) {
	return s.ownerRequests(ctx, ` WHERE r.state <> 'open' AND r.mailed_at IS NULL AND c.mail_off = 0 ORDER BY r.id LIMIT ?`, limit)
}

func (s *Store) ownerRequests(ctx context.Context, where string, args ...any) ([]OwnerRequest, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+requestCols+requestFrom+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []OwnerRequest

	for rows.Next() {
		var (
			r                       OwnerRequest
			created, answered, told Time
		)

		if err := rows.Scan(&r.ID, &r.ServiceID, &r.Domain, &r.Email, &r.Stop, &r.MailOff, &r.Field, &r.Value, &r.Source,
			&r.State, &r.Answer, &created, &answered, &told); err != nil {
			return nil, err
		}

		r.CreatedAt, r.Answered, r.Told = created.Time, answered.Time, told.Time
		out = append(out, r)
	}

	return out, rows.Err()
}

// AnswerOwnerRequest closes an open request with an answer. It reports false
// when somebody answered it already. An answer given while the emails are
// stopped counts as dealt with: it is on the owner's page, and never emailed.
func (s *Store) AnswerOwnerRequest(ctx context.Context, id uint64, state, answer string, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE owner_requests r JOIN owner_claims c ON c.id = r.claim_id `+
			`SET r.state = ?, r.answer = ?, r.answered_at = ?, r.mailed_at = IF(c.mail_off = 1, ?, NULL) WHERE r.id = ? AND r.state = 'open'`,
		state, answer, T(now), T(now), id))
}
