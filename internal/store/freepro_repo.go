package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Pro given for free. Every statement here is system: a row belongs to an
// address until its owner has signed in, and the list is the operators'.
//
// teams.plan stays the one place that says what a team has. A free Pro sets
// it when it starts and takes it back when it ends; a payment sets it as
// before. Each change locks the team's row first, so that the two can't
// undo each other.

// How a free Pro came to its end.
const (
	FreeProByDate  = "date"
	FreeProByAdmin = "admin"
)

// ErrFreeProTaken is returned for an address that has a free Pro already.
var ErrFreeProTaken = errors.New("store: this address has a free Pro already")

// FreePro is a row of free_pro. A time that is NULL is zero.
type FreePro struct {
	ID        uint64
	Email     string
	TeamID    uint64 // 0 until it started
	Note      string // the operators' own, never in an email
	Words     string // what the email says in the operator's words
	Raised    bool   // it, and no payment, is why the team is on Pro
	CreatedAt time.Time
	EndsAt    time.Time
	StartedAt time.Time
	EndedAt   time.Time
	EndedBy   string
	MailedAt  time.Time
	MailUntil time.Time // the end that the last email named
}

// FreeProDue is one that can start: its address has signed in.
type FreeProDue struct {
	ID     uint64
	UserID uint64
}

const freeProCols = `id, email, COALESCE(team_id, 0), note, words, raised, created_at, ends_at, started_at, ended_at, ended_by, mailed_at, mail_until`

func scanFreePro(row scanner) (FreePro, error) {
	var (
		f                                          FreePro
		created, ends, started, ended, mail, until Time
	)

	err := row.Scan(&f.ID, &f.Email, &f.TeamID, &f.Note, &f.Words, &f.Raised, &created, &ends, &started, &ended, &f.EndedBy, &mail, &until)
	f.CreatedAt, f.EndsAt, f.StartedAt, f.EndedAt = created.Time, ends.Time, started.Time, ended.Time
	f.MailedAt, f.MailUntil = mail.Time, until.Time

	return f, err
}

func (s *Store) freePros(ctx context.Context, q string, args ...any) ([]FreePro, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+freeProCols+` FROM free_pro `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []FreePro

	for rows.Next() {
		f, err := scanFreePro(rows)
		if err != nil {
			return nil, err
		}

		out = append(out, f)
	}

	return out, rows.Err()
}

// GiveFreePro stores a free Pro for an address, unless limit of them are open
// already: then it reports false. The address starts it by signing in.
func (s *Store) GiveFreePro(ctx context.Context, email, note, words string, ends, now time.Time, limit int) (id uint64, ok bool, err error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO free_pro (email, open_email, note, words, created_at, ends_at)
		 SELECT ?, ?, ?, ?, ?, ? FROM (SELECT COUNT(*) AS n FROM free_pro WHERE open_email IS NOT NULL) o WHERE o.n < ?`,
		email, email, note, words, T(now), T(ends), limit)

	if err != nil {
		// The unique key refuses a second one for the address.
		var there uint64

		if taken, _ := found(s.DB.QueryRowContext(ctx, `SELECT id FROM free_pro WHERE open_email = ?`, email).Scan(&there)); taken {
			return 0, false, ErrFreeProTaken
		}
	}

	if ok, err = affected(res, err); err != nil || !ok {
		return 0, false, err
	}

	last, err := res.LastInsertId()

	return uint64(last), true, err
}

// FreeProByID reads one.
func (s *Store) FreeProByID(ctx context.Context, id uint64) (FreePro, bool, error) {
	f, err := scanFreePro(s.DB.QueryRowContext(ctx, `SELECT `+freeProCols+` FROM free_pro WHERE id = ?`, id))
	ok, err := found(err)

	return f, ok, err
}

// FreeProOpen lists those that are not over, newest first.
func (s *Store) FreeProOpen(ctx context.Context) ([]FreePro, error) {
	return s.freePros(ctx, `WHERE open_email IS NOT NULL ORDER BY id DESC`)
}

// FreeProEnded lists the last ones that are over.
func (s *Store) FreeProEnded(ctx context.Context, limit int) ([]FreePro, error) {
	return s.freePros(ctx, `WHERE open_email IS NULL ORDER BY ended_at DESC, id DESC LIMIT ?`, limit)
}

// FreeProOfTeam is the newest one that started for a team, over or not.
func (s *Store) FreeProOfTeam(ctx context.Context, teamID uint64) (FreePro, bool, error) {
	f, err := scanFreePro(s.DB.QueryRowContext(ctx,
		`SELECT `+freeProCols+` FROM free_pro WHERE team_id = ? ORDER BY id DESC LIMIT 1`, teamID))
	ok, err := found(err)

	return f, ok, err
}

// ChangeFreePro sets the end and the words of one that is not over.
func (s *Store) ChangeFreePro(ctx context.Context, id uint64, note, words string, ends, now time.Time) (bool, error) {
	var there uint64

	// Asked for first: an update to what is there already affects no row.
	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT id FROM free_pro WHERE id = ? AND open_email IS NOT NULL AND ends_at > ?`, id, T(now)).Scan(&there))
	if err != nil || !ok {
		return false, err
	}

	_, err = s.DB.ExecContext(ctx,
		`UPDATE free_pro SET ends_at = ?, note = ?, words = ? WHERE id = ? AND open_email IS NOT NULL AND ends_at > ?`, T(ends), note, words, id, T(now))

	return err == nil, err
}

