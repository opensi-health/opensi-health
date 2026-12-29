package store

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
)

// A list is all or nothing. One that MySQL ends for a deadlock is run again
// with the count read anew, only a second spelling of an address is passed
// over, and every other error goes back.
func TestGivingFreeProToAList(t *testing.T) {
	const (
		read   = `SELECT open_email FROM free_pro WHERE open_email IS NOT NULL FOR UPDATE`
		insert = `INSERT INTO free_pro (email`
	)

	st, m := mock(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	gift := FreeProGift{Emails: []string{"ada@example.com", "bob@example.com"}, Ends: now.Add(time.Hour)}
	rows := func(emails ...string) *sqlmock.Rows {
		r := sqlmock.NewRows([]string{"open_email"})
		for _, e := range emails {
			r.AddRow(e)
		}

		return r
	}
	begin := func(open ...string) {
		m.ExpectBegin()
		m.ExpectQuery(regexp.QuoteMeta(read)).WillReturnRows(rows(open...))
	}
	fail := func(number uint16) {
		m.ExpectExec(regexp.QuoteMeta(insert)).WillReturnError(&mysql.MySQLError{Number: number})
	}
	stores := func() { m.ExpectExec(regexp.QuoteMeta(insert)).WillReturnResult(sqlmock.NewResult(7, 1)) }

	begin()
	stores()
	fail(1213)
	m.ExpectRollback()
	begin("cem@example.com")
	fail(1062)
	stores()
	m.ExpectCommit()

	if given, _, err := st.GiveFreePros(ctx, gift, now, 5); err != nil || len(given) != 1 || given[0].Email != "bob@example.com" {
		t.Errorf("after a deadlock: %+v, %v", given, err)
	}

	begin()
	fail(1213)
	m.ExpectRollback()
	begin("cem@example.com")
	m.ExpectRollback()

	if given, _, err := st.GiveFreePros(ctx, gift, now, 1); !errors.Is(err, ErrFreeProChanged) || given != nil {
		t.Errorf("the places went meanwhile: %+v, %v", given, err)
	}

	begin()
	stores()
	fail(1205)
	m.ExpectRollback()

	if given, _, err := st.GiveFreePros(ctx, gift, now, 5); err == nil || given != nil {
		t.Errorf("another error: %+v, %v", given, err)
	}

	if err := m.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}
