package migrations

import "testing"

// GoFr skips a migration whose number is below one that ran already.
func TestSponsorsAreAboveWhatTheyFollow(t *testing.T) {
	if _, ok := All()[sponsorsKey]; !ok || sponsorsKey <= offersKey {
		t.Fatalf("migration %d has to be there and above %d", sponsorsKey, offersKey)
	}
}

func TestSponsorChecksAreAboveTheSponsors(t *testing.T) {
	if _, ok := All()[sponsorChecksKey]; !ok || sponsorChecksKey <= sponsorsKey {
		t.Fatalf("migration %d has to be there and above %d", sponsorChecksKey, sponsorsKey)
	}
}
