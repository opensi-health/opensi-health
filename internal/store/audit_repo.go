package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// The audit log is append-only: this file inserts, lists and, for retention,
// deletes by age. Nothing updates a row.
//
// AuditByTeam carries `team_id = ?` in the statement, like every other read
// of a team's private data. AuditSearch is system: it is the operators' view
// and is only reached through the admin check.

// AuditRow is a row of audit_log. ActorName and ActorEmail are not columns:
// the two lists read them from users for the rows of the page, and they are
// empty for the system (actor 0) and for a user who no longer exists.
type AuditRow struct {
	ID          uint64
	At          time.Time
	TeamID      uint64
	ActorUserID uint64
	Action      string
	TargetType  string
	TargetID    string
	Outcome     string
	Detail      string

	ActorName  string
	ActorEmail string
}

// AuditFilter narrows AuditSearch. Team 0 (rows of no team) and actor 0 (the
// system) are real values, so each has a flag saying whether it is set. From
// is inclusive and To exclusive; a zero time leaves that side open.
type AuditFilter struct {
	HasTeam      bool
	TeamID       uint64
	HasActor     bool
	Actor        uint64
	ActionPrefix string
	Outcome      string
	From         time.Time
	To           time.Time
}

const (
	auditInsertHead = `INSERT INTO audit_log (at, team_id, actor_user_id, action, target_type, target_id, outcome, detail) ` +
		`VALUES`
	auditInsertSQL = auditInsertHead + ` (?, ?, ?, ?, ?, ?, ?, ?)`

	// The list reads audit_log alone, so that MySQL walks the index in order
	// and stops at the LIMIT. With users joined in, MySQL 8 collected every
	// matching row in a temporary table and sorted it (EXPLAIN in
	// audit_integration_test.go).
	auditSelectSQL = `SELECT a.id, a.at, a.team_id, a.actor_user_id, a.action, a.target_type, a.target_id, a.outcome, a.detail ` +
		`FROM audit_log a`

	// Where a cursor row sits in the order. The team form cannot find another
	// team's row.
	// Who the actors of one page are: at most a page of IDs. What an agent did
	// before a person took its account over keeps the agent's name.
	auditActorsSQL     = `SELECT id, name, email FROM users WHERE id IN `
	auditAgentsSQL     = `SELECT user_id, CONCAT('Agent “', agent, '”'), '' FROM agent_accounts WHERE user_id IN `
	auditCursorSQL     = `SELECT at FROM audit_log WHERE id = ?`
	auditCursorTeamSQL = `SELECT at FROM audit_log WHERE id = ? AND team_id = ?`

	// Everything after the cursor row in (at DESC, id DESC). The first term
	// repeats what the second implies; it is what lets the index be ranged.
	auditAfterSQL = `a.at <= ? AND (a.at < ? OR a.id < ?)`
	auditOrderSQL = ` ORDER BY a.at DESC, a.id DESC LIMIT ?`

	// The row that says someone left a team outlives its age while the team
	// has an email channel to them: it is what keeps alerts from going there.
	auditPruneSQL = `DELETE FROM audit_log WHERE at < ?
		 AND NOT (action IN ('` + AuditLeft + `', '` + AuditRemoved + `') AND outcome = 'ok' AND EXISTS (
		   SELECT 1 FROM alert_channels c JOIN users u ON c.target IN (u.email, u.alert_email)
		   WHERE c.team_id = audit_log.team_id AND c.kind = 'email' AND CAST(u.id AS CHAR) = audit_log.target_id))
		 ORDER BY at LIMIT ?`
)

// InsertAudit appends one row.
func (s *Store) InsertAudit(ctx context.Context, r AuditRow) error {
	_, err := s.DB.ExecContext(ctx, auditInsertSQL,
		T(r.At), r.TeamID, r.ActorUserID, r.Action, r.TargetType, r.TargetID, r.Outcome, r.Detail)

	return err
}

