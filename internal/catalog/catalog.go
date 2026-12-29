// Package catalog turns catalog/*.yaml into the services and monitors the rest
// of the program works with, and into the links between services (links.go).
// Adding a service is a YAML change only.
package catalog

import (
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Category groups services in the tools directory.
type Category string

const (
	CatLLM       Category = "llm-api"
	CatGateway   Category = "gateway"
	CatInference Category = "inference"
	CatCoding    Category = "coding"
	CatApp       Category = "app"
	CatMedia     Category = "media"
	CatAgents    Category = "agents"
	CatInfra     Category = "infra"
)

// Categories is the display order used by the directory.
var Categories = []Category{CatLLM, CatGateway, CatInference, CatCoding, CatApp, CatMedia, CatAgents, CatInfra}

// Label is the singular name shown beside a service.
func (c Category) Label() string {
	switch c {
	case CatLLM:
		return "LLM API"
	case CatGateway:
		return "Gateway"
	case CatInference:
		return "Inference platform"
	case CatCoding:
		return "Coding tool"
	case CatApp:
		return "App"
	case CatMedia:
		return "Voice, image or video"
	case CatAgents:
		return "Agent and context tool"
	case CatInfra:
		return "Cloud and data"
	}

	return string(c)
}

// Plural is the name of the category as a filter.
func (c Category) Plural() string {
	switch c {
	case CatLLM:
		return "LLM APIs"
	case CatGateway:
		return "Gateways"
	case CatInference:
		return "Inference platforms"
	case CatCoding:
		return "Coding tools"
	case CatApp:
		return "Apps"
	case CatMedia:
		return "Voice, image and video"
	case CatAgents:
		return "Agent and context tools"
	case CatInfra:
		return "Cloud and data"
	}

	return string(c)
}

// App reports whether the services of the category are used as an app, in a
// browser or an editor, rather than called as an API: such a service has no
// API key a visitor could check.
func (c Category) App() bool { return c == CatApp || c == CatCoding }

func (c Category) valid() bool {
	for _, k := range Categories {
		if k == c {
			return true
		}
	}

	return false
}

// Monitor modes. A catalog "kind" such as llm.openai expands into one liveness
// monitor and one inference monitor per model.
const (
	ModeLiveness  = "liveness"
	ModeInference = "inference"
	ModeOfficial  = "official"
	ModeHTTP      = "http"
)

// Tiers of an inference monitor.
const (
	TierCheap = "cheap"
	// TierStandard is a model between the cheap one and the flagship. It is
	// called as often as the cheap one.
	TierStandard = "standard"
	TierFlagship = "flagship"
)

// Kind names that are not LLM probers.
const (
	KindOfficial = "official"
	KindHTTP     = "http"
)

// MinInterval is the shortest interval a monitor may be given.
const MinInterval = 30 * time.Second

// Duration is a time.Duration that reads "60s", "5m" from YAML.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}

	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("line %d: bad duration %q", n.Line, s)
	}

	*d = Duration(v)

	return nil
}

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Intervals are per-service overrides of the cost profile. Zero means "use
// the profile".
type Intervals struct {
	Liveness  Duration `yaml:"liveness"`
	Inference Duration `yaml:"inference"`
	Flagship  Duration `yaml:"flagship"`
	Official  Duration `yaml:"official"`
	HTTP      Duration `yaml:"http"`
}

