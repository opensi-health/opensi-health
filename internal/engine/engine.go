package engine

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/cause"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// Options wire the engine to the rest of the program. Every func may be nil.
type Options struct {
	Config    *config.Holder
	History   *History
	Crowd     *Crowd
	Incidents *incident.Manager
	Region    string
	Getenv    func(string) string
	// Simulated reports whether a monitor's results are generated.
	Simulated func(*catalog.Monitor) bool
	// Heartbeat returns the time of the scheduler's last dispatch.
	Heartbeat func() time.Time
	// OnTrigger is told about events that should start an adaptive burst.
	OnTrigger func(service uint32, trigger string, at time.Time)
	// OnIncident receives every incident event, after the engine recorded it.
	OnIncident func(incident.Event)
	// Every returns the interval a monitor runs at right now, after bursts,
	// the cost guard and the refusal back-off. Nil means the configured one.
	// It is called with the engine locked and must not call back into it.
	Every func(*catalog.Monitor) time.Duration
}

type officialSeen struct {
	state probe.OfficialState
	at    time.Time
}

// Engine holds the live state.
type Engine struct {
	o Options

	// stepping is held while a step applies its readings to the incidents.
	stepping sync.Mutex
	causes   *cause.Matcher // the cause rule for causesOf's names
	causesOf *catalog.Catalog

	// heard is what the cause rule says of the texts this step reads, and
	// heardLast of those the last one read.
	heard, heardLast map[heardKey]heard

	mu        sync.Mutex
	rings     map[uint32][]probe.Result
	conn      []connEvent          // recent calls, for telling our own outage from theirs
	fails     map[uint32][]Failure // failed checks of the last day, by service
	baseline  map[uint32]time.Duration
	streak    map[uint32]int
	streakAt  map[uint32]time.Time
	official  map[uint32]officialSeen // by service ID
	refused   map[uint32]*refusal     // monitors whose key is being refused
	seen      map[uint32]time.Time    // newest result per service
	since     map[uint32]time.Time    // first reading per service
	proven    map[uint32]time.Time    // by monitor ID, see provenBy
	observed  map[uint32]time.Time    // newest result already counted by Step
	records   *vendor.Book            // see KeepRecords
	incidents []*incident.Incident    // newest first
	drift     map[uint32]DriftScore
	slow      map[uint32]Trend // per monitor
	slowSvc   map[uint32]Trend // per service
	slowAt    time.Time
	lastStep  time.Time

	// The record of the time without a reading (unread.go); nil until
	// LoadUnread.
	unread      map[uint32][]incident.Period
	unreadSince time.Time
	unreadAt    time.Time
	unreadDirty map[uint32]time.Time // changed records, and from when
	unreadNew   bool                 // the start of the record is not stored yet

	// reads and all are room for the moments of a day's readings, of one
	// service and of all, used again for each.
	reads, all []time.Time

	snap atomic.Pointer[Snapshot]
}

// New builds an engine.
func New(o Options) *Engine {
	if o.History == nil {
		o.History = NewHistory()
	}

	if o.Crowd == nil {
		o.Crowd = NewCrowd()
	}

	if o.Incidents == nil {
		o.Incidents = incident.NewManager()
	}

	if o.Getenv == nil {
		o.Getenv = func(string) string { return "" }
	}

	if o.Simulated == nil {
		o.Simulated = func(*catalog.Monitor) bool { return false }
	}

	return &Engine{
		o: o, rings: map[uint32][]probe.Result{}, baseline: map[uint32]time.Duration{}, fails: map[uint32][]Failure{},
		streak: map[uint32]int{}, streakAt: map[uint32]time.Time{}, official: map[uint32]officialSeen{},
		seen: map[uint32]time.Time{}, since: map[uint32]time.Time{}, proven: map[uint32]time.Time{}, observed: map[uint32]time.Time{}, drift: map[uint32]DriftScore{}, refused: map[uint32]*refusal{},
	}
}

// History returns the rollup store the engine reads.
func (e *Engine) History() *History { return e.o.History }

// Crowd returns the report counter.
func (e *Engine) Crowd() *Crowd { return e.o.Crowd }

// Snapshot returns the current snapshot. It is never nil after the first Build.
func (e *Engine) Snapshot() *Snapshot { return e.snap.Load() }

// SetBaselines installs the 7-day p95 TTFT per monitor.
func (e *Engine) SetBaselines(b map[uint32]time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.baseline = b
}

// SetDrift installs the latest drift scores per monitor.
func (e *Engine) SetDrift(d map[uint32]DriftScore) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.drift = d
}

// LoadIncidents installs stored incidents at boot and re-opens the open ones.
// History is loaded before it. It returns the incidents it had to put right
// (see markAlreadyOpen and incident.Relabel), for the caller to save.
func (e *Engine) LoadIncidents(list []incident.Incident) []incident.Incident {
	e.mu.Lock()
	defer e.mu.Unlock()

	clear(e.since)
	clear(e.proven)

	list = slices.DeleteFunc(slices.Clone(list), e.Unreadable)
	changed := e.markAlreadyOpen(list)

	for _, i := range e.rewindow(list) {
		if !slices.ContainsFunc(changed, func(x incident.Incident) bool { return x.ID == list[i].ID }) {
			changed = append(changed, list[i])
		}
	}

	for i := range list {
		relabelled := incident.Relabel(&list[i])
		// An rhealth page names no incident. A title stored for one is made
		// of the names of its parts, which the words alone do not show.
		if s := e.o.Config.Get().Catalog.ServiceByID(list[i].ServiceID); s != nil && s.Official != nil && s.Official.Format == "rhealth" {
			relabelled = incident.Unname(&list[i]) || relabelled
		}

		if relabelled && !slices.ContainsFunc(changed, func(x incident.Incident) bool { return x.ID == list[i].ID }) {
			changed = append(changed, list[i])
		}
	}

	e.incidents = e.incidents[:0]

	for i := range list {
		inc := list[i]
		e.incidents = append(e.incidents, &inc)
	}

	sort.SliceStable(e.incidents, func(i, j int) bool { return e.incidents[i].CountStart().After(e.incidents[j].CountStart()) })
	e.o.Incidents.Restore(list)
	e.slowAt = time.Time{}

	return changed
}

// Unreadable reports whether a stored incident is one we would not open
// today, and so is not shown: read from a feed that never says when an
// incident ends, or titled by the page as a test. Everything that reads
// stored incidents leaves these out; their rows stay as they are, so that no
// end is made up for them.
func (e *Engine) Unreadable(inc incident.Incident) bool {
	if !inc.FromOfficial() {
		return false
	}

	s := e.o.Config.Get().Catalog.ServiceByID(inc.ServiceID)

	return s != nil && s.Official != nil && s.Official.NoEnds || probe.TestTitle(inc.Detail.OfficialTitle)
}

// Invalidate forces the slow parts of the view to be rebuilt on the next Build.
func (e *Engine) Invalidate() {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.slowAt = time.Time{}
}

