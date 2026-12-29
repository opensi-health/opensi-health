package incident

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Rules of the incident lifecycle.
const (
	// OpenAfter is how many consecutive bad windows open an incident.
	OpenAfter = 2
	// ResolveAfter is how long a service must stay operational before its
	// incident is resolved.
	ResolveAfter = 10 * time.Minute

	seriesLead = 20 // minutes of chart kept from before the incident opened
	seriesMax  = 360
)

// Observation is what the engine knows about one service at one minute.
type Observation struct {
	ServiceID uint32
	Service   string
	Name      string
	Status    status.Status
	// Fresh is set when at least one new probe result arrived since the
	// previous observation. A window that merely re-reads the same failed
	// probe is not a second bad window.
	Fresh bool
	// Success is the lowest success rate among the service's monitors.
	Success    float64
	HasSuccess bool
	// Worst is the lowest success rate that may be told as the worst point,
	// where HasWorst is set: a window with one failed call alone gives none.
	Worst    float64
	HasWorst bool
	// HealthyAt is when the official page was read, where that reading reports
	// no problem; zero where it reports one or could not be read.
	HealthyAt time.Time
	// Lone is the one model of several that we call, while it alone fails.
	Lone string
	// Source is where the status came from: "measured" or "official".
	Source string

	Reports    int     // user reports in the last hour
	Baseline   float64 // usual reports for this hour
	CrowdSpike bool

	OfficialBad     bool
	OfficialStarted time.Time // the vendor's own start time, if it gives one
	OfficialTitle   string
	Restored        bool // the official fields are what was stored before a restart
	// OfficialModel is the one model the vendor's incident is about, on a
	// page that files an incident per model.
	OfficialModel string
	// OfficialImpact is the vendor's own mark of it (probe.OfficialState).
	OfficialImpact string
	// OfficialParts is the parts the page names on it, one to a line.
	OfficialParts string
	// What the vendor's page says about the incident it closed last: its
	// title and its own end time. Zero when the page has said nothing.
	OfficialResolved      time.Time
	OfficialResolvedTitle string
	// The window of impact the page's resolved or postmortem update states
	// for that incident, when it states one. Zero otherwise.
	OfficialImpactStart time.Time
	OfficialImpactEnd   time.Time

	Affected []string
	Healthy  []string
	Region   string
	// Reach is set when the status stands on our checks that the API server
	// answers, and on no model call (see Detail.Reach).
	Reach  bool
	Sample bool

	// Other is set on the observation of another product on the provider's
	// page (see Detail.Other): the owner of the page. It is followed apart
	// from the service's own incidents, and what it opens never sets the
	// service's status.
	Other string

	// LongRunning is set on the observation of the long-running regional
	// events of the provider's page (see Detail.LongRunning), followed apart
	// like Other. LongRegions says where they are. OfficialStarted is the
	// start of the newest of them.
	LongRunning bool
	LongRegions string

	// FirstRead is when we first read the service; zero when we never have.
	FirstRead time.Time

	// Remarks are what the page's words about its open incident say of other
	// providers. ClosedRemarks are those of the incident it closed last,
	// which ClosedTitle and ClosedStarted name.
	Remarks       []Remark
	ClosedRemarks []Remark
	ClosedTitle   string
	ClosedStarted time.Time

	// Listed is set when the official page was read in a format that lists
	// its incidents: Notices is then every open one that counts here, and
	// Ended those the page says are over. Headline is the page's own words
	// for how it is, "" when it has none.
	Listed   bool
	Notices  []Notice
	Ended    []EndedNotice
	Headline string
	// Quiet is set when that page was read, lists no open incident, and
	// gives no status because it monitors none of its parts: what it no
	// longer lists is over, though it does not call the service fine.
	Quiet bool

	// Owner is whose status page it is, where it is not the service's own.
	Owner string
}

type state struct {
	bad      int
	firstBad time.Time
	okSince  time.Time
	// counted is what ResolveAfter is counted from: okSince, unless we read
	// nothing for that long (see good).
	counted time.Time
	// resumed: okSince was stored before a restart, and no reading with no
	// problem has come since.
	resumed bool
	open    *Incident
	pre     []Point
	worst   []float64 // of each point of pre; 1 where nothing was measured
	ack     time.Time // when the vendor's page first said so in this bad run
	crowd   bool      // the crowd-spike line has been written
	recover bool      // the "recovering" line has been written
	seenOK  bool      // this lane has had an operational observation
	// parked are further open long-running incidents of the service. They
	// close when open does: one reading covers all long-running events.
	parked []*Incident
	// green: the page lists the incident while it shows no problem.
	green bool
	// healthy counts the readings of the page that reported no problem since
	// it last reported one, and healthyAt is when the newest was taken.
	healthy   int
	healthyAt time.Time
	// pageFirst: the problem in this lane was the page's first (takeOver).
	pageFirst bool
	// restored: its incident was open when the process started.
	restored bool
	// unsure: the level it had then is not known for certain. Current holds
	// its worst one, or none, until a reading gives the level.
	unsure bool
	// readAt is when its incident was last read, zero after a restart.
	readAt time.Time
}

// seen keeps that the incident was read at now. It reports whether that came
// after so long without a reading that how bad it was meanwhile is not known,
// and records it (Detail.LevelGap).
func (s *state) seen(o Observation, now time.Time) bool {
	if o.Status == status.NoData {
		return false
	}

	gap := !s.readAt.IsZero() && now.Sub(s.readAt) > startSlack && !s.open.Detail.LevelGap
	s.readAt = now

	if gap {
		s.open.Detail.LevelGap = true
	}

	return gap
}

// MissedLevel reports whether how bad an open incident was is not known for a
// stretch of gaps, the time without a reading of it: more than startSlack of
// it fell in one of them.
func MissedLevel(inc *Incident, gaps []Period, now time.Time) bool {
	return inc.Open() && slices.ContainsFunc(gaps, func(p Period) bool {
		from, to := p.From, p.To
		if from.Before(inc.StartedAt) {
			from = inc.StartedAt
		}

		if to.After(now) {
			to = now
		}

		return to.Sub(from) > startSlack
	})
}

