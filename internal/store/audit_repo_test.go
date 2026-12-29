package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

var auditRowCols = []string{
	"id", "at", "team_id", "actor_user_id", "action", "target_type", "target_id", "outcome", "detail",
}

const (
	// The list reads audit_log alone. A join to users made MySQL sort the
	// whole result in a temporary table (seen with EXPLAIN on MySQL 8); the
	// actors of a page are read by a second statement instead.
	auditSelect = `SELECT a.id, a.at, a.team_id, a.actor_user_id, a.action, a.target_type, a.target_id, a.outcome, a.detail ` +
		`FROM audit_log a`
	auditOrder = ` ORDER BY a.at DESC, a.id DESC LIMIT ?`
	auditAfter = ` AND a.at <= ? AND (a.at < ? OR a.id < ?)`
	auditUsers = `SELECT id, name, email FROM users WHERE id IN `
)

// auditRows builds n result rows with descending IDs starting at first, all
// by user 9.
func auditRows(first uint64, n int) *sqlmock.Rows {
	rows := sqlmock.NewRows(auditRowCols)

	for i := 0; i < n; i++ {
		rows.AddRow(first-uint64(i), []byte(atSQL), 2, 9, "apikey.create", "apikey", "41", "ok", `{"name":"ci"}`)
	}

	return rows
}

func exact(sql string) string { return "^" + regexp.QuoteMeta(sql) + "$" }

// expectActors expects the one statement that names the actors of a page.
func expectActors(m sqlmock.Sqlmock) {
	m.ExpectQuery(exact(auditUsers + `(?)`)).WithArgs(uint64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "email"}).AddRow(9, "Ada", "ada@example.com"))
}

func TestInsertAuditWritesEveryColumn(t *testing.T) {
	s, m := mock(t)

	m.ExpectExec(exact(`INSERT INTO audit_log (at, team_id, actor_user_id, action, target_type, target_id, outcome, detail) `+
		`VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)).
		WithArgs(atSQL, uint64(2), uint64(9), "apikey.create", "apikey", "41", "ok", `{"name":"ci"}`).
		WillReturnResult(sqlmock.NewResult(7, 1))

	// The time is written as UTC text whatever zone the value carries.
	ist := time.FixedZone("IST", 5*3600+1800)

	err := s.InsertAudit(context.Background(), AuditRow{
		At: at.In(ist), TeamID: 2, ActorUserID: 9, Action: "apikey.create", TargetType: "apikey", TargetID: "41",
		Outcome: "ok", Detail: `{"name":"ci"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	s, m = mock(t)
	m.ExpectExec(`INSERT INTO audit_log`).WillReturnError(errors.New("database is down"))

	if err := s.InsertAudit(context.Background(), AuditRow{At: at}); err == nil {
		t.Fatal("a failed insert was reported as written")
	}
}

// The customer's list: the team filter is in the statement, and one row more
// than the page is asked for so that "is there an older page" needs no COUNT.
func TestAuditByTeamFirstPage(t *testing.T) {
	ctx := context.Background()

	s, m := mock(t)
	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ?`+auditOrder)).
		WithArgs(uint64(2), 21).WillReturnRows(auditRows(100, 21))
	expectActors(m)

	rows, more, err := s.AuditByTeam(ctx, 2, 0, 0, 20)
	if err != nil || len(rows) != 20 || !more {
		t.Fatalf("21 rows for a page of 20: %d rows, more %v, err %v", len(rows), more, err)
	}

	if r := rows[0]; r.ID != 100 || !r.At.Equal(at) || r.TeamID != 2 || r.ActorUserID != 9 || r.Action != "apikey.create" ||
		r.TargetType != "apikey" || r.TargetID != "41" || r.Outcome != "ok" || r.Detail != `{"name":"ci"}` ||
		r.ActorName != "Ada" || r.ActorEmail != "ada@example.com" {
		t.Fatalf("row = %+v", r)
	}

	if rows[19].ID != 81 || rows[19].ActorName != "Ada" {
		t.Fatalf("the page ends at row %d (%q), want 81: the extra row must be the one cut off", rows[19].ID, rows[19].ActorName)
	}

	// Exactly a page: no older page.
	s, m = mock(t)
	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ?`+auditOrder)).
		WithArgs(uint64(2), 21).WillReturnRows(auditRows(100, 20))
	expectActors(m)

	if rows, more, err := s.AuditByTeam(ctx, 2, 0, 0, 20); err != nil || len(rows) != 20 || more {
		t.Fatalf("20 rows for a page of 20: %d rows, more %v, err %v", len(rows), more, err)
	}

	// Nothing at all: one statement, nobody to name.
	s, m = mock(t)
	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ?`+auditOrder)).
		WithArgs(uint64(2), 21).WillReturnRows(sqlmock.NewRows(auditRowCols))

	if rows, more, err := s.AuditByTeam(ctx, 2, 0, 0, 20); err != nil || len(rows) != 0 || more {
		t.Fatalf("empty table: %d rows, more %v, err %v", len(rows), more, err)
	}
}

// The actors of a page are named by one statement, each once, whatever the
// number of rows; the system (actor 0) and a user who is gone have no name.
func TestAuditPageNamesItsActorsInOneStatement(t *testing.T) {
	s, m := mock(t)

	rows := sqlmock.NewRows(auditRowCols)
	for i, actor := range []uint64{9, 0, 4, 9, 77, 4, 0} {
		rows.AddRow(100-i, []byte(atSQL), 2, actor, "signin", "", "", "ok", "{}")
	}

	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ?`+auditOrder)).WithArgs(uint64(2), 21).WillReturnRows(rows)
	m.ExpectQuery(exact(auditUsers+`(?, ?, ?)`)).WithArgs(uint64(4), uint64(9), uint64(77)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "email"}).
			AddRow(9, "Ada", "ada@example.com").AddRow(4, "", "bob@example.com"))
	// 77 is nobody any more: it may have been an agent.
	m.ExpectQuery(exact(auditAgentsSQL + `(?)`)).WithArgs(uint64(77)).WillReturnRows(sqlmock.NewRows([]string{"id", "name", "email"}))

	got, _, err := s.AuditByTeam(context.Background(), 2, 0, 0, 20)
	if err != nil || len(got) != 7 {
		t.Fatalf("%d rows, err %v", len(got), err)
	}

	for i, want := range []string{"Ada|ada@example.com", "|", "|bob@example.com", "Ada|ada@example.com", "|", "|bob@example.com", "|"} {
		if g := got[i].ActorName + "|" + got[i].ActorEmail; g != want {
			t.Errorf("row %d (actor %d) is named %q, want %q", i, got[i].ActorUserID, g, want)
		}
	}

	// Only the system on the page: nobody to look up.
	s, m = mock(t)
	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ?`+auditOrder)).WithArgs(uint64(2), 21).
		WillReturnRows(sqlmock.NewRows(auditRowCols).AddRow(1, []byte(atSQL), 2, 0, "billing.plan_changed", "team", "2", "ok", "{}"))

	if got, _, err := s.AuditByTeam(context.Background(), 2, 0, 0, 20); err != nil || len(got) != 1 {
		t.Fatalf("%d rows, err %v", len(got), err)
	}

	// The names failing to load fails the page: a list that silently loses
	// who did it would read as "a former member".
	s, m = mock(t)
	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ?`+auditOrder)).WithArgs(uint64(2), 21).WillReturnRows(auditRows(5, 1))
	m.ExpectQuery(`FROM users`).WillReturnError(errors.New("database is down"))

	if _, _, err := s.AuditByTeam(context.Background(), 2, 0, 0, 20); err == nil {
		t.Fatal("a failed actor lookup was not reported")
	}
}