// Ingest takes one probe result.
func (e *Engine) Ingest(r probe.Result) {
	b := e.o.Config.Get()

	m := b.Catalog.Monitor(r.MonitorID)
	if m == nil {
		return // the monitor was removed by a reload while the probe ran
	}

	// A result keeps the class it was stored or relayed with; read it by
	// today's rules.
	r.Class = probe.Reread(r.Class, r.HTTP)

	var trigger string

	e.mu.Lock()

	e.judge(m.ID, r)

	ring := append(e.rings[r.MonitorID], r)

	cut := r.At.Add(-RingSpan)
	i := 0

	for i < len(ring) && ring[i].At.Before(cut) {
		i++
	}

	e.rings[r.MonitorID] = ring[i:]
	e.note(m.ServiceID, r)
	e.fail(b.Catalog, m, r)

	if r.At.After(e.seen[m.ServiceID]) {
		e.seen[m.ServiceID] = r.At
	}

	if r.Official != nil {
		e.official[m.ServiceID] = officialSeen{state: *r.Official, at: r.At}

		if OfficialStatus(r.Official.State).Bad() {
			trigger = config.TriggerOfficial
		}
	}

	// A burst is for a failure that a closer look can confirm. A call on a
	// refused key cannot be confirmed either way. Neither can a failed fetch
	// of a website: a burst speeds up the model calls, not that check.
	if r.Class != probe.OK && !r.Class.Ours() && !(unreachable(r.Class) && e.refusedAt(m.ID, r.At)) {
		switch m.Mode {
		case catalog.ModeLiveness:
			trigger = config.TriggerLiveness
		case catalog.ModeInference:
			trigger = config.TriggerInference
		}
	}

	// So is a slow answer: one alone is no slowdown.
	if r.Class == probe.OK && m.Mode == catalog.ModeInference && slow(r.TTFT, e.baseline[m.ID]) {
		trigger = config.TriggerInference
	}

	e.mu.Unlock()

	if trigger != "" && e.o.OnTrigger != nil {
		// A failure seen through a gateway is evidence about the provider
		// too, so both get the closer look.
		e.o.OnTrigger(m.ServiceID, trigger, r.At)

		if m.Provider != "" {
			if p := b.Catalog.Service(m.Provider); p != nil {
				e.o.OnTrigger(p.ID, trigger, r.At)
			}
		}
	}
}

// Report counts one user problem report and starts a burst on a spike.
func (e *Engine) Report(service uint32, now time.Time) {
	e.o.Crowd.Add(service, 1, now)

	if e.o.OnTrigger != nil && e.o.Crowd.View(service, now).Spike {
		e.o.OnTrigger(service, config.TriggerCrowd, now)
	}
}

// Unreport takes back one report counted at time at.
func (e *Engine) Unreport(service uint32, at time.Time) { e.o.Crowd.Remove(service, at) }

// monitorEval is the live judgement of one monitor.
type monitorEval struct {
	m      *catalog.Monitor
	w      Window
	status status.Status
	keyed  bool
	sim    bool
}

// eval must be called with e.mu held.
func (e *Engine) eval(m *catalog.Monitor, now time.Time) monitorEval {
	ev := monitorEval{m: m, sim: e.o.Simulated(m)}
	ev.keyed = ev.sim || m.Keyed(e.o.Getenv)

	ring := e.rings[m.ID]
	from := now.Add(-WindowSpan)

	if m.Mode == catalog.ModeOfficial {
		// The official monitor carries the vendor's state, not a success
		// rate of our own.
		ev.w = Compute(ring, from)

		return ev
	}

	ev.w = Compute(ring, from)

	// A monitor probed less often than the window is long would flicker to
	// "no data" between probes; widen the window to cover its interval.
	// The interval is the one in effect: a monitor that the cost guard or the
	// refusal back-off has slowed down keeps its result that much longer.
	if ev.w.N == 0 && ev.w.Ours == 0 {
		if every := e.every(m); every >= WindowSpan {
			ev.w = Compute(ring, now.Add(-every-2*time.Minute))
		}
	}

	ev.w = e.lookBack(m, ring, ev.w, now)

	in := RuleInput{Window: ev.w, Baseline: e.baseline[m.ID], Streak: e.streak[m.ID], LivenessOnly: m.Mode != catalog.ModeInference}

	// With several regions reporting, a major outage has to be confirmed by
	// two of them, and one region failing alone is a partial outage.
	if regions, failing := regionSplit(ring, from); regions >= 2 && ev.w.Success < PartialSuccess {
		if failing < 2 {
			in.Streak = 0
		}
	}

	ev.status = Rule(in)

	return ev
}

// lookBack widens a window that holds one bad or slow call to the regular call
// before it. With a call every 5 minutes the window never holds two, and where
// no closer look can be paid for, an outage would read as one miss after
// another and never as a problem. e.mu held.
func (e *Engine) lookBack(m *catalog.Monitor, ring []probe.Result, w Window, now time.Time) Window {
	if m.Mode != catalog.ModeInference || !lone(w, e.baseline[m.ID]) {
		return w
	}

	every := e.every(m)
	if every < WindowSpan {
		return w
	}

	return Compute(ring, w.Latest.Add(-every-2*time.Minute))
}

func regionSplit(ring []probe.Result, from time.Time) (regions, failing int) {
	type acc struct{ n, ok int }

	by := map[string]*acc{}

	for i := range ring {
		r := &ring[i]
		if r.At.Before(from) || r.Class.Ours() {
			continue
		}

		a := by[r.Region]
		if a == nil {
			a = &acc{}
			by[r.Region] = a
		}

		a.n++

		if r.Class == probe.OK {
			a.ok++
		}
	}

	for _, a := range by {
		regions++

		if float64(a.ok)/float64(a.n) < PartialSuccess {
			failing++
		}
	}

	return regions, failing
}

// serviceEval is the live judgement of one service.
type serviceEval struct {
	measured   status.Status
	via        string
	official   status.Status
	offSeen    officialSeen
	hasOff     bool
	headline   status.Status
	source     string
	evals      map[uint32]monitorEval
	primary    []monitorEval
	affected   []string
	healthy    []string
	minSuccess float64
	worst      float64 // the lowest of a window with MinFailures failures, 1 without one
	hasSuccess bool
	last       time.Time
	own        time.Time // the newest result measured stands on
	p95        time.Duration
	live       int
	sample     bool
	serverDown bool // the check of the API server fails
	// endpointOnly: the service has models we call, every one of them is
	// being refused, and the status comes from its endpoint checks alone.
	endpointOnly bool
	// site is what the checks of its public website found, for a service
	// with no result of a call or an endpoint check. It is a note on the
	// service's own page and never a part of measured.
	site status.Status
}

// viaMonitors lists the monitors of other services that reach this provider
// through a gateway.
func viaMonitors(c *catalog.Catalog, slug string) []*catalog.Monitor {
	var out []*catalog.Monitor

	for _, m := range c.Monitors {
		if m.Provider == slug && m.Service != slug {
			out = append(out, m)
		}
	}

	return out
}

