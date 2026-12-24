// Package probe defines what a check is and what it returns. Each kind lives
// in internal/probe/kinds and registers itself in init().
package probe

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// ErrClass is the outcome of one probe.
type ErrClass uint8

const (
	OK ErrClass = iota
	Timeout
	RateLimited
	ServerError
	AuthError
	BadResponse
	Network
	// Inconclusive: the provider answered, but the probe itself could not be
	// judged: it refused our request as malformed (a 4xx that is not about the
	// key), or the model produced no visible text inside our token limit.
	Inconclusive
)

var classNames = [...]string{"ok", "timeout", "rate_limited", "server_error", "auth_error", "bad_response", "network", "inconclusive"}

func (c ErrClass) String() string {
	if int(c) < len(classNames) {
		return classNames[c]
	}

	return fmt.Sprintf("class(%d)", uint8(c))
}

// Ours reports whether the failure is on our side of the call (our key or
// account was refused: 401, 402, 403; we were rate limited: 429; or the probe
// was inconclusive). Such results say
// nothing about the provider and are left out of success rates.
func (c ErrClass) Ours() bool { return c == RateLimited || c == AuthError || c == Inconclusive }

// Official page states, mapped from whatever the vendor's page calls them.
const (
	OfficialOperational = "operational"
	OfficialDegraded    = "degraded"
	OfficialPartial     = "partial_outage"
	OfficialMajor       = "major_outage"
	OfficialMaintenance = "maintenance"
	OfficialUnknown     = "unknown"
)

// The vendor's marks of OfficialState.IncidentImpact.
const (
	ImpactMinor  = "minor"
	ImpactHigher = "higher"
)

// OfficialState is what a vendor status page says right now.
type OfficialState struct {
	State           string    // one of the Official* constants
	Description     string    // the page's own headline, e.g. "All Systems Operational"
	IncidentTitle   string    // title of the most recent unresolved incident, if any
	IncidentStarted time.Time // when the vendor says that incident began; zero if none
	// IncidentModel is the model the incident is about, for a provider that
	// files an incident per model (catalog per_model_incidents), taken from
	// its title. Empty when the title names no one model.
	IncidentModel string
	// IncidentImpact is the vendor's own mark of how bad the incidents it
	// holds open are: ImpactMinor when every one is marked at its lowest,
	// ImpactHigher when one is marked above that, and empty when the format
	// or the page gives no mark.
	IncidentImpact string
	// IncidentParts is the parts of the page those incidents name, in the
	// page's own words, one to a line. Empty when they name none.
	IncidentParts string

	// Other is the latest unresolved incident on a product of the page that
	// is not this service: it names components and none is on the catalog's
	// allow-list. It never sets State. Its title is empty when there is none;
	// OtherState is its impact, one of the Official* constants.
	OtherTitle   string
	OtherStarted time.Time
	OtherState   string

	// The long-running regional events the page holds open (see the official
	// package): they never set State, IncidentTitle or IncidentStarted.
	// LongNotices is each of them, packed (PackNotices), with its own title,
	// start and region. LongTitle and LongStarted are of the oldest, so that
	// the title and the start are one event's; LongRegions says in words
	// where they all are ("Bahrain and UAE"), and LongState is their impact,
	// one of the Official* constants. All empty when there is none.
	LongTitle   string
	LongRegions string
	LongStarted time.Time
	LongState   string
	LongNotices string

	// Said is what the page wrote about the incident named above, and
	// ClosedSaid what it wrote about the one it closed last: a Words packed
	// into a string (see UnpackWords), so that the state stays comparable.
	Said       string
	ClosedSaid string

	// Listed is set when the page was read in a format that lists its open
	// incidents. Notices is then all of them that count for the service,
	// packed (see UnpackNotices), OtherNotices those of the page's other
	// products, and Ended those the page says are over.
	Listed       bool
	Notices      string
	OtherNotices string
	Ended        string
	// Headline is the page's own words for how it is as a whole, when it says
	// there is a problem; "" when the page has none of its own.
	Headline string

	// Unmonitored is set when the page was read and its owner monitors none
	// of the parts it lists: State is then OfficialUnknown.
	Unmonitored bool

	// Restored is set on a state rebuilt at boot from what was stored. It
	// says nothing of other products or of long-running events: only a page
	// read now does.
	Restored bool

	// What the page says about the incident it closed last: its title and
	// when the page's own list says it began and ended. Set on the readings
	// that follow a close, and zero otherwise.
	ResolvedTitle   string
	ResolvedStarted time.Time
	ResolvedAt      time.Time
	// The window of impact the provider stated in its resolved or postmortem
	// update ("between 00:26 and 00:48 UTC"), when it stated one that can be
	// true of the incident. Zero otherwise.
	ResolvedImpactStart time.Time
	ResolvedImpactEnd   time.Time
}

