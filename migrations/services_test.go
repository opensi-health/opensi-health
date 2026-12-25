package migrations

import (
	"strings"
	"testing"
)

// What a team's own services keep goes with the team, the service or the
// channel it belongs to, and every column a stored target did not have gets a
// value that means what it meant before.
func TestMyServicesTablesGoWithTheirOwner(t *testing.T) {
	if _, ok := All()[myServicesKey]; !ok || myServicesKey <= categoriesKey {
		t.Fatalf("there is no migration %d after %d", myServicesKey, categoriesKey)
	}

	for _, s := range myServices[1:] {
		if strings.Contains(s, "site_optouts") {
			continue
		}

		if !strings.HasPrefix(s, "CREATE TABLE IF NOT EXISTS ") || !strings.Contains(s, "ON DELETE CASCADE") {
			t.Errorf("a table outlives its owner: %.80s", s)
		}
	}

	for _, col := range strings.Split(myServices[0], "ADD COLUMN")[1:] {
		if !strings.Contains(col, "DEFAULT") && !strings.Contains(col, " NULL,") {
			t.Errorf("no value for the rows there are: %s", col)
		}
	}
}