// evalService must be called with e.mu held.
func (e *Engine) evalService(c *catalog.Catalog, s *catalog.Service, now time.Time) serviceEval {
	se := serviceEval{evals: map[uint32]monitorEval{}, minSuccess: 1, worst: 1}

	var (
		inference, basic []monitorEval
		site             []status.Status
		liveness         = status.NoData
		reached          time.Time // the newest liveness result that says something
	)

	refused := 0

	for _, m := range s.Monitors {
		ev := e.eval(m, now)
		se.evals[m.ID] = ev

		if ev.w.Latest.After(se.last) {
			se.last = ev.w.Latest
		}

		switch m.Mode {
		case catalog.ModeInference:
			if e.silent(m) {
				refused++
			}

			if ev.status != status.NoData {
				inference = append(inference, ev)
			}
		case catalog.ModeLiveness:
			liveness = status.Worst(liveness, ev.status)

			if ev.status != status.NoData {
				basic = append(basic, ev)

				if ev.w.Latest.After(reached) {
					reached = ev.w.Latest
				}
			}
		case catalog.ModeHTTP:
			// A website that answers is not the product working: this
			// check is kept apart from the ones a status stands on.
			if ev.status != status.NoData {
				site = append(site, ev.status)
			}
		}
	}

	var via []monitorEval

	troubled := map[string]bool{}

	for _, m := range viaMonitors(c, s.Slug) {
		ev := e.eval(m, now)
		se.evals[m.ID] = ev

		if e.silent(m) {
			refused++
		}

		if ev.status == status.NoData {
			continue
		}

		g := c.Service(m.Service)
		if g == nil {
			continue
		}

		// A route says nothing about the provider while the gateway
		// itself is failing: the call never got as far as the provider.
		bad, ok := troubled[g.Slug]
		if !ok {
			bad = e.gatewayBad(g, now)
			troubled[g.Slug] = bad
		}

		if bad {
			continue
		}

		via = append(via, ev)
		se.via = g.Name
	}

	switch {
	case len(inference) > 0:
		se.primary, se.via = inference, ""
	case len(via) > 0:
		se.primary = via
		liveness = status.NoData // the gateway's liveness is not the provider's
	default:
		se.primary, se.via = basic, ""

		if len(basic) == 0 {
			se.site = Combine(site, status.NoData)
		}
	}

	statuses := make([]status.Status, 0, len(se.primary))

	var ttfts []time.Duration

	for _, ev := range se.primary {
		if ev.w.Latest.After(se.own) {
			se.own = ev.w.Latest
		}

		statuses = append(statuses, ev.status)
		se.live++
		se.sample = se.sample || ev.sim

		if ev.w.N > 0 {
			se.hasSuccess = true
			if ev.w.Success < se.minSuccess {
				se.minSuccess = ev.w.Success
			}

			// The worst point an incident tells: one failed call alone is
			// no share of failed requests.
			if ev.w.N-ev.w.OK >= MinFailures && ev.w.Success < se.worst {
				se.worst = ev.w.Success
			}
		}

		if ev.w.HasTTFT {
			ttfts = append(ttfts, ev.w.P95)
		}

		if ev.m.Mode == catalog.ModeInference {
			if ev.status.Bad() {
				se.affected = append(se.affected, ev.m.Name)
			} else {
				se.healthy = append(se.healthy, ev.m.Name)
			}
		}
	}

	if len(ttfts) > 0 {
		sort.Slice(ttfts, func(i, j int) bool { return ttfts[i] < ttfts[j] })
		se.p95 = ttfts[len(ttfts)/2]
	}

	se.measured = Combine(statuses, liveness)
	se.serverDown = liveness.Bad()

	// The one model we call can't show that the others are out too. While the
	// API server answers, its failure is of some models (I167).
	if len(inference) > 0 && se.measured == status.Major && liveness != status.Major && e.oneOfSeveral(s) {
		se.measured = status.Partial
	}

	// A model called once a day stands beside an API server checked every
	// minute: the newest of the two dates what they say together.
	if liveness != status.NoData && reached.After(se.own) {
		se.own = reached
	}

	// A gateway's own models each sit behind a provider. Judge it by provider,
	// so that one upstream outage is not reported as the gateway's.
	if len(inference) > 0 {
		by := map[string][]status.Status{}
		gateway := false

		for _, ev := range inference {
			by[ev.m.Provider] = append(by[ev.m.Provider], ev.status)
			gateway = gateway || ev.m.Provider != ""
		}

		if gateway {
			se.measured = Gateway(by, liveness)

			if !se.measured.Bad() {
				se.affected = nil
			}
		}
	}

	if seen, ok := e.official[s.ID]; ok && s.Official != nil {
		// An official reading goes stale: if the page has not been fetched for
		// a while we no longer know what it says.
		if now.Sub(seen.at) <= 15*time.Minute {
			se.hasOff, se.offSeen = true, seen
			se.official = OfficialStatus(seen.state.State)

			if seen.at.After(se.last) {
				se.last = seen.at
			}

			for _, m := range s.Monitors {
				if m.Mode == catalog.ModeOfficial && e.o.Simulated(m) && se.measured == status.NoData {
					se.sample = true
				}
			}
		}
	}

	se.headline, se.source = Fuse(se.measured, se.official)
	se.endpointOnly = refused > 0 && len(inference) == 0 && len(via) == 0 && se.measured != status.NoData

	return se
}

// Step runs the once-a-minute logic: failure streaks and the incident state
// machine. It is separate from Build so that the seed command can replay a
// month of history without building a snapshot for every minute.
func (e *Engine) Step(now time.Time) []incident.Event {
	b := e.o.Config.Get()
	c := b.Catalog

	e.stepping.Lock()
	defer e.stepping.Unlock()

	e.mu.Lock()

	e.lastStep = now
	e.heard, e.heardLast = nil, e.heard
	e.forgive()

	for _, m := range c.Monitors {
		if m.Mode == catalog.ModeOfficial {
			continue
		}

		w := Compute(e.rings[m.ID], now.Add(-WindowSpan))
		w = e.lookBack(m, e.rings[m.ID], w, now)

		switch {
		case w.N == 0:
			// No evidence either way: the streak neither grows nor resets.
		case w.N-w.OK >= MinFailures && w.Success < PartialSuccess:
			// Only a window with a result we have not counted yet is a new
			// bad window; otherwise one failed probe would be counted three
			// times as it slides through the window.
			if w.Latest.After(e.streakAt[m.ID]) {
				e.streak[m.ID]++
				e.streakAt[m.ID] = w.Latest
			}
		default:
			e.streak[m.ID] = 0
		}
	}

	var obs []incident.Observation

	for _, s := range c.Services {
		se := e.evalService(c, s, now)
		cv := e.o.Crowd.View(s.ID, now)

		o := incident.Observation{
			ServiceID: s.ID, Service: s.Slug, Name: s.Name, Status: se.headline, Source: se.source,
			Fresh:   se.last.After(e.observed[s.ID]),
			Success: se.minSuccess, HasSuccess: se.hasSuccess && se.source == SourceMeasured,
			Worst: se.worst, HasWorst: true,
			Reports: cv.LastHour, Baseline: cv.Baseline, CrowdSpike: cv.Spike,
			Affected: se.affected, Healthy: se.healthy, Region: e.o.Region, Sample: se.sample,
			Reach:     se.source == SourceMeasured && len(se.affected) == 0,
			FirstRead: e.firstRead(c, s),
		}

		// One model of several that fails while the API server answers is
		// named in what is said of it (I167).
		if len(se.affected) == 1 && !se.serverDown && e.oneOfSeveral(s) {
			o.Lone = se.affected[0]
		}

		if se.hasOff && !se.offSeen.state.Restored && se.official == status.Operational {
			o.HealthyAt = se.offSeen.at
		}

		if owner := s.OfficialOwner(); owner != s.Name {
			o.Owner = owner
		}

		if se.hasOff {
			o.Restored = se.offSeen.state.Restored
			o.OfficialResolved, o.OfficialResolvedTitle = se.offSeen.state.ResolvedAt, se.offSeen.state.ResolvedTitle
			o.OfficialImpactStart, o.OfficialImpactEnd = se.offSeen.state.ResolvedImpactStart, se.offSeen.state.ResolvedImpactEnd
		}

		if se.hasOff && se.official.Bad() {
			o.OfficialBad = true
			o.OfficialStarted = se.offSeen.state.IncidentStarted
			o.OfficialTitle = se.offSeen.state.IncidentTitle
			o.OfficialModel = se.offSeen.state.IncidentModel
			o.OfficialImpact = se.offSeen.state.IncidentImpact
			o.OfficialParts = se.offSeen.state.IncidentParts

			if st := se.offSeen.state; st.IncidentTitle != "" {
				o.Remarks = e.remarks(c, s, st.IncidentTitle, st.IncidentStarted, probe.UnpackWords(st.Said))
			}
		}

		// A page read now that lists its incidents: each is followed by
		// the provider's own id.
		if st := se.offSeen.state; se.hasOff && st.Listed && !st.Restored {
			o.Listed, o.Headline = true, st.Headline
			o.Notices = e.notices(c, s, probe.UnpackNotices(st.Notices))
			o.Quiet = st.Unmonitored && len(o.Notices) == 0

			for _, x := range probe.UnpackEnded(st.Ended) {
				o.Ended = append(o.Ended, incident.EndedNotice{
					Ended: x, Remarks: e.remarks(c, s, x.Title, x.Started, probe.Words{Updates: x.Updates}),
				})
			}
		}

		if se.hasOff && se.offSeen.state.ClosedSaid != "" {
			words := probe.UnpackWords(se.offSeen.state.ClosedSaid)
			o.ClosedTitle, o.ClosedStarted = words.Title, words.Started
			o.ClosedRemarks = e.remarks(c, s, words.Title, words.Started, words)
		}

		if o.Fresh {
			e.observed[s.ID] = se.last
		}

		// The long-running events go first: the service's open incident may
		// move to their lane before the reading without them is applied.
		if long, ok := longObservation(s, se, o); ok {
			// Each long-running event is followed by its own id, where the
			// reader lists them.
			if st := se.offSeen.state; long.Status != status.NoData && st.Listed && (st.LongNotices != "" || st.LongTitle == "") {
				long.Listed, long.Ended = true, o.Ended
				long.Notices = e.notices(c, s, probe.UnpackNotices(st.LongNotices))
			}

			obs = append(obs, long)
		}

		obs = append(obs, o)

		if other, ok := otherObservation(s, se, o); ok {
			obs = append(obs, other)
		}
	}

	e.mu.Unlock()

	var events []incident.Event

	for _, o := range obs {
		events = append(events, e.o.Incidents.Observe(o, now)...)
	}

	if len(events) == 0 {
		return nil
	}

	e.mu.Lock()

	for i := range events {
		e.record(&events[i].Incident)
	}

	e.slowAt = time.Time{}
	e.mu.Unlock()

	if e.o.OnIncident != nil {
		for _, ev := range events {
			e.o.OnIncident(ev)
		}
	}

	return events
}

