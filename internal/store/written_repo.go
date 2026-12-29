package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// What an operator writes to people from /admin: the text once, and a row for
// each person it goes to, one email each. Every statement here is system.
//
// A row is written before its email is handed over, so that nobody is
// forgotten, and its state is taken with one UPDATE that only one caller can
// win, so that nobody is written to twice.

// The states of an email.
const (
	WrittenWaiting = "waiting"
	WrittenSending = "sending"
	WrittenSent    = "sent"
	WrittenFailed  = "failed"
)

// Why an email failed.
const (
	WrittenRefused = "refused" // the mail service does not take it
	WrittenTired   = "tired"   // every try failed, and none of them went out
	WrittenUnsure  = "unsure"  // it may have gone out: nobody said
	WrittenLeft    = "left"    // no longer on the list
	WrittenFree    = "free"    // has Pro for free since
	WrittenOpen    = "open"    // the feature is open since, and its notice says so
	WrittenHalted  = "stopped" // an operator stopped it
	WrittenOne     = "one"     // was promised one email, when it is ready
	WrittenOver    = "over"    // their free Pro ended before its email went
	WrittenPays    = "pays"    // pays for Pro since, so its email would not be true
)

// WrittenGift stands in a text's Feature for the emails about Pro given for
// free to several people at once. They go to those who were given it, on a
// waitlist or not.
const WrittenGift = "free_pro"

// WrittenKnown is for how long an email that may have gone out goes again under
// its key: the mail service knows a key for 24 hours.
const WrittenKnown = 23 * time.Hour

// Refusals of AddWritten.
var (
	ErrIssueGone     = errors.New("store: there is no such message with an address to answer")
	ErrIssueAnswered = errors.New("store: this message is answered")
	ErrAnswerWaits   = errors.New("store: an answer to this message is on its way")
)

// Written is one text and how its emails stand.
type Written struct {
	ID   uint64
	Form string // the form it was sent with
	At   time.Time
	// Feature is the waitlist it went to, or WrittenGift, and IssueID the
	// message it answers. One of the two is set.
	Feature       string
	IssueID       uint64
	Subject, Body string

	To                         string // the first address
	People, Sent, Wait, Failed int
}

// WrittenMail is one email of a text.
type WrittenMail struct {
	ID         uint64
	Message    uint64
	Email      string
	State, Why string
	Tries      int
	Round      int
	Next       time.Time
	Taken      time.Time // when it was last taken for sending
	Unsure     time.Time
	Sent       time.Time

	// Of its text. Made is when it was stored.
	Made          time.Time
	Feature       string
	IssueID       uint64
	Subject, Body string
	// ListID is the person's row on that waitlist, 0 when they left it, and
	// Free whether they have Pro for free now.
	ListID uint64
	Free   bool
	// News: that person may be written to (mayNews).
	News bool
}

// WrittenTo is how the latest email to somebody stands.
type WrittenTo struct {
	Message uint64
	State   string
	At      time.Time // when it was sent
}

// AddWritten stores a text and one waiting email for each address. A form that
// was stored already is found again: its ID comes back and nothing is added.
// An answer is refused where the message is answered, or has one on its way.
func (s *Store) AddWritten(ctx context.Context, w Written, to []string, now time.Time) (id uint64, added bool, err error) {
	if len(to) == 0 {
		return 0, false, errors.New("store: a text to nobody")
	}

	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Locks the message: two answers at once are taken one after the other.
		if w.IssueID != 0 {
			if err := mayAnswer(ctx, tx, w, &id); err != nil || id != 0 {
				return err
			}
		}

		id, added, err = addWritten(ctx, tx, w, to, now)

		return err
	})
	if err != nil {
		return 0, false, err
	}

	return id, added, nil
}

