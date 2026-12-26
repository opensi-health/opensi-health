package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// What visitors tell us through the form at /report-an-issue. A row holds
// what they typed and, if they gave one, an address to answer them at; never
// an IP address, a user agent or an account.

// IssueText is the most characters of a report's own words that are stored.
const IssueText = 2000

// Issue is one report.
type Issue struct {
	ID    uint64
	At    time.Time
	About string // its subject, a key of the form's list
	Name  string // the website or service that is missing
	Link  string // its address
	Page  string // the page of this site it is about
	Text  string
	Email string
	Known bool // the address is that of the account that was signed in
	// Direct is a message for a person to answer. A copy of it goes to the
	// site's own mailbox.
	Direct           bool
	Closed, Answered time.Time
}

// IssueFilter narrows the operators' list.
type IssueFilter struct {
	// State is "open", "closed", "waiting" for the open ones that somebody is
	// to be answered about, or "" for all.
	State string
	About string
	Query string // words in what was typed, or in the address
	IDs   []uint64
	// Upto is the newest report the operator had seen; 0 is no limit.
	Upto uint64
}

// IssueCount is how many reports match a filter, and the newest of them.
type IssueCount struct {
	Total  int
	Newest uint64
}

// errNoIssues is the answer of an instance that runs without a database.
var errNoIssues = errors.New("store: no database to keep reports in")

const issueColumns = `id, created_at, about, name, link, page, body, email, known, direct, closed_at, answered_at`

// waitingIssue is the condition that somebody waits for an answer.
const waitingIssue = `closed_at IS NULL AND direct = 1 AND email <> ''`

func (f IssueFilter) conditions() (string, []any) {
	var (
		where []string
		args  []any
	)

	switch f.State {
	case "open":
		where = append(where, `closed_at IS NULL`)
	case "closed":
		where = append(where, `closed_at IS NOT NULL`)
	case "waiting":
		where = append(where, waitingIssue)
	}

	if f.About != "" {
		where, args = append(where, `about = ?`), append(args, f.About)
	}

	if f.Query != "" {
		like := "%" + likePrefix(f.Query)
		where = append(where, `(name LIKE ? OR link LIKE ? OR page LIKE ? OR body LIKE ? OR email LIKE ?)`)
		args = append(args, like, like, like, like, like)
	}

	if len(f.IDs) > 0 {
		in, ids := oneOf(f.IDs)
		where, args = append(where, in), append(args, ids...)
	}

	if f.Upto != 0 {
		where, args = append(where, `id <= ?`), append(args, f.Upto)
	}

	if len(where) == 0 {
		return "", nil
	}

	return " WHERE " + strings.Join(where, " AND "), args
}

// oneOf is the condition that a report is one of those named.
func oneOf(ids []uint64) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}

	return `id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `)`, args
}

// SaveIssue stores one report.
func (s *Store) SaveIssue(ctx context.Context, i Issue) error {
	if s.DB == nil {
		return errNoIssues
	}

	_, err := s.DB.ExecContext(ctx, `INSERT INTO issue_reports (created_at, about, name, link, page, body, email, known, direct) VALUES (?,?,?,?,?,?,?,?,?)`,
		T(i.At), i.About, i.Name, i.Link, i.Page, i.Text, i.Email, i.Known, i.Direct)

	return err
}

// Issues lists the reports that match, newest first, and counts them.
func (s *Store) Issues(ctx context.Context, f IssueFilter, limit, offset int) ([]Issue, IssueCount, error) {
	var n IssueCount

	if s.DB == nil {
		return nil, n, errNoIssues
	}

	where, args := f.conditions()

	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(id), 0) FROM issue_reports`+where, args...).Scan(&n.Total, &n.Newest)
	if err != nil || n.Total == 0 {
		return nil, n, err
	}

	rows, err := s.DB.QueryContext(ctx, `SELECT `+issueColumns+` FROM issue_reports`+where+` ORDER BY id DESC LIMIT ? OFFSET ?`,
		append(append([]any{}, args...), limit, offset)...)
	if err != nil {
		return nil, n, err
	}

	out, err := readIssues(rows)

	return out, n, err
}

func readIssues(rows *sql.Rows) ([]Issue, error) {
	defer rows.Close()

	var out []Issue

	for rows.Next() {
		var (
			i                    Issue
			at, closed, answered Time
		)

		if err := rows.Scan(&i.ID, &at, &i.About, &i.Name, &i.Link, &i.Page, &i.Text, &i.Email, &i.Known, &i.Direct, &closed, &answered); err != nil {
			return nil, err
		}

		i.At, i.Closed, i.Answered = at.Time, closed.Time, answered.Time
		out = append(out, i)
	}

	return out, rows.Err()
}

// IssuesOpen is how many reports are open, and about how many of those
// somebody waits for an answer.
// Addressed are the open ones whose sender left an address.
type IssuesOpen struct{ Open, Waiting, Addressed int }

