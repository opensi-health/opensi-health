package engine

import (
	"net/url"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Impact is who uses whom, and what is said of it right now. It only adds
// words and lines: no link changes a status, an uptime figure, an incident
// count or a day of either end.

// Claim is what can be said of a service that uses a provider. The three are
// never mixed.
type Claim string

const (
	// ClaimNamed: the service's own status page names the provider as the
	// cause of its open incident.
	ClaimNamed Claim = "vendor_named_it"
	// ClaimBoth: both have an open incident, begun within a day of each
	// other. Nothing more is claimed.
	ClaimBoth Claim = "both_in_trouble"
	// ClaimUses: the service uses the provider.
	ClaimUses Claim = "uses"
)

// bothWithin is how far apart the two incidents of ClaimBoth may have begun.
const bothWithin = 24 * time.Hour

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

	// The service's open incident and when each side's began; zero when
	// there is none or the start is not known.
	IncidentID                uint64
	IncidentStartedAt         time.Time
	UpstreamIncidentStartedAt time.Time
	// SameIncident says that both ends read one status page and report one
	// incident on it, which is not two services in trouble.
	SameIncident bool
	// Statement is what the service's status page says of the provider, or
	// nil.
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

		cause := namedBy(v.Open)
		if s.MonitoringDegraded || cause == nil || listed[[2]string{v.Def.Slug, cause.Upstream}] || c.NameOf(cause.Upstream) == "" {
			continue
		}

		row := ImpactLink{Service: v.Def.Slug, ServiceName: v.Def.Name, ServiceStatus: v.Status, Claim: ClaimUses}
		judge(&row, v, services[cause.Upstream], cause.Upstream)
		rows[cause.Upstream] = append(rows[cause.Upstream], row)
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
	out.LongRunning, out.LongRunningMsg = nil, ""

	if v.MeasuredVia == "" {
		out.Status = v.Measured
	}

	if v.Open != nil && v.Open.FromOfficial() {
		out.Open = nil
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

// namedBy is the cause an open incident's page names, unless it was hidden.
func namedBy(inc *incident.Incident) *incident.Cause {
	if inc == nil || inc.Detail.Cause == nil || inc.Detail.Cause.Hidden {
		return nil
	}

	return inc.Detail.Cause
}

// judge puts a service that uses a provider under the first claim that fits.
// up is nil for a supplier.
func judge(row *ImpactLink, v, up *Service, slug string) {
	inc := v.Open
	if inc == nil {
		return
	}

	row.IncidentID = inc.ID
	row.IncidentStartedAt, _ = inc.Began()

	var upInc *incident.Incident
	if up != nil {
		upInc = up.Open
	}

	if upInc != nil {
		row.UpstreamIncidentStartedAt, _ = upInc.Began()
		row.SameIncident = sameIncident(v.Def, inc, up.Def, upInc)
	}

	if c := inc.Detail.Cause; c != nil && c.Upstream == slug {
		// A hidden cause is shown nowhere, and nor is its sentence.
		if !c.Hidden {
			row.Claim = ClaimNamed
			row.Statement = &Statement{Text: c.Sentence, URL: c.URL, At: c.At, NamesCause: true}

			return
		}
	} else {
		for _, m := range inc.Detail.Mentions {
			if m.Upstream == slug {
				row.Statement = &Statement{Text: m.Sentence, URL: m.URL, At: m.At}
			}
		}
	}

	if upInc == nil || row.SameIncident {
		return
	}

	a, b := row.IncidentStartedAt, row.UpstreamIncidentStartedAt
	if !a.IsZero() && !b.IsZero() && a.Sub(b).Abs() <= bothWithin {
		row.Claim = ClaimBoth
	}
}

// sameIncident reports whether two services read one status page and their
// open incidents are one on it: the same title or the same start.
func sameIncident(a *catalog.Service, x *incident.Incident, b *catalog.Service, y *incident.Incident) bool {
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

	// A whole platform's title may open with the components' names.
	s, t := x.Detail.OfficialTitle, y.Detail.OfficialTitle
	if s != "" && t != "" && (s == t || strings.HasSuffix(s, ": "+t) || strings.HasSuffix(t, ": "+s)) {
		return true
	}

	start := func(i *incident.Incident) time.Time {
		if !i.Detail.VendorStarted.IsZero() {
			return i.Detail.VendorStarted
		}

		return i.OfficialStartedAt
	}

	p, q := start(x), start(y)

	return !p.IsZero() && !q.IsZero() && p.Sub(q).Abs() < time.Minute
}
