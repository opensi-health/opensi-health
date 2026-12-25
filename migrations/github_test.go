package migrations

import (
	"strings"
	"testing"
)

// The table says whose a GitHub account is, and nothing else of it.
func TestTheGitHubTable(t *testing.T) {
	if _, ok := All()[githubKey]; !ok || githubKey <= passkeysKey {
		t.Fatalf("there is no migration %d after %d", githubKey, passkeysKey)
	}

	all := strings.Join(github, "\n")
	if len(github) != 1 || !strings.Contains(all, "CREATE TABLE IF NOT EXISTS github_accounts") || !strings.Contains(all, "REFERENCES users (id) ON DELETE CASCADE") || strings.Contains(all, "token") {
		t.Error("the migration does something else than it says")
	}
}