// OfficialSpec points at a vendor status page.
type OfficialSpec struct {
	Format string `yaml:"format"` // statuspage | incidentio | instatus | rss | gworkspace | gcloud | awshealth | rhealth | betterstack
	URL    string `yaml:"url"`    // machine-readable endpoint we poll
	Page   string `yaml:"page"`   // human page we link to; defaults to URL
	// Owner is whose status page this is, when it is not the service's own:
	// Claude Code is a component of Anthropic's page. Empty means its own.
	Owner string `yaml:"owner"`
	// Covers says which part of the service the page reports on, when that
	// is not all of it: Google reports the Gemini app, not the Gemini API.
	// It is said wherever the page is linked.
	Covers string `yaml:"covers"`
	// Excludes is a product people ask about at this service that the page
	// does not report. No answer about that product is read from the page.
	Excludes *Excluded `yaml:"excludes"`
	// Components is the allow-list of the page's components that are this
	// service: Anthropic's page also covers products that are not the Claude
	// API or claude.ai. An incident that names its components, none of them
	// on the list, is another product's: it is listed but never counts
	// against this service. An incident that names no component counts.
	// Empty counts every incident. Names match without regard to case.
	Components []string `yaml:"components"`
	// ExcludeComponents are components of the page that are not this service
	// because they have entries of their own. Their statuses are not read,
	// and an incident that names only them does not count.
	ExcludeComponents []string `yaml:"exclude_components"`
	// PerModelIncidents is set for a provider whose page files an incident
	// per model it serves ("Service Degradation for <model>"). Such an
	// incident is one model of many: it makes the service degraded at most,
	// and is shown with the model's name.
	PerModelIncidents bool `yaml:"per_model_incidents"`
	// PerRouteIncidents is set for a gateway whose page files an incident per
	// route it serves: one upstream provider ("Elevated errors on Meta
	// Provider") or one model. Such an incident is one route of many: it
	// makes the gateway degraded at most, never a partial or major outage.
	PerRouteIncidents bool `yaml:"per_route_incidents"`
	// Whole is set for the page of a whole platform (a cloud): many products
	// and places, one page. On a summary page the title of an incident names
	// the components the incident lists, and a maintenance window in one
	// place does not change the platform's state. On a feed, which gives no
	// impact of its own, the state read from the words is a partial outage
	// at most. Not for a source narrowed to components.
	Whole bool `yaml:"whole"`
	// NoEnds is set for a feed whose entries never say when an incident
	// ends. No incident can be read from it truthfully, so none is: the page
	// is fetched, and the service says why it has no status from it.
	NoEnds bool `yaml:"feed_never_ends"`
}

// Mixed reports whether the page also lists what is not the service, such as
// parts of other companies: Covers says "X and also Y".
func (o *OfficialSpec) Mixed() bool { return strings.Contains(o.Covers, " also ") }

// Excluded is a product that a service's official page leaves out.
type Excluded struct {
	Name string `yaml:"name"` // "Gemini API"
	// Slugs are the addresses of the service that ask about the product.
	Slugs []string `yaml:"slugs"`
	// Called says that our own checks, with a key, reach the product.
	Called bool `yaml:"called"`
	// See is the slug of the "is it down" page about what the page covers.
	See string `yaml:"see"`
}

// Excludes is what the official page leaves out, or nil.
func (s *Service) Excludes() *Excluded {
	if s.Official == nil {
		return nil
	}

	return s.Official.Excludes
}

// Unseen is the excluded product that slug asks about, or nil.
func (s *Service) Unseen(slug string) *Excluded {
	if e := s.Excludes(); e != nil && slices.Contains(e.Slugs, slug) {
		return e
	}

	return nil
}

// CallsName is the name under which our own calls to the service are spoken
// of: "Gemini API" for the service called "Gemini app".
func (s *Service) CallsName() string {
	if e := s.Excludes(); e != nil && e.Called {
		return e.Name
	}

	return s.Name
}

// DownName is what the "is it down" page at the service's own slug asks about.
func (s *Service) DownName() string {
	if e := s.Unseen(s.Slug); e != nil {
		return e.Name
	}

	return s.ShortName()
}

// KindLabel is the singular word for what the service is. A service whose
// status is an app's and not its API's goes by the app, whatever its category.
func (s *Service) KindLabel() string {
	if s.Label != "" {
		return s.Label
	}

	if e := s.Excludes(); e != nil && e.Called {
		return CatApp.Label()
	}

	return s.Category.Label()
}

// HTTPSpec is a plain endpoint check.
type HTTPSpec struct {
	Name   string `yaml:"name"`
	URL    string `yaml:"url"`
	Expect string `yaml:"expect"` // optional body substring
}

