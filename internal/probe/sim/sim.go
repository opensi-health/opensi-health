// Package sim generates believable probe results without touching the
// network. It exists so that `make dev` shows a complete site with no API
// keys, and so that the seed command can lay down a month of history. The
// output is a pure function of (monitor, time, region): running it twice
// gives the same history, and the live simulator continues the seeded past
// without a seam.
//
// Simulated data is always labelled "Sample data" on the pages.
package sim

import (
	"math"
	"math/rand/v2"
	"os"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// Episode kinds.
const (
	kindLatency = iota
	kindErrors
	kindOutage
)

// Episode is one stretch of simulated trouble for a service.
type Episode struct {
	Start, End time.Time
	Kind       int
	FailProb   float64
	LatencyX   float64
	// FlagshipOnly leaves the cheap models healthy, which is what a partial
	// outage looks like.
	FlagshipOnly bool
	// Ack is how long after Start the simulated official page admits the
	// problem; zero means it never does.
	Ack time.Duration
}

func (e *Episode) active(t time.Time) bool {
	return e != nil && !t.Before(e.Start) && t.Before(e.End)
}

// Sim is the generator.
type Sim struct {
	// Catalog returns the current catalog.
	Catalog func() *catalog.Catalog
	Getenv  func(string) string
	// Extra regions to emit inference results for, besides the caller's own.
	RegionList []string
	// Force names a service that gets an episode starting at ForceFrom. It
	// makes an open incident reproducible for a demo or a test.
	Force     string
	ForceFrom time.Time
	// Cause is "service:upstream": from ForceFrom the service has an
	// incident whose status page names the upstream as its cause.
	Cause string
	// DeadKey names a service whose key is refused from DeadFrom on: its
	// model list still answers and every model call is HTTP 402, which is
	// what a key without credit looks like. Unset, both come from the
	// environment: SIMULATE_DEAD_KEY_OF=<slug>, dead for the DeadKeySpan before
	// the process started, so that `opensi seed` and the server agree.
	DeadKey  string
	DeadFrom time.Time
}

// namedCause is the upstream the service's forced incident names, or "".
func (s *Sim) namedCause(slug string) string {
	service, upstream, _ := strings.Cut(s.Cause, ":")
	if service != slug {
		return ""
	}

	return upstream
}

// DeadKeyEnv is the switch the smoke test sets for one service.
const DeadKeyEnv = "SIMULATE_DEAD_KEY_OF"

// DeadKeySpan is how long before the start of the process the key staged by
// DeadKeyEnv ran dry: long enough to be settled, short enough that the
// service still has a day of history from before.
const DeadKeySpan = 6 * time.Hour

var started = time.Now()

// dead reports whether a model call of a service at t is on the dead key.
func (s *Sim) dead(slug string, t time.Time) bool {
	key, from := s.DeadKey, s.DeadFrom
	if key == "" {
		key, from = os.Getenv(DeadKeyEnv), started.Add(-DeadKeySpan)
	}

	return key != "" && key == slug && !t.Before(from)
}

// Covers reports whether a monitor is simulated. With simulation on, a
// monitor with a real key still makes real calls; everything that could not
// run without a key or a network is generated.
func (s *Sim) Covers(m *catalog.Monitor) bool {
	if m.Mode == catalog.ModeOfficial || m.Mode == catalog.ModeHTTP {
		return true
	}

	if !m.NeedsKey() {
		return true
	}

	return !m.Keyed(s.Getenv)
}

// Regions lists the regions inference results are emitted for.
func (s *Sim) Regions() []string { return s.RegionList }

func rng(parts ...uint64) *rand.Rand {
	var a, b uint64 = 0x9E3779B97F4A7C15, 0xD1B54A32D192ED03

	for _, p := range parts {
		a = (a ^ p) * 0xBF58476D1CE4E5B9
		b = (b + p) * 0x94D049BB133111EB
		a ^= a >> 29
		b ^= b >> 31
	}

	return rand.New(rand.NewPCG(a, b))
}

// Typical p95 first-token latency by service, in milliseconds, for the
// names people will look at first. Everything else gets a stable value
// derived from its slug.
var baseTTFT = map[string]float64{
	"groq": 105, "cerebras": 95, "mistral": 230, "gemini-api": 255, "gemini": 255, "openai": 330,
	"anthropic": 360, "xai": 400, "bedrock": 460, "aws-bedrock": 460, "deepseek": 520, "azure-openai": 390,
	"together": 280, "fireworks": 240, "openrouter": 420, "perplexity-api": 610, "cohere": 340,
}

func base(slug string) float64 {
	if v, ok := baseTTFT[slug]; ok {
		return v
	}

	return 220 + float64(catalog.Hash("ttft", slug)%480)
}

func regionFactor(region string) float64 {
	switch region {
	case "fra":
		return 0.84
	case "iad":
		return 0.76
	case "sin":
		return 0.93
	}

	return 1
}

// Episode returns the episode a service is in at t, or nil. At most one
// episode starts per service per day, and none crosses midnight.
func (s *Sim) Episode(svc *catalog.Service, t time.Time) *Episode {
	named := s.namedCause(svc.Slug) != ""
	if (named || s.Force != "" && svc.Slug == s.Force) && !s.ForceFrom.IsZero() {
		e := &Episode{
			Start: s.ForceFrom, End: s.ForceFrom.Add(40 * time.Minute), Kind: kindErrors,
			FailProb: 0.42, LatencyX: 1.4, FlagshipOnly: true, Ack: 9 * time.Minute,
		}
		// A page that names a cause says so soon.
		if named {
			e.Ack = time.Minute
		}

		if e.active(t) || (t.After(e.Start) && t.Before(e.End.Add(10*time.Minute))) {
			return e
		}
	}

	day := t.UTC().Truncate(24 * time.Hour)
	r := rng(uint64(svc.ID), uint64(day.Unix()))

	chance := 0.045
	if svc.Category != catalog.CatLLM && svc.Category != catalog.CatGateway && svc.Category != catalog.CatInference {
		chance = 0.03
	}

	if r.Float64() >= chance {
		return nil
	}

	start := day.Add(time.Duration(60+r.IntN(1240)) * time.Minute)
	e := &Episode{Start: start, End: start.Add(time.Duration(14+r.IntN(38)) * time.Minute), LatencyX: 1}

	// A service staged with a refused key has no other trouble: which day has
	// an episode is chance, and the page of the key would show it instead.
	if s.dead(svc.Slug, e.End.Add(10*time.Minute)) {
		return nil
	}

	switch k := r.Float64(); {
	case k < 0.40:
		e.Kind, e.LatencyX, e.FailProb = kindLatency, 2.6+r.Float64()*1.6, 0.03
	case k < 0.78:
		e.Kind, e.FailProb, e.LatencyX = kindErrors, 0.28+r.Float64()*0.2, 1.5
		e.FlagshipOnly = r.Float64() < 0.6
	default:
		e.Kind, e.FailProb, e.LatencyX = kindOutage, 0.75+r.Float64()*0.2, 1.8
	}

	// Most vendors acknowledge an incident some minutes late; a few never do.
	if r.Float64() < 0.72 {
		e.Ack = time.Duration(6+r.IntN(11)) * time.Minute
	}

	hasAPI := false

	for _, m := range svc.Monitors {
		if m.Mode == catalog.ModeInference {
			hasAPI = true
		}
	}

	// For a service we only know through its status page, the page is the
	// episode: it has to say something or nothing happened.
	if !hasAPI {
		e.Ack = time.Duration(1+r.IntN(4)) * time.Minute
	}

	return e
}

func (s *Sim) service(m *catalog.Monitor) (own, provider *catalog.Service) {
	c := s.Catalog()
	own = c.ServiceByID(m.ServiceID)

	if m.Provider != "" {
		provider = c.Service(m.Provider)
	}

	return own, provider
}

// Probe generates the result of one check at one time from one region.
func (s *Sim) Probe(m *catalog.Monitor, at time.Time, region string) probe.Result {
	own, provider := s.service(m)
	res := probe.Result{MonitorID: m.ID, At: at, Region: region, Class: probe.OK, HTTP: 200}

	if own == nil {
		return res
	}

	r := rng(uint64(m.ID), uint64(at.Unix()/10), uint64(catalog.Hash(region)))

	ep := s.Episode(own, at)
	if !ep.active(at) {
		ep = nil
	}

	judged := own

	if provider != nil {
		judged = provider

		if pe := s.Episode(provider, at); pe.active(at) {
			ep = pe
		}
	}

	switch m.Mode {
	case catalog.ModeOfficial:
		res.Total = time.Duration(120+r.IntN(260)) * time.Millisecond
		res.Official = s.official(own, at)

		return res

	case catalog.ModeLiveness, catalog.ModeHTTP:
		res.Total = time.Duration(70+r.IntN(160)) * time.Millisecond

		if ep != nil && ep.Kind == kindOutage && !ep.FlagshipOnly && r.Float64() < 0.8 {
			res.Class, res.HTTP = probe.ServerError, 503
		}

		return res
	}

	// Inference.
	if s.dead(own.Slug, at) {
		res.Class, res.HTTP = probe.AuthError, 402
		res.Total = time.Duration(40+r.IntN(110)) * time.Millisecond

		return res
	}

	hit := ep != nil && (!ep.FlagshipOnly || m.Tier == catalog.TierFlagship)

	fail := 0.0006
	if hit {
		fail = ep.FailProb
	}

	if r.Float64() < fail {
		if r.Float64() < 0.15 {
			res.Class, res.HTTP, res.Total = probe.Timeout, 0, probe.ProbeTimeout
		} else {
			res.Class, res.HTTP = probe.ServerError, 529
			res.Total = time.Duration(200+r.IntN(900)) * time.Millisecond
		}

		return res
	}

	ms := base(judged.Slug) * regionFactor(region)

	if m.Tier == catalog.TierFlagship {
		ms *= 1.55
	}

	if provider != nil {
		ms = ms*1.12 + 45 // the gateway hop
	}

	// A daily rhythm plus noise with a longer right tail, the way latency
	// really behaves.
	hour := float64(at.UTC().Hour()) + float64(at.UTC().Minute())/60
	ms *= 1 + 0.07*math.Sin((hour-14)/24*2*math.Pi)
	ms *= 0.82 + r.Float64()*0.22

	if r.Float64() < 0.05 {
		ms *= 1.25 + r.Float64()*0.5
	}

	if hit {
		ms *= ep.LatencyX
	}

	res.TTFT = time.Duration(ms * float64(time.Millisecond))
	res.Total = res.TTFT + time.Duration(60+r.IntN(160))*time.Millisecond
	res.TokensIn, res.TokensOut = probe.PromptTokens, 2

	return res
}

func (s *Sim) official(svc *catalog.Service, at time.Time) *probe.OfficialState {
	// As the reader does: a feed that never says when an incident ends gives no
	// status.
	if svc.Official != nil && svc.Official.NoEnds {
		return &probe.OfficialState{State: probe.OfficialUnknown}
	}

	st := &probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}

	// The page lags: it keeps saying there is a problem for a few minutes
	// after the service has recovered.
	ep := s.Episode(svc, at)
	if ep == nil {
		ep = s.Episode(svc, at.Add(-6*time.Minute))
	}

	if ep == nil || ep.Ack == 0 {
		return st
	}

	ack := ep.Start.Add(ep.Ack)
	if at.Before(ack) || !at.Before(ep.End.Add(6*time.Minute)) {
		return st
	}

	st.IncidentStarted = ack

	switch ep.Kind {
	case kindLatency:
		st.State, st.Description, st.IncidentTitle = probe.OfficialDegraded, "Degraded Performance", "Increased latency"
	case kindErrors:
		st.State, st.Description, st.IncidentTitle = probe.OfficialPartial, "Partial System Outage", "Elevated error rates"
	default:
		st.State, st.Description, st.IncidentTitle = probe.OfficialMajor, "Major System Outage", "Service unavailable"
	}

	if names := s.Catalog().CalledNames(s.namedCause(svc.Slug)); len(names) > 0 {
		st.Said = probe.Words{Title: st.IncidentTitle, Started: ack, Updates: []probe.Said{
			{At: ack, Text: "This is due to an ongoing " + names[0] + " outage."},
		}}.Pack()
	}

	return st
}

// Reports is how many user problem reports a service gets in the 5-minute
// bucket starting at t: a trickle normally, a flood during an episode.
func (s *Sim) Reports(svc *catalog.Service, t time.Time) uint32 {
	r := rng(uint64(svc.ID), uint64(t.Unix()/300), 7)

	// Popular consumer apps get more background noise than APIs.
	rate := 0.04
	if svc.Category.App() {
		rate = 0.12
	}

	n := uint32(0)

	for range 3 {
		if r.Float64() < rate {
			n++
		}
	}

	if ep := s.Episode(svc, t); ep.active(t) {
		mult := map[int]uint32{kindLatency: 5, kindErrors: 11, kindOutage: 22}[ep.Kind]
		// Reports build up over the first ten minutes.
		ramp := math.Min(1, t.Sub(ep.Start).Minutes()/10+0.2)
		n += uint32(float64(mult+uint32(r.IntN(6))) * ramp)
	}

	return n
}
