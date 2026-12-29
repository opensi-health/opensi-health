package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func statusRules(team uint64, n int) []AlertRule {
	out := make([]AlertRule, n)
	for i := range out {
		out[i] = AlertRule{TeamID: team, UserID: 1, ServiceID: uint32(i + 1), Kind: RuleStatus, MinSeverity: 1}
	}

	return out
}

// Seventy-one alerts are one INSERT, in a transaction that locks the team
// before it counts.
func TestI52CreateAlertRulesIsOneInsert(t *testing.T) {
	s, m := mock(t)

	read := sqlmock.NewRows([]string{"service_id", "id"})
	for i := 1; i <= 71; i++ {
		read.AddRow(i, 1000+i)
	}

	args := make([]driver.Value, 71*7)
	for i := range args {
		args[i] = sqlmock.AnyArg()
	}

	m.ExpectBegin()
	m.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM teams WHERE id = ? FOR UPDATE`)).WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	m.ExpectQuery(regexp.QuoteMeta(`SELECT service_id, kind, enabled FROM alert_rules WHERE team_id = ?`)).WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"service_id", "kind", "enabled"}))
	m.ExpectExec(`INSERT IGNORE INTO alert_rules .* VALUES ` + regexp.QuoteMeta(strings.TrimSuffix(strings.Repeat(`(?, ?, ?, ?, ?, ?, ?),`, 71), ","))).
		WithArgs(args...).WillReturnResult(sqlmock.NewResult(1001, 71))
	m.ExpectQuery(`SELECT service_id, id FROM alert_rules WHERE team_id = \? AND kind = \?`).WillReturnRows(read)
	m.ExpectCommit()

	added, err := s.CreateAlertRules(context.Background(), statusRules(2, 71), -1, at)
	if err != nil || len(added) != 71 || added[70].ID != 1071 {
		t.Fatalf("%d added, %v", len(added), err)
	}
}

// Past the limit nothing is inserted and the transaction is rolled back.
func TestI56CreateAlertRulesPastTheLimit(t *testing.T) {
	s, m := mock(t)

	m.ExpectBegin()
	m.ExpectQuery(`FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	m.ExpectQuery(`SELECT service_id, kind`).WillReturnRows(sqlmock.NewRows([]string{"service_id", "kind", "enabled"}).AddRow(1, "status", true).AddRow(9, "status", true).AddRow(8, "status", false))
	m.ExpectRollback()

	_, err := s.CreateAlertRules(context.Background(), statusRules(2, 3), 3, at)

	var over *AlertLimitError
	if !errors.As(err, &over) || over.Covered != 2 || over.Adding != 2 {
		t.Fatalf("%v", err)
	}
}

// The bulk statements carry the team beside the IDs.
func TestI53BulkStatementsCarryTheTeam(t *testing.T) {
	ctx := context.Background()
	s, m := mock(t)

	m.ExpectExec(regexp.QuoteMeta(`DELETE FROM alert_rules WHERE team_id = ? AND id IN (?, ?)`)).
		WithArgs(uint64(2), uint64(7), uint64(8)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec(regexp.QuoteMeta(`UPDATE alert_rules SET min_severity = ? WHERE team_id = ? AND id IN (?, ?)`)).
		WithArgs(uint8(3), uint64(2), uint64(7), uint64(8)).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM alert_rules WHERE team_id = ? AND id IN (?, ?)`)).
		WithArgs(uint64(2), uint64(7), uint64(8)).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))

	if n, err := s.DeleteAlertRules(ctx, 2, []uint64{7, 8}); n != 1 || err != nil {
		t.Fatalf("delete: %d, %v", n, err)
	}

	// A row already at the severity is matched though MySQL changed nothing.
	if n, err := s.SetAlertRulesSeverity(ctx, 2, []uint64{7, 8}, 3); n != 1 || err != nil {
		t.Fatalf("severity: %d, %v", n, err)
	}

	// No IDs, no statement.
	if n, err := s.DeleteAlertRules(ctx, 2, nil); n != 0 || err != nil {
		t.Fatalf("delete of none: %d, %v", n, err)
	}
}
