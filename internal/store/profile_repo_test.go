package store

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// Taking a seat away and the person's email channel are one transaction: a
// channel that cannot be removed leaves the seat where it was, and the
// owner's seat, which is never taken, costs no channel.
func TestI64ASeatAndItsEmailChannelGoTogether(t *testing.T) {
	ctx := context.Background()
	seat := regexp.QuoteMeta(`DELETE FROM team_members WHERE team_id = ? AND user_id = ? AND role <> ?`)
	channel := `DELETE c FROM alert_channels c JOIN users u ON u\.id = \?\s+WHERE c\.team_id = \? AND c\.kind = 'email'`

	s, m := mock(t)
	m.ExpectBegin()
	m.ExpectExec(seat).WithArgs(3, 9, RoleOwner).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec(channel).WithArgs(9, 3, 9).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec(regexp.QuoteMeta(`DELETE FROM removed_items WHERE team_id = ?`)).WithArgs(3).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectCommit()

	if ok, err := s.RemoveMember(ctx, 3, 9); !ok || err != nil {
		t.Fatalf("RemoveMember = %v, %v", ok, err)
	}

	s, m = mock(t)
	m.ExpectBegin()
	m.ExpectExec(seat).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec(channel).WillReturnError(errDown)
	m.ExpectRollback()

	if ok, err := s.RemoveMember(ctx, 3, 9); ok || !errors.Is(err, errDown) {
		t.Fatalf("a channel that stayed: %v, %v", ok, err)
	}

	s, m = mock(t)
	m.ExpectBegin()
	m.ExpectExec(seat).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectCommit()

	if ok, err := s.RemoveMember(ctx, 3, 1); ok || err != nil {
		t.Fatalf("the owner's seat: %v, %v", ok, err)
	}
}

// A refusal inside the transaction deletes nothing.
func TestI63ARefusedDeleteRunsNoDelete(t *testing.T) {
	no := errors.New("not yet")

	s, m := mock(t)
	m.ExpectBegin()
	m.ExpectQuery(`FROM users WHERE id = \? FOR UPDATE`).WithArgs(9).
		WillReturnRows(sqlmock.NewRows([]string{"email", "alert"}).AddRow("ada@example.com", ""))
	m.ExpectQuery(`FROM teams WHERE owner_id = \? ORDER BY id FOR UPDATE`).WithArgs(9).WillReturnRows(sqlmock.NewRows([]string{"id", "name"}))
	m.ExpectQuery(`FROM team_members m JOIN teams t`).WithArgs(9, 9).WillReturnRows(sqlmock.NewRows([]string{"name"}))
	m.ExpectQuery(`FROM app_grants WHERE user_id = \?\),\s+\(SELECT COUNT\(\*\) FROM owner_claims WHERE user_id = \?\),\s+\(SELECT COUNT\(\*\) FROM human_watches WHERE user_id = \?`).WithArgs(9, 9, 9).WillReturnRows(sqlmock.NewRows([]string{"apps", "claims", "follows"}).AddRow(0, 0, 0))
	m.ExpectRollback()

	if _, ok, err := s.DeleteAccount(context.Background(), 9, func(Holdings) error { return no }); ok || !errors.Is(err, no) {
		t.Fatalf("DeleteAccount = %v, %v", ok, err)
	}
}