// A member's list is the same statement narrowed to their own rows.
func TestAuditByTeamForOneMember(t *testing.T) {
	s, m := mock(t)
	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ? AND a.actor_user_id = ?`+auditOrder)).
		WithArgs(uint64(2), uint64(9), 21).WillReturnRows(auditRows(5, 1))
	expectActors(m)

	if rows, more, err := s.AuditByTeam(context.Background(), 2, 9, 0, 20); err != nil || len(rows) != 1 || more {
		t.Fatalf("%d rows, more %v, err %v", len(rows), more, err)
	}
}

// The cursor is a row ID. Its position is looked up with the team filter, so
// another team's ID is no position at all.
func TestAuditByTeamCursor(t *testing.T) {
	ctx := context.Background()

	s, m := mock(t)
	m.ExpectQuery(exact(`SELECT at FROM audit_log WHERE id = ? AND team_id = ?`)).
		WithArgs(uint64(81), uint64(2)).WillReturnRows(sqlmock.NewRows([]string{"at"}).AddRow([]byte(atSQL)))
	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ?`+auditAfter+auditOrder)).
		WithArgs(uint64(2), atSQL, atSQL, uint64(81), 21).WillReturnRows(auditRows(80, 3))
	expectActors(m)

	rows, more, err := s.AuditByTeam(ctx, 2, 0, 81, 20)
	if err != nil || len(rows) != 3 || more || rows[0].ID != 80 {
		t.Fatalf("second page: %d rows, more %v, err %v", len(rows), more, err)
	}

	// With the member filter the cursor comes after it.
	s, m = mock(t)
	m.ExpectQuery(exact(`SELECT at FROM audit_log WHERE id = ? AND team_id = ?`)).
		WithArgs(uint64(81), uint64(2)).WillReturnRows(sqlmock.NewRows([]string{"at"}).AddRow([]byte(atSQL)))
	m.ExpectQuery(exact(auditSelect+` WHERE a.team_id = ? AND a.actor_user_id = ?`+auditAfter+auditOrder)).
		WithArgs(uint64(2), uint64(9), atSQL, atSQL, uint64(81), 21).WillReturnRows(auditRows(80, 1))
	expectActors(m)

	if rows, _, err := s.AuditByTeam(ctx, 2, 9, 81, 20); err != nil || len(rows) != 1 {
		t.Fatalf("member's second page: %d rows, err %v", len(rows), err)
	}

	// A cursor that is not a row of this team: no position, so no rows, and
	// the list statement is never run.
	s, m = mock(t)
	m.ExpectQuery(exact(`SELECT at FROM audit_log WHERE id = ? AND team_id = ?`)).
		WithArgs(uint64(7000), uint64(2)).WillReturnRows(sqlmock.NewRows([]string{"at"}))

	if rows, more, err := s.AuditByTeam(ctx, 2, 0, 7000, 20); err != nil || len(rows) != 0 || more {
		t.Fatalf("a foreign cursor: %d rows, more %v, err %v", len(rows), more, err)
	}
}

