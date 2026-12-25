package migrations

import (
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr/migration"
)

// The table of what visitors report has no column about who sent a report but the address they gave, and takes over what was
// asked for with "Suggest a service" without touching it.
func TestIssueReportsMigration(t *testing.T) {
	m, ok := All()[issuesKey]
	if !ok {
		t.Fatalf("there is no migration %d", issuesKey)
	}

	if len(issueTables) != 2 || !strings.HasPrefix(issueTables[0], "CREATE TABLE IF NOT EXISTS issue_reports (") {
		t.Fatalf("statements = %q", issueTables)
	}

	for _, who := range []string{"ip ", "agent", "cookie", "visitor", "session", "user", "team"} {
		if strings.Contains(strings.ToLower(issueTables[0]), who) {
			t.Errorf("the table has a column about the visitor (%q)", who)
		}
	}

	if up := strings.ToUpper(issueTables[1]); !strings.HasPrefix(up, "INSERT INTO ISSUE_REPORTS") || strings.Contains(up, "DELETE") || strings.Contains(up, "DROP") {
		t.Errorf("the copy is %q", issueTables[1])
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, stmt := range issueTables {
		mock.ExpectExec(stmt).WillReturnResult(sqlmock.NewResult(0, 0))
	}

	if err := m.UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatal(err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