// otherObservation is what the official page says of the provider's other
// products, for a service whose catalog entry lists its own components. It
// is followed apart from the service's own incidents and never sets the
// service's status. A stale or missing reading is no data: the incident
// neither worsens nor heals.
func otherObservation(s *catalog.Service, se serviceEval, o incident.Observation) (incident.Observation, bool) {
	if s.Official == nil || len(s.Official.Components) == 0 {
		return incident.Observation{}, false
	}

	other := incident.Observation{
		ServiceID: s.ID, Service: s.Slug, Name: s.Name, Status: status.NoData, Source: SourceOfficial,
		Fresh: o.Fresh, Region: o.Region, Sample: o.Sample, Other: s.OfficialOwner(), Owner: o.Owner, FirstRead: o.FirstRead,
	}

	if se.hasOff && !se.offSeen.state.Restored {
		st := se.offSeen.state
		other.Status = status.Operational

		if st.OtherTitle != "" {
			if sev := OfficialStatus(st.OtherState); sev.Bad() {
				other.Status = sev
			} else {
				other.Status = status.Degraded
			}

			other.OfficialBad, other.OfficialTitle, other.OfficialStarted = true, st.OtherTitle, st.OtherStarted
		}

		if st.Listed {
			other.Listed, other.Ended = true, o.Ended

			for _, n := range probe.UnpackNotices(st.OtherNotices) {
				other.Notices = append(other.Notices, incident.Notice{Notice: n})
			}
		}
	}

	return other, true
}

// notices pairs each open incident of the page with what its words say of
// other providers. e.mu held.
func (e *Engine) notices(c *catalog.Catalog, s *catalog.Service, list []probe.Notice) []incident.Notice {
	var out []incident.Notice

	for _, n := range list {
		out = append(out, incident.Notice{
			Notice: n, Remarks: e.remarks(c, s, n.Title, n.Started, probe.Words{Updates: n.Updates}),
		})
	}

	return out
}

// longObservation is what the official page says of long-running regional
// events. Like otherObservation it is followed apart and never sets the
// service's status, and a stale or missing reading is no data.
func longObservation(s *catalog.Service, se serviceEval, o incident.Observation) (incident.Observation, bool) {
	if s.Official == nil {
		return incident.Observation{}, false
	}

	long := incident.Observation{
		ServiceID: s.ID, Service: s.Slug, Name: s.Name, Status: status.NoData, Source: SourceOfficial,
		Fresh: o.Fresh, Region: o.Region, Sample: o.Sample, FirstRead: o.FirstRead, LongRunning: true, Owner: o.Owner,
	}

	if st := se.offSeen.state; se.hasOff && !st.Restored && se.official != status.NoData {
		long.Status = status.Operational

		if st.LongTitle != "" {
			long.Status = status.Degraded
			if sev := OfficialStatus(st.LongState); sev.Bad() {
				long.Status = sev
			}

			long.OfficialBad, long.OfficialTitle = true, st.LongTitle
			long.OfficialStarted, long.LongRegions = st.LongStarted, st.LongRegions
		}
	}

	return long, true
}

// record inserts or replaces an incident in the newest-first list. e.mu held.
func (e *Engine) record(inc *incident.Incident) {
	c := *inc

	for i, old := range e.incidents {
		if old.ID == c.ID {
			e.incidents[i] = &c
			return
		}
	}

	e.incidents = append([]*incident.Incident{&c}, e.incidents...)
	sort.SliceStable(e.incidents, func(i, j int) bool { return e.incidents[i].CountStart().After(e.incidents[j].CountStart()) })
}