// FreeProToStart lists those whose address has an account that was signed in
// to: nobody but the owner of the address could do that. email "" is every
// address.
func (s *Store) FreeProToStart(ctx context.Context, email string, now time.Time) ([]FreeProDue, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT f.id, u.id FROM free_pro f JOIN users u ON u.email = f.open_email AND u.email COLLATE utf8mb4_bin = f.open_email
		 WHERE f.started_at IS NULL AND f.ends_at > ? AND u.last_login_at IS NOT NULL AND (? = '' OR f.open_email = ?)
		 ORDER BY f.id LIMIT 100`, T(now), email, email)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []FreeProDue

	for rows.Next() {
		var d FreeProDue
		if err := rows.Scan(&d.ID, &d.UserID); err != nil {
			return nil, err
		}

		out = append(out, d)
	}

	return out, rows.Err()
}

// FreeProOver lists the open ones whose end has passed.
func (s *Store) FreeProOver(ctx context.Context, now time.Time) ([]uint64, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id FROM free_pro WHERE open_email IS NOT NULL AND ends_at <= ? ORDER BY id LIMIT 100`, T(now))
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

// raiseTeam puts a team on Pro when it is on Free, inside a transaction that
// holds the team's row. A higher plan is left as it is.
func raiseTeam(ctx context.Context, tx *sql.Tx, teamID uint64) (bool, error) {
	return affected(tx.ExecContext(ctx, `UPDATE teams SET plan = 'pro' WHERE id = ? AND plan = 'free'`, teamID))
}

// StartFreePro turns one on for a team. raised says that the team was on Free
// and is on Pro now; it is false for a team that has a paid plan. started is
// false when somebody else started it or it is over.
func (s *Store) StartFreePro(ctx context.Context, id, teamID uint64, now time.Time) (started, raised bool, err error) {
	err = s.serviceTx(ctx, teamID, func(tx *sql.Tx) error {
		var ferr error

		started, ferr = affected(tx.ExecContext(ctx,
			`UPDATE free_pro SET team_id = ?, started_at = ? WHERE id = ? AND started_at IS NULL AND open_email IS NOT NULL AND ends_at > ?`,
			teamID, T(now), id, T(now)))
		if ferr != nil || !started {
			return ferr
		}

		if raised, ferr = raiseTeam(ctx, tx, teamID); ferr != nil || !raised {
			return ferr
		}

		_, ferr = tx.ExecContext(ctx, `UPDATE free_pro SET raised = 1 WHERE id = ?`, id)

		return ferr
	})

	return started && err == nil, raised && err == nil, err
}

// KeepFreePro is asked when a payment for a team is over: with a free Pro
// that is still running the team is put, or left, on Pro and true comes back.
// Otherwise nothing changes, and the caller takes the plan away.
func (s *Store) KeepFreePro(ctx context.Context, teamID uint64, now time.Time) (kept bool, err error) {
	err = s.serviceTx(ctx, teamID, func(tx *sql.Tx) error {
		var id uint64

		ok, ferr := found(tx.QueryRowContext(ctx,
			`SELECT id FROM free_pro WHERE team_id = ? AND open_email IS NOT NULL AND started_at IS NOT NULL AND ends_at > ?
			 ORDER BY id DESC LIMIT 1 FOR UPDATE`, teamID, T(now)).Scan(&id))
		if ferr != nil || !ok {
			return ferr
		}

		// Nothing is paid for any more, whichever plan that was.
		if _, ferr = tx.ExecContext(ctx, `UPDATE teams SET plan = 'pro' WHERE id = ?`, teamID); ferr != nil {
			return ferr
		}

		kept = true
		_, ferr = tx.ExecContext(ctx, `UPDATE free_pro SET raised = 1 WHERE id = ?`, id)

		return ferr
	})

	return kept && err == nil, err
}

