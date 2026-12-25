package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// FitsFile is the list a submitted website is judged by, beside the services.
const FitsFile = "fits.yaml"

// Fits is catalog/fits.yaml: which websites are Super Intelligence products,
// or what such products run on, and how a name is compared with the names of
// the catalog.
type Fits struct {
	// Domains are registered domains that fit. A name covers everything
	// under it.
	Domains []string `yaml:"domains"`
	// Names are names people know beside those of the catalog. A website
	// whose name looks like one of them is looked at by hand first.
	Names []string `yaml:"names"`
	// Common are names that are also everyday words. Such a name counts only
	// as a whole label.
	Common []string `yaml:"common"`
	// Ordinary are everyday words that hold a name, or are a letter away
	// from one: "canvas" is not Canva.
	Ordinary []string `yaml:"ordinary"`
	// Services are the websites of services of the catalog, by slug, beside
	// those a service names itself.
	Services map[string][]string `yaml:"services"`
}

// addFits reads fits.yaml and the domains of the services.
func (c *Catalog) addFits(raw []byte) []error {
	var errs []error

	c.Fits = &Fits{}

	if len(raw) > 0 {
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)

		if err := dec.Decode(c.Fits); err != nil && !errors.Is(err, io.EOF) {
			return []error{fmt.Errorf(FitsFile+": %w", err)}
		}
	}

	seen := map[string]bool{}

	for _, d := range c.Fits.Domains {
		switch {
		case !plainHost(d):
			errs = append(errs, fmt.Errorf(FitsFile+": %q is not a host name in lower case", d))
		case seen[d]:
			errs = append(errs, fmt.Errorf(FitsFile+": %s is listed twice", d))
		}

		seen[d] = true
	}

	c.byDomain = map[string]*Service{}
	bySlug := map[string]*Service{}

	for _, s := range c.Services {
		bySlug[s.Slug] = s
	}

	for slug := range c.Fits.Services {
		if bySlug[slug] == nil {
			errs = append(errs, fmt.Errorf(FitsFile+": services: there is no service %q", slug))
		}
	}

	named := map[*Service]bool{}

	for _, s := range c.Services {
		for _, d := range slices.Concat(s.Domains, c.Fits.Services[s.Slug]) {
			named[s] = true

			switch other := c.byDomain[d]; {
			case !plainHost(d):
				errs = append(errs, fmt.Errorf("%s: domain %q is not a host name in lower case", s.Slug, d))
			case other != nil && other != s:
				errs = append(errs, fmt.Errorf("%s: domain %s is also %s's", s.Slug, d, other.Slug))
			}

			c.byDomain[d] = s
		}
	}

	// A service that lists no domain is known by the site its own status
	// page belongs to: status.example.com says example.com. A page two
	// services share says nothing about either.
	told := map[string][]*Service{}

	for _, s := range c.Services {
		if d := s.statusDomain(); d != "" {
			told[d] = append(told[d], s)
		}
	}

	for d, list := range told {
		if len(list) == 1 && !named[list[0]] && c.byDomain[d] == nil {
			c.byDomain[d] = list[0]
		}
	}

	return errs
}

// statusDomain is what is left of the host of the service's own status page
// without its "status.", or "".
func (s *Service) statusDomain() string {
	if s.Official == nil || s.Official.Owner != "" {
		return ""
	}

	u, err := url.Parse(s.OfficialPage())
	if err != nil {
		return ""
	}

	d, ok := strings.CutPrefix(strings.ToLower(u.Hostname()), "status.")
	if !ok || !strings.Contains(d, ".") {
		return ""
	}

	return d
}

// plainHost reports whether d is written as a host name is stored: lower
// case, labels between dots, nothing else.
func plainHost(d string) bool {
	if !strings.Contains(d, ".") || strings.HasPrefix(d, "www.") {
		return false
	}

	for _, label := range strings.Split(d, ".") {
		if label == "" || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}

	return true
}

// ServiceAt is the service a website belongs to: the one that lists the host
// or a name above it. Nil when none does.
func (c *Catalog) ServiceAt(host string) *Service {
	for host != "" {
		if s := c.byDomain[host]; s != nil {
			return s
		}

		_, rest, ok := strings.Cut(host, ".")
		if !ok {
			return nil
		}

		host = rest
	}

	return nil
}
