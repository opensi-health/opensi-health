package ask

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// The box takes an address too. One alone is no question: that of a service on
// our list leads to the service's status, and any other goes to the box that
// watches a website. Neither is a call to the model or counts as a question.

var aHost = regexp.MustCompile(`^(?:[\pL\pN](?:[\pL\pN-]*[\pL\pN])?\.)+\pL[\pL\pN-]*\pL$`)

// hostOf is the host of a text that is an address and nothing else, or "".
// With no "https://" before it, it has to end in a name that domains end in,
// so that "gpt-5.5", "node.js" and "invalid_request.error" are none.
func hostOf(text string) (host string, ok bool) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 400 || strings.ContainsAny(text, " \t\r\n\"'<>`|\\") {
		return "", false
	}

	low := strings.ToLower(text)
	scheme := strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")

	if !scheme {
		if strings.Contains(low, "://") {
			return "", false
		}

		low = "https://" + low
	}

	u, err := url.Parse(low)
	if err != nil || u.Hostname() == "" {
		return "", false
	}

	host = strings.TrimSuffix(u.Hostname(), ".")

	if scheme {
		return host, true
	}

	if u.User != nil || !aHost.MatchString(host) {
		return "", false
	}

	suffix, icann := publicsuffix.PublicSuffix(host)

	if suffix == host || !icann && !strings.Contains(suffix, ".") {
		return "", false
	}

	return host, true
}

// hostsIn are the addresses inside a longer text.
func hostsIn(text string) []string {
	var out []string

	for _, w := range strings.Fields(text) {
		w = strings.Trim(w, `.,;:!?()[]{}"'“”‘’<>`)

		if h, ok := hostOf(w); ok && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}

	return out
}

// listed is the service that an address belongs to, or nil.
func listed(c *catalog.Catalog, host string) *catalog.Service {
	if c == nil {
		return nil
	}

	return c.ServiceAt(strings.TrimPrefix(host, "www."))
}

// At is the reading of the service on our list that an address belongs to. ok
// is false for any other address.
func (s Sources) At(host string) (f Facts, ok bool) {
	snap := s.MCP.Snapshot()

	d := listed(snap.Catalog(), host)
	if d == nil {
		return Facts{}, false
	}

	f = Facts{}

	if snap.MonitoringDegraded {
		f.Lead = []string{sayLate}

		return f, true
	}

	r, read := s.MCP.ReadStatus(d.Slug)
	if !read {
		f.Lead = []string{s.clean(r.Text)}

		return f, r.Text != ""
	}

	f.Services = append(f.Services, r)
	f.Lead = []string{said(r)}

	return f, true
}