// FreeProDropped lists the teams that a running free Pro should have on Pro
// and that are on Free: a payment that ended in the moment it started.
func (s *Store) FreeProDropped(ctx context.Context, now time.Time) ([]uint64, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT t.id FROM free_pro f JOIN teams t ON t.id = f.team_id
		 WHERE f.open_email IS NOT NULL AND f.ends_at > ? AND t.plan = 'free' LIMIT 100`, T(now))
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

// EndFreePro ends one. The team goes to Free when this free Pro is why it is
// on Pro and nothing is paid for: paying are the subscription statuses that
// keep a paid plan. ended is false when it was over already; lowered says
// that the plan changed.
func (s *Store) EndFreePro(ctx context.Context, id uint64, by string, now time.Time, paying []string) (f FreePro, ended, lowered bool, err error) {
	f, ok, err := s.FreeProByID(ctx, id)
	if err != nil || !ok || !f.EndedAt.IsZero() {
		return f, false, false, err
	}

	const over = `UPDATE free_pro SET open_email = NULL, ended_at = ?, ended_by = ? WHERE id = ? AND open_email IS NOT NULL`

	// Never used: there is no team to change. One that starts at this
	// moment has its team from then on and is not matched here.
	if f.TeamID == 0 {
		ended, err = affected(s.DB.ExecContext(ctx, over+` AND team_id IS NULL`, T(now), by, id))

		return f, ended, false, err
	}

	err = s.serviceTx(ctx, f.TeamID, func(tx *sql.Tx) error {
		var ferr error

		if ended, ferr = affected(tx.ExecContext(ctx, over, T(now), by, id)); ferr != nil || !ended {
			return ferr
		}

		args := []any{f.TeamID, id}
		for _, p := range paying {
			args = append(args, p)
		}

		lowered, ferr = affected(tx.ExecContext(ctx,
			`UPDATE teams t SET t.plan = 'free' WHERE t.id = ? AND t.plan = 'pro'
			  AND EXISTS (SELECT 1 FROM free_pro f WHERE f.id = ? AND f.raised = 1)
			  AND NOT EXISTS (SELECT 1 FROM subscriptions b WHERE b.team_id = t.id AND b.status IN (`+placeholders(len(paying))+`))`, args...))

		return ferr
	})

	return f, ended && err == nil, lowered && err == nil, err
}

// ClaimFreeProMail takes the one email about an end date. It is taken again
// only when the end has moved since. Of any number of callers one is told
// true.
func (s *Store) ClaimFreeProMail(ctx context.Context, id uint64, ends, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE free_pro SET mailed_at = ?, mail_until = ends_at
		 WHERE id = ? AND open_email IS NOT NULL AND ends_at = ? AND ends_at > ?
		   AND (mail_until IS NULL OR mail_until <> ends_at)`, T(now), id, T(ends), T(now)))
}

// ReleaseFreeProMail puts back what ClaimFreeProMail changed, after an email
// that did not go out. It changes nothing once somebody else has claimed since.
func (s *Store) ReleaseFreeProMail(ctx context.Context, f FreePro, claimed time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE free_pro SET mailed_at = ?, mail_until = ? WHERE id = ? AND mailed_at = ?`,
		NT(f.MailedAt), NT(f.MailUntil), f.ID, T(claimed))

	return err
}

// SettleWaitlist marks an address's rows for a feature as written to: it was
// told in another email.
func (s *Store) SettleWaitlist(ctx context.Context, email, feature string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE waitlist SET notified_at = ? WHERE email = ? AND feature = ? AND notified_at IS NULL`, T(now), email, feature)

	return err
}

// FreeProEmails is how many alert emails went out since a time to the teams
// that have Pro for free now.
func (s *Store) FreeProEmails(ctx context.Context, since time.Time) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id
		 WHERE d.team_id IN (SELECT team_id FROM free_pro WHERE open_email IS NOT NULL AND team_id IS NOT NULL)
		   AND d.created_at >= ? AND d.status = ? AND c.kind = 'email'`, T(since), DeliverySent).Scan(&n)

	return n, err
}

// FreeProRaised is how many teams are on Pro without paying: nothing is
// earned with them. paying are the subscription statuses that keep a paid
// plan.
func (s *Store) FreeProRaised(ctx context.Context, paying []string) (int, error) {
	var (
		n    int
		args []any
	)

	for _, p := range paying {
		args = append(args, p)
	}

	err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM free_pro f JOIN teams t ON t.id = f.team_id
		 WHERE f.open_email IS NOT NULL AND f.raised = 1 AND t.plan = 'pro'
		   AND NOT EXISTS (SELECT 1 FROM subscriptions b WHERE b.team_id = t.id AND b.status IN (`+placeholders(len(paying))+`))`, args...).Scan(&n)

	return n, err
}

// PruneFreePro forgets those that were over before a time.
func (s *Store) PruneFreePro(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM free_pro WHERE open_email IS NULL AND ended_at < ?`, T(before))
	if err != nil {
		return 0, err
	}

	return res.RowsAffected()
}
