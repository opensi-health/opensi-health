package store

import (
	"context"
	"strings"
	"time"
)

// The waitlist and the weekly email's send record. Every statement here is
// system: a waitlist row belongs to no team, and the list is the operators'.
//
// Both "send exactly once" rules are one statement each: ClaimWaitlist is an
// UPDATE that only one caller can win, ClaimDigest an INSERT on the primary
// key. Neither claim expires by itself: a row whose sender died keeps it and
// is not sent again.

// WaitlistRow is a row of waitlist. ClaimedAt and NotifiedAt are zero while
// the column is NULL. Service is the slug of the service the visitor asked
// about, or "" when the form was not about one.
type WaitlistRow struct {
	ID         uint64
	Email      string
	Feature    string
	Source     string
	Service    string
	Asks       uint32 // how many times this address asked for this
	CreatedAt  time.Time
	ClaimedAt  time.Time
	NotifiedAt time.Time
	// News: the person may be written to before the notice (mayNews).
	News bool
}

// WaitlistCount is the size of one feature's list. Waiting are the rows with
// no notice yet; Stuck are the waiting rows that hold a claim.
type WaitlistCount struct {
	Feature string
	Total   int
	Waiting int
	Stuck   int
}

// DigestRecipient is one subscriber the weekly email is still owed to.
type DigestRecipient struct {
	ID    uint64
	Email string
}

// DigestProgress is where one week's sending stands.
type DigestProgress struct {
	Recipients int       // confirmed and not unsubscribed, now
	Claimed    int       // rows of the week, sent or not
	Sent       int       // rows of the week with a send time
	LastSent   time.Time // the latest send of any week; zero when there is none
	Failed     int       // sends of the week that failed; each is tried again
	Note       string    // why nothing, or not all, of the week went out
}

const waitlistCols = `id, email, feature, source, service, asks, created_at, claimed_at, notified_at, ` + mayNews

// mayNews is that a person on the waitlist w may be written to before the
// feature is ready: they joined, or joined again, under words that allow it.
// One row of theirs for the feature says so. Who has none was promised that one
// email and nothing else.
const mayNews = `EXISTS (SELECT 1 FROM waitlist n WHERE n.email = w.email AND n.feature = w.feature AND n.news_ok = 1)`

// waitlistLead picks, of the rows of one address and feature, the oldest. A
// person is one such row: the counts are of people, and the notice that a
// feature is live is claimed and sent on this row alone, so it goes once to a
// person and not once for each service they named. The outer table is w.
const waitlistLead = `NOT EXISTS (SELECT 1 FROM waitlist o WHERE o.email = w.email AND o.feature = w.feature AND o.id < w.id)`

