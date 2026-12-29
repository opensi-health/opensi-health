package migrations

import (
	"strings"
	"testing"
)

func TestThePlacesOfFreeProAreATableOfOneRow(t *testing.T) {
	if _, ok := All()[freeProPlacesKey]; !ok || freeProPlacesKey <= freeProWordsKey {
		t.Fatalf("migration %d has to be there and above %d", freeProPlacesKey, freeProWordsKey)
	}

	// It starts empty: the number is FREE_PRO_LIMIT until somebody sets one.
	if s := strings.Join(freeProPlaces, ";"); !strings.Contains(s, "CREATE TABLE IF NOT EXISTS free_pro_places") || strings.Contains(s, "INSERT") {
		t.Error(s)
	}
}
