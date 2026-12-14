//go:build integration

package store

// The audit log against a real MySQL 8: the migration applies, the insert,
// both reads and the prune work on real tables, and both reads are answered
// from an index. It uses one throwaway database of its own,
// opensi_it_audit_<pid>, created and dropped here.

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

var auditITName = regexp.MustCompile(`^opensi_it_audit_[0-9]+$`)

// auditITStore returns a store on a fresh, fully migrated database. The name
// is checked before the CREATE and before the DROP.
func auditITStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()

	name := fmt.Sprintf("opensi_it_audit_%d", os.Getpid())
	if !auditITName.MatchString(name) {
		t.Fatalf("refusing to use database name %q", name)
	}

	admin := itOpen(t, "", nil)

	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
		t.Fatalf("drop a left-over %s: %v", name, err)
	}

	if _, err := admin.Exec("CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4"); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}

	t.Cleanup(func() {
		db := itOpen(t, "", nil)
		if _, err := db.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}

		if n := itCount(t, db, "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", name); n != 0 {
			t.Errorf("%s is still there after the test", name)
		}
	})

	db := itOpen(t, name, nil)
	itMigrate(t, db)

	return New(db), db
}

// recordingDB keeps the list statements a store method ran, so that EXPLAIN
// is asked about exactly what the code sends.
type recordingDB struct {
	DB
	queries []string
	args    [][]any
}

func (r *recordingDB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	r.queries, r.args = append(r.queries, q), append(r.args, args)

	return r.DB.QueryContext(ctx, q, args...)
}

// plan is the EXPLAIN line of one table of a statement.
type plan struct {
	table, access, key, extra string
	rows                      int64
}

func explain(t *testing.T, db *sql.DB, q string, args ...any) map[string]plan {
	t.Helper()

	rows, err := db.Query("EXPLAIN "+q, args...)
	if err != nil {
		t.Fatalf("EXPLAIN %s: %v", q, err)
	}
	defer rows.Close()

	cols, _ := rows.Columns()
	out := map[string]plan{}

	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))

		for i := range vals {
			ptrs[i] = &vals[i]
		}

		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}

		var p plan

		for i, c := range cols {
			switch strings.ToLower(c) {
			case "table":
				p.table = vals[i].String
			case "type":
				p.access = vals[i].String
			case "key":
				p.key = vals[i].String
			case "extra":
				p.extra = vals[i].String
			case "rows":
				fmt.Sscan(vals[i].String, &p.rows)
			}
		}

		out[p.table] = p
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

