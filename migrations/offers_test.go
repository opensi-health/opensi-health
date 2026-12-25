package migrations

import (
	"strings"
	"testing"
)

// GoFr skips a migration whose number is below one that ran already.
func TestOffersAreAboveWhatTheyFollow(t *testing.T) {
	if _, ok := All()[offersKey]; !ok || offersKey <= passwordsKey {
		t.Fatalf("migration %d has to be there and above %d", offersKey, passwordsKey)
	}

	// The offer that is left ready is a draft: it has no days and is not on.
	ready := offersTables[len(offersTables)-1]
	if !strings.HasPrefix(ready, "INSERT INTO offers (name, month_usd, year_usd, created_at)") || strings.Contains(ready, "on_at") {
		t.Fatalf("the offer that is left ready is no plain draft: %s", ready)
	}
}
