package store

import (
	"context"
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
	ID     uint64
	At     time.Time
	About  string // its subject, a key of the form's list
	Name   string // the website or service that is missing
	Link   string // its address
	Page   string // the page of this site it is about
	Text   string
	Email  string
	Known  bool // the address is that of the account that was signed in
	Closed time.Time
}

// IssueFilter narrows the operators' list.
type IssueFilter struct {
	State string // "open", "closed" or "" for both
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

const issueColumns = `id, created_at, about, name, link, page, body, email, known, closed_at`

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

	_, err := s.DB.ExecContext(ctx, `INSERT INTO issue_reports (created_at, about, name, link, page, body, email, known) VALUES (?,?,?,?,?,?,?,?)`,
		T(i.At), i.About, i.Name, i.Link, i.Page, i.Text, i.Email, i.Known)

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
	defer rows.Close()

	var out []Issue

	for rows.Next() {
		var (
			i          Issue
			at, closed Time
		)

		if err := rows.Scan(&i.ID, &at, &i.About, &i.Name, &i.Link, &i.Page, &i.Text, &i.Email, &i.Known, &closed); err != nil {
			return nil, n, err
		}

		i.At, i.Closed = at.Time, closed.Time
		out = append(out, i)
	}

	return out, n, rows.Err()
}

// OpenIssues is how many reports are open, and how many of those are about
// one of the subjects named.
func (s *Store) OpenIssues(ctx context.Context, about ...string) (open, named int, err error) {
	if s.DB == nil {
		return 0, 0, errNoIssues
	}

	sum, args := `0`, []any{}

	if len(about) > 0 {
		sum = `COALESCE(SUM(about IN (` + strings.TrimSuffix(strings.Repeat("?,", len(about)), ",") + `)), 0)`

		for _, a := range about {
			args = append(args, a)
		}
	}

	err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*), `+sum+` FROM issue_reports WHERE closed_at IS NULL`, args...).Scan(&open, &named)

	return open, named, err
}

// SwitchIssues closes the reports named, or opens them again, and says how
// many changed. Nothing is deleted: that is RemoveIssues.
func (s *Store) SwitchIssues(ctx context.Context, ids []uint64, closed bool, now time.Time) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	var args []any

	set, was := `closed_at = NULL`, `closed_at IS NOT NULL`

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
	if f.State != "" && f.State != want {
		return 0, nil
	}

	f.State = want
	where, args := f.conditions()

	if closed {
		return s.switched(ctx, `UPDATE issue_reports SET closed_at = ?`+where, append([]any{T(now)}, args...))
	}

	return s.switched(ctx, `UPDATE issue_reports SET closed_at = NULL`+where, args)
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

// RemoveIssues deletes the reports named, for good, and says how many there
// were.
func (s *Store) RemoveIssues(ctx context.Context, ids []uint64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	in, named := oneOf(ids)

	return s.switched(ctx, `DELETE FROM issue_reports WHERE `+in, named)
}
