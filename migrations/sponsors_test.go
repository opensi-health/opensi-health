package migrations

import (
	"testing"

	"github.com/go-sql-driver/mysql"
)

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

func TestSponsorSeatsAreAboveTheirChecks(t *testing.T) {
	if _, ok := All()[sponsorSeatsKey]; !ok || sponsorSeatsKey <= sponsorChecksKey {
		t.Fatalf("migration %d has to be there and above %d", sponsorSeatsKey, sponsorChecksKey)
	}
}

// The seats migration can run again from wherever it stopped.
func TestSponsorSeatsCanRunAgain(t *testing.T) {
	for _, c := range []struct {
		stmt string
		code uint16
	}{{sponsorSeats[0], errDuplicateColumn}, {sponsorSeats[1], errDuplicateKey}, {sponsorSeats[2], errNothingToDrop}} {
		if !applied(c.stmt, &mysql.MySQLError{Number: c.code}) {
			t.Errorf("%q does not run again", c.stmt)
		}
	}

	if applied(sponsorSeats[0], &mysql.MySQLError{Number: errNothingToDrop}) {
		t.Error("only a key that is gone already is no error")
	}
}
