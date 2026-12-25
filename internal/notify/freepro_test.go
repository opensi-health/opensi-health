package notify

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// The page about Pro given for free says how many of the day's emails are
// left for it: those that are always kept for alerts, less those that are
// kept for paying teams.
func TestFreeProMailsFollowTheDaysBudget(t *testing.T) {
	if got := AlertsKept - PaidReserve; got != account.FreeProMails {
		t.Errorf("%d emails are left for free Pros, and the page says %d", got, account.FreeProMails)
	}
}
