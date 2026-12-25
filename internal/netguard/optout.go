package netguard

import (
	"net/url"
	"strings"
)

// OptOuts are the hosts whose owners asked us not to check them. A no covers
// the host and everything under it, on the public side and the private one.
type OptOuts map[string]bool

// NewOptOuts builds the set.
func NewOptOuts(hosts []string) OptOuts {
	o := make(OptOuts, len(hosts))
	for _, h := range hosts {
		o[strings.ToLower(strings.TrimSuffix(h, "."))] = true
	}

	return o
}

// Covers reports whether the owner of host, or of a name above it, said no.
func (o OptOuts) Covers(host string) bool {
	if len(o) == 0 {
		return false
	}

	host = strings.ToLower(strings.TrimSuffix(host, "."))

	for host != "" {
		// A "www." site is the same site as the bare name, where it is.
		if o[host] || o["www."+host] && WWW(host) != "" {
			return true
		}

		_, rest, ok := strings.Cut(host, ".")
		if !ok {
			return false
		}

		host = rest
	}

	return false
}

// CoversAddress is Covers for the host of a stored address.
func (o OptOuts) CoversAddress(address string) bool {
	if len(o) == 0 {
		return false
	}

	u, err := url.Parse(address)

	return err == nil && o.Covers(u.Hostname())
}
