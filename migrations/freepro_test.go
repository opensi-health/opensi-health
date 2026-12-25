package migrations

import (
	"strings"
	"testing"
)

// GoFr skips a migration whose number is below one that ran already, so this
// one has to stand above everything that is released before it.
func TestFreeProIsAboveWhatItFollows(t *testing.T) {
	if _, ok := All()[freeProKey]; !ok {
		t.Fatalf("there is no migration %d", freeProKey)
	}

	for _, before := range []int64{ownersKey, issuesKey, myServicesKey, connectedAppsKey, serviceUsesKey} {
		if freeProKey <= before {
			t.Errorf("migration %d is not above %d", freeProKey, before)
		}
	}

	// One address has one at a time, and an account that is deleted takes
	// its rows along.
	for _, want := range []string{"UNIQUE KEY uq_free_pro_open (open_email)", "REFERENCES teams (id) ON DELETE CASCADE"} {
		if !strings.Contains(freeProTables[0], want) {
			t.Errorf("the table has no %q", want)
		}
	}
}