// ModelSpec is one model probed through an LLM monitor.
type ModelSpec struct {
	ID   string `yaml:"id"`
	Tier string `yaml:"tier"`
	// MaxTokens overrides the 5-token limit for a model that spends tokens
	// reasoning before it answers and would otherwise return nothing.
	MaxTokens int `yaml:"max_tokens"`
	// Thinking is the thinking setting an Anthropic model is sent: "disabled"
	// or "between_tools". Not every model accepts either; empty sends none.
	Thinking string `yaml:"thinking"`
	Name     string `yaml:"name"` // display name; defaults to ID
	// Every overrides the profile's interval for this one model: "5m" for
	// the one model the shipped budget pays for. PROBE_INTERVALS
	// still wins on an instance that sets it. Zero means "use the profile".
	Every Duration `yaml:"every"`
	// Provider is the slug of the service that actually serves this model when
	// it is reached through a gateway. It makes the model show up on that
	// provider's page as a "via <gateway>" row.
	Provider string `yaml:"provider"`
}

// MonitorSpec is one entry under `monitors:`.
type MonitorSpec struct {
	Kind string `yaml:"kind"`
	// Liveness set to false skips the liveness monitor, for an API that has
	// no models-list endpoint to call.
	Liveness *bool       `yaml:"liveness"`
	BaseURL  string      `yaml:"base_url"`
	BaseEnv  string      `yaml:"base_url_env"` // base URL taken from the environment (Azure)
	KeyEnv   string      `yaml:"key_env"`
	Auth     string      `yaml:"auth"` // bearer (default) | api-key | x-api-key | query
	Region   string      `yaml:"region_env"`
	Models   []ModelSpec `yaml:"models"`
}

// Named is a product people know a service by: ChatGPT is OpenAI's app. It
// is not a second service. It is another name of the one service, with an
// address of its own, because people ask "is ChatGPT down".
type Named struct {
	Slug string `yaml:"slug"`
	Name string `yaml:"name"`

	Of *Service `yaml:"-"` // the service this is a name of
}

// Service is one row of the catalog.
type Service struct {
	ID       uint32   `yaml:"-"`
	Slug     string   `yaml:"slug"`
	Name     string   `yaml:"name"`
	Short    string   `yaml:"short"` // name used in "Is X down"; defaults to Name
	Product  string   `yaml:"product"`
	Category Category `yaml:"category"`
	// Label is the word a row shows for what the service is, where its
	// category's own word does not fit it: "Model maker".
	Label string `yaml:"label"`
	// Aliases are other spellings of the slug. Also are the named aliases:
	// the provider's products that people ask about by name.
	Aliases         []string `yaml:"aliases"`
	Also            []*Named `yaml:"also"`
	HideComparisons bool     `yaml:"hide_comparisons"`
	// Platform marks a service of another category that is a cloud, data or
	// developer platform and runs no model a visitor picks (GitHub). Every
	// infra and agents service is one without the flag.
	Platform bool `yaml:"platform"`
	// Called are the names a vendor may use for the service in an incident;
	// empty means its Name. See Catalog.CalledNames.
	Called []string `yaml:"called"`
	// Spoken are other names the service's own page gives the whole of it.
	// They only read a feed's titles; no cause is found by them.
	Spoken []string `yaml:"spoken"`
	// Domains are the websites that are this service: a host and everything
	// under it. A submitted website found here is already tracked. Empty
	// means the site its own "status." page belongs to (see addFits).
	Domains   []string      `yaml:"domains"`
	Official  *OfficialSpec `yaml:"official"`
	HTTP      []HTTPSpec    `yaml:"http"`
	Specs     []MonitorSpec `yaml:"monitors"`
	Intervals Intervals     `yaml:"intervals"`

	Monitors []*Monitor `yaml:"-"`

	// Mark is the two letters the pages show beside the name (setMarks).
	Mark string `yaml:"-"`
}

// ShortName is the name people search for ("Claude", not "Anthropic").
func (s *Service) ShortName() string {
	if s.Short != "" {
		return s.Short
	}

	return s.Name
}