// InsertWaitlist adds an address to one feature's list, for one service (""
// when the form was not about one). A person who asks about three providers
// has three rows. A second insert of the same address, feature and service is
// not an error and adds no row: the caller answers the same either way, the
// row keeps the page and the time it was first asked from, and its asks
// column counts one more. asks is how many times a person asked for the same
// thing, which is a measure of how much they want it. news is that the words
// they joined under allow news before the notice (mayNews); joining again under
// words that don't takes nothing back.
func (s *Store) InsertWaitlist(ctx context.Context, email, feature, source, service string, news bool, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO waitlist (email, feature, source, service, news_ok, created_at) VALUES (?, ?, ?, ?, ?, ?) `+
			`ON DUPLICATE KEY UPDATE asks = asks + 1, news_ok = GREATEST(news_ok, VALUES(news_ok))`,
		email, feature, source, service, news, T(now))

	return err
}

// WaitlistFeatures is which of features the address is on the list for,
// whatever service each row names.
func (s *Store) WaitlistFeatures(ctx context.Context, email string, features []string) (map[string]bool, error) {
	on := map[string]bool{}
	if len(features) == 0 {
		return on, nil
	}

	args := make([]any, 0, len(features)+1)
	args = append(args, email)

	for _, f := range features {
		args = append(args, f)
	}

	rows, err := s.DB.QueryContext(ctx,
		`SELECT DISTINCT feature FROM waitlist WHERE email = ? AND feature IN (?`+strings.Repeat(", ?", len(features)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}

		on[f] = true
	}

	return on, rows.Err()
}

// WaitlistCounts is the size of every feature's list, by feature name.
func (s *Store) WaitlistCounts(ctx context.Context) ([]WaitlistCount, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT feature, COUNT(*), COALESCE(SUM(notified_at IS NULL), 0), `+
			`COALESCE(SUM(notified_at IS NULL AND claimed_at IS NOT NULL), 0) FROM waitlist w WHERE `+waitlistLead+
			` GROUP BY feature ORDER BY feature`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WaitlistCount

	for rows.Next() {
		var c WaitlistCount
		if err := rows.Scan(&c.Feature, &c.Total, &c.Waiting, &c.Stuck); err != nil {
			return nil, err
		}

		out = append(out, c)
	}

	return out, rows.Err()
}

// WaitlistList is the operators' list, newest first. feature "" is every
// feature; before 0 is the first page, otherwise the ID of the last row
// already shown. It asks for one row more than limit so that the caller knows
// whether there is an older page without a COUNT.
func (s *Store) WaitlistList(ctx context.Context, feature string, before uint64, limit int) (list []WaitlistRow, more bool, err error) {
	var (
		where []string
		args  []any
	)

	if feature != "" {
		where = append(where, `feature = ?`)
		args = append(args, feature)
	}

	if before != 0 {
		where = append(where, `id < ?`)
		args = append(args, before)
	}

	q := `SELECT ` + waitlistCols + ` FROM waitlist w`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}

	list, err = s.waitlistRows(ctx, q+` ORDER BY id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}

	if len(list) > limit {
		list, more = list[:limit], true
	}

	return list, more, nil
}

// WaitlistPending reads the oldest rows of the given features behind row
// after that have had no notice and hold no claim: one row for a person, the
// oldest of theirs for that feature (waitlistLead). Somebody who has Pro for
// free is not told that it can be bought.
func (s *Store) WaitlistPending(ctx context.Context, features []string, after uint64, limit int) ([]WaitlistRow, error) {
	if len(features) == 0 {
		return nil, nil
	}

	args := make([]any, 0, len(features)+2)
	args = append(args, after)

	for _, f := range features {
		args = append(args, f)
	}

	return s.waitlistRows(ctx,
		`SELECT `+waitlistCols+` FROM waitlist w WHERE id > ? AND notified_at IS NULL AND claimed_at IS NULL AND feature IN (`+
			strings.TrimSuffix(strings.Repeat("?, ", len(features)), ", ")+`) AND `+waitlistLead+
			` AND NOT (feature = 'plan_pro' AND EXISTS (SELECT 1 FROM free_pro f WHERE f.open_email = w.email)) ORDER BY id LIMIT ?`,
		append(args, limit)...)
}

func (s *Store) waitlistRows(ctx context.Context, q string, args ...any) ([]WaitlistRow, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WaitlistRow

	for rows.Next() {
		var (
			r                          WaitlistRow
			created, claimed, notified Time
		)

		if err := rows.Scan(&r.ID, &r.Email, &r.Feature, &r.Source, &r.Service, &r.Asks, &created, &claimed, &notified, &r.News); err != nil {
			return nil, err
		}

		r.CreatedAt, r.ClaimedAt, r.NotifiedAt = created.Time, claimed.Time, notified.Time
		out = append(out, r)
	}

	return out, rows.Err()
}

// ClaimWaitlist takes a row for sending its notice. Of any number of callers
// exactly one is told true.
func (s *Store) ClaimWaitlist(ctx context.Context, id uint64, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE waitlist SET claimed_at = ? WHERE id = ? AND claimed_at IS NULL AND notified_at IS NULL`, T(now), id))
}

// ReleaseWaitlist gives a claim back after a send that failed, so that the
// next run takes the row again. It never touches a row that was notified.
func (s *Store) ReleaseWaitlist(ctx context.Context, id uint64) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE waitlist SET claimed_at = NULL WHERE id = ? AND notified_at IS NULL`, id)

	return err
}

// MarkWaitlistNotified records that the notice of a claimed row was sent. The
// notice is the person's for that feature, so every row of the same address
// and feature is marked: the one for each service they named.
func (s *Store) MarkWaitlistNotified(ctx context.Context, id uint64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE waitlist w JOIN (SELECT email, feature FROM waitlist WHERE id = ?) k `+
			`ON w.email = k.email AND w.feature = k.feature SET w.notified_at = ? WHERE w.notified_at IS NULL`, id, T(now))

	return err
}