// Build computes a snapshot and publishes it.
func (e *Engine) Build(now time.Time) *Snapshot {
	b := e.o.Config.Get()
	c := b.Catalog

	e.mu.Lock()
	defer e.mu.Unlock()

	e.forgive()
	e.recordGaps(c, now)

	if minute := now.Truncate(time.Minute); !minute.Equal(e.slowAt) {
		e.refreshSlow(c, now)
		e.slowAt = minute
	}

	snap := &Snapshot{
		At: now, Region: e.o.Region, Profile: b.Cost.Cost.Profile, catalog: c,
		bySlug: map[string]*Service{}, byIncident: map[uint64]*incident.Incident{}, byMonitor: map[uint32]*Model{},
		Fastest: map[string][]Fast{},
		Unread:  e.unread[AllServices], UnreadSince: e.unreadSince,
	}

	if e.o.Heartbeat != nil {
		snap.Heartbeat = e.o.Heartbeat()
		snap.MonitoringDegraded = !snap.Heartbeat.IsZero() && now.Sub(snap.Heartbeat) > HeartbeatLimit
	}

	cutoff := now.Add(-90 * 24 * time.Hour)

	for _, inc := range e.incidents {
		recent := inc.StartedAt.After(cutoff)
		if inc.Detail.LongRunning {
			recent = inc.ResolvedAt.After(cutoff)
		}

		if inc.Open() || recent {
			// Open incidents show the live copy held by the manager.
			if inc.Open() {
				if live, ok := e.o.Incidents.Live(inc.ID); ok {
					l := live
					inc = &l
				}
			}

			snap.byIncident[inc.ID] = inc

			// So is a long-running regional event.
			if inc.Detail.LongRunning {
				snap.LongRunning = append(snap.LongRunning, inc)
				continue
			}

			// Another product's incident is listed apart: nothing that
			// counts incidents or works out a status reads that list.
			if inc.Detail.Other != "" {
				snap.Others = append(snap.Others, inc)
				continue
			}

			snap.Incidents = append(snap.Incidents, inc)
		}
	}

	for _, s := range c.Services {
		v := e.view(c, b, s, now)

		for i, inc := range snap.Incidents {
			if inc.ServiceID != s.ID {
				continue
			}

			// The page has turned green since the manager last ran: an
			// incident that the page never listed as one shows no more.
			if v.Status == status.Operational && v.Official == status.Operational && !v.OfficialAt.IsZero() &&
				inc.Open() && inc.FromOfficial() && !inc.Listed() && !inc.Recovering() {
				over := *inc
				over.Detail.RecoveringSince = v.OfficialAt
				inc = &over
				snap.Incidents[i], snap.byIncident[inc.ID] = inc, inc
			}

			// The one shown: one that still goes on before one that seems to
			// be over, then the most severe, then the newest.
			switch {
			case !inc.Open():
			case v.Open == nil:
				v.Open = inc
			case v.Open.Recovering() && !inc.Recovering(), v.Open.Recovering() == inc.Recovering() && incident.Before(inc, v.Open):
				v.Open, v.AlsoOpen = inc, append(v.AlsoOpen, v.Open)
			default:
				v.AlsoOpen = append(v.AlsoOpen, inc)
			}

			if len(v.Recent) < 5 {
				v.Recent = append(v.Recent, inc)
			}
		}

		for _, inc := range snap.LongRunning {
			if inc.ServiceID == s.ID && inc.Open() {
				v.LongEvents = append(v.LongEvents, inc)
			}
		}

		// Every open one, the one that began first ahead.
		slices.SortStableFunc(v.LongEvents, func(a, b *incident.Incident) int { return a.LongSince().Compare(b.LongSince()) })

		if len(v.LongEvents) > 0 {
			v.LongRunning = v.LongEvents[0]
		}

		snap.Services = append(snap.Services, v)
		snap.bySlug[s.Slug] = v
		snap.Sample = snap.Sample || v.Sample

		for _, m := range v.Models {
			snap.byMonitor[m.Monitor.ID] = m
		}

		switch v.Status {
		case status.NoData:
			snap.Totals.NoData++
		case status.Operational:
			snap.Totals.Operational++
		case status.Degraded:
			snap.Totals.Degraded++
		case status.Partial:
			snap.Totals.Partial++
		case status.Major:
			snap.Totals.Major++
		}

		if v.Status != status.NoData {
			snap.Totals.Monitored++
		}

		if v.Status.Bad() && (snap.Totals.Worst == nil || v.Status > snap.Totals.Worst.Status) {
			snap.Totals.Worst = v
		}
	}

	// Said of every service: the budget is one for all the calls.
	if !BudgetHolds(snap, b.Cost) {
		for _, v := range snap.Services {
			v.CallsUnpaid = true
		}
	}

	for _, inc := range snap.Incidents {
		if inc.Detail.Sample {
			snap.Sample = true
			break
		}
	}

	// A database that holds seeded history is mixed: live probes may be real
	// while the charts behind them are generated. Say so on every service
	// rather than let generated history pass as measured.
	if snap.Sample {
		for _, v := range snap.Services {
			v.Sample = true

			for _, m := range v.Models {
				m.Sample = true
			}
		}
	}

	e.related(snap)
	e.fastest(c, snap, now)
	e.driftLeaders(snap)

	// Last, from what is already in the snapshot: a link changes nothing
	// above.
	snap.impact = impactOf(snap, c.Links)

	snap.public = snap.Public()
	e.snap.Store(snap)

	return snap
}

// view builds the live part of a service view. e.mu held.
func (e *Engine) view(c *catalog.Catalog, b *config.Bundle, s *catalog.Service, now time.Time) *Service {
	se := e.evalService(c, s, now)

	v := &Service{
		Def: s, Status: se.headline, Source: se.source, Measured: se.measured, MeasuredVia: se.via,
		LiveModels: se.live, Official: se.official, LastCheck: se.last, MeasuredAt: se.own, P95Now: se.p95, Sample: se.sample,
		Trend: e.slowSvc[s.ID], HasO: s.Official != nil && !s.Official.NoEnds, HasR: b.Cost.Flags.Crowd,
		Crowd: e.o.Crowd.View(s.ID, now), Failures: e.failures(s.ID, now), Since: e.firstRead(c, s),
	}

	v.Gaps = e.gaps(c, s, now)
	v.Unread = e.unread[s.ID]

	if v.HasO {
		v.LastUnmonitored, v.OfficialLast = e.official[s.ID].state.Unmonitored, e.official[s.ID].at
	}

	if se.hasOff {
		v.OfficialAt, v.OfficialMsg = se.offSeen.at, se.offSeen.state.Description
		v.Maintenance = se.offSeen.state.State == probe.OfficialMaintenance
		v.Unmonitored = se.offSeen.state.Unmonitored
		v.PageLists = se.offSeen.state.Listed && !se.offSeen.state.Restored && len(probe.UnpackNotices(se.offSeen.state.Notices)) > 0
		if t := se.offSeen.state.IncidentTitle; t != "" && se.official.Bad() {
			// The title is of one of the incidents the page holds open: say
			// how many more there are, as AWS's title does.
			if n := len(probe.UnpackNotices(se.offSeen.state.Notices)) - 1; n > 0 && !strings.Contains(t, " more event") {
				t += " (and " + strconv.Itoa(n) + " more)"
			}

			v.OfficialMsg, v.OfficialTitle = t, t
		}

		v.LongRunningMsg = se.offSeen.state.LongTitle
	}

	var hasAPI, anyKeyed bool

	add := func(m *catalog.Monitor, via *catalog.Service) {
		ev := se.evals[m.ID]
		md := &Model{
			Monitor: m, Slug: ModelSlug(m.Target), Name: m.Name, Every: b.Interval(m),
			Closer: closer(b, m),
			Status: ev.status, NotMonitored: !ev.keyed, Sample: ev.sim, Window: ev.w, Trend: e.slow[m.ID],
		}

		switch {
		case via != nil:
			md.Via, md.ViaSlug, md.Tier = via.Name, via.Slug, "Gateway"
			md.Slug = via.Slug + "-" + md.Slug
		case m.Tier == catalog.TierFlagship:
			md.Tier = "Flagship"
		case m.Tier == catalog.TierStandard:
			md.Tier = "Standard"
		default:
			md.Tier = "Cheap"
		}

		if d, ok := e.drift[m.ID]; ok {
			md.HasDrift, md.Drift = true, d
		}

		v.Models = append(v.Models, md)
	}

	for _, m := range s.Monitors {
		ev := se.evals[m.ID]

		switch m.Mode {
		case catalog.ModeInference:
			hasAPI = true
			anyKeyed = anyKeyed || ev.keyed

			add(m, nil)
		case catalog.ModeLiveness:
			hasAPI = true
			anyKeyed = anyKeyed || ev.keyed
			v.Reached = v.Reached || ev.keyed
		}
	}

	for _, m := range viaMonitors(c, s.Slug) {
		if se.evals[m.ID].keyed {
			anyKeyed = true
		}

		hasAPI = true

		add(m, c.Service(m.Service))
	}

	v.HasM = hasAPI && anyKeyed
	v.EndpointOnly = se.endpointOnly
	v.OneModel = e.oneOfSeveral(s)
	v.WebsiteCheck = se.site
	v.NotMonitored = hasAPI && !anyKeyed

	return v
}