// FullName is the name with the names of its products: "OpenAI · ChatGPT".
// A product the name already holds is not said twice ("Google Gemini").
func (s *Service) FullName() string {
	return strings.Join(append([]string{s.Name}, s.NewNames()...), " · ")
}

// NewNames are the names of its products that its own name does not hold.
func (s *Service) NewNames() []string {
	var out []string

	said := strings.ToLower(s.Name)

	for _, n := range s.Also {
		if name := strings.ToLower(n.Name); !strings.Contains(said, name) {
			out = append(out, n.Name)
			said += " · " + name
		}
	}

	return out
}

// OfficialPage is the vendor page we link to, or "".
// OfficialOwner is whose official status page reports on this service: the
// service's own name unless the catalog names another owner.
func (s *Service) OfficialOwner() string {
	if s.Official != nil && s.Official.Owner != "" {
		return s.Official.Owner
	}

	return s.Name
}

// OfficialPartOnly reports whether we read one part of a status page that
// another owner publishes: Replicate on Cloudflare's. What we read then says
// nothing about the rest of the page.
func (s *Service) OfficialPartOnly() bool {
	return s.Official != nil && s.OfficialOwner() != s.Name && s.Official.narrowed()
}

// OfficialPart names the part we read of the service's own status page, when
// that is not all of it: "the Claude API and claude.ai". It is empty for a
// page read whole. Of a page another owner publishes it is only the part that
// covers states in so many words ("Amazon Bedrock in us-east-1 only").
func (s *Service) OfficialPart() string {
	o := s.Official
	if o == nil {
		return ""
	}

	part, only := strings.CutSuffix(o.Covers, " only")
	if !only && (s.OfficialOwner() != s.Name || !o.narrowed()) {
		return ""
	}

	part, _, _ = strings.Cut(part, ", ")

	return part
}

// narrowed reports whether the source is told to read some parts of its page.
func (o *OfficialSpec) narrowed() bool {
	return strings.Contains(o.URL, "#component=") || len(o.Components) > 0
}

// OfficialLink is what a link to the official page says. A page the service
// shares with its owner says whose it is and where, so that nobody takes
// the owner's other products for this one: "Official status page
// (status.x.ai, shared with xAI)".
func (s *Service) OfficialLink() string {
	const label = "Official status page"

	if scope := s.OfficialScope(); scope != "" {
		return label + " (" + scope + ")"
	}

	return label
}

// OfficialScope says where the official page is, whose else it is and what of
// it we read, when it is not simply the service's own: "status.x.ai, shared
// with xAI". It is empty for a page of the service alone that we read whole.
func (s *Service) OfficialScope() string {
	if s.Official == nil || (s.Official.Owner == "" && s.Official.Covers == "") {
		return ""
	}

	host := s.OfficialPage()
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = strings.TrimPrefix(u.Host, "www.")
	}

	parts := []string{host}
	if s.Official.Owner != "" && !strings.Contains(s.Official.Covers, s.Official.Owner) {
		parts = append(parts, "shared with "+s.Official.Owner)
	}

	if s.Official.Covers != "" {
		parts = append(parts, "for "+s.Official.Covers)
	}

	return strings.Join(parts, ", ")
}

func (s *Service) OfficialPage() string {
	if s.Official == nil {
		return ""
	}

	if s.Official.Page != "" {
		return s.Official.Page
	}

	return s.Official.URL
}

// Monitor is one thing the scheduler runs.
type Monitor struct {
	ID        uint32
	ServiceID uint32
	Service   string // slug
	Kind      string // prober kind: llm.openai, official, http, ...
	Mode      string // liveness | inference | official | http
	Target    string // model ID, or URL
	Name      string // display name
	Tier      string // cheap | flagship | ""
	BaseURL   string
	BaseEnv   string
	KeyEnv    string
	Auth      string
	RegionEnv string
	Format    string // official page format
	// Components is the official page's allow-list (OfficialSpec.Components).
	Components []string
	// Excluded is OfficialSpec.ExcludeComponents.
	Excluded []string
	// PerModel is OfficialSpec.PerModelIncidents.
	PerModel bool
	// PerRoute is OfficialSpec.PerRouteIncidents.
	PerRoute bool
	// Mixed is OfficialSpec.Mixed.
	Mixed bool
	// Whole is OfficialSpec.Whole.
	Whole bool
	// Calls are the names a notice may call the whole service of an official
	// page by, and NoAPI says that "the API" is not the whole of it.
	Calls []string
	NoAPI bool
	// NoEnds is OfficialSpec.NoEnds.
	NoEnds    bool
	Expect    string // http body substring
	Provider  string // slug of the real provider when probed through a gateway
	MaxTokens int    // output-token limit of an inference probe; 0 means the default
	Thinking  string // Anthropic thinking type to send; "" sends none
	Every     time.Duration
}