// addWritten is AddWritten inside a transaction.
func addWritten(ctx context.Context, tx *sql.Tx, w Written, to []string, now time.Time) (id uint64, added bool, err error) {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO written_messages (form, created_at, feature, issue_id, subject, body) VALUES (?, ?, ?, NULLIF(?, 0), ?, ?)
		 ON DUPLICATE KEY UPDATE id = LAST_INSERT_ID(id)`, w.Form, T(now), w.Feature, w.IssueID, w.Subject, w.Body)
	if err != nil {
		return 0, false, err
	}

	last, err := res.LastInsertId()
	if err != nil {
		return 0, false, err
	}

	// One row is an insert; a duplicate changes none.
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return uint64(last), false, err
	}

	args := make([]any, 0, 3*len(to))
	for _, email := range to {
		args = append(args, last, email, T(now))
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO written_mails (message_id, email, next_at) VALUES `+
		strings.TrimSuffix(strings.Repeat("(?, ?, ?), ", len(to)), ", "), args...)

	return uint64(last), err == nil, err
}

// mayAnswer locks the message an answer is for, and says why there can be
// none. An answer that came from the same form is found instead.
func mayAnswer(ctx context.Context, tx *sql.Tx, w Written, id *uint64) error {
	var (
		email    string
		answered Time
	)

	ok, err := found(tx.QueryRowContext(ctx, `SELECT email, answered_at FROM issue_reports WHERE id = ? FOR UPDATE`, w.IssueID).Scan(&email, &answered))
	if err != nil {
		return err
	}

	if !ok || email == "" {
		return ErrIssueGone
	}

	if ok, err := found(tx.QueryRowContext(ctx, `SELECT id FROM written_messages WHERE form = ?`, w.Form).Scan(id)); ok || err != nil {
		return err
	}

	if answered.Valid {
		return ErrIssueAnswered
	}

	var there int

	ok, err = found(tx.QueryRowContext(ctx,
		`SELECT 1 FROM written_mails r JOIN written_messages m ON m.id = r.message_id
		 WHERE m.issue_id = ? AND r.state IN ('waiting', 'sending') LIMIT 1`, w.IssueID).Scan(&there))
	if ok {
		return ErrAnswerWaits
	}

	return err
}

// WrittenDue lists the emails that can go now, answers first, then the oldest.
// message 0 is every text.
func (s *Store) WrittenDue(ctx context.Context, message uint64, now time.Time, limit int) ([]WrittenMail, error) {
	return s.writtenMails(ctx, `WHERE r.state = 'waiting' AND r.next_at <= ? AND (? = 0 OR r.message_id = ?)
		ORDER BY m.issue_id IS NULL, r.id LIMIT ?`, T(now), message, message, limit)
}

// WrittenMails lists the emails of one text.
func (s *Store) WrittenMails(ctx context.Context, message uint64) ([]WrittenMail, error) {
	return s.writtenMails(ctx, `WHERE r.message_id = ? ORDER BY r.id`, message)
}

