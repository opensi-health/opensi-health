package smoke

import (
	"fmt"
	"testing"
)

// A short list of one's own services has no search above it.
func TestShortServiceListHasNoSearch(t *testing.T) {
	p := open(t)
	addr := email("short-list")
	p.signIn(addr)
	p.goTo("/app/services#add-service")

	if !p.has("#add-service") {
		t.Skip("own services are off on this server")
	}

	// The row is written directly: the form looks the name up, and this suite
	// needs no name server. A .invalid name is never a real host.
	smokeSQL(t, fmt.Sprintf(`INSERT INTO private_targets (team_id,name,kind,base_url,credentials_enc,every_s,created_at)
		SELECT m.team_id,'Short list','http','https://short-list.invalid/','',300,UTC_TIMESTAMP()
		FROM team_members m JOIN users u ON u.id=m.user_id WHERE u.email='%s' LIMIT 1`, addr))
	p.goTo("/app/services")

	if !p.has("#services tbody tr") {
		t.Fatal("/app/services: the service is not listed, so there is no short list to look at")
	}

	if p.has("#services-find") {
		failf(t, "/app/services: one service, and a search above it")
	}
}
