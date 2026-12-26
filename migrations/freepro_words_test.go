package migrations

import (
	"strings"
	"testing"
)

func TestTheWordsOfAFreeProAreAColumnOfTheirOwn(t *testing.T) {
	if _, ok := All()[freeProWordsKey]; !ok || freeProWordsKey <= sponsorChecksKey {
		t.Fatalf("migration %d has to be there and above %d", freeProWordsKey, sponsorChecksKey)
	}

	// Rows from before have no words: the column says so by itself.
	if s := strings.Join(freeProWords, ";"); !strings.Contains(s, "ADD COLUMN words VARCHAR(600) NOT NULL DEFAULT ''") {
		t.Error(s)
	}
}
