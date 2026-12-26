package engine

import (
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Impact is who uses whom, and what is said of it right now. It only adds
// words and lines: no link changes a status, an uptime figure, an incident
// count or a day of either end.

// Claim is what can be said of a service that uses a provider. The two are
// never mixed. Two linked services that are in trouble at once are not related
// by that: only a service's own notice relates them.
type Claim string

const (
	// ClaimNamed: the service's own status page names the provider as the
	// cause of its open incident.
	ClaimNamed Claim = "vendor_named_it"
	// ClaimUses: the service uses the provider.
	ClaimUses Claim = "uses"
)

// Upstream is a service or a supplier that others use, with its links.
type Upstream struct {
	Slug     string
	Name     string
	Supplier bool // its status cannot be read
	// Status is the service's own; StatusKnown is false for a supplier and
	// for a service with no data.
	Status      status.Status
	StatusKnown bool
	// Its open incident, when it has one that counts.
	IncidentID        uint64
	IncidentTitle     string
	IncidentStartedAt time.Time
	Links             []ImpactLink
}

// ImpactLink is one service that uses an Upstream.
type ImpactLink struct {
	Service       string
	ServiceName   string
	ServiceStatus status.Status
	Claim         Claim

	// Listed says that links.yaml holds the link. It is false for a
	// provider a service named that we hold no link for: the fields from
	// Kind to Checked are then empty.
	Listed   bool
	Kind     string
	Strength string // whole | part | one-of-several
	Part     string
	Region   string
	SeenIn   string
	Source   string
	Quote    string
	SaidBy   string
	Dated    string
	Checked  string
	CanUse   bool // the source shows only that it can
	Note     string

	// The service's open incident and when each side's began. Only a link
	// whose service named the provider (ClaimNamed) carries them; they are
	// zero on every other, and when a start is not known.
	IncidentID                uint64
	IncidentStartedAt         time.Time
	UpstreamIncidentStartedAt time.Time
	// SameIncident says that both ends read one status page and give one
	// incident on it the same title.
	SameIncident bool
	// Statement is the sentence of the service's status page that names the
	// provider as the cause, or nil.
	Statement *Statement
}

// Statement is a sentence of a service's status page that names a provider.
type Statement struct {
	Text       string
	URL        string
	At         time.Time
	NamesCause bool
}

// Impact is every provider that has a link, in catalog order, as it was when
// the snapshot was built. The web pages, the API and the MCP server all read
// it from here. The caller must not change it.
func (s *Snapshot) Impact() []Upstream { return s.impact }

// ImpactOf is the impact of one service or supplier, by slug or alias. ok is
// false when nothing is linked to it.
func (s *Snapshot) ImpactOf(slug string) (Upstream, bool) {
	if s.catalog != nil {
		if def := s.catalog.Resolve(slug); def != nil {
			slug = def.Slug
		}
	}

	for _, u := range s.impact {
		if u.Slug == slug {
			return u, true
		}
	}

	return Upstream{}, false
}

// impactOf works out the impact of a snapshot's open incidents on the links.
// It reads the snapshot and changes nothing of it. An incident of another
// product and a long-running regional event are never a service's Open, so
// they count for neither end.
func impactOf(s *Snapshot, links []*catalog.Link) []Upstream {
	c := s.catalog
	if c == nil {
		return nil
	}

	services := map[string]*Service{}
	for _, v := range s.Services {
		services[v.Def.Slug] = linked(v)
	}

	rows := map[string][]ImpactLink{}
	listed := map[[2]string]bool{}

	for _, l := range links {
		v := services[l.Service]
		if v == nil || l.Expired(s.At) {
			continue
		}

		listed[[2]string{l.Service, l.Uses}] = true

		row := ImpactLink{
			Service: l.Service, ServiceName: v.Def.Name, ServiceStatus: v.Status, Claim: ClaimUses, Listed: true,
			Kind: l.Kind, Strength: l.Strength, Part: l.Part, Region: l.Region, SeenIn: l.SeenIn,
			Source: l.Source, Quote: l.Quote, SaidBy: l.SaidBy, Dated: l.Dated, Checked: l.Checked,
			CanUse: l.CanUse, Note: l.Note,
		}

		if !s.MonitoringDegraded {
			judge(&row, v, services[l.Uses], l.Uses)
		}

		rows[l.Uses] = append(rows[l.Uses], row)
	}

	// A provider a service names without a link is the service's own word,
	// and is shown as such.
	for _, v := range s.Services {
		v = services[v.Def.Slug]

		for _, inc := range v.open() {
			cause := namedBy(inc)
			if s.MonitoringDegraded || cause == nil || listed[[2]string{v.Def.Slug, cause.Upstream}] || c.NameOf(cause.Upstream) == "" {
				continue
			}

			// Two of its incidents may name one provider: one row.
			listed[[2]string{v.Def.Slug, cause.Upstream}] = true

			row := ImpactLink{Service: v.Def.Slug, ServiceName: v.Def.Name, ServiceStatus: v.Status, Claim: ClaimUses}
			judge(&row, v, services[cause.Upstream], cause.Upstream)
			rows[cause.Upstream] = append(rows[cause.Upstream], row)
		}
	}

	var out []Upstream

	for _, slug := range c.Upstreams() {
		if len(rows[slug]) == 0 {
			continue
		}

		u := Upstream{Slug: slug, Name: c.NameOf(slug), Supplier: c.Supplier(slug) != nil, Links: rows[slug]}

		if v := services[slug]; v != nil {
			u.Status, u.StatusKnown = v.Status, v.Status != status.NoData

			if inc := v.Open; inc != nil && !s.MonitoringDegraded {
				u.IncidentID, u.IncidentTitle = inc.ID, inc.Detail.OfficialTitle
				u.IncidentStartedAt, _ = inc.Began()
			}
		}

		out = append(out, u)
	}

	return out
}

// linked is a service as a link to it means it. Where the official page leaves
// out the product our calls reach (the Gemini API), the link is to that
// product: what the page says is not of it, and its status is our own calls'
// or none.
func linked(v *Service) *Service {
	e := v.Def.Excludes()
	if e == nil || !e.Called {
		return v
	}

	def := *v.Def
	def.Name, def.Short, def.Official = e.Name, e.Name, nil

	out := *v
	out.Def, out.Status = &def, status.NoData
	out.Official, out.HasO, out.OfficialMsg, out.OfficialTitle = status.NoData, false, "", ""
	out.LongRunning, out.LongRunningMsg, out.LongEvents = nil, "", nil

	if v.MeasuredVia == "" {
		out.Status = v.Measured
	}

	// Only an incident our own calls opened is of it.
	out.Open, out.AlsoOpen = nil, nil

	for _, inc := range v.open() {
		if !inc.FromOfficial() {
			out.Open = inc
		}
	}

	return &out
}

// Linked is a service of the snapshot as the links mean it, or nil.
func (s *Snapshot) Linked(slug string) *Service {
	if v := s.Service(slug); v != nil {
		return linked(v)
	}

	return nil
}

// open are all the open incidents of the service, the one shown first.
func (v *Service) open() []*incident.Incident {
	if v.Open == nil {
		return nil
	}

	return append([]*incident.Incident{v.Open}, v.AlsoOpen...)
}

// namedBy is the cause an open incident's page names, unless it was hidden.
func namedBy(inc *incident.Incident) *incident.Cause {
	if inc == nil || inc.Detail.Cause == nil || inc.Detail.Cause.Hidden {
		return nil
	}

	return inc.Detail.Cause
}

// judge says what may be said of a service that uses a provider. up is nil
// for a supplier. Unless the service's own page names the provider as the
// cause, nothing of its incident is carried.
func judge(row *ImpactLink, v, up *Service, slug string) {
	for _, inc := range v.open() {
		if up == nil {
			break
		}

		for _, x := range up.open() {
			row.SameIncident = row.SameIncident || SameIncident(v.Def, inc, up.Def, x)
		}
	}

	// The incident that names it need not be the one shown for the service.
	// A hidden cause is shown nowhere, and nor is its sentence.
	at := slices.IndexFunc(v.open(), func(inc *incident.Incident) bool {
		c := namedBy(inc)

		return c != nil && c.Upstream == slug
	})
	if at < 0 {
		return
	}

	inc := v.open()[at]
	c := namedBy(inc)

	row.Claim = ClaimNamed
	row.Statement = &Statement{Text: c.Sentence, URL: c.URL, At: c.At, NamesCause: true}
	row.IncidentID = inc.ID
	row.IncidentStartedAt, _ = inc.Began()

	if up != nil && up.Open != nil {
		row.UpstreamIncidentStartedAt, _ = up.Open.Began()
	}
}

// SameIncident reports whether two services read one status page and these
// incidents of theirs are one on it: the vendor's own id, or where it gives none,
// its title. A start alone does not show it.
func SameIncident(a *catalog.Service, x *incident.Incident, b *catalog.Service, y *incident.Incident) bool {
	host := func(s *catalog.Service) string {
		u, err := url.Parse(s.OfficialPage())
		if err != nil {
			return ""
		}

		return strings.ToLower(u.Host)
	}

	if h := host(a); h == "" || h != host(b) {
		return false
	}

	// The page's own ids settle it, where it gives them to both.
	if m, n := x.Detail.VendorID, y.Detail.VendorID; m != "" && n != "" && !probe.MadeKey(m) && !probe.MadeKey(n) {
		return probe.SameID(m, n)
	}

	// A whole platform's title may open with the components' names.
	s, t := x.Detail.OfficialTitle, y.Detail.OfficialTitle

	return s != "" && t != "" && (s == t || strings.HasSuffix(s, ": "+t) || strings.HasSuffix(t, ": "+s))
}