// displayMonitors picks the monitors whose history represents a service:
// its own inference monitors, else those reached through a gateway, else its
// liveness checks. A service known only through its official page has none:
// whether we could fetch that page is not the service's uptime. Nor is
// whether its website answered, so a website check is never picked.
func displayMonitors(c *catalog.Catalog, s *catalog.Service, has func(uint32) bool) []uint32 {
	pick := func(ms []*catalog.Monitor, mode string) []uint32 {
		var out []uint32

		for _, m := range ms {
			if m.Mode == mode && has(m.ID) {
				out = append(out, m.ID)
			}
		}

		return out
	}

	if ids := pick(s.Monitors, catalog.ModeInference); len(ids) > 0 {
		return ids
	}

	if ids := pick(viaMonitors(c, s.Slug), catalog.ModeInference); len(ids) > 0 {
		return ids
	}

	return pick(s.Monitors, catalog.ModeLiveness)
}

// refreshSlow rebuilds the history views. e.mu held.
func (e *Engine) refreshSlow(c *catalog.Catalog, now time.Time) {
	e.slow = map[uint32]Trend{}
	e.slowSvc = map[uint32]Trend{}

	h := e.o.History
	dayFrom := now.Add(-DaySlots * 24 * time.Hour)

	// A model that is refused or never called represents nothing: what its
	// history holds is calls that could not have succeeded, or are long over.
	has := func(id uint32) bool {
		m := c.Monitor(id)

		return m != nil && !e.silent(m) && (len(h.Span(id, Grain1d, dayFrom, now.Add(24*time.Hour))) > 0 ||
			len(h.Span(id, Grain1m, now.Add(-24*time.Hour), now.Add(time.Minute))) > 0)
	}

	for _, s := range c.Services {
		var incs []*incident.Incident

		// Another product's incident colours no day of this service's strip
		// (I20): it counts for nothing of the service's.
		for _, inc := range e.incidents {
			if inc.ServiceID == s.ID && inc.Detail.Other == "" && !inc.Detail.LongRunning {
				incs = append(incs, inc)
			}
		}

		ids := displayMonitors(c, s, has)
		calls := ids
		ids = e.callsCoverTheDay(c, s, ids, has, now)
		t := e.history(ids, incs, e.unread[s.ID], now)
		noteUnread(t.Days, e.unread[s.ID])

		if len(calls) > 0 {
			if m := c.Monitor(calls[0]); m != nil && m.Mode == catalog.ModeInference {
				ran := e.daysWithResults(calls, now)
				for i := range t.Days {
					t.Days[i].Calls = ran[t.Days[i].Date.Unix()]
				}
			}
		}

		if len(ids) > 0 {
			if m := c.Monitor(ids[0]); m != nil && m.Mode == catalog.ModeLiveness {
				t.Reach = true
			}
		}

		e.slowSvc[s.ID] = t

		for _, m := range s.Monitors {
			if m.Mode == catalog.ModeInference && has(m.ID) {
				t := e.history([]uint32{m.ID}, modelIncidents(incs, m), e.unread[s.ID], now)
				ofCalls(t.Days)

				// Of a model called less often than hourly, most of a day has
				// no reading: one gap named would say we had the rest.
				if e.o.Config.Get().Interval(m) <= time.Hour {
					noteUnread(t.Days, e.unread[s.ID])
				}

				e.slow[m.ID] = t
			}
		}
	}
}

// modelIncidents is the incidents that colour a model's days: those our
// calls to the model opened (they list it among the models affected), and
// those the provider's page filed for that model. An incident of the whole
// service, or of another model, leaves the model's days to its own calls: a
// model that answered every call that day is not shown in an outage.
func modelIncidents(incs []*incident.Incident, m *catalog.Monitor) []*incident.Incident {
	var out []*incident.Incident

	for _, inc := range incs {
		if namesModel(inc, m) {
			out = append(out, inc)
		}
	}

	return out
}

// namesModel reports whether an incident is about the model m: one of the
// models our calls saw fail, or the model the provider's incident title
// names. Names are compared without case, spaces or punctuation, so
// "Claude Haiku 5.5" on the provider's page is the catalog's model.
func namesModel(inc *incident.Incident, m *catalog.Monitor) bool {
	name, target := squash(m.Name), squash(m.Target)

	same := func(s string) bool {
		s = squash(s)

		return s != "" && (s == name || s == target)
	}

	for _, a := range inc.Detail.Models {
		if same(a) {
			return true
		}
	}

	return same(inc.Detail.Model)
}

// squash is a name in lower case with only its letters and digits.
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}

		return -1
	}, s)
}

// callsCoverTheDay keeps a service's figures from mixing two kinds of
// history (I33). A service's figures are its model calls only while the calls
// stand for what the figures cover:
//
//   - Model calls that began within the last 24 hours do not cover the span
//     of a 24-hour figure, while the checks that the API server answers may
//     reach back for months.
//   - Over the days the strip holds, the calls must have run on at least as
//     many days as the endpoint checks ran alone. Otherwise most of the window
//     is endpoint checks, and a figure of the calls would be called uptime
//     over days no model was run.
//
// When either fails, the service's figures are its API endpoint checks, and
// the pages call them that; each model's own page still shows its calls. A
// young deployment, whose endpoint checks are no older than its calls, keeps
// the calls. e.mu held.
func (e *Engine) callsCoverTheDay(c *catalog.Catalog, s *catalog.Service, ids []uint32, has func(uint32) bool, now time.Time) []uint32 {
	if len(ids) == 0 {
		return ids
	}

	if m := c.Monitor(ids[0]); m == nil || m.Mode != catalog.ModeInference {
		return ids
	}

	var live []uint32

	for _, m := range s.Monitors {
		if m.Mode == catalog.ModeLiveness && has(m.ID) {
			live = append(live, m.ID)
		}
	}

	calls, checks := e.firstAt(ids, now), e.firstAt(live, now)
	if calls.IsZero() || checks.IsZero() {
		return ids
	}

	// Calls that run once a day, or once an hour, are a handful of samples
	// a day: they say the model answered, not how much of the day it was up.
	// While endpoint checks run, those are the figures, named for what they
	// are (I44).
	// Nor is one model of several the service (I167).
	if e.allSparse(c, ids) || e.oneOfSeveral(s) {
		return live
	}

	if now.Sub(calls) < 24*time.Hour && checks.Before(calls) {
		return live
	}

	callDays, checkDays := e.daysWithResults(ids, now), e.daysWithResults(live, now)
	alone := 0

	for d := range checkDays {
		if !callDays[d] {
			alone++
		}
	}

	if len(callDays) < alone {
		return live
	}

	return ids
}

// oneOfSeveral reports whether this instance calls exactly one of the models
// it lists for a service. What that one says is said of it by name, never of
// the service. It goes by what is configured, so that a refused call or a
// spent budget doesn't change it from one minute to the next.
func (e *Engine) oneOfSeveral(s *catalog.Service) bool {
	b := e.o.Config.Get()
	if b == nil {
		return false
	}

	listed, called := 0, 0

	for _, m := range s.Monitors {
		if m.Mode != catalog.ModeInference || m.Provider != "" {
			continue
		}

		listed++

		sim := e.o.Simulated(m)
		if !m.Off() && (sim || m.Keyed(e.o.Getenv) && sched.Affordable(m, b.Cost)) {
			called++
		}
	}

	return listed > 1 && called == 1
}

// allSparse reports whether every call of ids runs on purpose no more than
// once an hour (config.Bundle.Sparse). e.mu held.
func (e *Engine) allSparse(c *catalog.Catalog, ids []uint32) bool {
	b := e.o.Config.Get()
	if b == nil {
		return false
	}

	for _, id := range ids {
		if m := c.Monitor(id); m == nil || !b.Sparse(m) {
			return false
		}
	}

	return true
}