// SetLevelGap records Detail.LevelGap on the followed incidents of ids. It is
// for boot: a restored incident has no reading to count a gap from (seen).
func (m *Manager) SetLevelGap(ids map[uint64]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	set := func(s *state) {
		for _, inc := range append([]*Incident{s.open}, s.parked...) {
			if inc != nil && ids[inc.ID] {
				inc.Detail.LevelGap = true
			}
		}
	}

	for _, lane := range []map[uint32]*state{m.st, m.other, m.long} {
		for _, s := range lane {
			set(s)
		}
	}

	for _, ns := range m.sets {
		for _, t := range ns.tracks {
			set(t)
		}
	}
}

// eased reports whether a reading's level is lower only than a level that is
// not known to be the last one: no news, and nobody is alerted. It is asked
// once for each reading that gives a level.
func (s *state) eased(level status.Status) bool {
	was := s.unsure
	s.unsure = false

	return was && level < s.open.Level() || s.open.LevelUnknown() && level <= s.open.Severity
}

// resume takes up what was stored of an incident that had no problem when the
// process stopped: when that began is when it ends, if the problem stays away.
func (s *state) resume(inc *Incident) {
	if at := inc.Detail.RecoveringSince; !at.IsZero() {
		s.okSince, s.counted, s.resumed, s.recover = at, at, true, true
	}
}

// good takes a reading with no problem. The wait of ResolveAfter is counted
// from the first one. After a restart that came back later than that, nothing
// was read for most of the wait: it is counted again, and the end stays.
func (s *state) good(now time.Time) {
	switch {
	case s.okSince.IsZero():
		s.okSince, s.counted = now, now
	case s.resumed && now.Sub(s.okSince) >= ResolveAfter:
		s.counted = now
		s.open.Detail.Timeline = append(s.open.Detail.Timeline, Entry{
			At: now, Tone: ToneInfo, Text: "We restarted in between, and may have missed some readings.",
		})
	}

	s.resumed = false
}

// Manager is the incident state machine. Observe must be called once a minute
// per service; the manager is otherwise passive.
type Manager struct {
	mu    sync.Mutex
	st    map[uint32]*state
	other map[uint32]*state // incidents of the provider's other products
	long  map[uint32]*state // long-running regional events
	// sets are the incidents followed one by one, by the provider's own id.
	sets map[setKey]*noticeSet
}

// NewManager returns an empty manager.
func NewManager() *Manager {
	return &Manager{
		st: map[uint32]*state{}, other: map[uint32]*state{}, long: map[uint32]*state{}, sets: map[setKey]*noticeSet{},
	}
}

// lane is where the state of an observation or an incident is kept.
func (m *Manager) lane(other string, long bool) map[uint32]*state {
	switch {
	case long:
		return m.long
	case other != "":
		return m.other
	}

	return m.st
}

// dropRecovery takes the time without a problem from an open incident whose
// row may not have kept that the problem came back, and reports whether it did.
func dropRecovery(inc *Incident) bool {
	if !inc.Recovering() || inc.Detail.RecoverySaved {
		return false
	}

	inc.Detail.RecoveringSince = time.Time{}
	inc.Summary = Summarise(inc, time.Now())

	return true
}

// Restore re-opens the incidents that were open when the process last
// stopped, and remembers the closed ones their provider could open again.
func (m *Manager) Restore(open []Incident) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i := range open {
		inc := open[i]
		dropRecovery(&inc)

		unsure := inc.Detail.LevelNow == ""
		inc.Detail.LevelNow = ""
		named := inc.Detail.VendorID != ""
		key := setKey{service: inc.ServiceID, other: inc.Detail.Other != "", long: inc.Detail.LongRunning}

		if !inc.Open() {
			if named {
				set := m.set(key)
				set.closed = append(set.closed, &inc)
			}

			continue
		}

		if named {
			set := m.set(key)
			t := &state{open: &inc, bad: OpenAfter, firstBad: inc.StartedAt, restored: true, unsure: unsure}
			t.resume(&inc)
			set.tracks = append(set.tracks, t)

			continue
		}

		lane := m.lane(inc.Detail.Other, inc.Detail.LongRunning)
		if inc.Detail.LongRunning {
			keepLong(lane, &inc)
			continue
		}

		s := &state{open: &inc, bad: OpenAfter, firstBad: inc.StartedAt, restored: true, unsure: unsure}
		s.resume(&inc)
		lane[inc.ServiceID] = s
	}

	m.handedOn(open)
}

// keepLong puts an open long-running incident in its lane. The oldest is the
// one the readings are followed on; any other is parked beside it.
func keepLong(lane map[uint32]*state, inc *Incident) {
	s := lane[inc.ServiceID]
	if s == nil {
		s = &state{}
		lane[inc.ServiceID] = s
	}

	switch {
	case s.open == nil:
		s.open, s.bad, s.firstBad = inc, OpenAfter, inc.StartedAt
		s.okSince, s.recover = time.Time{}, false
	case inc.StartedAt.Before(s.open.StartedAt):
		s.parked = append(s.parked, s.open)
		s.open, s.firstBad = inc, inc.StartedAt
	default:
		s.parked = append(s.parked, inc)
	}

	// Only the one the readings were followed on has this stored.
	s.resume(inc)
}

// Open returns a copy of the open incident of a service that is shown for
// it, if any: the most severe, then the newest.
func (m *Manager) Open(service uint32) (Incident, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.shown(service, false)
}

// OpenOther is Open for the other products on the service's status page.
func (m *Manager) OpenOther(service uint32) (Incident, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.shown(service, true)
}

// OpenLong returns a copy of the open long-running regional event of a
// service that began first, if any.
func (m *Manager) OpenLong(service uint32) (Incident, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var first *Incident

	if s := m.long[service]; s != nil {
		first = s.open
	}

	if set := m.sets[setKey{service: service, long: true}]; set != nil {
		for _, t := range set.tracks {
			if first == nil || t.open.LongSince().Before(first.LongSince()) {
				first = t.open
			}
		}
	}

	if first == nil {
		return Incident{}, false
	}

	return clone(first), true
}

// ID derives the incident ID from its start and its service. It is needed
// for a URL before the row reaches MySQL, so it cannot be auto-incremented.
func ID(service uint32, started time.Time) uint64 {
	return uint64(started.Unix())*100000 + uint64(service%100000)
}