// DigestRecipients reads the confirmed subscribers behind subscriber after
// who have no row for the week yet: not sent, and not claimed by anyone.
func (s *Store) DigestRecipients(ctx context.Context, week string, after uint64, limit int) ([]DigestRecipient, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT n.id, n.email FROM newsletter_subscribers n `+
			`LEFT JOIN digest_sends d ON d.subscriber_id = n.id AND d.week = ? `+
			`WHERE n.id > ? AND n.confirmed_at IS NOT NULL AND n.unsubscribed_at IS NULL AND d.subscriber_id IS NULL `+
			`ORDER BY n.id LIMIT ?`, week, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DigestRecipient

	for rows.Next() {
		var r DigestRecipient
		if err := rows.Scan(&r.ID, &r.Email); err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, rows.Err()
}

// ClaimDigest takes one subscriber's mail of one week. It reports false when
// the pair is already there: sent, or being sent by another run. It reports
// false too for one who has unsubscribed since the list was read.
func (s *Store) ClaimDigest(ctx context.Context, subscriberID uint64, week string, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO digest_sends (subscriber_id, week, claimed_at) SELECT id, ?, ? FROM newsletter_subscribers `+
			`WHERE id = ? AND confirmed_at IS NOT NULL AND unsubscribed_at IS NULL`, week, T(now), subscriberID))
}

// ReleaseDigest forgets a claim whose send failed. A row that was sent stays.
func (s *Store) ReleaseDigest(ctx context.Context, subscriberID uint64, week string) error {
	_, err := s.DB.ExecContext(ctx,
		`DELETE FROM digest_sends WHERE subscriber_id = ? AND week = ? AND sent_at IS NULL`, subscriberID, week)

	return err
}

// MarkDigestSent records that a claimed mail went out.
func (s *Store) MarkDigestSent(ctx context.Context, subscriberID uint64, week string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE digest_sends SET sent_at = ? WHERE subscriber_id = ? AND week = ? AND sent_at IS NULL`,
		T(now), subscriberID, week)

	return err
}

// DigestStatus counts one week's sending, for the operators' preview.
func (s *Store) DigestStatus(ctx context.Context, week string) (DigestProgress, error) {
	var (
		p    DigestProgress
		last Time
	)

	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM newsletter_subscribers WHERE confirmed_at IS NOT NULL AND unsubscribed_at IS NULL`).
		Scan(&p.Recipients); err != nil {
		return p, err
	}

	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*), COUNT(sent_at) FROM digest_sends WHERE week = ?`, week).Scan(&p.Claimed, &p.Sent); err != nil {
		return p, err
	}

	if err := s.DB.QueryRowContext(ctx, `SELECT MAX(sent_at) FROM digest_sends`).Scan(&last); err != nil {
		return p, err
	}

	p.LastSent = last.Time

	_, err := found(s.DB.QueryRowContext(ctx, `SELECT failed, note FROM digest_weeks WHERE week = ?`, week).Scan(&p.Failed, &p.Note))

	return p, err
}

// CountDigestFailure counts a send of a week that failed.
func (s *Store) CountDigestFailure(ctx context.Context, week string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO digest_weeks (week, failed, noted_at) VALUES (?, 1, ?) ON DUPLICATE KEY UPDATE failed = failed + 1`, week, T(now))

	return err
}

// NoteDigest keeps why nothing, or not all, of a week went out. "" clears it.
// It reports whether the note is a new one, so that it is logged once and not
// every minute, by however many processes.
func (s *Store) NoteDigest(ctx context.Context, week, note string, now time.Time) (bool, error) {
	if note == "" {
		return affected(s.DB.ExecContext(ctx, `UPDATE digest_weeks SET note = '' WHERE week = ? AND note <> ''`, week))
	}

	won, err := affected(s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO digest_weeks (week, note, noted_at) VALUES (?, ?, ?)`, week, note, T(now)))
	if won || err != nil {
		return won, err
	}

	return affected(s.DB.ExecContext(ctx,
		`UPDATE digest_weeks SET note = ?, noted_at = ? WHERE week = ? AND note <> ?`, note, T(now), week, note))
}