// Result is one probe outcome.
type Result struct {
	MonitorID uint32
	At        time.Time
	Region    string
	Class     ErrClass
	TTFT      time.Duration // zero for non-streaming kinds
	Total     time.Duration
	HTTP      uint16
	Official  *OfficialState
	// TokensIn and TokensOut are what the provider says the call used, or the
	// most it can have used where it did not say. USD is the price it named,
	// 0 where it named none. Only the spend guard reads them: see usage.go.
	TokensIn, TokensOut int
	USD                 float64
}

// Prober runs one kind of check.
type Prober interface {
	Kind() string
	Probe(ctx context.Context, m *catalog.Monitor) Result
}

// Deps is what a prober is built from.
type Deps struct {
	Client *Client
	Getenv func(string) string
	Now    func() time.Time
}

// Factory builds a prober.
type Factory func(Deps) Prober

var (
	regMu    sync.RWMutex
	registry = map[string]Factory{}
)

// Register adds a kind. It is called from init() of each kind package.
func Register(kind string, f Factory) {
	regMu.Lock()
	defer regMu.Unlock()

	if _, dup := registry[kind]; dup {
		panic("probe: kind registered twice: " + kind)
	}

	registry[kind] = f
}

// Kinds returns the registered kinds as a set, for catalog validation.
func Kinds() map[string]bool {
	regMu.RLock()
	defer regMu.RUnlock()

	out := make(map[string]bool, len(registry))
	for k := range registry {
		out[k] = true
	}

	return out
}

// KindNames returns the registered kinds, sorted.
func KindNames() []string {
	var out []string
	for k := range Kinds() {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

// Build instantiates every registered prober.
func Build(d Deps) map[string]Prober {
	regMu.RLock()
	defer regMu.RUnlock()

	out := make(map[string]Prober, len(registry))
	for k, f := range registry {
		out[k] = f(d)
	}

	return out
}

// Rules every kind follows.
const (
	// ProbeTimeout bounds one probe end to end. There are no retries.
	ProbeTimeout = 30 * time.Second
	// MaxTokens is how many output tokens an inference probe asks for.
	MaxTokens = 5
	// Prompt is the inference prompt; a probe passes only if the reply
	// contains Expect.
	Prompt = "Reply with exactly: OK"
	Expect = "OK"
	// PerHost is the most requests in flight to one host.
	PerHost = 2
	// PromptTokens is the rough input size of Prompt, for spend estimates.
	PromptTokens = 12
)

// TokenLimit is how many output tokens an inference probe of m may ask for:
// MaxTokens unless the catalog raises it for a model that reasons first.
func TokenLimit(m *catalog.Monitor) int {
	if m.MaxTokens > 0 {
		return m.MaxTokens
	}

	return MaxTokens
}

// Reread gives the class a stored or relayed result has by today's rules. A
// row keeps the class it was written with, and the rules have changed: a 402
// was once stored as inconclusive (or, from a liveness check, as a bad
// response). The HTTP status stored next to the class settles it, so no row
// has to be rewritten.
func Reread(c ErrClass, status uint16) ErrClass {
	if c != Inconclusive && c != BadResponse {
		return c
	}

	if now := ClassifyStatus(int(status)); now == AuthError || now == RateLimited {
		return now
	}

	return c
}