// Observe advances the state machine by one minute for one service and
// returns what happened, if anything.
func (m *Manager) Observe(o Observation, now time.Time) []Event {
	m.mu.Lock()
	defer m.mu.Unlock()

	var moved []Event

	if o.LongRunning {
		moved = m.graduate(o, now)
		if len(moved) > 0 && !o.Listed {
			return moved
		}
	}

	if m.listed(o) {
		return append(moved, m.observeNotices(o, now)...)
	}

	lane := m.lane(o.Other, o.LongRunning)

	s := lane[o.ServiceID]
	if s == nil {
		s = &state{}
		lane[o.ServiceID] = s
	}

	pt := Point{At: now, Success: 1}

	switch {
	case o.HasSuccess:
		pt.Success = o.Success
	case o.Status == status.NoData:
		pt.Success = math.NaN()
	case o.Status.Bad():
		// An official-only service has no success rate; draw the outage as
		// a step so the chart still shows when it happened.
		pt.Success = map[status.Status]float64{status.Degraded: 0.95, status.Partial: 0.7, status.Major: 0.2}[o.Status]
	}

	if s.open == nil {
		if s.pageFirst && s.lapsed(now) {
			s.forget()
		}

		if !math.IsNaN(pt.Success) {
			s.pre, s.worst = append(s.pre, pt), append(s.worst, o.worst())
			if len(s.pre) > seriesLead {
				s.pre, s.worst = s.pre[len(s.pre)-seriesLead:], s.worst[len(s.worst)-seriesLead:]
			}
		}

		if !o.Status.Bad() {
			if set := m.sets[setKey{service: o.ServiceID, other: o.Other != ""}]; set != nil && !o.LongRunning && o.Status == status.Operational {
				clear(set.pending)
			}

			if o.Status == status.Operational {
				s.seenOK = true
				s.forget()
			}

			return nil
		}

		if (o.OfficialBad || o.Source == "official") && s.ack.IsZero() {
			s.ack = now
		}

		if s.firstBad.IsZero() {
			s.firstBad = now
			s.bad = 1
		} else if o.Fresh {
			s.bad++
		}

		if s.bad < OpenAfter {
			return nil
		}

		return []Event{m.open(s, o, now)}
	}

	return m.advance(s, o, pt, now)
}

// graduate moves each open incident of the service that the page's reading
// now holds as long-running to the long-running events: the same incident
// under the same ID, not a resolved one. The service's own lane starts again,
// so an event elsewhere opens an incident of its own.
func (m *Manager) graduate(o Observation, now time.Time) []Event {
	list := o.Notices
	if !o.Listed {
		list = []Notice{{Notice: probe.Notice{Started: o.OfficialStarted, Region: o.LongRegions}}}
	}

	var out []Event

	for _, n := range list {
		if ev, ok := m.graduateOne(o, n, now); ok {
			out = append(out, ev)
		}
	}

	return out
}

func (m *Manager) graduateOne(o Observation, n Notice, now time.Time) (Event, bool) {
	same := func(s *state) bool {
		if s == nil || s.open == nil || !s.open.FromOfficial() {
			return false
		}

		if id := s.open.Detail.VendorID; id != "" && n.ID != "" {
			return id == n.ID
		}

		start := s.open.Detail.VendorStarted
		if start.IsZero() {
			start = s.open.OfficialStartedAt
		}

		// The database keeps milliseconds, so a stored start is compared to
		// the second.
		return sameStarts(start, n.Started)
	}

	main, set := m.st[o.ServiceID], m.sets[setKey{service: o.ServiceID}]
	at := -1

	if set != nil {
		at = slices.IndexFunc(set.tracks, same)
	}

	var inc *Incident

	switch {
	case same(main):
		inc = main.open
	case at >= 0:
		inc = set.tracks[at].open
	default:
		return Event{}, false
	}

	inc.Detail.Source = SourceOfficial
	inc.Detail.LongRunning, inc.Detail.LongRegions = true, n.Region
	if !n.Started.IsZero() {
		inc.Detail.VendorStarted = n.Started.UTC()
	}

	inc.Detail.RecoveringSince = time.Time{}

	where := ""
	if n.Region != "" {
		where = " in " + n.Region
	}

	inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{
		At: now, Tone: ToneInfo,
		Text: fmt.Sprintf("Open for more than %d days%s: now followed as a long-running regional event.", LongRunningAfter/(24*time.Hour), where),
	})
	inc.Summary = Summarise(inc, now)

	if at >= 0 && (main == nil || main.open != inc) {
		set.tracks = slices.Delete(set.tracks, at, at+1)
	} else {
		m.st[o.ServiceID] = &state{seenOK: main.seenOK}
	}

	if o.Listed {
		if n.ID != "" {
			inc.Detail.VendorID = n.ID
		}

		long := m.set(setKey{service: o.ServiceID, long: true})
		long.tracks = append(long.tracks, &state{open: inc, bad: OpenAfter, firstBad: inc.StartedAt})
	} else {
		keepLong(m.long, inc)
	}

	return Event{Kind: Updated, At: now, Incident: clone(inc)}, true
}

