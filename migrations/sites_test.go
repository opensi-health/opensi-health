package migrations

import (
	"strings"
	"testing"
)

// The tables of submitted websites are new, can be made twice, and hold no
// column for who submitted one or for more than its host.
func TestTheTablesOfSubmittedWebsites(t *testing.T) {
	if _, ok := All()[sitesKey]; !ok || sitesKey <= myServicesKey {
		t.Fatalf("there is no migration %d after %d", sitesKey, myServicesKey)
	}

	all := strings.Join(sitesTables, "\n")

	for _, table := range []string{"sites", "site_days", "site_outages", "site_reviews", "site_fit", "site_optouts"} {
		if !strings.Contains(all, "CREATE TABLE IF NOT EXISTS "+table+" (") {
			t.Errorf("%s is not made, or not made only when it is missing", table)
		}
	}

	for _, never := range []string{"user_id", "team_id", "email", "ip ", "addr", "path", "query", "submitted_by", "DROP "} {
		if strings.Contains(all, never) {
			t.Errorf("a statement holds %q", never)
		}
	}

	// Nothing that shipped is changed: every statement makes a table.
	for _, stmt := range sitesTables {
		if !strings.HasPrefix(stmt, "CREATE TABLE IF NOT EXISTS ") {
			t.Errorf("a statement does more than make a table: %.80s", stmt)
		}
	}
}

// Every row has a value for what an owner may say later: nobody has shown yet
// that a site is theirs, and nothing is said of what it uses.
func TestASiteStartsWithoutAnOwner(t *testing.T) {
	sites := strings.Join(strings.Fields(sitesTables[0]), " ")

	for _, col := range []string{
		"owner_at DATETIME(3) NULL,", "uses VARCHAR(500) CHARACTER SET ascii NOT NULL DEFAULT '',", "'owner'", "name VARCHAR(80) NOT NULL DEFAULT '',",
		"UNIQUE KEY uq_sites_host (host)",
	} {
		if !strings.Contains(sites, col) {
			t.Errorf("sites has no %q", col)
		}
	}

	for _, s := range sitesTables[1:3] {
		if !strings.Contains(s, "REFERENCES sites (id) ON DELETE CASCADE") {
			t.Errorf("a table keeps rows of a site that is gone: %.60s", s)
		}
	}
}