// InsertAuditRows appends the rows of one action with one statement.
func (s *Store) InsertAuditRows(ctx context.Context, rows []AuditRow) error {
	args := make([]any, 0, 8*len(rows))
	for _, r := range rows {
		args = append(args, T(r.At), r.TeamID, r.ActorUserID, r.Action, r.TargetType, r.TargetID, r.Outcome, r.Detail)
	}

	return s.bulk(ctx, auditInsertHead, `(?, ?, ?, ?, ?, ?, ?, ?)`, ``, args, 8)
}

// AuditByTeam lists a team's rows, newest first: at most limit of them, and
// whether there are older ones. actor narrows the list to one member's rows;
// 0 lists the whole team's. before is the ID of the last row of the page
// before this one, or 0 for the first page.
func (s *Store) AuditByTeam(ctx context.Context, teamID, actor, before uint64, limit int) ([]AuditRow, bool, error) {
	where, args := []string{`a.team_id = ?`}, []any{teamID}

	if actor != 0 {
		where, args = append(where, `a.actor_user_id = ?`), append(args, actor)
	}

	if before != 0 {
		var pos Time

		ok, err := found(s.DB.QueryRowContext(ctx, auditCursorTeamSQL, before, teamID).Scan(&pos))
		if err != nil || !ok {
			return nil, false, err
		}

		where, args = append(where, auditAfterSQL), append(args, T(pos.Time), T(pos.Time), before)
	}

	return s.auditPage(ctx, where, args, limit)
}

// AuditSearch is system: the operators' view of every team's rows, newest
// first, with the same paging as AuditByTeam.
func (s *Store) AuditSearch(ctx context.Context, f AuditFilter, before uint64, limit int) ([]AuditRow, bool, error) {
	where, args := f.conditions()

	if before != 0 {
		var pos Time

		ok, err := found(s.DB.QueryRowContext(ctx, auditCursorSQL, before).Scan(&pos))
		if err != nil || !ok {
			return nil, false, err
		}

		where, args = append(where, auditAfterSQL), append(args, T(pos.Time), T(pos.Time), before)
	}

	return s.auditPage(ctx, where, args, limit)
}

// conditions are the WHERE terms of a filter and their arguments.
func (f AuditFilter) conditions() (where []string, args []any) {
	add := func(cond string, arg any) { where, args = append(where, cond), append(args, arg) }

	if f.HasTeam {
		add(`a.team_id = ?`, f.TeamID)
	}

	if f.HasActor {
		add(`a.actor_user_id = ?`, f.Actor)
	}

	if f.ActionPrefix != "" {
		add(`a.action LIKE ?`, likePrefix(f.ActionPrefix))
	}

	if f.Outcome != "" {
		add(`a.outcome = ?`, f.Outcome)
	}

	if !f.From.IsZero() {
		add(`a.at >= ?`, T(f.From))
	}

	if !f.To.IsZero() {
		add(`a.at < ?`, T(f.To))
	}

	return where, args
}

// AuditPrev is the cursor of the page before the one that starts after the row
// before, for a list of this filter with limit rows a page: 0 when that page
// is the first one. With a team in the filter the cursor row must be its own.
func (s *Store) AuditPrev(ctx context.Context, f AuditFilter, before uint64, limit int) (uint64, error) {
	var (
		pos Time
		row *sql.Row
	)

	if f.HasTeam {
		row = s.DB.QueryRowContext(ctx, auditCursorTeamSQL, before, f.TeamID)
	} else {
		row = s.DB.QueryRowContext(ctx, auditCursorSQL, before)
	}

	ok, err := found(row.Scan(&pos))
	if err != nil || !ok {
		return 0, err
	}

	// Counting up from the cursor row, itself the last of that page: the row
	// past its limit rows is the one it follows.
	where, args := f.conditions()
	where = append(where, `a.at >= ? AND (a.at > ? OR a.id >= ?)`)
	args = append(args, T(pos.Time), T(pos.Time), before, limit)

	var prev uint64

	_, err = found(s.DB.QueryRowContext(ctx, `SELECT a.id FROM audit_log a WHERE `+strings.Join(where, ` AND `)+
		` ORDER BY a.at ASC, a.id ASC LIMIT 1 OFFSET ?`, args...).Scan(&prev))

	return prev, err
}