func (m *Manager) open(s *state, o Observation, now time.Time) Event {
	inc := &Incident{
		ID: ID(o.ServiceID, s.firstBad), ServiceID: o.ServiceID, Service: o.Service, ServiceName: o.Name,
		Severity: o.Status, Current: o.Status, StartedAt: s.firstBad,
		Detail: Detail{
			Models: o.Affected, Healthy: o.Healthy, MinSuccess: 1, PeakReports: o.Reports,
			Series: append([]Point(nil), s.pre...), Sample: o.Sample, Reach: o.Reach, Lone: o.Lone, PageFirst: s.pageFirst || o.Source != SourceOfficial && m.listedBefore(s, o),
			OpenedLevel: o.Status.Slug(), PageMark: ImpactUnmarked,
		},
	}

	if o.Source == SourceOfficial {
		inc.Detail.Source = SourceOfficial
		inc.Detail.OfficialTitle = titled(o.OfficialTitle)
		inc.Detail.Model = o.OfficialModel
		inc.Detail.Impact = o.OfficialImpact
		addParts(&inc.Detail, lines(o.OfficialParts))
		inc.Detail.Headline = OneLine(o.Headline)
		inc.Detail.PageOwner = o.Owner
		if inc.Detail.Impact == "" {
			inc.Detail.Impact = ImpactUnmarked
		}
	}

	if o.Other != "" {
		inc.Detail.Other = o.Other
		// Both lanes of a service may open in the same reading; a second
		// later keeps the derived IDs apart. Readings are a minute apart,
		// so no incident of the service's own starts then.
		inc.ID = ID(o.ServiceID, s.firstBad.Add(time.Second))
	}

	if o.LongRunning {
		inc.Detail.LongRunning, inc.Detail.LongRegions = true, o.LongRegions
		inc.ID = ID(o.ServiceID, s.firstBad.Add(2*time.Second))
	}

	if o.Source == SourceOfficial {
		if !o.OfficialStarted.IsZero() {
			inc.Detail.VendorStarted = o.OfficialStarted.UTC()
		}

		// The page reported it at our first reading of the service: we did
		// not see it start.
		inc.Detail.AlreadyOpen = !s.seenOK && !o.FirstRead.IsZero() && s.firstBad.Sub(o.FirstRead) <= FirstReadWindow &&
			!o.OfficialStarted.After(o.FirstRead)
	}

	if o.Region != "" {
		inc.Detail.Regions = []string{o.Region}
	}

	// Only a measured point is a success rate; the step drawn for an
	// official-only service is not.
	for _, w := range s.worst[:len(inc.Detail.Series)] {
		inc.Detail.MinSuccess = min(inc.Detail.MinSuccess, w)
	}

	if o.Source == "official" {
		// The vendor's page is how we learned of it. The first line of the
		// timeline says so; the acknowledgement is recorded without another.
		inc.OfficialStartedAt = acknowledged(s, o, now)
	}

	for m.taken(inc.ServiceID, inc.ID) {
		inc.ID += 100000 // the same service, a second later
	}

	first := "Our probes see " + symptom(o.Status) + on(o.Affected) + from(o.Region) + "."
	if inc.ServerCheck() {
		first = serverLine(o.Region)
	}

	if o.Source == "official" {
		first = "The official status page reports a problem"
		if inc.Detail.OfficialTitle != "" {
			first = officialListsLine + "“" + inc.Detail.OfficialTitle + "”"
		}

		first += ". " + inc.ShownLine()
	}

	// The first line is of the reading the incident is dated from, when the
	// page reported no problem.
	if s.pageFirst && o.Source == SourceOfficial {
		first = "Our checks still found a problem after the official status page reported none."
	}

	// What opened it: our own checks, or the provider's page saying so on
	// consecutive readings. Nothing was measured in the second case.
	opened := measuredOpened
	if o.Source == SourceOfficial {
		opened = fmt.Sprintf("Incident opened: the official status page reported a problem on %d readings in a row.", OpenAfter)
	}

	inc.Detail.Timeline = []Entry{
		{At: s.firstBad, Text: first, Tone: ToneBad},
		{At: now, Text: opened, Tone: ToneBad},
	}

	if inc.Detail.AlreadyOpen {
		inc.Detail.Timeline = alreadyLines(inc)
	}

	pageMarked(inc, o)

	s.open, s.okSince, s.crowd, s.recover = inc, time.Time{}, false, false
	s.readAt = now
	m.note(s, o, now)
	remark(inc, o.Remarks, now)

	inc.Summary = Summarise(inc, now)

	return Event{Kind: Opened, At: now, Incident: clone(inc)}
}

// pageMarked keeps the highest mark the page itself gave (Detail.PageMark),
// and reports whether it changed. What was stored before a restart is no
// reading of the page. One opened before the mark was kept takes none.
func pageMarked(inc *Incident, o Observation) bool {
	was := inc.Detail.PageMark

	switch {
	case was == "" || o.Restored || o.Source != SourceOfficial && !o.OfficialBad:
	case o.OfficialImpact == probe.ImpactHigher:
		inc.Detail.PageMark = probe.ImpactHigher
	case o.OfficialImpact == probe.ImpactMinor && was == ImpactUnmarked:
		inc.Detail.PageMark = probe.ImpactMinor
	}

	return inc.Detail.PageMark != was
}

// mark keeps the highest mark the vendor gave an open incident, and reports
// whether it changed. A problem that our own checks see is more than the
// vendor's minor one. An incident stored without a mark takes none.
// shown is the status this reading gives the incident (severityOf).
func mark(inc *Incident, o Observation, shown status.Status, now time.Time) bool {
	was, minor := inc.Detail.Impact, inc.Minor()

	switch {
	case was == "" || was == probe.ImpactHigher:
	case o.Status.Bad() && o.Source != SourceOfficial, o.OfficialBad && o.OfficialImpact == probe.ImpactHigher:
		inc.Detail.Impact = probe.ImpactHigher
	case o.OfficialBad && o.OfficialImpact == probe.ImpactMinor:
		inc.Detail.Impact = probe.ImpactMinor
	}

	switch {
	case minor && !inc.Minor() && (!o.Status.Bad() || shown == inc.Current):
		// The mark goes and no line says the level changed: say so.
		inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{
			At: now, Text: "It is no longer counted as minor.", Tone: ToneBad,
		})
		inc.Summary = Summarise(inc, now)
	case !minor && restate(inc):
		inc.Summary = Summarise(inc, now)
	}

	return inc.Detail.Impact != was
}

