package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// A guest is stored whole or not at all: each step that fails undoes the ones
// before it. (That the SQL is right is TestITGuests's to say.)
func TestCreateGuestIsAllOrNothing(t *testing.T) {
	bad := errors.New("db")

	steps := []func(m sqlmock.Sqlmock, err error){
		func(m sqlmock.Sqlmock, err error) {
			e := m.ExpectQuery(`SELECT g.team_id, c.secret_enc FROM guest_links g JOIN alert_channels c .* WHERE g.where_hash = \? .* FOR UPDATE`).WithArgs("where")
			if err != nil {
				e.WillReturnError(err)
			} else {
				e.WillReturnRows(sqlmock.NewRows([]string{"team_id", "secret_enc"}).AddRow(4, []byte("old")))
			}
		},
		func(m sqlmock.Sqlmock, err error) {
			m.ExpectExec(`DELETE d FROM alert_deliveries d JOIN teams t`).WithArgs(uint64(4)).
				WillReturnResult(sqlmock.NewResult(0, 3)).WillReturnError(err)
		},
		func(m sqlmock.Sqlmock, err error) {
			m.ExpectExec(`DELETE FROM teams WHERE id = \? AND owner_id IS NULL`).WithArgs(uint64(4)).
				WillReturnResult(sqlmock.NewResult(0, 1)).WillReturnError(err)
		},
		func(m sqlmock.Sqlmock, err error) {
			m.ExpectExec(`INSERT INTO teams \(name, owner_id, created_at\) VALUES \(\?, NULL, \?\)`).
				WillReturnResult(sqlmock.NewResult(5, 1)).WillReturnError(err)
		},
		func(m sqlmock.Sqlmock, err error) {
			m.ExpectExec(`INSERT INTO alert_channels`).WithArgs(uint64(5), "slack", "#a", []byte("s"), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(6, 1)).WillReturnError(err)
		},
		func(m sqlmock.Sqlmock, err error) {
			m.ExpectExec(`INSERT INTO alert_rules`).WithArgs(uint64(5), uint32(7), RuleStatus, uint8(2), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(9, 1)).WillReturnError(err)
		},
		func(m sqlmock.Sqlmock, err error) {
			m.ExpectExec(`INSERT INTO guest_links`).WithArgs("token", uint64(5), "where", sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(0, 1)).WillReturnError(err)
		},
		func(m sqlmock.Sqlmock, err error) { m.ExpectCommit().WillReturnError(err) },
	}

	for fails := range len(steps) + 1 {
		s, m := mock(t)
		m.ExpectBegin()

		for i, step := range steps[:min(fails+1, len(steps))] {
			if i == fails {
				step(m, bad)

				if i < len(steps)-1 {
					m.ExpectRollback()
				}
			} else {
				step(m, nil)
			}
		}

		g, err := s.createGuest(context.Background(), "token", "where", AlertChannel{Kind: "slack", Target: "#a", SecretEnc: []byte("s")}, []uint32{7}, 2, at)
		if whole := fails == len(steps); whole != (err == nil) || whole && (g.TeamID != 5 || g.ChannelID != 6) {
			t.Errorf("step %d fails: %+v, %v", fails, g, err)
		}
	}
}

// Only a guest's rules can be set this way, and never to nothing.
func TestSetGuestRulesIsForGuests(t *testing.T) {
	s, m := mock(t)

	if err := s.SetGuestRules(context.Background(), 5, nil, 1, at); err == nil {
		t.Error("a guest with no service is taken")
	}

	m.ExpectBegin()
	m.ExpectQuery(`SELECT id FROM teams WHERE id = \? AND owner_id IS NULL FOR UPDATE`).WithArgs(uint64(5)).WillReturnError(sql.ErrNoRows)
	m.ExpectRollback()

	if err := s.SetGuestRules(context.Background(), 5, []uint32{1}, 1, at); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("a team with an owner: %v", err)
	}
}

// Orphan rows are found and then deleted by id, a batch at a time.
func TestPruneDeliveriesDeletesByIDInBatches(t *testing.T) {
	s, m := mock(t)

	for _, n := range []int{pruneBatch, 2} {
		rows := sqlmock.NewRows([]string{"id"})
		for i := range n {
			rows.AddRow(i + 1)
		}

		m.ExpectQuery(`SELECT d.id FROM alert_deliveries d LEFT JOIN teams t .* d.team_id <> 0 LIMIT \?`).WithArgs(pruneBatch).WillReturnRows(rows)
		m.ExpectExec(`DELETE FROM alert_deliveries WHERE id IN \(\?`).WillReturnResult(sqlmock.NewResult(0, int64(n)))
	}

	if err := s.PruneDeliveries(context.Background()); err != nil {
		t.Error(err)
	}
}