func (s *Store) writtenMails(ctx context.Context, rest string, args ...any) ([]WrittenMail, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT r.id, r.message_id, r.email, r.state, r.why, r.tries, r.round, r.next_at, r.taken_at, r.unsure_at, r.sent_at,
		        m.created_at, m.feature, COALESCE(m.issue_id, 0), m.subject, m.body,
		        COALESCE((SELECT MIN(w.id) FROM waitlist w WHERE w.email = r.email AND w.feature = m.feature), 0),
		        EXISTS (SELECT 1 FROM free_pro f WHERE f.open_email = r.email),
		        EXISTS (SELECT 1 FROM waitlist w WHERE w.email = r.email AND w.feature = m.feature AND w.news_ok = 1)
		 FROM written_mails r JOIN written_messages m ON m.id = r.message_id `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WrittenMail

	for rows.Next() {
		var (
			m                         WrittenMail
			next, taken, unsure, sent Time
			made                      Time
		)

		if err := rows.Scan(&m.ID, &m.Message, &m.Email, &m.State, &m.Why, &m.Tries, &m.Round, &next, &taken, &unsure, &sent,
			&made, &m.Feature, &m.IssueID, &m.Subject, &m.Body, &m.ListID, &m.Free, &m.News); err != nil {
			return nil, err
		}

		m.Next, m.Taken, m.Unsure, m.Sent, m.Made = next.Time, taken.Time, unsure.Time, sent.Time, made.Time
		out = append(out, m)
	}

	return out, rows.Err()
}

// TakeWritten takes one email for sending. Of any number of callers exactly
// one is told true. An email to a waitlist is not taken for somebody who may
// not be written to (mayNews).
func (s *Store) TakeWritten(ctx context.Context, id uint64, now time.Time) (bool, error) {
	// Read by itself: inside the UPDATE it would lock rows of the waitlist,
	// and leaving the list takes them in the other order. No row loses news_ok
	// while the email is there, so nothing can change in between.
	var may int

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT 1 FROM written_mails r JOIN written_messages m ON m.id = r.message_id WHERE r.id = ? AND (m.issue_id IS NOT NULL OR m.feature = 'free_pro' OR
		   EXISTS (SELECT 1 FROM waitlist w WHERE w.email = r.email AND w.feature = m.feature AND w.news_ok = 1))`, id).Scan(&may))
	if err != nil || !ok {
		return false, err
	}

	return affected(s.DB.ExecContext(ctx,
		`UPDATE written_mails SET state = 'sending', taken_at = ? WHERE id = ? AND state = 'waiting'`, T(now), id))
}

// WrittenWent records that a taken email went out. The message it answers is
// answered with it, and closed: answered says whether it was not before.
func (s *Store) WrittenWent(ctx context.Context, id uint64, now time.Time) (answered bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE written_mails SET state = 'sent', why = '', sent_at = ? WHERE id = ? AND state = 'sending'`, T(now), id); err != nil {
			return err
		}

		var issue uint64

		ok, err := found(tx.QueryRowContext(ctx,
			`SELECT m.issue_id FROM written_mails r JOIN written_messages m ON m.id = r.message_id WHERE r.id = ? AND m.issue_id IS NOT NULL`, id).Scan(&issue))
		if err != nil || !ok {
			return err
		}

		answered, err = affected(tx.ExecContext(ctx,
			`UPDATE issue_reports SET answered_at = ?, closed_at = COALESCE(closed_at, ?) WHERE id = ? AND answered_at IS NULL`, T(now), T(now), issue))

		return err
	})

	return answered && err == nil, err
}

// WrittenWaits gives a taken email back, for a later try. tries is how many
// have failed; unsure says that this one may have gone out all the same.
func (s *Store) WrittenWaits(ctx context.Context, id uint64, tries int, next time.Time, unsure bool) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE written_mails SET state = 'waiting', tries = ?, next_at = ?, unsure_at = IF(?, COALESCE(unsure_at, taken_at), unsure_at)
		 WHERE id = ? AND state = 'sending'`, tries, T(next), unsure, id)

	return err
}

// WrittenFails ends an email that has not been sent. unsure is as in
// WrittenWaits.
func (s *Store) WrittenFails(ctx context.Context, id uint64, why string, unsure bool) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE written_mails SET state = 'failed', why = ?, unsure_at = IF(?, COALESCE(unsure_at, taken_at), unsure_at)
		 WHERE id = ? AND state IN ('waiting', 'sending')`, why, unsure, id)

	return err
}

// HaltWritten ends the emails of a text that wait, and says how many. One that
// may have gone out says so.
func (s *Store) HaltWritten(ctx context.Context, message uint64) (int, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE written_mails SET state = 'failed', why = IF(unsure_at IS NULL, 'stopped', 'unsure') WHERE message_id = ? AND state = 'waiting'`, message)
	if err != nil {
		return 0, err
	}

	n, err := res.RowsAffected()

	return int(n), err
}