func (m *Manager) advance(s *state, o Observation, pt Point, now time.Time) []Event {
	inc := s.open
	was := inc.Detail.RecoveringSince

	if !math.IsNaN(pt.Success) {
		if len(inc.Detail.Series) < seriesMax {
			inc.Detail.Series = append(inc.Detail.Series, pt)
		}

		inc.Detail.MinSuccess = min(inc.Detail.MinSuccess, o.worst())
	}

	m.note(s, o, now)

	gap := s.seen(o, now)
	noted := remark(inc, o.Remarks, now) || gap
	noted = pageMarked(inc, o) || noted
	if closedIs(inc, o.ClosedTitle, o.ClosedStarted) {
		noted = remark(inc, o.ClosedRemarks, now) || noted
	}

	if o.LongRunning && o.LongRegions != "" {
		inc.Detail.LongRegions = o.LongRegions
	}

	// The page may name the incident a reading or two after it shows it. What
	// was stored before a restart is no such reading: it can be the page's
	// headline, stored where a title goes.
	if inc.FromOfficial() && inc.Detail.OfficialTitle == "" && !o.Restored {
		inc.Detail.OfficialTitle = titled(o.OfficialTitle)
		inc.Detail.Model = o.OfficialModel
	}

	if inc.FromOfficial() && o.OfficialBad {
		noted = addParts(&inc.Detail, lines(o.OfficialParts)) || noted
	}

	var events []Event

	if mark(inc, o, o.Status, now) {
		events = append(events, Event{Kind: Updated, Marked: true, At: now, Incident: clone(inc)})
	}

	s.readPage(o)

	// Kept while only our calls fail, for the incident they open after this one.
	if !(o.Restored && o.Source == SourceOfficial) && inc.onlyCalls(o, now) {
		inc.Summary, noted = Summarise(inc, now), true
	}

	switch {
	case o.Restored && o.Source == SourceOfficial && (s.resumed || o.Status == status.Operational):
		// What was stored of the page before a restart is no reading of it:
		// it ends nothing, and does not say that a problem is back.

	case inc.FromOfficial() && callsOnly(o) && !o.HealthyAt.IsZero():
		// The page reports no problem and only our calls see one. What they
		// see is not the page's word: the page's incident is followed to its
		// end, and they open their own after it.
		s.good(now)
		inc.Detail.StillBy = StillCalls
		m.recovers(s, o, now)

		if s.over(o, now) {
			events = append(events, m.settle(s, o, now)...)
		}

	case inc.FromOfficial() && callsOnly(o) && inc.Recovering() && (s.healthy > 0 || inc.Detail.StillBy == StillCalls):
		// The page reported no problem and can't be read now. Our calls open
		// their own incident after ResolveAfter; this one does not wait for it.
		if s.okSince.IsZero() {
			break
		}

		// Our calls are readings: after a restart the wait goes on by them.
		s.good(now)

		if s.over(o, now) {
			inc.Detail.StillBy = StillCalls
			events = append(events, m.settle(s, o, now)...)
		}

	case o.Status.Bad():
		s.okSince, s.recover, s.healthy = time.Time{}, false, 0
		inc.Detail.RecoveringSince, inc.Detail.StillBy = time.Time{}, ""

		if len(o.Affected) > 0 {
			inc.Detail.Models = union(inc.Detail.Models, o.Affected)
		}

		// Another model or the API server fails too: it is not that one's.
		if o.Lone == "" && (len(o.Affected) > 0 || o.Reach) {
			inc.Detail.Lone = ""
		}

		if eased := s.eased(o.Status); o.Status != inc.Current {
			inc.Current = o.Status
			if o.Status > inc.Severity {
				inc.Severity = o.Status
			}

			inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{
				At: now, Text: "Status changed to " + strings.ToLower(o.Status.Label()) + ".", Tone: ToneBad,
			})
			inc.Summary = Summarise(inc, now)

			if eased {
				inc.Detail.Unsent = append(inc.Detail.Unsent, now)
				events = unsent(events, inc)
				noted = true
			} else {
				events = append(events, Event{Kind: Updated, At: now, Incident: clone(inc)})
			}
		}

	case o.Status == status.Operational:
		s.good(now)
		inc.Detail.StillBy = ""
		m.recovers(s, o, now)

		if now.Sub(s.counted) >= ResolveAfter {
			events = append(events, m.settle(s, o, now)...)
		}
	}

	// When it was first without a problem, and that it no longer is, have to
	// outlast a restart: the change is saved.
	if inc.Open() && !inc.Detail.RecoveringSince.Equal(was) {
		inc.Summary, noted = Summarise(inc, now), true

		for i := range events {
			events[i].Incident = clone(inc)
		}
	}

	if noted && len(events) == 0 {
		events = append(events, Event{Kind: Noted, At: now, Incident: clone(inc)})
	}

	// status.NoData: we know nothing, so the incident neither worsens nor heals.
	return events
}

// note records the official acknowledgement and the crowd spike, once each.
func (m *Manager) note(s *state, o Observation, now time.Time) {
	inc := s.open

	if o.Reports > inc.Detail.PeakReports {
		inc.Detail.PeakReports = o.Reports
	}

	if o.OfficialBad && inc.OfficialStartedAt.IsZero() && o.Source != "official" {
		inc.OfficialStartedAt = acknowledged(s, o, now)

		text := acknowledgedLine
		if o.OfficialTitle != "" {
			text = acknowledgedQuote + o.OfficialTitle + "."
		}

		inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{At: now, Text: text, Tone: ToneOfficial})
		inc.Summary = Summarise(inc, now)
	}

	if o.CrowdSpike && !s.crowd {
		s.crowd = true
		text := "User reports climb well above the usual level for this hour."

		if o.Baseline >= 1 {
			text = fmt.Sprintf("User reports climb to %.0f× the usual level for this hour.", float64(o.Reports)/o.Baseline)
		}

		inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{At: now, Text: text, Tone: ToneInfo})
	}
}

// officialEnd records the end time the provider's page gives for an incident
// we learned of from that page. Its time is believed only when it is the same
// incident, after the incident began and not after our own first reading with
// no problem. A measured incident keeps the end we measured.
func (m *Manager) officialEnd(s *state, o Observation, now time.Time) {
	inc := s.open

	if !inc.FromOfficial() || !inc.Detail.OfficialResolvedAt.IsZero() || o.OfficialResolved.IsZero() {
		return
	}

	if inc.Detail.OfficialTitle != "" && titled(o.OfficialResolvedTitle) != inc.Detail.OfficialTitle {
		return
	}

	if !o.OfficialResolved.After(inc.StartedAt) || o.OfficialResolved.After(s.okSince) {
		return
	}

	inc.Detail.OfficialResolvedAt = o.OfficialResolved.UTC()
	if inc.Detail.OfficialTitle == "" {
		inc.Detail.OfficialTitle = titled(o.OfficialResolvedTitle)
	}

	inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{
		At:   now,
		Text: "The official status page gives " + inc.Detail.OfficialResolvedAt.Format("15:04") + " UTC as the end.",
		Tone: ToneOfficial,
	})

	// The provider's own window of impact, which the probe has checked
	// against when it posted and resolved the incident.
	if from, to := o.OfficialImpactStart, o.OfficialImpactEnd; !from.IsZero() && to.After(from) {
		inc.Detail.ImpactStart, inc.Detail.ImpactEnd = from.UTC(), to.UTC()
	}
}

