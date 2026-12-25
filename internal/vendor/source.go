package vendor

import (
	"net/url"
	"slices"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// Source is where a page's incident list is read. Services that share a page
// share its source, so that the page is asked once.
type Source struct {
	List   string // the address of the list
	Format string // the catalog's format
	Page   string // the host the records are kept under (Incident.Page)
	Base   string // the address of the page people read
}

// SourceOf is where the incidents of a service's official page are listed.
// ok is false for a service with no page, for a page whose format has no list
// (an rhealth page, and incident.io's own summary), and for a feed that never
// says when an incident ends (I105).
func SourceOf(s *catalog.Service) (src Source, ok bool) {
	if s.Official == nil || s.Official.NoEnds {
		return Source{}, false
	}

	u, err := url.Parse(s.Official.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return Source{}, false
	}

	u.Fragment = ""

	switch s.Official.Format {
	case "statuspage", "incidentio":
		list, found := strings.CutSuffix(u.Path, "/api/v2/summary.json")
		if !found {
			return Source{}, false
		}

		u.Path = list + "/api/v2/incidents.json"
	case "instatus":
		list, found := strings.CutSuffix(u.Path, "/summary.json")
		if !found {
			return Source{}, false
		}

		u.Path = list + "/history.rss"
	case "rss", "gworkspace", "gcloud", "awshealth", "betterstack":
	default:
		return Source{}, false
	}

	base := u.Scheme + "://" + u.Host

	if p, err := url.Parse(s.OfficialPage()); err == nil && p.Scheme == "https" && p.Host != "" {
		p.RawQuery, p.Fragment = "", ""
		base = p.String()

		// A page's search result is not where its incidents are.
		if s.Official.Format == "statuspage" || s.Official.Format == "incidentio" {
			base = p.Scheme + "://" + p.Host
		}
	}

	return Source{List: u.String(), Format: s.Official.Format, Page: strings.ToLower(u.Host), Base: base}, true
}

// Touch is whether an incident of a page is on a service the page covers.
type Touch uint8

const (
	// Apart: the page names the parts it is on, and none is the service.
	Apart Touch = iota
	// Unsaid: the page names no part, on a page that covers more than the
	// service. Nothing may be said of which service it was on.
	Unsaid
	// Named: the page names the service's part, or covers nothing else.
	Named
)

// Touches reports whether an incident of the service's page is on the
// service, by the catalog's rules for a shared page.
func Touches(i *Incident, s *catalog.Service) Touch {
	if s.Official == nil {
		return Apart
	}

	part := ""
	if u, err := url.Parse(s.Official.URL); err == nil {
		part = strings.TrimPrefix(u.Fragment, "component=")
	}

	switch {
	case part != "" && s.Official.Format == "gworkspace":
		if slices.Contains(i.PartIDs, part) {
			return Named
		}

		return Apart
	case part != "":
		return among(i.Parts, []string{part})
	case len(s.Official.Components) > 0:
		return among(i.Parts, s.Official.Components)
	case len(s.Official.ExcludeComponents) > 0 && len(i.Parts) > 0:
		for _, p := range i.Parts {
			if !holds(s.Official.ExcludeComponents, p) {
				return Named
			}
		}

		return Apart
	case len(s.Official.ExcludeComponents) > 0, s.Official.Owner != "":
		// Another product's whole page: it does not say that this one was hit.
		return Unsaid
	}

	return Named
}

func among(parts, names []string) Touch {
	if len(parts) == 0 {
		return Unsaid
	}

	for _, p := range parts {
		// A feed's part is "Product: Part"; the catalog names the product.
		product, _, _ := strings.Cut(p, ":")
		if holds(names, p) || holds(names, product) {
			return Named
		}
	}

	return Apart
}

func holds(list []string, name string) bool {
	return slices.ContainsFunc(list, func(x string) bool {
		return strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(name))
	})
}