// handlerReads runs a statement on a connection of its own and returns how
// many rows the storage engine handed over for it: the session's
// Handler_read_* counters after, less before. EXPLAIN's "rows" is the size
// of the index range, which says nothing about where a LIMIT stops; this is
// what was really read.
func handlerReads(t *testing.T, db *sql.DB, q string, args ...any) int64 {
	t.Helper()

	conn, err := db.Conn(itCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	reads := func() int64 {
		rows, err := conn.QueryContext(itCtx, "SHOW SESSION STATUS LIKE 'Handler_read%'")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()

		var total int64

		for rows.Next() {
			var (
				name string
				n    int64
			)

			if err := rows.Scan(&name, &n); err != nil {
				t.Fatal(err)
			}

			total += n
		}

		return total
	}

	before := reads()

	rows, err := conn.QueryContext(itCtx, q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}

	for rows.Next() {
	}

	rows.Close()

	return reads() - before
}

func TestITAuditLog(t *testing.T) {
	s, db := auditITStore(t)
	ctx := itCtx

	// ---- the migration made the table the plan describes ----
	cols := map[string]string{}

	rows, err := db.Query(`SELECT COLUMN_NAME, CONCAT_WS('|', COLUMN_TYPE, IS_NULLABLE, COALESCE(COLUMN_DEFAULT, 'no default'), EXTRA)
		FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'audit_log'`)
	if err != nil {
		t.Fatal(err)
	}

	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}

		cols[k] = v
	}

	rows.Close()

	for col, want := range map[string]string{
		"id": "bigint unsigned|NO|no default|auto_increment", "at": "datetime(3)|NO|no default|",
		"team_id": "bigint unsigned|NO|no default|", "actor_user_id": "bigint unsigned|NO|no default|",
		"action": "varchar(48)|NO|no default|", "target_type": "varchar(24)|NO|no default|",
		"target_id": "varchar(64)|NO|no default|", "outcome": "varchar(8)|NO|no default|",
		"detail": "varchar(512)|NO|no default|",
	} {
		if cols[col] != want {
			t.Errorf("column %s is %q, want %q", col, cols[col], want)
		}
	}

	if len(cols) != 9 {
		t.Errorf("audit_log has %d columns, want 9: %v", len(cols), cols)
	}

	// The primary key and one index per read path, newest first.
	indexes := itText(t, db, `SELECT GROUP_CONCAT(CONCAT(INDEX_NAME, ':', COLUMN_NAME, ':', COALESCE(COLLATION, '-'))
		ORDER BY INDEX_NAME, SEQ_IN_INDEX SEPARATOR ' ')
		FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'audit_log'`)

	if want := "ix_audit_log_at:at:D ix_audit_log_at:id:D ix_audit_log_team_at:team_id:A ix_audit_log_team_at:at:D " +
		"ix_audit_log_team_at:id:D PRIMARY:id:A"; indexes != want {
		t.Errorf("indexes:\n got %s\nwant %s", indexes, want)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM information_schema.REFERENTIAL_CONSTRAINTS
		WHERE CONSTRAINT_SCHEMA = DATABASE() AND (TABLE_NAME = 'audit_log' OR REFERENCED_TABLE_NAME = 'audit_log')`); n != 0 {
		t.Errorf("audit_log has %d foreign keys, want none", n)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM information_schema.CHECK_CONSTRAINTS c JOIN information_schema.TABLE_CONSTRAINTS t
		ON t.CONSTRAINT_SCHEMA = c.CONSTRAINT_SCHEMA AND t.CONSTRAINT_NAME = c.CONSTRAINT_NAME
		WHERE t.TABLE_SCHEMA = DATABASE() AND t.TABLE_NAME = 'audit_log'`); n != 0 {
		t.Errorf("audit_log has %d CHECK constraints, want none", n)
	}

	// ---- one row, in and out ----
	base := time.Date(2026, 10, 6, 9, 30, 15, 123_000_000, time.UTC)

	ada, err := s.CreateUser(ctx, "ada@example.com", "Ada", "", base)
	if err != nil {
		t.Fatal(err)
	}

	bob, err := s.CreateUser(ctx, "bob@example.com", "", "", base)
	if err != nil {
		t.Fatal(err)
	}

	const hint = `{"name":"webhook hooks.example.com ••••wxyz"}`

	first := AuditRow{
		At: base.In(time.FixedZone("IST", 5*3600+1800)), TeamID: 7, ActorUserID: ada, Action: "channel.add",
		TargetType: "channel", TargetID: "41", Outcome: "ok", Detail: hint,
	}
	if err := s.InsertAudit(ctx, first); err != nil {
		t.Fatalf("insert: %v", err)
	}

	// The stored wall clock is UTC, to the millisecond.
	if got := itText(t, db, "SELECT CAST(at AS CHAR) FROM audit_log"); got != "2026-10-06 09:30:15.123" {
		t.Errorf("stored time is %s", got)
	}

	got, more, err := s.AuditByTeam(ctx, 7, 0, 0, 20)
	if err != nil || len(got) != 1 || more {
		t.Fatalf("read back: %d rows, more %v, err %v", len(got), more, err)
	}

	if r := got[0]; r.ID == 0 || !r.At.Equal(base) || r.TeamID != 7 || r.ActorUserID != ada || r.Action != "channel.add" ||
		r.TargetType != "channel" || r.TargetID != "41" || r.Outcome != "ok" || r.Detail != hint ||
		r.ActorName != "Ada" || r.ActorEmail != "ada@example.com" {
		t.Fatalf("row read back as %+v", r)
	}

	// A value wider than its column is refused, not cut silently: the code
	// cuts before it writes.
	if err := s.InsertAudit(ctx, AuditRow{At: base, Action: strings.Repeat("a", 49), Outcome: "ok"}); err == nil {
		t.Error("an action of 49 characters was stored in a 48-character column")
	}

	// ---- a team's pages: many rows, several in the same millisecond ----
	if _, err := db.Exec("DELETE FROM audit_log"); err != nil {
		t.Fatal(err)
	}

	var want7 []string // team 7's rows, newest first

	for i := 0; i < 45; i++ {
		// Three rows share each millisecond, so the ID has to break the tie.
		at := base.Add(time.Duration(i/3) * time.Millisecond)

		actor := ada
		if i%5 == 0 {
			actor = bob
		}

		if i%9 == 0 {
			actor = 0
		}

		if err := s.InsertAudit(ctx, AuditRow{
			At: at, TeamID: 7, ActorUserID: actor, Action: "apikey.create", TargetType: "apikey",
			TargetID: fmt.Sprint(i), Outcome: "ok", Detail: "{}",
		}); err != nil {
			t.Fatal(err)
		}

		want7 = append([]string{fmt.Sprint(i)}, want7...)

		// Another team's rows in between, at the same times.
		if err := s.InsertAudit(ctx, AuditRow{
			At: at, TeamID: 8, ActorUserID: bob, Action: "apikey.revoke", TargetType: "apikey",
			TargetID: fmt.Sprint(1000 + i), Outcome: "refused", Detail: `{"reason":"not_found"}`,
		}); err != nil {
			t.Fatal(err)
		}
	}

	walk := func(page func(before uint64) ([]AuditRow, bool, error)) (ids []string, last []AuditRow, pages int) {
		t.Helper()

		var before uint64

		for {
			rows, more, err := page(before)
			if err != nil {
				t.Fatal(err)
			}

			pages++

			for _, r := range rows {
				ids = append(ids, r.TargetID)
			}

			last = append(last, rows...)

			if !more {
				return ids, last, pages
			}

			if len(rows) == 0 || pages > 20 {
				t.Fatalf("paging does not end: page %d has %d rows and says there are more", pages, len(rows))
			}

			before = rows[len(rows)-1].ID
		}
	}

	ids, all7, pages := walk(func(before uint64) ([]AuditRow, bool, error) { return s.AuditByTeam(ctx, 7, 0, before, 20) })
	if pages != 3 || strings.Join(ids, ",") != strings.Join(want7, ",") {
		t.Fatalf("team 7 in %d pages:\n got %v\nwant %v", pages, ids, want7)
	}

	for _, r := range all7 {
		switch {
		case r.TeamID != 7:
			t.Fatalf("team 7's list holds a row of team %d", r.TeamID)
		case r.ActorUserID == 0 && (r.ActorName != "" || r.ActorEmail != ""):
			t.Fatalf("a system row has an actor: %+v", r)
		case r.ActorUserID == bob && r.ActorEmail != "bob@example.com":
			t.Fatalf("bob's row reads %+v", r)
		}
	}

	// A member's rows only.
	ids, mine, _ := walk(func(before uint64) ([]AuditRow, bool, error) { return s.AuditByTeam(ctx, 7, bob, before, 20) })
	if len(ids) != 8 { // i = 5, 10, ... 40 without 0 and 45, which are the system's
		t.Fatalf("bob's rows in team 7: %v", ids)
	}

	for _, r := range mine {
		if r.ActorUserID != bob || r.TeamID != 7 {
			t.Fatalf("bob's list holds %+v", r)
		}
	}

	// Another team's row as the cursor is no position: nothing, not team 8's
	// rows and not team 7's first page.
	var foreign uint64
	if err := db.QueryRow("SELECT MAX(id) FROM audit_log WHERE team_id = 8").Scan(&foreign); err != nil {
		t.Fatal(err)
	}

	if rows, more, err := s.AuditByTeam(ctx, 7, 0, foreign, 20); err != nil || len(rows) != 0 || more {
		t.Fatalf("team 8's row as team 7's cursor: %d rows, more %v, err %v", len(rows), more, err)
	}

	if rows, _, err := s.AuditByTeam(ctx, 99, 0, 0, 20); err != nil || len(rows) != 0 {
		t.Fatalf("a team with no rows: %d rows, err %v", len(rows), err)
	}

	// ---- the operators' search ----
	extra := []AuditRow{
		{At: base.Add(48 * time.Hour), TeamID: 7, Action: "billing.plan_changed", TargetType: "team", TargetID: "7", Outcome: "ok", Detail: `{"from":"free","to":"pro"}`},
		// One character away from the prefix "billing.plan_": the underscore
		// must not act as a wildcard.
		{At: base.Add(48 * time.Hour), TeamID: 7, Action: "billing.planXchanged", Outcome: "ok", Detail: "{}"},
		{At: base.Add(49 * time.Hour), Action: "signin.refused", Outcome: "refused", Detail: `{"reason":"link_invalid"}`},
		{At: base.Add(50 * time.Hour), TeamID: 8, ActorUserID: bob, Action: "probe.add", Outcome: "error", Detail: "{}"},
	}

	for _, r := range extra {
		if err := s.InsertAudit(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	day3 := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)

	for name, c := range map[string]struct {
		f    AuditFilter
		want int
	}{
		"everything":      {AuditFilter{}, 94},
		"team 7":          {AuditFilter{HasTeam: true, TeamID: 7}, 47},
		"no team":         {AuditFilter{HasTeam: true}, 1},
		"the system":      {AuditFilter{HasActor: true}, 8}, // i = 0, 9, 18, 27, 36, and the three above with no actor
		"bob":             {AuditFilter{HasActor: true, Actor: bob}, 54},
		"prefix apikey.":  {AuditFilter{ActionPrefix: "apikey."}, 90},
		"prefix with _":   {AuditFilter{ActionPrefix: "billing.plan_"}, 1},
		"prefix with %":   {AuditFilter{ActionPrefix: "%"}, 0},
		"refused":         {AuditFilter{Outcome: "refused"}, 46},
		"error":           {AuditFilter{Outcome: "error"}, 1},
		"from day 3":      {AuditFilter{From: day3}, 4},
		"before day 3":    {AuditFilter{To: day3}, 90},
		"one hour":        {AuditFilter{From: base.Add(49 * time.Hour), To: base.Add(50 * time.Hour)}, 1},
		"team and action": {AuditFilter{HasTeam: true, TeamID: 8, ActionPrefix: "probe.", Outcome: "error", From: day3}, 1},
	} {
		ids, rows, _ := walk(func(before uint64) ([]AuditRow, bool, error) { return s.AuditSearch(ctx, c.f, before, 50) })
		if len(ids) != c.want {
			t.Errorf("search %s: %d rows, want %d", name, len(ids), c.want)
		}

		// Newest first, the higher ID first within a millisecond, no row twice.
		seen := map[uint64]bool{}

		for i, r := range rows {
			if seen[r.ID] {
				t.Errorf("search %s: row %d is listed twice", name, r.ID)
			}

			seen[r.ID] = true

			if i > 0 {
				prev := rows[i-1]
				if r.At.After(prev.At) || (r.At.Equal(prev.At) && r.ID > prev.ID) {
					t.Errorf("search %s: row %d (%s) comes after row %d (%s)", name, r.ID, r.At, prev.ID, prev.At)
				}
			}
		}
	}

	// ---- both reads are answered from an index ----
	// Enough rows, in enough teams, that scanning the table would be the
	// wrong plan, and fresh statistics so the optimizer knows it.
	const bulk = "INSERT INTO audit_log (at, team_id, actor_user_id, action, target_type, target_id, outcome, detail) VALUES "

	for batch := 0; batch < 20; batch++ {
		var (
			sb   strings.Builder
			args []any
		)

		for i := 0; i < 500; i++ {
			n := batch*500 + i

			if i > 0 {
				sb.WriteString(",")
			}

			sb.WriteString("(?, ?, ?, 'apikey.create', 'apikey', ?, 'ok', '{}')")
			args = append(args, T(base.Add(-time.Duration(n)*time.Minute)), 100+n%200, ada, n)
		}

		if _, err := db.Exec(bulk+sb.String(), args...); err != nil {
			t.Fatalf("bulk insert: %v", err)
		}
	}

	if _, err := db.Exec("ANALYZE TABLE audit_log"); err != nil {
		t.Fatal(err)
	}

	total := int64(itCount(t, db, "SELECT COUNT(*) FROM audit_log"))
	if total < 10000 {
		t.Fatalf("only %d rows to plan over", total)
	}

	rec := &recordingDB{DB: db}
	rs := New(rec)

	var cursor uint64
	if err := db.QueryRow("SELECT id FROM audit_log WHERE team_id = 150 ORDER BY at DESC, id DESC LIMIT 1 OFFSET 20").Scan(&cursor); err != nil {
		t.Fatal(err)
	}

	checks := []struct {
		name string
		run  func() error
		key  string
	}{
		{"a team's first page", func() error { _, _, err := rs.AuditByTeam(ctx, 150, 0, 0, 20); return err }, "ix_audit_log_team_at"},
		{"a team's next page", func() error { _, _, err := rs.AuditByTeam(ctx, 150, 0, cursor, 20); return err }, "ix_audit_log_team_at"},
		{"a member's page", func() error { _, _, err := rs.AuditByTeam(ctx, 150, ada, 0, 20); return err }, "ix_audit_log_team_at"},
		{"operators, no filter", func() error { _, _, err := rs.AuditSearch(ctx, AuditFilter{}, 0, 50); return err }, "ix_audit_log_at"},
		{"operators, next page", func() error { _, _, err := rs.AuditSearch(ctx, AuditFilter{}, cursor, 50); return err }, "ix_audit_log_at"},
		{"operators, one team", func() error {
			_, _, err := rs.AuditSearch(ctx, AuditFilter{HasTeam: true, TeamID: 150}, 0, 50)
			return err
		}, "ix_audit_log_team_at"},
		{"operators, a date range", func() error {
			_, _, err := rs.AuditSearch(ctx, AuditFilter{From: base.Add(-48 * time.Hour), To: base.Add(-24 * time.Hour)}, 0, 50)
			return err
		}, "ix_audit_log_at"},
	}

	for _, c := range checks {
		rec.queries, rec.args = nil, nil

		if err := c.run(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}

		// Up to three statements ran: the cursor lookup, the list, and the
		// names of the page's actors.
		var (
			q    string
			args []any
		)

		for i, stmt := range rec.queries {
			switch {
			case strings.Contains(stmt, "FROM audit_log a"):
				q, args = stmt, rec.args[i]
			case strings.HasPrefix(stmt, "SELECT at FROM audit_log"):
				if p := explain(t, db, stmt, rec.args[i]...)["audit_log"]; p.access != "const" || p.key != "PRIMARY" {
					t.Errorf("%s: the cursor lookup is not a primary-key read: %+v", c.name, p)
				}
			case strings.Contains(stmt, "FROM users"):
				if p := explain(t, db, stmt, rec.args[i]...)["users"]; p.key != "PRIMARY" || p.access == "ALL" {
					t.Errorf("%s: the actors are not read by primary key: %+v", c.name, p)
				}
			default:
				t.Errorf("%s: an unexpected statement: %s", c.name, stmt)
			}
		}

		if len(rec.queries) > 3 {
			t.Errorf("%s: %d statements for one page", c.name, len(rec.queries))
		}

		p, ok := explain(t, db, q, args...)["a"]
		if !ok {
			t.Fatalf("%s: EXPLAIN has no line for audit_log", c.name)
		}

		// The limit is the last argument of every list statement.
		limit := int64(args[len(args)-1].(int))
		read := handlerReads(t, db, q, args...)

		t.Logf("%-24s type=%-6s key=%-22s estimate=%-6d read=%-4d extra=%q", c.name, p.access, p.key, p.rows, read, p.extra)

		switch {
		case p.access == "ALL":
			t.Errorf("%s: full table scan (%s)", c.name, q)
		case p.key != c.key:
			t.Errorf("%s: uses %q, want %s", c.name, p.key, c.key)
		case strings.Contains(p.extra, "filesort"), strings.Contains(p.extra, "temporary"):
			t.Errorf("%s: sorts instead of reading the index in order: %s", c.name, p.extra)
		case read > limit+2:
			// In index order with nothing to sort, the scan stops at the
			// LIMIT: it reads the page and no more, out of 10,000 rows.
			t.Errorf("%s: read %d rows of %d for a page of %d", c.name, read, total, limit)
		}
	}

	// ---- retention: bounded batches, the oldest first, nothing too new ----
	cutoff := base.Add(-5 * 24 * time.Hour)
	old := int64(itCount(t, db, "SELECT COUNT(*) FROM audit_log WHERE at < ?", T(cutoff)))

	if old < 1500 {
		t.Fatalf("only %d rows older than the cutoff", old)
	}

	var removed int64

	for round := 1; ; round++ {
		n, err := s.PruneAudit(ctx, cutoff, 1000)
		if err != nil {
			t.Fatalf("prune: %v", err)
		}

		if n > 1000 {
			t.Fatalf("a batch of 1000 removed %d rows", n)
		}

		removed += n

		if n < 1000 {
			break
		}

		// The oldest go first: what is left is never older than what went.
		if left := itCount(t, db, "SELECT COUNT(*) FROM audit_log WHERE at < ?", T(cutoff)); int64(left) != old-removed {
			t.Fatalf("after round %d: %d old rows left, want %d", round, left, old-removed)
		}

		if round > 20 {
			t.Fatal("pruning does not end")
		}
	}

	if removed != old {
		t.Errorf("pruned %d rows, want %d", removed, old)
	}

	if n := int64(itCount(t, db, "SELECT COUNT(*) FROM audit_log")); n != total-old {
		t.Errorf("%d rows left, want %d: a row inside the retention was removed", n, total-old)
	}

	if n := itCount(t, db, "SELECT COUNT(*) FROM audit_log WHERE at < ?", T(cutoff)); n != 0 {
		t.Errorf("%d rows older than the cutoff are left", n)
	}

	if p := explain(t, db, "DELETE FROM audit_log WHERE at < ? ORDER BY at LIMIT ?", T(cutoff), 1000)["audit_log"]; p.access == "ALL" {
		t.Errorf("the prune scans the table: %+v", p)
	}

	if n, err := s.PruneAudit(ctx, cutoff, 1000); err != nil || n != 0 {
		t.Errorf("a second prune removed %d rows, err %v", n, err)
	}
}
