//go:build integration

package store

import (
	"testing"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/migrations"
)

// Migration 20261008120001 removes the entries that were typed into the live
// site to check its forms before launch. It removes those and nothing else:
// an address on example.com is never a person's, and the two suggestion names
// are the ones the checks used.
func TestLaunchCheckEntriesAreRemovedAndNothingElseOnRealMySQL(t *testing.T) {
	_, db := itStore(t)

	exec := func(q string, args ...any) {
		t.Helper()

		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}

	for _, email := range []string{"test-hero-alerts@example.com", "test-signin@example.com", "test-plan-pro@example.com", "person@company.com", "tester@example.org", "contest-winner@gmail.com"} {
		exec(`INSERT INTO waitlist (email, feature, source, service, created_at) VALUES (?, 'alerts', '/', '', NOW(3))`, email)
	}

	for _, email := range []string{"test-contribute@example.com", "sponsor@company.com"} {
		exec(`INSERT INTO contributions (kind, email, provider, note, created_at) VALUES ('sponsor', ?, 'OpenAI', 'TEST ENTRY', NOW(3))`, email)
	}

	for _, name := range []string{"TEST Example Provider (launch check)", "TEST Example Provider 2 (launch check)", "deploy-check-please-ignore", "Example Provider", "Testim", "DeployBot"} {
		exec(`INSERT INTO suggestions (name, url, created_at) VALUES (?, '', NOW(3))`, name)
	}

	if err := migrations.All()[20261008120001].UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		table, col string
		want       []string
	}{
		{"waitlist", "email", []string{"contest-winner@gmail.com", "person@company.com", "tester@example.org"}},
		{"contributions", "email", []string{"sponsor@company.com"}},
		{"suggestions", "name", []string{"DeployBot", "Example Provider", "Testim"}},
	}

	for _, tc := range tests {
		rows, err := db.Query(`SELECT ` + tc.col + ` FROM ` + tc.table + ` ORDER BY ` + tc.col)
		if err != nil {
			t.Fatal(err)
		}

		var got []string

		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}

			got = append(got, s)
		}

		rows.Close()

		if len(got) != len(tc.want) {
			t.Fatalf("%s: left %v, want %v", tc.table, got, tc.want)
		}

		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: left %v, want %v", tc.table, got, tc.want)
			}
		}
	}
}