// NeedsKey reports whether the monitor makes authenticated calls.
func (m *Monitor) NeedsKey() bool { return m.KeyEnv != "" }

// Off is the Every of a check that the operator has switched off: it is in
// the catalog and it never runs.
const Off time.Duration = -1

// Off reports whether the operator has switched this check off.
func (m *Monitor) Off() bool { return m.Every < 0 }

// Keyed reports whether the monitor can run with the environment it is given.
// A monitor whose key is missing is "Not monitored"; it is never an error.
func (m *Monitor) Keyed(getenv func(string) string) bool {
	if m.KeyEnv != "" && getenv(m.KeyEnv) == "" {
		return false
	}

	if m.BaseEnv != "" && m.BaseURL == "" && getenv(m.BaseEnv) == "" {
		return false
	}

	return true
}

// Catalog is an immutable, validated view of every service.
type Catalog struct {
	Services []*Service
	Monitors []*Monitor

	// Links, Suppliers and Past are links.yaml, suppliers.yaml and past.yaml.
	Links     []*Link
	Suppliers []*Supplier
	Past      []*Past

	bySlug    map[string]*Service
	byAlias   map[string]*Service
	byNamed   map[string]*Named
	byID      map[uint32]*Service
	byMonitor map[uint32]*Monitor
	byDomain  map[string]*Service

	// Fits is fits.yaml.
	Fits *Fits
}

// Service looks a service up by slug.
func (c *Catalog) Service(slug string) *Service { return c.bySlug[slug] }

// Resolve looks a service up by slug, alias or named alias.
func (c *Catalog) Resolve(name string) *Service {
	if s := c.bySlug[name]; s != nil {
		return s
	}

	if n := c.byNamed[name]; n != nil {
		return n.Of
	}

	return c.byAlias[name]
}

// Named looks a named alias up by its slug, or gives nil.
func (c *Catalog) Named(slug string) *Named { return c.byNamed[slug] }

// Asked is the name people ask about a slug by: a named alias's own name
// ("ChatGPT"), otherwise the short name of the service. It is "" for a slug
// the catalog does not know.
func (c *Catalog) Asked(slug string) string {
	if n := c.byNamed[slug]; n != nil {
		return n.Name
	}

	if s := c.Resolve(slug); s != nil {
		return s.ShortName()
	}

	return ""
}

// ServiceByID looks a service up by ID.
func (c *Catalog) ServiceByID(id uint32) *Service { return c.byID[id] }

// Monitor looks a monitor up by ID.
func (c *Catalog) Monitor(id uint32) *Monitor { return c.byMonitor[id] }

// Aliases returns every plain alias and the service it points at. A named
// alias is not among them.
func (c *Catalog) Aliases() map[string]*Service { return c.byAlias }

// Hash is the stable ID of a service or monitor. IDs are derived rather than
// auto-incremented so that a ROLE=probe instance agrees with the main instance
// without sharing a database.
func Hash(parts ...string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.Join(parts, "|")))

	return h.Sum32()
}

