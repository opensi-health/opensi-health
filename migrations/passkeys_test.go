package migrations

import (
	"strings"
	"testing"
)

// The table holds public keys, and goes with the account.
func TestThePasskeyTable(t *testing.T) {
	if _, ok := All()[passkeysKey]; !ok || passkeysKey <= passwordsKey {
		t.Fatalf("there is no migration %d after %d", passkeysKey, passwordsKey)
	}

	all := strings.Join(passkeys, "\n")
	if len(passkeys) != 1 || !strings.Contains(all, "CREATE TABLE IF NOT EXISTS passkeys") || !strings.Contains(all, "REFERENCES users (id) ON DELETE CASCADE") {
		t.Error("the migration does something else than it says")
	}
}