// daysWithResults is the set of strip days (UTC midnights, as Unix seconds)
// on which any of ids has a counted result: a day bucket, or for today the
// minutes. e.mu held.
func (e *Engine) daysWithResults(ids []uint32, now time.Time) map[int64]bool {
	h := e.o.History
	out := map[int64]bool{}

	for _, id := range ids {
		for _, b := range h.Span(id, Grain1d, now.Add(-DaySlots*24*time.Hour), now.Add(24*time.Hour)) {
			if b.N > 0 {
				out[b.At.UTC().Truncate(24*time.Hour).Unix()] = true
			}
		}

		for _, b := range h.Span(id, Grain1m, now.Add(-24*time.Hour), now.Add(time.Minute)) {
			if b.N > 0 {
				out[b.At.UTC().Truncate(24*time.Hour).Unix()] = true
			}
		}
	}

	return out
}

// firstAt is when the oldest counted result we hold for any of ids was
// taken, to the hour; a day bucket counts only when it is older than the hours we keep,
// since a day bucket says nothing of the hour its first call ran. e.mu held.
func (e *Engine) firstAt(ids []uint32, now time.Time) time.Time {
	h := e.o.History

	var first time.Time

	keep := func(bs []Bucket) {
		for _, b := range bs {
			if b.N > 0 {
				if first.IsZero() || b.At.Before(first) {
					first = b.At
				}

				return
			}
		}
	}

	hoursFrom := now.Add(-30 * 24 * time.Hour)

	for _, id := range ids {
		keep(h.Span(id, Grain1m, now.Add(-24*time.Hour), now.Add(time.Minute)))
		keep(h.Span(id, Grain1h, hoursFrom, now.Add(time.Hour)))
		keep(h.Span(id, Grain1d, now.Add(-DaySlots*24*time.Hour), hoursFrom))
	}

	return first
}

// history is the record of the monitors ids of a service, with its incidents.
// gaps is the time we had no reading of it.
func (e *Engine) history(ids []uint32, incs []*incident.Incident, gaps []incident.Period, now time.Time) Trend {
	h := e.o.History
	out := Trend{Series: map[string][]Pt{}}

	if len(ids) == 0 {
		return out
	}

	minutes := h.Sum(ids, Grain1m, now.Add(-24*time.Hour), now.Add(time.Minute))
	hours := h.Sum(ids, Grain1h, now.Add(-30*24*time.Hour), now.Add(time.Hour))
	days := h.Sum(ids, Grain1d, now.Add(-DaySlots*24*time.Hour), now.Add(24*time.Hour))

	// The last day is read from minutes when we have them, else from hours.
	// Hours are used only when they reach further back than the minutes do
	// (history loaded from rollups). A young deployment has a few minutes
	// and one unfinished hour: the minutes are the better picture.
	last24 := minutes
	if recent := after(hours, now.Add(-24*time.Hour)); len(recent) > 0 &&
		(len(minutes) == 0 || recent[0].At.Before(minutes[0].At.Add(-time.Hour))) {
		last24 = recent
	}

	if r, ok := Ratio(last24); ok {
		if calls(last24) >= MinFigureCalls {
			out.HasUptime, out.Uptime24h, out.Errors24h = true, r, 1-r
		} else {
			out.Few24h = true
		}
	}

	// The long-run figure starts at two days and is labelled with the span
	// it covers; with one day it would only repeat the 24-hour figure.
	if r, ok := Ratio(days); ok && len(days) >= 2 {
		if calls(days) >= MinFigureCalls {
			out.Has90d, out.Uptime90d = true, r
		} else {
			out.FewLong = true
		}
	}

	out.P95Hour = SpeedP95(after(minutes, now.Add(-time.Hour)))
	if out.P95Hour == 0 {
		out.P95Hour = SpeedP95(after(hours, now.Add(-2*time.Hour)))
	}

	// Sparkline: 24 hourly values.
	out.SparkKind = "success"

	for _, b := range last24 {
		if b.P95 > 0 {
			out.SparkKind = "ttft"
			break
		}
	}

	out.Spark = make([]float64, 24)
	end, step := sparkWindow(last24, now)
	out.SparkEnd, out.SparkStep = end, step

	for i := range out.Spark {
		from := end.Add(-time.Duration(24-i) * step)
		bs := between(last24, from, from.Add(step))
		out.Spark[i] = math.NaN()

		// A line of success rates is uptime drawn: it needs the same calls.
		if len(bs) == 0 || (out.SparkKind == "success" && !out.HasUptime) {
			continue
		}

		if out.SparkKind == "ttft" {
			if p := WeightedP95(bs); p > 0 {
				out.Spark[i] = float64(p.Milliseconds())
			}
		} else if r, ok := Ratio(bs); ok {
			out.Spark[i] = r
		}

		if !math.IsNaN(out.Spark[i]) {
			out.SparkPoints++
		}
	}

	out.Series[Range24h] = downsample(last24, now.Add(-24*time.Hour), now, 48, time.Minute)
	out.Series[Range7d] = downsample(hours, now.Add(-7*24*time.Hour), now, 84, time.Hour)
	out.Series[Range30d] = downsample(hours, now.Add(-30*24*time.Hour), now, 60, time.Hour)

	// 90-day strip.
	byDay := map[int64]Bucket{}
	for _, b := range days {
		byDay[b.At.Unix()] = b
	}

	today := now.UTC().Truncate(24 * time.Hour)

	for i := DaySlots - 1; i >= 0; i-- {
		d := today.Add(-time.Duration(i) * 24 * time.Hour)
		day := Day{Date: d, Status: status.NoData, Tip: d.Format("2 Jan") + " · No data"}

		if b, ok := byDay[d.Unix()]; ok && b.N > 0 {
			day.Uptime, day.Measured, day.Failed = float64(b.OK)/float64(b.N), true, int(b.N-b.OK)
			day.Checks, day.Few = int(b.N), b.N < MinFigureCalls
			day.Status = status.Operational
			day.Tip = fmt.Sprintf("%s · Operational · %s", d.Format("2 Jan"), Pct(day.Uptime))

			// A share of too few calls is not said; what failed is.
			if day.Few {
				what := "no failed check"
				if day.Failed > 0 {
					what = fmt.Sprintf("%d of %d checks failed", day.Failed, day.Checks)
				}

				day.Tip = fmt.Sprintf("%s · Operational · %s", d.Format("2 Jan"), what)
			}
		}

		var (
			worst   status.Status
			untimed bool
			minor   bool
		)

		var inDay []*incident.Incident

		for _, inc := range incs {
			own := inc.CountedSpans(now)

			if !overlaps(own, d, d.Add(24*time.Hour)) {
				continue
			}

			// The vendor's minor one colours no day; the tip says so.
			if inc.Minor() {
				minor = true
				continue
			}

			inDay = append(inDay, inc)
			// One we did not see start has no duration of ours to show.
			untimed = untimed || inc.Detail.AlreadyOpen
		}

		// Time two of them share is one time, and a day holds its own part of
		// an incident that runs over midnight.
		said := incident.LevelsIn(inDay, d, d.Add(24*time.Hour), now, gaps)
		worst = said.Worst

		if worst.Bad() {
			day.Status = worst
			day.Tip = d.Format("2 Jan") + " · " + said.Short()
			if untimed {
				day.Tip = fmt.Sprintf("%s · %s, already open when we started watching", d.Format("2 Jan"), said.Word())
			}
		}

		if minor && !worst.Bad() {
			day.Tip += " · " + MinorTip
		}

		out.Days = append(out.Days, day)
	}

	return out
}