// Parse builds a catalog from YAML documents, keyed by file name. kinds is the
// set of registered prober kinds.
func Parse(files map[string][]byte, kinds map[string]bool) (*Catalog, error) {
	names := make([]string, 0, len(files))
	other := map[string][]byte{}

	for n := range files {
		switch base := path.Base(n); base {
		case LinksFile, SuppliersFile, PastFile, FitsFile:
			other[base] = files[n]
		default:
			names = append(names, n)
		}
	}

	sort.Strings(names)

	c := &Catalog{
		bySlug: map[string]*Service{}, byAlias: map[string]*Service{}, byNamed: map[string]*Named{},
		byID: map[uint32]*Service{}, byMonitor: map[uint32]*Monitor{},
	}

	var errs []error

	for _, n := range names {
		var list []*Service
		if err := yaml.Unmarshal(files[n], &list); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", n, err))
			continue
		}

		for _, s := range list {
			if err := c.add(s, kinds); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", n, err))
			}
		}
	}

	// Files are read in name order; services are shown in category order
	// (APIs first), keeping the order inside each file.
	rank := map[Category]int{}
	for i, k := range Categories {
		rank[k] = i
	}

	sort.SliceStable(c.Services, func(i, j int) bool { return rank[c.Services[i].Category] < rank[c.Services[j].Category] })
	setMarks(c.Services)

	c.Monitors = c.Monitors[:0]
	for _, s := range c.Services {
		c.Monitors = append(c.Monitors, s.Monitors...)
	}

	if len(c.Services) == 0 && len(errs) == 0 {
		errs = append(errs, errors.New("catalog is empty"))
	}

	// A provider reference must point at a real service.
	for _, m := range c.Monitors {
		if m.Provider != "" && c.bySlug[m.Provider] == nil {
			errs = append(errs, fmt.Errorf("%s: model %q names unknown provider %q", m.Service, m.Target, m.Provider))
		}
	}

	// Links name services, so they are read once those are known to be good.
	if len(errs) == 0 {
		errs = append(c.addLinks(other), c.addFits(other[FitsFile])...)
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	return c, nil
}

func (c *Catalog) add(s *Service, kinds map[string]bool) error {
	if s.Slug == "" || s.Name == "" {
		return errors.New("service needs a slug and a name")
	}

	if !validSlug(s.Slug) {
		return fmt.Errorf("%s: slug may only contain a-z, 0-9 and '-'", s.Slug)
	}

	if !s.Category.valid() {
		return fmt.Errorf("%s: unknown category %q", s.Slug, s.Category)
	}

	if s.Platform && s.Category != CatCoding && s.Category != CatInfra && s.Category != CatAgents {
		return fmt.Errorf("%s: platform is for a coding, infra or agents service, not %q", s.Slug, s.Category)
	}

	if c.taken(s.Slug) {
		return fmt.Errorf("%s: duplicate slug or alias", s.Slug)
	}

	seen := map[string]bool{s.Slug: true}

	for _, a := range s.Aliases {
		if !validSlug(a) {
			return fmt.Errorf("%s: alias %q may only contain a-z, 0-9 and '-'", s.Slug, a)
		}

		if seen[a] || c.taken(a) {
			return fmt.Errorf("%s: duplicate slug or alias %q", s.Slug, a)
		}

		seen[a] = true
	}

	for _, n := range s.Also {
		if n == nil || n.Slug == "" || n.Name == "" {
			slug := ""
			if n != nil {
				slug = n.Slug
			}

			return fmt.Errorf("%s: named alias %q needs a slug and a name", s.Slug, slug)
		}

		if !validSlug(n.Slug) {
			return fmt.Errorf("%s: named alias %q may only contain a-z, 0-9 and '-'", s.Slug, n.Slug)
		}

		if seen[n.Slug] || c.taken(n.Slug) {
			return fmt.Errorf("%s: duplicate slug or alias %q", s.Slug, n.Slug)
		}

		seen[n.Slug] = true
	}

	s.ID = Hash("service", s.Slug)
	if other := c.byID[s.ID]; other != nil {
		return fmt.Errorf("%s: ID collides with %s", s.Slug, other.Slug)
	}

	if err := s.expand(kinds); err != nil {
		return err
	}

	for _, m := range s.Monitors {
		if other := c.byMonitor[m.ID]; other != nil {
			return fmt.Errorf("%s: monitor %s %q duplicates or collides with %s %q",
				s.Slug, m.Kind, m.Target, other.Service, other.Target)
		}

		c.byMonitor[m.ID] = m
	}

	c.Services = append(c.Services, s)
	c.Monitors = append(c.Monitors, s.Monitors...)
	c.bySlug[s.Slug] = s
	c.byID[s.ID] = s

	for _, a := range s.Aliases {
		c.byAlias[a] = s
	}

	for _, n := range s.Also {
		n.Of = s
		c.byNamed[n.Slug] = n
	}

	return nil
}

