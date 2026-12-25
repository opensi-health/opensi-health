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

	for _, stmt := range letters {
		mock.ExpectExec(stmt).WillReturnResult(sqlmock.NewResult(0, 0))
	}

	if err := m.UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatal(err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