// likePrefix turns a literal prefix into a LIKE pattern: the characters LIKE
// reads as wildcards are escaped.
func likePrefix(prefix string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix) + "%"
}

// auditPage runs a list statement for limit+1 rows: the extra row is never
// returned, it only says that an older page exists. No COUNT is needed.
func (s *Store) auditPage(ctx context.Context, where []string, args []any, limit int) ([]AuditRow, bool, error) {
	q := auditSelectSQL
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}

	rows, err := s.DB.QueryContext(ctx, q+auditOrderSQL, append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	out := make([]AuditRow, 0, limit)
	more := false

	for rows.Next() {
		var (
			r  AuditRow
			at Time
		)

		if err := rows.Scan(&r.ID, &at, &r.TeamID, &r.ActorUserID, &r.Action, &r.TargetType, &r.TargetID,
			&r.Outcome, &r.Detail); err != nil {
			return nil, false, err
		}

		if len(out) == limit {
			more = true

			break
		}

		r.At = at.Time
		out = append(out, r)
	}

	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	// The rows are read to the end before the next statement: one connection
	// cannot run two at once.
	rows.Close()

	if err := s.nameActors(ctx, out); err != nil {
		return nil, false, err
	}

	return out, more, nil
}

// nameActors fills ActorName and ActorEmail for the rows of one page with one
// statement, each user once, and one more where an agent is among them.
func (s *Store) nameActors(ctx context.Context, page []AuditRow) error {
	var ids []uint64

	for _, r := range page {
		if r.ActorUserID != 0 && !slices.Contains(ids, r.ActorUserID) {
			ids = append(ids, r.ActorUserID)
		}
	}

	if len(ids) == 0 {
		return nil
	}

	slices.Sort(ids)

	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}

	people := map[uint64]person{}
	if err := s.addActors(ctx, people, auditActorsSQL, args); err != nil {
		return err
	}

	// An agent's own row says nothing of it, and is gone once a person has
	// taken its account over.
	args = args[:0]

	for _, id := range ids {
		if p, ok := people[id]; !ok || strings.HasSuffix(p.email, "@"+AgentEmailDomain) {
			args = append(args, id)
		}
	}

	if len(args) > 0 {
		if err := s.addActors(ctx, people, auditAgentsSQL, args); err != nil {
			return err
		}
	}

	for i := range page {
		p := people[page[i].ActorUserID]
		page[i].ActorName, page[i].ActorEmail = p.name, p.email
	}

	return nil
}

type person struct{ name, email string }

// addActors reads who the people with these IDs are, with one statement.
func (s *Store) addActors(ctx context.Context, into map[uint64]person, q string, ids []any) error {
	rows, err := s.DB.QueryContext(ctx, q+`(?`+strings.Repeat(`, ?`, len(ids)-1)+`)`, ids...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id uint64
			p  person
		)

		if err := rows.Scan(&id, &p.name, &p.email); err != nil {
			return err
		}

		into[id] = p
	}

	return rows.Err()
}

// PruneAudit is system: retention deletes at most batch of the rows written
// before the given time, oldest first, and reports how many. The caller
// repeats it until a batch comes back short, so no single statement holds a
// year of rows.
func (s *Store) PruneAudit(ctx context.Context, before time.Time, batch int) (int64, error) {
	if batch <= 0 {
		return 0, errors.New("store: the audit prune batch must be positive")
	}

	res, err := s.DB.ExecContext(ctx, auditPruneSQL, T(before), batch)
	if err != nil {
		return 0, err
	}

	return res.RowsAffected()
}