func TestAuditSearchFilters(t *testing.T) {
	ctx := context.Background()
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)

	cases := map[string]struct {
		f     AuditFilter
		where string
		args  []driver.Value
	}{
		"no filter": {AuditFilter{}, ``, nil},
		"team":      {AuditFilter{HasTeam: true, TeamID: 2}, ` WHERE a.team_id = ?`, []driver.Value{uint64(2)}},
		// Team 0 and actor 0 are real values: rows of no team, rows of the system.
		"no team":      {AuditFilter{HasTeam: true}, ` WHERE a.team_id = ?`, []driver.Value{uint64(0)}},
		"system actor": {AuditFilter{HasActor: true}, ` WHERE a.actor_user_id = ?`, []driver.Value{uint64(0)}},
		"actor":        {AuditFilter{HasActor: true, Actor: 9}, ` WHERE a.actor_user_id = ?`, []driver.Value{uint64(9)}},
		// A prefix: _ and % are wildcards in LIKE and must not act as ones.
		"action prefix": {
			AuditFilter{ActionPrefix: "billing.plan_"}, ` WHERE a.action LIKE ?`, []driver.Value{`billing.plan\_%`},
		},
		"action prefix with a percent": {
			AuditFilter{ActionPrefix: `50%\`}, ` WHERE a.action LIKE ?`, []driver.Value{`50\%\\%`},
		},
		"outcome": {AuditFilter{Outcome: "refused"}, ` WHERE a.outcome = ?`, []driver.Value{"refused"}},
		"from":    {AuditFilter{From: from}, ` WHERE a.at >= ?`, []driver.Value{"2026-10-01 00:00:00.000"}},
		"to":      {AuditFilter{To: to}, ` WHERE a.at < ?`, []driver.Value{"2026-10-05 00:00:00.000"}},
		"everything": {
			AuditFilter{HasTeam: true, TeamID: 2, HasActor: true, Actor: 9, ActionPrefix: "apikey.", Outcome: "ok", From: from, To: to},
			` WHERE a.team_id = ? AND a.actor_user_id = ? AND a.action LIKE ? AND a.outcome = ? AND a.at >= ? AND a.at < ?`,
			[]driver.Value{uint64(2), uint64(9), "apikey.%", "ok", "2026-10-01 00:00:00.000", "2026-10-05 00:00:00.000"},
		},
	}

	for name, c := range cases {
		s, m := mock(t)
		m.ExpectQuery(exact(auditSelect + c.where + auditOrder)).
			WithArgs(append(append([]driver.Value{}, c.args...), 51)...).WillReturnRows(auditRows(200, 51))
		expectActors(m)

		rows, more, err := s.AuditSearch(ctx, c.f, 0, 50)
		if err != nil || len(rows) != 50 || !more {
			t.Errorf("%s: %d rows, more %v, err %v", name, len(rows), more, err)
		}
	}
}

func TestAuditSearchCursor(t *testing.T) {
	ctx := context.Background()

	// With no other filter the cursor opens the WHERE.
	s, m := mock(t)
	m.ExpectQuery(exact(`SELECT at FROM audit_log WHERE id = ?`)).
		WithArgs(uint64(151)).WillReturnRows(sqlmock.NewRows([]string{"at"}).AddRow([]byte(atSQL)))
	m.ExpectQuery(exact(auditSelect+` WHERE a.at <= ? AND (a.at < ? OR a.id < ?)`+auditOrder)).
		WithArgs(atSQL, atSQL, uint64(151), 51).WillReturnRows(auditRows(150, 2))
	expectActors(m)

	if rows, more, err := s.AuditSearch(ctx, AuditFilter{}, 151, 50); err != nil || len(rows) != 2 || more {
		t.Fatalf("%d rows, more %v, err %v", len(rows), more, err)
	}

	s, m = mock(t)
	m.ExpectQuery(exact(`SELECT at FROM audit_log WHERE id = ?`)).
		WithArgs(uint64(151)).WillReturnRows(sqlmock.NewRows([]string{"at"}).AddRow([]byte(atSQL)))
	m.ExpectQuery(exact(auditSelect+` WHERE a.outcome = ?`+auditAfter+auditOrder)).
		WithArgs("error", atSQL, atSQL, uint64(151), 51).WillReturnRows(auditRows(150, 2))
	expectActors(m)

	if rows, _, err := s.AuditSearch(ctx, AuditFilter{Outcome: "error"}, 151, 50); err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, err %v", len(rows), err)
	}

	// A cursor whose row retention has removed.
	s, m = mock(t)
	m.ExpectQuery(exact(`SELECT at FROM audit_log WHERE id = ?`)).
		WithArgs(uint64(3)).WillReturnRows(sqlmock.NewRows([]string{"at"}))

	if rows, more, err := s.AuditSearch(ctx, AuditFilter{}, 3, 50); err != nil || len(rows) != 0 || more {
		t.Fatalf("a cursor that is gone: %d rows, more %v, err %v", len(rows), more, err)
	}
}

func TestPruneAuditIsOneBoundedBatch(t *testing.T) {
	ctx := context.Background()
	cutoff := time.Date(2025, 10, 6, 0, 10, 0, 0, time.UTC)

	s, m := mock(t)
	m.ExpectExec(exact(auditPruneSQL)).
		WithArgs("2025-10-06 00:10:00.000", 5000).WillReturnResult(sqlmock.NewResult(0, 5000))

	if n, err := s.PruneAudit(ctx, cutoff, 5000); err != nil || n != 5000 {
		t.Fatalf("PruneAudit = %d, %v", n, err)
	}

	s, m = mock(t)
	m.ExpectExec(`DELETE FROM audit_log`).WithArgs("2025-10-06 00:10:00.000", 5000).WillReturnError(errors.New("lock wait timeout"))

	if n, err := s.PruneAudit(ctx, cutoff, 5000); err == nil || n != 0 {
		t.Fatalf("a failed batch: %d, %v", n, err)
	}

	// A batch size that is not positive never reaches the database: there is
	// no such thing as an unbounded audit delete.
	s, _ = mock(t)

	for _, batch := range []int{0, -1} {
		if _, err := s.PruneAudit(ctx, cutoff, batch); err == nil {
			t.Fatalf("batch %d was accepted", batch)
		}
	}
}

func TestAuditReadsPassStorageErrorsOn(t *testing.T) {
	ctx := context.Background()
	down := errors.New("database is down")

	s, m := mock(t)
	m.ExpectQuery(`FROM audit_log a`).WillReturnError(down)

	if _, _, err := s.AuditByTeam(ctx, 2, 0, 0, 20); !errors.Is(err, down) {
		t.Fatalf("list: %v", err)
	}

	s, m = mock(t)
	m.ExpectQuery(`SELECT at FROM audit_log`).WillReturnError(down)

	if _, _, err := s.AuditByTeam(ctx, 2, 0, 81, 20); !errors.Is(err, down) {
		t.Fatalf("cursor lookup: %v", err)
	}

	s, m = mock(t)
	m.ExpectQuery(`FROM audit_log a`).WillReturnError(down)

	if _, _, err := s.AuditSearch(ctx, AuditFilter{}, 0, 50); !errors.Is(err, down) {
		t.Fatalf("search: %v", err)
	}

	// A row that does not scan is an error, not a short page.
	s, m = mock(t)
	m.ExpectQuery(`FROM audit_log a`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))

	if _, _, err := s.AuditByTeam(ctx, 2, 0, 0, 20); err == nil {
		t.Fatal("a row with the wrong shape was accepted")
	}
}

// The statements of this file never change a row, and the only delete is the
// bounded one.
func TestAuditStatementsAreAppendOnly(t *testing.T) {
	for _, sql := range []string{auditInsertSQL, auditCursorSQL, auditCursorTeamSQL, auditPruneSQL, auditSelectSQL, auditActorsSQL} {
		if sql == "" {
			t.Fatal("an audit statement is empty")
		}

		up := strings.ToUpper(sql)

		if strings.Contains(up, "UPDATE ") {
			t.Errorf("an audit statement updates: %s", sql)
		}

		if strings.Contains(up, "DELETE ") && !strings.Contains(up, " LIMIT ?") {
			t.Errorf("an audit delete has no LIMIT: %s", sql)
		}

		if strings.Contains(up, " JOIN ") && sql != auditPruneSQL {
			t.Errorf("an audit statement joins, which costs the list its index order: %s", sql)
		}
	}
}