// WrittenStopped gives back the emails taken before a time by a process that
// stopped before it could say what became of them.
func (s *Store) WrittenStopped(ctx context.Context, before time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE written_mails SET state = 'waiting', unsure_at = COALESCE(unsure_at, taken_at) WHERE state = 'sending' AND taken_at < ?`, T(before))

	return err
}

// SendWrittenAgain makes the failed emails of a text wait again, and says how
// many: the one that mail names, or with 0 all that surely did not go out. One
// that may have keeps its round, and so its key, for the day in which the mail
// service knows it. An answer to a message that has been answered since, or
// has another on its way, does not go again.
func (s *Store) SendWrittenAgain(ctx context.Context, message, mail uint64, now time.Time) (n int, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// The message first, as in AddWritten, so that the two take turns.
		var issue uint64

		ok, err := found(tx.QueryRowContext(ctx,
			`SELECT i.id FROM issue_reports i JOIN written_messages m ON m.issue_id = i.id WHERE m.id = ? FOR UPDATE`, message).Scan(&issue))
		if err != nil {
			return err
		}

		if ok {
			var there int

			taken, err := found(tx.QueryRowContext(ctx,
				`SELECT 1 FROM issue_reports i WHERE i.id = ? AND (i.answered_at IS NOT NULL OR EXISTS (
				   SELECT 1 FROM written_mails r JOIN written_messages m ON m.id = r.message_id WHERE m.issue_id = i.id AND r.state IN ('waiting', 'sending')))`,
				issue).Scan(&there))
			if taken || err != nil {
				return err
			}
		}

		day := T(now.Add(-WrittenKnown))

		// MySQL sets the columns in this order: round looks at the old
		// unsure_at.
		res, err := tx.ExecContext(ctx,
			`UPDATE written_mails SET state = 'waiting', why = '', tries = 0, next_at = ?,
			   round = round + IF(unsure_at IS NULL OR unsure_at < ?, 1, 0), unsure_at = IF(unsure_at < ?, NULL, unsure_at)
			 WHERE message_id = ? AND state = 'failed' AND IF(? = 0, why IN ('refused', 'tired'), id = ? AND why IN ('refused', 'tired', 'unsure', 'stopped'))`,
			T(now), day, day, message, mail, mail)
		if err != nil {
			return err
		}

		left, err := res.RowsAffected()
		n = int(left)

		return err
	})
	if err != nil {
		return 0, err
	}

	return n, nil
}

const writtenCols = `SELECT m.id, m.form, m.created_at, m.feature, COALESCE(m.issue_id, 0), m.subject, m.body, COALESCE(MIN(r.email), ''),
	COUNT(r.id), COALESCE(SUM(r.state = 'sent'), 0), COALESCE(SUM(r.state IN ('waiting', 'sending')), 0), COALESCE(SUM(r.state = 'failed'), 0)
	FROM written_messages m LEFT JOIN written_mails r ON r.message_id = m.id`

func scanWritten(row scanner) (w Written, err error) {
	var at Time

	err = row.Scan(&w.ID, &w.Form, &at, &w.Feature, &w.IssueID, &w.Subject, &w.Body, &w.To, &w.People, &w.Sent, &w.Wait, &w.Failed)
	w.At = at.Time

	return w, err
}

// WrittenList is the texts, newest first: those before an ID, or with 0 the
// newest.
func (s *Store) WrittenList(ctx context.Context, before uint64, limit int) (list []Written, more bool, err error) {
	rows, err := s.DB.QueryContext(ctx, writtenCols+` WHERE ? = 0 OR m.id < ? GROUP BY m.id ORDER BY m.id DESC LIMIT ?`, before, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	for rows.Next() {
		w, err := scanWritten(rows)
		if err != nil {
			return nil, false, err
		}

		list = append(list, w)
	}

	if len(list) > limit {
		list, more = list[:limit], true
	}

	return list, more, rows.Err()
}

// WrittenByID reads one text.
func (s *Store) WrittenByID(ctx context.Context, id uint64) (Written, bool, error) {
	w, err := scanWritten(s.DB.QueryRowContext(ctx, writtenCols+` WHERE m.id = ? GROUP BY m.id`, id))
	ok, err := found(err)

	return w, ok, err
}

// WrittenAs is the text that a form was stored as.
func (s *Store) WrittenAs(ctx context.Context, form string) (id uint64, ok bool, err error) {
	ok, err = found(s.DB.QueryRowContext(ctx, `SELECT id FROM written_messages WHERE form = ?`, form).Scan(&id))

	return id, ok, err
}

// WrittenToList is how the latest email to each person on a waitlist stands,
// by address.
func (s *Store) WrittenToList(ctx context.Context, feature string) (map[string]WrittenTo, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT r.email, r.message_id, r.state, r.sent_at FROM written_mails r JOIN written_messages m ON m.id = r.message_id
		 WHERE m.feature = ? ORDER BY r.id`, feature)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]WrittenTo{}

	for rows.Next() {
		var (
			email string
			to    WrittenTo
			sent  Time
		)

		if err := rows.Scan(&email, &to.Message, &to.State, &sent); err != nil {
			return nil, err
		}

		// One that failed does not hide an earlier one that arrived.
		if was, ok := out[email]; ok && to.State == WrittenFailed && was.State != WrittenFailed {
			continue
		}

		to.At = sent.Time
		out[email] = to
	}

	return out, rows.Err()
}