// OpenIssues counts them.
func (s *Store) OpenIssues(ctx context.Context) (n IssuesOpen, err error) {
	if s.DB == nil {
		return n, errNoIssues
	}

	err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(`+waitingIssue+`), 0), COALESCE(SUM(email <> ''), 0) FROM issue_reports WHERE closed_at IS NULL`).Scan(&n.Open, &n.Waiting, &n.Addressed)

	return n, err
}

// SwitchIssues closes the reports named, or opens them again, and says how
// many changed. Nothing is deleted: that is RemoveIssues.
func (s *Store) SwitchIssues(ctx context.Context, ids []uint64, closed bool, now time.Time) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	var args []any

	set, was := `closed_at = NULL, answered_at = NULL`, `closed_at IS NOT NULL`

	if closed {
		set, was = `closed_at = ?`, `closed_at IS NULL`

		args = append(args, T(now))
	}

	in, named := oneOf(ids)

	return s.switched(ctx, `UPDATE issue_reports SET `+set+` WHERE `+was+` AND `+in, append(args, named...))
}

// SwitchMatching is SwitchIssues for every report a filter matches.
func (s *Store) SwitchMatching(ctx context.Context, f IssueFilter, closed bool, now time.Time) (int, error) {
	// Only a row on the other side of the switch changes, whatever the
	// filter's own state is.
	want := map[bool]string{true: "open", false: "closed"}[closed]
	if f.State == "" {
		f.State = want
	}

	if f.State != want && !(closed && f.State == "waiting") {
		return 0, nil
	}

	where, args := f.conditions()

	if closed {
		return s.switched(ctx, `UPDATE issue_reports SET closed_at = ?`+where, append([]any{T(now)}, args...))
	}

	return s.switched(ctx, `UPDATE issue_reports SET closed_at = NULL, answered_at = NULL`+where, args)
}

func (s *Store) switched(ctx context.Context, q string, args []any) (int, error) {
	if s.DB == nil {
		return 0, errNoIssues
	}

	res, err := s.DB.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}

	n, err := res.RowsAffected()

	return int(n), err
}

// AnswerIssues marks reports as answered, which closes them, and says how many
// changed: those named, or every open one that a filter matches.
func (s *Store) AnswerIssues(ctx context.Context, f IssueFilter, now time.Time) (int, error) {
	if len(f.IDs) == 0 && f.State != "waiting" {
		if f.State == "closed" {
			return 0, nil
		}

		f.State = "open"
	}

	where, args := f.conditions()

	return s.switched(ctx, `UPDATE issue_reports SET answered_at = ?, closed_at = COALESCE(closed_at, ?)`+where+` AND answered_at IS NULL`,
		append([]any{T(now), T(now)}, args...))
}

// IssuesToMail lists the messages for a person whose copy has not gone out by
// email: those from a signed-in sender first, then those about billing or
// security, then the others, each oldest first, so that a flood of one kind
// can't keep those before it out of a read of limit. One that was closed needs none.
func (s *Store) IssuesToMail(ctx context.Context, since time.Time, limit int) ([]Issue, error) {
	if s.DB == nil {
		return nil, errNoIssues
	}

	rows, err := s.DB.QueryContext(ctx, `SELECT `+issueColumns+` FROM issue_reports
		WHERE direct = 1 AND mailed_at IS NULL AND closed_at IS NULL AND created_at >= ?
		ORDER BY known DESC, about IN ('billing', 'security') DESC, id LIMIT ?`, T(since), limit)
	if err != nil {
		return nil, err
	}

	return readIssues(rows)
}

// TakeIssueMail notes that an email about the reports named goes out now, and
// says how many of them had none yet.
func (s *Store) TakeIssueMail(ctx context.Context, ids []uint64, at time.Time) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	in, named := oneOf(ids)

	return s.switched(ctx, `UPDATE issue_reports SET mailed_at = ? WHERE mailed_at IS NULL AND `+in, append([]any{T(at)}, named...))
}

// ReleaseIssueMail takes a note of that time back, for an email that did not
// go out.
func (s *Store) ReleaseIssueMail(ctx context.Context, ids []uint64, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}

	in, named := oneOf(ids)
	_, err := s.switched(ctx, `UPDATE issue_reports SET mailed_at = NULL WHERE mailed_at = ? AND `+in, append([]any{T(at)}, named...))

	return err
}

// LogIssueMail counts one email about reports. UnlogIssueMail takes it back.
func (s *Store) LogIssueMail(ctx context.Context, at time.Time) (uint64, error) {
	if s.DB == nil {
		return 0, errNoIssues
	}

	res, err := s.DB.ExecContext(ctx, `INSERT INTO issue_mails (sent_at) VALUES (?)`, T(at))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

// UnlogIssueMail: see LogIssueMail.
func (s *Store) UnlogIssueMail(ctx context.Context, id uint64) error {
	_, err := s.switched(ctx, `DELETE FROM issue_mails WHERE id = ?`, []any{id})

	return err
}

// IssueMailsSince is how many of those emails went out since a time.
func (s *Store) IssueMailsSince(ctx context.Context, since time.Time) (n int, err error) {
	if s.DB == nil {
		return 0, errNoIssues
	}

	err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM issue_mails WHERE sent_at >= ?`, T(since)).Scan(&n)

	return n, err
}

// RemoveIssues deletes the reports named, for good, and says how many there
// were.
func (s *Store) RemoveIssues(ctx context.Context, ids []uint64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	in, named := oneOf(ids)

	return s.switched(ctx, `DELETE FROM issue_reports WHERE `+in, named)
}