// officialTitleMax bounds the provider's own name for an incident.
const officialTitleMax = 160

// OneLine is a provider's words on one line: every line break, control
// character and run of spaces is one space.
func OneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// titled is a provider's name for an incident as the pages show it: on one
// line, without a closing full stop, and cut to officialTitleMax characters.
func titled(s string) string {
	s = strings.TrimRight(OneLine(s), ". ")
	if r := []rune(s); len(r) > officialTitleMax {
		s = strings.TrimSpace(string(r[:officialTitleMax-1])) + "…"
	}

	return s
}

// acknowledged is when the vendor acknowledged the incident: its own start
// time when it gives a believable one, otherwise the moment we first saw the
// page say so, which may be before the incident opened. A vendor that
// backdates its incident to before our detection, or whose page already said
// so in our first bad window, gets no lead time attributed to us.
func acknowledged(s *state, o Observation, now time.Time) time.Time {
	at := now
	if !s.ack.IsZero() && s.ack.Before(at) {
		at = s.ack
	}

	if !o.OfficialStarted.IsZero() && o.OfficialStarted.Before(at) {
		at = o.OfficialStarted
	}

	return at
}

// Summarise writes the one-paragraph summary from a template. No LLM is
// involved: the text only ever states what was measured, or what the
// provider's page says, in the page's own words, with our label named as ours.
func Summarise(inc *Incident, now time.Time) string { return summarise(inc, now, true) }

// SummariseUndated is Summarise for a page that gives the provider's start,
// and when we first read it, on a line of its own: it does not say them.
func SummariseUndated(inc *Incident, now time.Time) string { return summarise(inc, now, false) }

func summarise(inc *Incident, now time.Time, dated bool) string {
	var b strings.Builder

	official := false

	switch {
	case !inc.FromOfficial() && inc.Detail.MinSuccess < 1 && len(inc.Detail.Series) > 0 && !inc.Detail.AlreadyOpen:
		failed := 1 - inc.Detail.MinSuccess

		if inc.ServerCheck() {
			b.WriteString(ofChecks(share(failed)))
		} else {
			// A handful of calls of ours, not everybody's.
			fmt.Fprintf(&b, "%s of our requests%s failed at the worst point", strings.TrimSuffix(share(failed), " of"), to(inc.Detail.Models))
		}
	case inc.FromOfficial():
		official = true
		b.WriteString(quoted(inc))
	case inc.ServerCheck():
		// The model calls beside the failed checks were answered.
		fmt.Fprintf(&b, "The %s API server did not answer our checks", inc.ServiceName)
	default:
		if inc.Severity == status.Degraded && len(inc.Detail.Models) > 0 {
			fmt.Fprintf(&b, "Slow or failing responses from %s", list(inc.Detail.Models))
		} else if inc.Severity == status.Degraded {
			fmt.Fprintf(&b, "%s was degraded, with slow or failing responses", inc.ServiceName)
		} else if !inc.OneLevel() {
			fmt.Fprintf(&b, "%s had a problem, %s at its worst", inc.ServiceName, inc.Severity.Shown())
		} else {
			fmt.Fprintf(&b, "%s had a %s", inc.ServiceName, strings.ToLower(inc.Severity.Label()))
		}
	}

	// A measured summary is one sentence that the duration ends; the page's
	// words are sentences of their own.
	stop := "."
	if official {
		stop = ""
	}

	// say ends a measured sentence with its duration, or says it on its own
	// after the page's words.
	say := func(measured, after string) {
		if official {
			b.WriteString(" " + after)
		} else {
			b.WriteString("; " + measured)
		}
	}

	switch {
	case inc.Detail.AlreadyOpen:
		// We did not see it start, so no duration is given.
		fmt.Fprintf(&b, "%s It was already open when we started watching on %s.", stop, inc.StartedAt.UTC().Format(dayFormat))

		if at := inc.Detail.VendorStarted; dated && !at.IsZero() {
			fmt.Fprintf(&b, " The provider says it started on %s.", at.UTC().Format(dayFormat))
		}

		switch {
		case inc.Recovering():
			b.WriteString(" " + recovering(inc, now))
		case !inc.Open():
			fmt.Fprintf(&b, " It was resolved on %s.", inc.Ended().UTC().Format(dayFormat))
		}
	case inc.Recovering():
		b.WriteString(stop + " " + recovering(inc, now))
	case inc.Open():
		long := Human(inc.ShownDuration(now))
		if len(inc.Detail.Periods) > 0 {
			long = inc.DurationWords(now)
		}

		say("ongoing for "+long+".", "Ongoing for "+long+".")
	default:
		long := inc.DurationText(now)
		say("the incident lasted "+long+".", "The incident lasted "+long+".")
	}

	endOurs := inc.EndIsOurs()

	switch {
	case !official:
	case endOurs && inc.StartIsOurs():
		b.WriteString(" Start and end are our own readings.")
	case endOurs:
		b.WriteString(ownEnd)
	case inc.StartIsOurs() && !inc.pageStart().IsZero():
		b.WriteString(" The start is our own reading.")
	}

	// The provider's start, and beside it when we first saw it.
	if at, known := inc.Began(); dated && official && known && !inc.Detail.AlreadyOpen && !inc.Detail.LongRunning &&
		inc.StartedAt.Sub(at) >= time.Minute {
		layout := "15:04 UTC"
		if at.UTC().Format(dayFormat) != inc.StartedAt.UTC().Format(dayFormat) {
			layout = stampFormat
		}

		fmt.Fprintf(&b, " The provider gives %s as the start; we first read it at %s.", at.UTC().Format(layout), inc.StartedAt.UTC().Format(layout))
	}

	if inc.Detail.LongRunning {
		where := ""
		if inc.Detail.LongRegions != "" {
			where = " in " + inc.Detail.LongRegions
		}

		fmt.Fprintf(&b, " It is a long-running regional event%s.", where)
	}

	if inc.Detail.Other != "" || inc.Detail.LongRunning {
		fmt.Fprintf(&b, " It does not count against %s’s status.", inc.ServiceName)
	}

	if len(inc.Detail.Healthy) > 0 && len(inc.Detail.Models) > 0 {
		fmt.Fprintf(&b, " %s %s unaffected.", capitalise(list(inc.Detail.Healthy)), wasWere(len(inc.Detail.Healthy)))
	}

	// A lead that rounds to no minutes is not claimed, here or in the lists.
	if d, ok := inc.Lead(); ok && d.Round(time.Minute) >= time.Minute {
		fmt.Fprintf(&b, " We detected it %s before the official status page.", Human(d.Round(time.Minute)))
	}

	return b.String()
}