// overlaps reports whether any of the spans reaches into [from, to).
func overlaps(spans []incident.Period, from, to time.Time) bool {
	for _, p := range spans {
		if p.From.Before(to) && p.To.After(from) {
			return true
		}
	}

	return false
}

// MinorTip says in a day's tooltip why an incident left the day uncoloured.
const MinorTip = "minor incident on the official status page, not counted as a problem day"

func after(bs []Bucket, t time.Time) []Bucket {
	for i, b := range bs {
		if !b.At.Before(t) {
			return bs[i:]
		}
	}

	return nil
}

func between(bs []Bucket, from, to time.Time) []Bucket {
	var out []Bucket

	for _, b := range bs {
		if !b.At.Before(from) && b.At.Before(to) {
			out = append(out, b)
		}
	}

	return out
}

// sparkWindow picks the end and slot width of the sparkline: hourly slots
// ending at the next full hour once the data covers half a day, else 24 equal
// slots from the first bucket to now, so a young
// deployment draws a line instead of one point at the right edge.
func sparkWindow(bs []Bucket, now time.Time) (end time.Time, step time.Duration) {
	end, step = now.Truncate(time.Hour).Add(time.Hour), time.Hour
	if len(bs) == 0 {
		return end, step
	}

	span := now.Sub(bs[0].At)
	if span >= 12*time.Hour {
		return end, step
	}

	// 23 steps span the data, so the first bucket lands in the first slot
	// and the line starts at the left edge.
	end = now.Truncate(time.Minute).Add(time.Minute)
	if step = end.Sub(bs[0].At) / 23; step < time.Second {
		step = time.Second
	}

	return end, step
}

// downsample turns buckets into at most n chart points. When the data starts
// later than from, the points are spread over the time there is data for, no
// finer than grain (the width of one bucket).
func downsample(bs []Bucket, from, to time.Time, n int, grain time.Duration) []Pt {
	if len(bs) > 0 && bs[0].At.After(from) {
		from = bs[0].At
	}

	if fit := int(to.Sub(from)/grain) + 1; fit < n {
		n = fit
	}

	if n < 1 {
		return nil
	}

	step := to.Sub(from) / time.Duration(n)
	if step < grain {
		step = grain
	}

	var out []Pt

	for i := range n {
		a := from.Add(time.Duration(i) * step)

		in := between(bs, a, a.Add(step))

		// The median of the medians and the 95th percentile of the p95s: the
		// two lines must stay apart when the tail is slow.
		p50 := quantile(in, 0.50, func(b Bucket) uint32 { return b.P50 })
		p95 := quantile(in, 0.95, func(b Bucket) uint32 { return b.P95 })

		if p95 > 0 {
			out = append(out, Pt{At: a, P50: float64(p50), P95: float64(p95)})
		}
	}

	return out
}

// Pct formats a 0..1 ratio as a percentage with two decimals, never rounding
// a real failure up to "100.00%".
func Pct(r float64) string {
	p := r * 100
	if p > 99.99 && r < 1 {
		p = 99.99
	}

	return fmt.Sprintf("%.2f%%", p)
}

// related links each service to others worth checking next: up to five of
// the same category, and when the category has fewer than three, others to
// make three. Only a service with a status source is linked: a service that
// is coming soon has nothing to answer with, so a link to it is a dead end.
// The pages order the list by what people watch (see web's relatedOf).
func (e *Engine) related(snap *Snapshot) {
	live := func(o *Service) bool { return o.Present() && (o.Status != status.NoData || !o.Sourceless()) }

	for _, v := range snap.Services {
		for _, o := range snap.Services {
			if o == v || !live(o) || len(v.Related) >= relatedMax {
				continue
			}

			if o.Def.Category == v.Def.Category {
				v.Related = append(v.Related, o.Def)
			}
		}

		for _, o := range snap.Services {
			if len(v.Related) >= relatedFill {
				break
			}

			if o != v && live(o) && o.Def.Category != v.Def.Category {
				v.Related = append(v.Related, o.Def)
			}
		}
	}
}

// relatedMax is the most related services a page links; relatedFill is how
// many it links at least, from other categories when its own has too few.
const (
	relatedMax  = 5
	relatedFill = 3
)

// fastest ranks services by p95 TTFT over the last 15 minutes, per region.
// Services that asked not to be compared are left out.
func (e *Engine) fastest(c *catalog.Catalog, snap *Snapshot, now time.Time) {
	from := now.Add(-15 * time.Minute)
	best := map[string]map[uint32]Fast{}

	for _, m := range c.Monitors {
		if m.Mode != catalog.ModeInference || m.Provider != "" {
			continue
		}

		s := c.ServiceByID(m.ServiceID)
		if s == nil || s.HideComparisons {
			continue
		}

		by := map[string][]time.Duration{}

		for _, r := range e.rings[m.ID] {
			if !r.At.Before(from) && r.Class == probe.OK && r.TTFT > 0 {
				by[r.Region] = append(by[r.Region], r.TTFT)
			}
		}

		for region, ds := range by {
			if best[region] == nil {
				best[region] = map[uint32]Fast{}
			}

			p := Percentile(ds, 0.95)
			if cur, ok := best[region][s.ID]; !ok || p < cur.P95 {
				best[region][s.ID] = Fast{Service: s, Model: m.Name, P95: p}
			}
		}
	}

	for region, by := range best {
		list := make([]Fast, 0, len(by))
		for _, f := range by {
			list = append(list, f)
		}

		sort.Slice(list, func(i, j int) bool {
			if list[i].P95 != list[j].P95 {
				return list[i].P95 < list[j].P95
			}

			return list[i].Service.Slug < list[j].Service.Slug
		})

		snap.Fastest[region] = list
		snap.Regions = append(snap.Regions, region)
	}

	// Our own region first, then alphabetical.
	sort.Slice(snap.Regions, func(i, j int) bool {
		a, b := snap.Regions[i], snap.Regions[j]
		if (a == e.o.Region) != (b == e.o.Region) {
			return a == e.o.Region
		}

		return strings.Compare(a, b) < 0
	})
}

func (e *Engine) driftLeaders(snap *Snapshot) {
	for _, v := range snap.Services {
		if v.Def.HideComparisons {
			continue
		}

		for _, m := range v.Models {
			// A model with nothing to show has no page to link to.
			if m.HasDrift && m.Via == "" && m.Present() {
				snap.Drift = append(snap.Drift, Drift{Service: v.Def, Model: m, DriftScore: m.Drift})
			}
		}
	}

	sort.SliceStable(snap.Drift, func(i, j int) bool {
		return math.Abs(snap.Drift[i].Delta) > math.Abs(snap.Drift[j].Delta)
	})
}

// gatewayBad reports whether a gateway is itself in trouble: its own endpoint
// checks are failing, or enough of the providers behind it fail at once that the
// fault is the gateway's (see Gateway). e.mu held.
func (e *Engine) gatewayBad(g *catalog.Service, now time.Time) bool {
	by := map[string][]status.Status{}
	own := status.NoData

	for _, m := range g.Monitors {
		ev := e.eval(m, now)
		if ev.status == status.NoData {
			continue
		}

		switch m.Mode {
		case catalog.ModeInference:
			key := m.Provider
			if key == "" {
				key = m.Target
			}

			by[key] = append(by[key], ev.status)
		case catalog.ModeLiveness:
			own = status.Worst(own, ev.status)
		}
	}

	return own.Bad() || Gateway(by, status.NoData).Bad()
}