// AnswersTo is how the latest answer to each of the messages stands, by the
// message's ID.
func (s *Store) AnswersTo(ctx context.Context, issues []uint64) (map[uint64]WrittenTo, error) {
	out := map[uint64]WrittenTo{}
	if len(issues) == 0 {
		return out, nil
	}

	// The condition is on "id": what stands before it names the column.
	in, args := oneOf(issues)

	rows, err := s.DB.QueryContext(ctx,
		`SELECT m.issue_id, r.message_id, r.state, r.sent_at FROM written_mails r JOIN written_messages m ON m.id = r.message_id
		 WHERE m.issue_`+in+` ORDER BY r.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			issue uint64
			to    WrittenTo
			sent  Time
		)

		if err := rows.Scan(&issue, &to.Message, &to.State, &sent); err != nil {
			return nil, err
		}

		to.At = sent.Time
		out[issue] = to
	}

	return out, rows.Err()
}

// notWritten is the condition that a person on the waitlist w was never
// written to about it. One whose email surely failed was not, unless the mail
// service does not take the address.
const notWritten = `NOT EXISTS (SELECT 1 FROM written_mails r JOIN written_messages m ON m.id = r.message_id
	WHERE r.email = w.email AND m.feature = w.feature AND NOT (r.state = 'failed' AND r.why NOT IN ('unsure', 'refused')))`

// WaitlistUntold is how many people on each list have had no email from it:
// neither the notice that the feature is ready nor one that was written.
func (s *Store) WaitlistUntold(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}

	return out, s.byKind(ctx, out, `SELECT w.feature, COUNT(*) FROM waitlist w WHERE w.notified_at IS NULL AND `+waitlistLead+` AND `+notWritten+` GROUP BY w.feature`)
}

// maySell leaves out somebody who has Pro for free from what is written about
// buying it, as WaitlistPending does.
const maySell = `NOT (w.feature = 'plan_pro' AND EXISTS (SELECT 1 FROM free_pro f WHERE f.open_email = w.email))`

// WaitlistPromised is how many people on each list can't be written to,
// because they were promised one email, when the feature is ready.
func (s *Store) WaitlistPromised(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}

	return out, s.byKind(ctx, out, `SELECT w.feature, COUNT(*) FROM waitlist w WHERE `+waitlistLead+` AND `+maySell+` AND NOT `+mayNews+` GROUP BY w.feature`)
}

// WaitlistPeople lists the people on one list, one row each, who can be
// written to (maySell, mayNews). With untold it is those who have had no email from the list, the
// oldest first, else the others, the newest first.
func (s *Store) WaitlistPeople(ctx context.Context, feature string, untold bool, limit int) ([]WaitlistRow, error) {
	fresh, order := `(w.notified_at IS NULL AND `+notWritten+`)`, `w.id`
	if !untold {
		fresh, order = `NOT `+fresh, `w.id DESC`
	}

	return s.waitlistRows(ctx, `SELECT `+waitlistCols+` FROM waitlist w WHERE w.feature = ? AND `+waitlistLead+` AND `+maySell+` AND `+mayNews+` AND `+fresh+
		` ORDER BY `+order+` LIMIT ?`, feature, limit)
}

// WaitlistPicked is WaitlistPeople for the rows named.
func (s *Store) WaitlistPicked(ctx context.Context, feature string, ids []uint64) ([]WaitlistRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	in, named := oneOf(ids)

	return s.waitlistRows(ctx, `SELECT `+waitlistCols+` FROM waitlist w WHERE w.feature = ? AND `+waitlistLead+` AND `+maySell+` AND `+mayNews+` AND w.`+in+` ORDER BY w.id`,
		append([]any{feature}, named...)...)
}

// WaitlistByID reads one row.
func (s *Store) WaitlistByID(ctx context.Context, id uint64) (WaitlistRow, bool, error) {
	rows, err := s.waitlistRows(ctx, `SELECT `+waitlistCols+` FROM waitlist w WHERE id = ?`, id)
	if err != nil || len(rows) == 0 {
		return WaitlistRow{}, false, err
	}

	return rows[0], true, nil
}

// LeaveWaitlist takes an address off every waitlist, with what was written to
// it from there. It says whether it was on one.
func (s *Store) LeaveWaitlist(ctx context.Context, email string) (was bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if was, err = affected(tx.ExecContext(ctx, `DELETE FROM waitlist WHERE email = ? AND email COLLATE utf8mb4_bin = ?`, email, email)); err != nil {
			return err
		}

		return forgetWritten(ctx, tx, email, true)
	})

	return was && err == nil, err
}

// forgetWritten deletes the emails that were written to an address, and each
// text that nobody else had. listed leaves the answers to messages.
func forgetWritten(ctx context.Context, tx *sql.Tx, email string, listed bool) error {
	const theirs = `r.email = ? AND r.email COLLATE utf8mb4_bin = ? AND (NOT ? OR m.issue_id IS NULL)`

	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT m.id FROM written_mails r JOIN written_messages m ON m.id = r.message_id WHERE `+theirs, email, email, listed)
	if err != nil {
		return err
	}
	defer rows.Close()

	var ids []uint64

	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return err
		}

		ids = append(ids, id)
	}

	if err := rows.Err(); err != nil || len(ids) == 0 {
		return err
	}

	_ = rows.Close()

	in, named := oneOf(ids)

	// The texts first, always in this order: whoever else is forgotten at the
	// same time waits here, and not half way.
	locked, err := tx.QueryContext(ctx, `SELECT id FROM written_messages WHERE `+in+` ORDER BY id FOR UPDATE`, named...)
	if err != nil {
		return err
	}

	if err := locked.Close(); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE r FROM written_mails r JOIN written_messages m ON m.id = r.message_id WHERE `+theirs, email, email, listed); err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM written_messages WHERE `+in+
		` AND NOT EXISTS (SELECT 1 FROM written_mails r WHERE r.message_id = written_messages.id)`, named...)

	return err
}

// PruneWritten forgets what was written before a time.
func (s *Store) PruneWritten(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM written_messages WHERE created_at < ?`, T(before))
	if err != nil {
		return 0, err
	}

	return res.RowsAffected()
}