func (c *Catalog) taken(name string) bool {
	return c.bySlug[name] != nil || c.byAlias[name] != nil || c.byNamed[name] != nil
}

// expand turns the YAML specs into concrete monitors.
func (s *Service) expand(kinds map[string]bool) error {
	for name, d := range map[string]Duration{
		"liveness": s.Intervals.Liveness, "inference": s.Intervals.Inference, "flagship": s.Intervals.Flagship,
		"official": s.Intervals.Official, "http": s.Intervals.HTTP,
	} {
		if d != 0 && d.D() < MinInterval {
			return fmt.Errorf("%s: %s interval %s is under %s", s.Slug, name, d.D(), MinInterval)
		}
	}

	add := func(m *Monitor) {
		m.ServiceID, m.Service = s.ID, s.Slug
		m.ID = Hash("monitor", s.Slug, m.Kind, m.Mode, m.Target)
		s.Monitors = append(s.Monitors, m)
	}

	if o := s.Official; o != nil {
		if !kinds[KindOfficial] {
			return fmt.Errorf("%s: unknown kind %q", s.Slug, KindOfficial)
		}

		switch o.Format {
		case "statuspage", "incidentio", "instatus", "rss", "rhealth", "betterstack", "awshealth":
		case "gcloud":
			// The same list as gworkspace, read for the whole cloud.
			if strings.Contains(o.URL, "#component=") {
				return fmt.Errorf("%s: a gcloud source is read for the whole cloud; it takes no #component=", s.Slug)
			}
		case "gworkspace":
			// One incident list covers every Workspace product: it is read
			// for the one product named by its id.
			if !strings.Contains(o.URL, "#component=") {
				return fmt.Errorf("%s: a gworkspace source names its product with #component=<product id>", s.Slug)
			}
		default:
			return fmt.Errorf("%s: unknown official format %q", s.Slug, o.Format)
		}

		if err := checkURL(o.URL); err != nil {
			return fmt.Errorf("%s: official url: %w", s.Slug, err)
		}

		if o.Page != "" {
			if err := checkURL(o.Page); err != nil {
				return fmt.Errorf("%s: official page: %w", s.Slug, err)
			}
		}

		for _, name := range o.Components {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("%s: official components: a name is empty", s.Slug)
			}
		}

		// A "#component=" narrows the page to one component already; a list
		// beside it would say the same thing twice, and could disagree.
		if len(o.Components) > 0 && strings.Contains(o.URL, "#component=") {
			return fmt.Errorf("%s: official components and a #component= in the url are two ways to say one thing; use one", s.Slug)
		}

		if len(o.ExcludeComponents) > 0 {
			if o.Format != "statuspage" && o.Format != "incidentio" {
				return fmt.Errorf("%s: exclude_components is for a statuspage or incidentio source", s.Slug)
			}

			if len(o.Components) > 0 || strings.Contains(o.URL, "#component=") {
				return fmt.Errorf("%s: exclude_components is not used with components or #component=", s.Slug)
			}
		}

		if o.Whole {
			if o.Format != "statuspage" && o.Format != "incidentio" && o.Format != "rss" {
				return fmt.Errorf("%s: whole is for a statuspage, incidentio or rss source", s.Slug)
			}

			if len(o.Components) > 0 || strings.Contains(o.URL, "#component=") {
				return fmt.Errorf("%s: a whole platform is not narrowed to a component", s.Slug)
			}
		}

		add(&Monitor{Kind: KindOfficial, Mode: ModeOfficial, Target: o.URL, Name: "Official status page",
			Format: o.Format, Components: o.Components, Excluded: o.ExcludeComponents, PerModel: o.PerModelIncidents, PerRoute: o.PerRouteIncidents, Mixed: o.Mixed(),
			Whole: o.Whole, NoEnds: o.NoEnds, Every: s.Intervals.Official.D(),
			Calls: slices.Concat([]string{s.Name, s.ShortName()}, s.Called, s.Spoken),
			NoAPI: s.Category != CatLLM && s.Category != CatGateway && s.Category != CatInference && !strings.HasSuffix(s.Product, " API")})
	}

	for _, h := range s.HTTP {
		if !kinds[KindHTTP] {
			return fmt.Errorf("%s: unknown kind %q", s.Slug, KindHTTP)
		}

		if err := checkURL(h.URL); err != nil {
			return fmt.Errorf("%s: http url: %w", s.Slug, err)
		}

		name := h.Name
		if name == "" {
			name = h.URL
		}

		add(&Monitor{Kind: KindHTTP, Mode: ModeHTTP, Target: h.URL, Name: name, Expect: h.Expect,
			Every: s.Intervals.HTTP.D()})
	}

	for _, sp := range s.Specs {
		if !kinds[sp.Kind] || sp.Kind == KindOfficial || sp.Kind == KindHTTP {
			return fmt.Errorf("%s: unknown kind %q", s.Slug, sp.Kind)
		}

		if sp.BaseURL != "" {
			if err := checkURL(sp.BaseURL); err != nil {
				return fmt.Errorf("%s: base_url: %w", s.Slug, err)
			}
		}

		switch sp.Auth {
		case "", "bearer", "api-key", "x-api-key", "query":
		default:
			return fmt.Errorf("%s: unknown auth style %q", s.Slug, sp.Auth)
		}

		base := Monitor{Kind: sp.Kind, BaseURL: strings.TrimRight(sp.BaseURL, "/"), BaseEnv: sp.BaseEnv,
			KeyEnv: sp.KeyEnv, Auth: sp.Auth, RegionEnv: sp.Region}

		if sp.Liveness == nil || *sp.Liveness {
			live := base
			live.Mode, live.Target, live.Name, live.Every = ModeLiveness, "models", "API liveness", s.Intervals.Liveness.D()
			add(&live)
		}

		for _, md := range sp.Models {
			if md.ID == "" {
				return fmt.Errorf("%s: a model needs an id", s.Slug)
			}

			inf := base
			inf.Mode, inf.Target, inf.Name, inf.Provider = ModeInference, md.ID, md.Name, md.Provider

			if md.MaxTokens < 0 || md.MaxTokens > 512 {
				return fmt.Errorf("%s: model %q: max_tokens must be between 1 and 512", s.Slug, md.ID)
			}

			if md.Thinking != "" && (sp.Kind != "llm.anthropic" || (md.Thinking != "disabled" && md.Thinking != "between_tools")) {
				return fmt.Errorf("%s: model %q: thinking must be \"disabled\" or \"between_tools\", on an llm.anthropic model", s.Slug, md.ID)
			}

			inf.MaxTokens, inf.Thinking = md.MaxTokens, md.Thinking

			if inf.Name == "" {
				inf.Name = md.ID
			}

			switch md.Tier {
			case "", TierCheap:
				inf.Tier, inf.Every = TierCheap, s.Intervals.Inference.D()
			case TierStandard:
				inf.Tier, inf.Every = TierStandard, s.Intervals.Inference.D()
			case TierFlagship:
				inf.Tier, inf.Every = TierFlagship, s.Intervals.Flagship.D()
			default:
				return fmt.Errorf("%s: model %q has unknown tier %q", s.Slug, md.ID, md.Tier)
			}

			if md.Every != 0 {
				if md.Every.D() < MinInterval {
					return fmt.Errorf("%s: model %q: every %s is under %s", s.Slug, md.ID, md.Every.D(), MinInterval)
				}

				inf.Every = md.Every.D()
			}

			add(&inf)
		}
	}

	return nil
}

func validSlug(s string) bool {
	if s == "" || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}

	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}

	return true
}

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("bad URL %q", raw)
	}

	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("bad URL %q", raw)
	}

	return nil
}
