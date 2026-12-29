package migrations

import "testing"

// GoFr skips a migration whose number is below one that ran already.
func TestIncidentDeliveriesIsBetweenItsNeighbours(t *testing.T) {
	if _, ok := All()[incidentDeliveriesKey]; !ok || incidentDeliveriesKey <= agentAccountsKey || incidentDeliveriesKey >= settleKey {
		t.Fatalf("migration %d has to be there, above %d and below %d", incidentDeliveriesKey, agentAccountsKey, settleKey)
	}
}
