package smoke

import (
	"fmt"
	"testing"
)

// With a second channel the form also lists channels to send to. The search
// over the services keeps working.
func TestServicePickerWorksWithTwoChannels(t *testing.T) {
	p := open(t)
	address := email("two-channels")
	p.signIn(address)
	p.goTo("/app/alerts")

	for _, name := range []string{"Ops", "Payments"} {
		smokeSQL(t, fmt.Sprintf(`INSERT INTO alert_channels (team_id, kind, name, target, created_at)
			SELECT m.team_id, 'slack', '%s', 'https://hooks.slack.com/services/%s', UTC_TIMESTAMP()
			FROM team_members m JOIN users u ON u.id = m.user_id WHERE u.email = '%s'`, name, name, address))
	}

	p.goTo("/app/alerts#add-alert")
	p.fill("search", "#pick-search", "no-such-service")

	if !p.is(`!document.getElementById("pick-none").hidden`) {
		failf(t, "/app/alerts: a search that matches nothing does not say so")
	}
}
