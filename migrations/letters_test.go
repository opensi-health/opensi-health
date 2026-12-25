package migrations

import (
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr/migration"
)

// The reports get three columns, and nothing that is there is changed: no
// report of the past is mailed, answered or for a person.
func TestLettersMigration(t *testing.T) {
	m, ok := All()[lettersKey]
	if !ok || lettersKey <= vendorKey {
		t.Fatalf("there is no migration %d after %d", lettersKey, vendorKey)
	}

	if len(letters) != 2 || !strings.HasPrefix(letters[1], "CREATE TABLE IF NOT EXISTS issue_mails (") || strings.Count(letters[0], "ADD COLUMN") != 3 || strings.Contains(letters[0], "DROP") || strings.Contains(letters[0], "UPDATE") {
		t.Fatalf("statements = %q", letters)
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// A start that was cut off after the columns were added goes on with what
	// is left.
	for _, there := range []int{0, 1} {
		mock.ExpectQuery(lettersThere).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(there))

		for _, stmt := range letters[there:] {
			mock.ExpectExec(stmt).WillReturnResult(sqlmock.NewResult(0, 0))
		}

		if err := m.UP(migration.Datasource{SQL: db}); err != nil {
			t.Fatal(err)
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

const lettersThere = `SELECT COUNT(*) FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'issue_reports' AND COLUMN_NAME = 'direct'`

func TestTheOpenReportsMigrationComesAfterTheOthers(t *testing.T) {
	if _, ok := All()[lettersOpenKey]; !ok || lettersOpenKey <= githubRemovalsKey || lettersOpenKey >= 20261228050001 {
		t.Fatalf("there is no migration %d in its place", lettersOpenKey)
	}
}
