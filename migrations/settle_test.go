package migrations

import "testing"

// GoFr skips a migration whose number is below one that ran already.
func TestSettleIsAboveWhatItFollows(t *testing.T) {
	if _, ok := All()[settleKey]; !ok || settleKey <= sponsorSeatsKey {
		t.Fatalf("migration %d has to be there and above %d", settleKey, sponsorSeatsKey)
	}
}
