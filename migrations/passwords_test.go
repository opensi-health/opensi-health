package migrations

import (
	"strings"
	"testing"
)

// The two tables hold hashes, no password and no address of a visitor; the
// one a person has goes with the account.
func TestThePasswordTablesHoldHashes(t *testing.T) {
	if _, ok := All()[passwordsKey]; !ok || passwordsKey <= vendorKey {
		t.Fatalf("there is no migration %d after %d", passwordsKey, vendorKey)
	}

	all := strings.Join(passwords, "\n")

	for _, want := range []string{"CREATE TABLE IF NOT EXISTS passwords", "CREATE TABLE IF NOT EXISTS pending_passwords", "REFERENCES users (id) ON DELETE CASCADE", "KEY ix_pending_passwords_expires"} {
		if !strings.Contains(all, want) {
			t.Errorf("the migration lacks %q", want)
		}
	}

	if strings.Contains(all, "ip ") || len(passwords) != 2 {
		t.Error("the migration does more than it says")
	}
}
