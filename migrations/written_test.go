package migrations

import (
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr/migration"
)

// Two new tables, and one column on the waitlist that is 0 for who is there.
func TestWrittenMigration(t *testing.T) {
	m, ok := All()[writtenKey]
	if !ok || writtenKey <= githubRemovalsKey {
		t.Fatalf("there is no migration %d after %d", writtenKey, githubRemovalsKey)
	}

	if len(writtenTables) != 2 || !strings.HasPrefix(writtenTables[0], "CREATE TABLE IF NOT EXISTS written_messages (") ||
		!strings.HasPrefix(writtenTables[1], "CREATE TABLE IF NOT EXISTS written_mails (") {
		t.Fatalf("statements = %q", writtenTables)
	}

	// What was written goes with what it answers, and each email with its text.
	for _, stmt := range writtenTables {
		if strings.Count(stmt, "ON DELETE CASCADE") != 1 {
			t.Errorf("%q is not deleted with what it belongs to", stmt)
		}
	}

	if !strings.Contains(addNewsOK, "news_ok TINYINT(1) NOT NULL DEFAULT 0") {
		t.Errorf("who is on the list already is not left at 0: %q", addNewsOK)
	}

	// The second run finds the column, and adds nothing.
	for _, there := range []int{0, 1} {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		for _, stmt := range writtenTables {
			mock.ExpectExec(stmt).WillReturnResult(sqlmock.NewResult(0, 0))
		}

		mock.ExpectQuery(`SELECT COUNT(*) FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'waitlist' AND COLUMN_NAME = 'news_ok'`).
			WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(there))

		if there == 0 {
			mock.ExpectExec(addNewsOK).WillReturnResult(sqlmock.NewResult(0, 0))
		}

		if err := m.UP(migration.Datasource{SQL: db}); err != nil {
			t.Fatal(err)
		}

		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
}