// quoted is what the provider's page says of an incident, in its words, and
// then our label for it.
func quoted(inc *Incident) string {
	other := ""
	if inc.Detail.Other != "" {
		other = " on another " + inc.Detail.Other + " product"
	}

	title, head := inc.Detail.OfficialTitle, inc.Detail.Headline
	name := inc.ServiceName
	if inc.Detail.PageOwner != "" {
		name = inc.Detail.PageOwner
	}

	page := "The official " + name + " status page "

	// The page's headline may be all it gives: it is not quoted a second time
	// as an incident.
	if strings.EqualFold(title, titled(head)) {
		title = ""
	}

	// What the page says now of an open one, and what it said of one that is
	// over, or that it reported no more at the last reading.
	says, lists, reports, its := "says", "lists", "reports", "Its incident"
	if inc.quiet() {
		says, lists, reports, its = "said", "listed", "reported", "Its incident was"
	}

	var out string

	switch {
	case head != "" && other == "":
		out = page + says + ": “" + head + "”."
		if title != "" {
			out += " " + its + ": “" + title + "”."
		}
	case title != "":
		out = page + lists + " an incident" + other + ": “" + title + "”."
	default:
		out = page + reports + " a problem" + other + "."
	}

	// A closed one, and one with no problem at this reading, is said by its
	// worst level.
	// The page's one word is the level we show: said once.
	shown := inc.ShownLine()
	bare := strings.Replace(shown, " as a ", " as ", 1)

	if title == "" && other == "" && (strings.EqualFold("We show it as "+head+".", bare) || strings.EqualFold("We showed it as "+head+".", bare)) {
		return out
	}

	return out + " " + shown
}

// recovering is what is said of an open incident that had no problem at its
// last reading.
func recovering(inc *Incident, now time.Time) string {
	line := inc.FirstWithout(now)
	line = strings.ToUpper(line[:1]) + line[1:]

	// Where our calls still fail it closes whether or not the page can be read
	// again (see over).
	if inc.Detail.VendorID == "" && inc.Detail.StillBy == StillCalls {
		return line + ". The incident closes within " + Human(ResolveAfter) + " of that reading unless the status page shows a problem again."
	}

	rest := " with no problem."
	if inc.Detail.VendorID != "" {
		rest = "."
	}

	return line + ". The incident closes after " + Human(ResolveAfter) + rest
}

// FirstWithout says when we first read no problem of a recovering incident:
// "our first reading with no problem was at 11:02 UTC". It gives the time and
// no length up to now, as there may be minutes in which we read nothing.
func (i *Incident) FirstWithout(now time.Time) string {
	what := "with no problem"
	switch {
	case i.Detail.VendorID != "":
		what = "that no longer listed it as open"
	case i.Detail.StillBy == StillCalls:
		what = "with no problem on the status page"
	}

	at := i.Detail.RecoveringSince.UTC()
	day := ""

	if at.Format(time.DateOnly) != now.UTC().Format(time.DateOnly) {
		day = "on " + at.Format("2 Jan 2006") + " "
	}

	return "our first reading " + what + " was " + day + "at " + at.Format("15:04 UTC")
}

// Title is the page heading of an incident.
func Title(inc *Incident) string {
	if inc.Detail.LongRunning {
		return inc.ServiceName + " long-running regional event"
	}

	if l := inc.OtherLabel(); l != "" {
		return l + " " + strings.ToLower(inc.Severity.Label())
	}

	// One model's incident is not the whole provider's: the title says which.
	if model := cmp.Or(inc.Detail.Model, inc.Detail.Lone); model != "" {
		return inc.ServiceName + " " + strings.ToLower(inc.Severity.Label()) + " on " + model
	}

	return inc.ServiceName + " " + strings.ToLower(inc.Severity.Label())
}

// Human formats a duration the way the pages show it: "38 min", "2 h 5 min".
func Human(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)

	switch {
	case d < time.Minute:
		return "under a minute"
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m >= 24*60 && m%(24*60) < 60:
		return fmt.Sprintf("%d d", m/(24*60))
	case m >= 24*60:
		return fmt.Sprintf("%d d %d h", m/(24*60), (m%(24*60))/60)
	case m%60 == 0:
		return fmt.Sprintf("%d h", m/60)
	}

	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

func share(f float64) string {
	switch {
	case f >= 0.95:
		return "Nearly all"
	case f >= 0.85:
		return "About 9 in 10"
	case f >= 0.7:
		return "About 3 in 4"
	case f >= 0.6:
		return "About 2 in 3"
	case f >= 0.42:
		return "About half of"
	case f >= 0.28:
		return "About 1 in 3"
	case f >= 0.17:
		return "About 1 in 5"
	case f >= 0.07:
		return "About 1 in 10"
	}

	return fmt.Sprintf("About %.0f%% of", math.Max(f*100, 1))
}

func symptom(s status.Status) string {
	switch s {
	case status.Degraded:
		return "slow or failing responses"
	case status.Major:
		return "most requests failing"
	}

	return "failing requests"
}

func on(models []string) string {
	if len(models) == 0 {
		return ""
	}

	return " on " + list(models)
}

func to(models []string) string {
	if len(models) == 0 {
		return ""
	}

	return " to " + list(models)
}

func from(region string) string {
	if region == "" {
		return ""
	}

	return " from " + RegionName(region)
}

// RegionName turns a three-letter region code into a place name.
func RegionName(code string) string {
	switch strings.ToLower(code) {
	case "bom":
		return "Mumbai"
	case "fra":
		return "Frankfurt"
	case "cbf": // Council Bluffs: Google Cloud us-central1
		return "Iowa"
	case "iad":
		return "Virginia"
	case "sin":
		return "Singapore"
	case "sfo":
		return "San Francisco"
	case "lhr":
		return "London"
	case "nrt":
		return "Tokyo"
	}

	return strings.ToUpper(code)
}

// maxNamed is how many names a sentence lists before it counts instead.
const maxNamed = 3

