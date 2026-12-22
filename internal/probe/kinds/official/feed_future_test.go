package official

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// A maintenance announced for next month says nothing about today, and must
// not hide the outage that is open under it.
func TestAPlanForLaterIsNotTheStateNow(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	plan := `<item><title>Database maintenance</title><description>Scheduled - We will be undergoing scheduled maintenance.</description><pubDate>Wed, 13 Jan 2027 09:00:00 +0000</pubDate></item>`
	outage := `<item><title>API errors</title><description>Investigating - The API is down.</description><pubDate>Tue, 22 Dec 2026 11:00:00 +0000</pubDate></item>`
	ahead := `<item><title>API errors</title><description>Investigating - The API is down.</description><pubDate>Tue, 22 Dec 2026 12:02:00 +0000</pubDate></item>`

	for name, c := range map[string]struct{ items, state, title string }{
		"a plan alone":                     {plan, probe.OfficialOperational, ""},
		"an outage under it":               {plan + outage, probe.OfficialMajor, "API errors"},
		"an outage by a clock ahead of us": {ahead, probe.OfficialMajor, "API errors"},
	} {
		got, err := parseFeed([]byte("<rss><channel>"+c.items+"</channel></rss>"), "", now)
		if err != nil || got.State != c.state || got.IncidentTitle != c.title {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}

	// The day it begins, it is maintenance.
	got, _ := parseFeed([]byte("<rss><channel>"+plan+"</channel></rss>"), "", time.Date(2027, 1, 13, 10, 0, 0, 0, time.UTC))
	if got.State != probe.OfficialMaintenance {
		t.Errorf("on the day: %+v", got)
	}
}
