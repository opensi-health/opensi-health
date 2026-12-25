package catalog

import (
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// statusHosts are companies that host other companies' status pages. The name
// of such a page says nothing about whose the service is.
var statusHosts = map[string]bool{
	"statuspage.io": true, "incident.io": true, "instatus.com": true, "betterstack.com": true, "betteruptime.com": true,
	"uptimerobot.com": true, "statuspal.io": true, "hund.io": true, "openstatus.dev": true, "status.io": true,
	"onlineornot.com": true, "freshstatus.io": true, "hyperping.app": true, "cronitorstatus.com": true, "site24x7statusiq.com": true,
}

// OwnerDomain is the registered domain that stands behind a service here: the
// one its official status page is on. Whoever controls it can say that the
// page about the service is theirs. It is "" for a service with no official
// page, and for one whose page is somebody else's: Cursor is on the page of
// another company, and whoever has that domain can't speak for Cursor.
func (s *Service) OwnerDomain() string {
	if s.Official != nil && s.Official.Owner != "" {
		return ""
	}

	u, err := url.Parse(s.OfficialPage())
	if err != nil {
		return ""
	}

	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !strings.Contains(host, ".") {
		return ""
	}

	// Under a suffix that a company runs ("github.io") each name is another
	// customer's.
	if _, icann := publicsuffix.PublicSuffix(host); !icann {
		return ""
	}

	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil || statusHosts[domain] {
		return ""
	}

	return domain
}