func list(xs []string) string {
	if len(xs) > maxNamed {
		return fmt.Sprintf("%d models", len(xs))
	}

	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	case 2:
		return xs[0] + " and " + xs[1]
	}

	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

func wasWere(n int) string {
	if n == 1 {
		return "was"
	}

	return "were"
}

func capitalise(s string) string {
	if s == "" {
		return s
	}

	r, n := utf8.DecodeRuneInString(s)

	return string(unicode.ToUpper(r)) + s[n:]
}

// lines is the lines of s that hold something.
func lines(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '\n' })
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	for _, x := range a {
		seen[x] = true
	}

	for _, x := range b {
		if !seen[x] {
			a = append(a, x)
			seen[x] = true
		}
	}

	return a
}

// unsent gives the events of this reading made before it the list too: they
// hold the incident as it is stored.
func unsent(events []Event, inc *Incident) []Event {
	for i := range events {
		events[i].Incident = clone(inc)
	}

	return events
}

func clone(i *Incident) Incident {
	c := *i
	c.Detail.Models = append([]string(nil), i.Detail.Models...)
	c.Detail.Healthy = append([]string(nil), i.Detail.Healthy...)
	c.Detail.Regions = append([]string(nil), i.Detail.Regions...)
	c.Detail.Timeline = append([]Entry(nil), i.Detail.Timeline...)
	c.Detail.Unsent = append([]time.Time(nil), i.Detail.Unsent...)
	c.Detail.Series = append([]Point(nil), i.Detail.Series...)
	c.Detail.Parts = append([]string(nil), i.Detail.Parts...)
	c.Detail.Mentions = append([]Mention(nil), i.Detail.Mentions...)
	c.Detail.Denials = append([]Denial(nil), i.Detail.Denials...)
	c.Detail.Periods = append([]Period(nil), i.Detail.Periods...)

	if i.Detail.Cause != nil {
		cause := *i.Detail.Cause
		c.Detail.Cause = &cause
	}

	return c
}

// addParts adds the parts a page names to those already kept, up to
// probe.PartsMax, counts the rest, and reports whether that changed something.
// Names past the limit are not kept, so those of two readings cannot be told
// apart: the count is the most that one reading had beyond those kept, and is
// said as "at least".
func addParts(d *Detail, parts []string) bool {
	all, more := union(slices.Clone(d.Parts), parts), 0
	if len(all) > probe.PartsMax {
		all, more = all[:probe.PartsMax], len(all)-probe.PartsMax
	}

	more = max(more, d.MoreParts)
	changed := more != d.MoreParts || !slices.Equal(all, d.Parts)
	d.Parts, d.MoreParts = all, more

	return changed
}

// worst is what this reading adds to an incident's lowest success rate.
func (o Observation) worst() float64 {
	switch {
	case !o.HasSuccess:
		return 1
	case o.HasWorst:
		return o.Worst
	}

	return o.Success
}

// readPage counts the readings of the page that report no problem.
func (s *state) readPage(o Observation) {
	if o.HealthyAt.After(s.healthyAt) {
		s.healthy, s.healthyAt = s.healthy+1, o.HealthyAt
	}
}

// callsOnly reports whether it is our calls alone that see a problem.
func callsOnly(o Observation) bool {
	return o.Status.Bad() && o.Source != SourceOfficial && !o.OfficialBad
}

// recovers marks an open incident as having had no problem at this reading,
// and takes the end the page gives, if it gives one.
func (m *Manager) recovers(s *state, o Observation, now time.Time) {
	inc := s.open

	if inc.Detail.RecoveringSince.IsZero() {
		inc.Detail.RecoveringSince, inc.Detail.RecoverySaved = s.okSince, true
	}

	if !s.recover {
		s.recover = true
		text := "Success rate recovering."

		if len(o.Healthy) > 0 && len(inc.Detail.Models) > 0 && len(inc.Detail.Healthy) > 0 {
			text = "Success rate recovering; " + list(inc.Detail.Healthy) + " never affected."
		}

		if inc.ServerCheck() {
			text = serverBack
		}

		// No success rate was measured: say what the page says.
		if inc.FromOfficial() {
			text = "The official status page reports no problem."
		}

		inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{At: now, Text: text, Tone: ToneInfo})
	}

	m.officialEnd(s, o, now)
}

// settle closes an incident once nothing was wrong with it for ResolveAfter,
// and those parked beside it.
func (m *Manager) settle(s *state, o Observation, now time.Time) []Event {
	inc := s.open

	// The incident ended at the first reading with no problem. The
	// wait since then was our confirmation, not the provider's outage.
	// For an incident nobody measured, the provider's own end time is
	// the better one, when its page gave one we can believe.
	end := s.okSince
	if at := inc.Detail.OfficialResolvedAt; !at.IsZero() {
		end = at
	}

	inc.ResolvedAt, inc.Current = end, status.Operational
	inc.Detail.RecoveringSince = time.Time{}

	// The duration of an incident nobody measured is the window
	// the provider stated, or else runs from posted to resolved.
	if inc.FromOfficial() {
		inc.Detail.DurationSource = DurationPosted
		if inc.Detail.OfficialResolvedAt.IsZero() {
			inc.Detail.DurationSource = DurationRead
		}

		if !inc.Detail.ImpactStart.IsZero() {
			inc.Detail.DurationSource = DurationImpact
		}
	}

	// Our calls still show a problem where only the page stopped reporting one.
	if inc.Detail.StillBy == StillCalls {
		inc.Detail.StillBad, inc.Detail.StillModel = true, o.Lone
	}

	inc.sayWindow(now)
	inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{At: now, Text: resolvedText(inc, now), Tone: ToneOK})
	inc.Summary = Summarise(inc, now)

	events := []Event{{Kind: Resolved, At: now, Incident: clone(inc)}}

	for _, p := range s.parked {
		p.ResolvedAt, p.Current = end, status.Operational
		p.Detail.RecoveringSince = time.Time{}
		p.Detail.DurationSource = DurationRead
		p.Detail.Timeline = append(p.Detail.Timeline, Entry{At: now, Text: resolvedText(p, now), Tone: ToneOK})
		p.Summary = Summarise(p, now)

		events = append(events, Event{Kind: Resolved, At: now, Incident: clone(p)})
	}

	*s = state{seenOK: true}
	return append(events, m.follows(s, inc, o, now)...)
}
