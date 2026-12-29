package engine

import (
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Snapshot is everything the pages and the public API show, computed in one
// go and never changed afterwards. Handlers load it through an atomic pointer
// and read it without locks.
type Snapshot struct {
	// Unread are the stretches in which we read no service at all, and
	// UnreadSince is where that record starts, zero when there is none.
	Unread      []incident.Period
	UnreadSince time.Time

	At        time.Time
	Region    string
	Profile   string
	Heartbeat time.Time
	// MonitoringDegraded is set when the scheduler has not dispatched for more
	// than HeartbeatLimit. Pages then say so instead of blaming providers.
	MonitoringDegraded bool
	// Sample is set when any of the data shown was generated rather than
	// measured.
	Sample bool

	Services  []*Service
	Incidents []*incident.Incident // newest first: open ones and the last 90 days
	// Others are incidents of a provider's other products on its status
	// page (incident.Detail.Other), newest first. Incident lists show them;
	// no status, uptime, count or report total reads them.
	Others []*incident.Incident
	// LongRunning are the long-running regional events (incident.Detail.
	// LongRunning), newest first: open ones and those resolved in the last 90
	// days. Like Others they are listed and counted by nothing.
	LongRunning []*incident.Incident
	Fastest     map[string][]Fast // region → ranking, fastest first
	Regions     []string
	Drift       []Drift // the models whose score moved most
	// Waiting are the services that Public leaves out though they have an
	// official status page: it could not be read, and nothing else is known.
	Waiting []*Service
	Totals  Totals

	impact     []Upstream // see Impact
	bySlug     map[string]*Service
	byIncident map[uint64]*incident.Incident
	byMonitor  map[uint32]*Model
	public     *Snapshot // the view without no-data services; see Public
	full       *Snapshot // what a public one was made of, nil in any other
	catalog    *catalog.Catalog
}

// HeartbeatLimit is how stale the dispatch heartbeat may get.
const HeartbeatLimit = 3 * time.Minute

// Totals counts services by headline status.
type Totals struct {
	Monitored   int // services with any signal
	Operational int
	Degraded    int
	Partial     int
	Major       int
	NoData      int
	// Worst is the service to name in the hero line when something is wrong.
	Worst *Service
}

// Bad is the number of services that are not operational.
func (t Totals) Bad() int { return t.Degraded + t.Partial + t.Major }

// Service is the view of one service.
type Service struct {
	Def *catalog.Service

	Status status.Status // the headline
	Source string        // which signal the headline came from

	// The three signals.
	Measured    status.Status
	MeasuredVia string // gateway name, when the only measurements are through one
	LiveModels  int    // models with fresh data
	Official    status.Status
	OfficialAt  time.Time
	OfficialMsg string
	// OfficialLast is when the official page was last read, however long ago;
	// zero when it was not since the start. OfficialAt is zero once that
	// reading is too old to go by.
	OfficialLast time.Time
	// OfficialTitle is the page's title of the incident it reports now, ""
	// when it reports none or gives none.
	OfficialTitle string
	// Maintenance says that the official page reports scheduled maintenance
	// running now; OfficialMsg names it. It is not a problem (OfficialStatus).
	Maintenance bool
	// Unmonitored says that the official page was read and monitors none of
	// the parts it lists, so it gives no status.
	Unmonitored bool
	// LastUnmonitored is the same of the last reading there was, however old:
	// a page out of reach at this moment is not known to monitor its parts now.
	LastUnmonitored bool
	Crowd           CrowdView

	// Since is the first moment we read this service; zero when we never
	// have. Nothing before it is known to us.
	Since time.Time
	// Gaps are the stretches of the last 24 hours in which we could not read
	// this service at all. What happened in them is not known.
	Gaps []incident.Period
	// Unread is the same as far back as the record goes (unread.go).
	Unread []incident.Period
	// CallsUnpaid is set while the daily budget does not hold a day of the
	// model calls (BudgetHolds): no page then says how often one is made.
	CallsUnpaid bool
	// LongEvents is every open long-running regional event, each with its
	// own title and start; LongRunning is the one of them that began first.
	LongEvents []*incident.Incident
	// LongRunningMsg is the official page's live title of its long-running
	// regional events, "" when it holds none.
	LongRunningMsg string

	// Which signals this service has at all. HasM is a call or an endpoint
	// check of ours; a website check is not one.
	HasM, HasO, HasR bool
	NotMonitored     bool // it has API monitors, but no key is configured
	// Reached says that its own check that the API server answers runs on
	// this instance: the service has one, and its key is set. A provider
	// reached only through a gateway is not.
	Reached bool
	// EndpointOnly: the models of this service are called, but every call is
	// refused on our side, so the measured status comes from its endpoint
	// checks alone and there is no model figure to show.
	EndpointOnly bool
	// OneModel says that this instance calls only one of the several models it
	// lists for the service: its calls speak for that model alone (I167).
	OneModel bool
	// PageLists says that the last reading of the official page lists an
	// open incident.
	PageLists bool
	// WebsiteCheck is what our checks of its public website found, for a
	// service we have no call or endpoint check of. A website that answers
	// is not the product working: this is a note on the service's own page
	// and never the source of Status, of a figure or of an incident.
	WebsiteCheck status.Status
	Sample       bool

	// LastCheck is the newest reading of any kind, the official page's too.
	// MeasuredAt is the newest result that Measured stands on: a call or an
	// endpoint check of ours. It is zero while there is none.
	LastCheck, MeasuredAt time.Time
	P95Now                time.Duration // p95 TTFT of the live window

	Trend

	Models []*Model
	Open   *incident.Incident
	// AlsoOpen are its other open incidents: a page may list several at once.
	AlsoOpen []*incident.Incident
	Recent   []*incident.Incident
	// LongRunning is the open long-running regional event, or nil. It is in
	// neither Open nor Recent.
	LongRunning *incident.Incident
	// Failures are the failed checks of the last 24 hours, newest first:
	// what "Errors · 24 hours" is made of.
	Failures []Failure
	Related  []*catalog.Service
}

// Trend is the slow-moving part of a view, rebuilt once a minute.
type Trend struct {
	HasUptime bool
	Uptime24h float64 // 0..1
	Uptime90d float64
	Has90d    bool
	Errors24h float64
	// Few24h and FewLong say that calls of ours ran in the window and are
	// fewer than a figure needs (MinFigureCalls): HasUptime or Has90d is then
	// false, and a page says why.
	Few24h, FewLong bool
	// Reach says that the figures above come only from checks that the
	// service's API server answers: no model call stands behind them. Such a
	// figure is not uptime, and a page must not call it that.
	Reach   bool
	P95Hour time.Duration // p95 first token over the last hour
	Spark   []float64     // 24 values, oldest first; NaN where empty
	// SparkEnd and SparkStep say what the slots are: slot i covers SparkStep
	// from SparkEnd minus (24-i) steps. SparkPoints counts the filled ones.
	SparkEnd    time.Time
	SparkStep   time.Duration
	SparkPoints int
	SparkKind   string // "ttft" or "success"
	Days        []Day  // 90 days, oldest first
	Series      map[string][]Pt
}

// Called24h reports whether checks of ours ran in the last 24 hours, whether
// or not there are enough of them for a figure.
func (t Trend) Called24h() bool { return t.HasUptime || t.Few24h }

// Day is one bar of the 90-day strip.
type Day struct {
	Date   time.Time
	Status status.Status
	Uptime float64
	// Measured says that Uptime is a figure of ours for this day. A day can
	// have a status without it: an incident read from the provider's page
	// gives the day a colour and no uptime. Such a day is not a day at 0%.
	Measured bool
	// Calls says that model calls of ours ran on the day, for the service or
	// through a gateway, whether or not the service's figures are those
	// calls. A month whose days are mostly not such days is no month of
	// uptime (I39).
	Calls bool
	// Failed is how many of our checks failed on the day: the checks that
	// count against the provider, not those whose failure was ours.
	Failed int
	// Checks is how many checks Uptime is a share of, and Few says they are
	// fewer than a figure needs (MinFigureCalls).
	Checks int
	Few    bool
	Tip    string
}

// Pt is one point of the TTFT chart, in milliseconds.
type Pt struct {
	At       time.Time
	P50, P95 float64
}

// Chart ranges.
const (
	Range24h = "24h"
	Range7d  = "7d"
	Range30d = "30d"
)

// Ranges in display order.
var Ranges = []string{Range24h, Range7d, Range30d}

// Model is one probed model: a row of the models table and a page of its own.
type Model struct {
	Monitor *catalog.Monitor
	Slug    string // URL segment
	Name    string
	Tier    string // "Flagship", "Cheap" or "Gateway"
	Every   time.Duration
	// Closer is the shorter interval it is also called at, at most, while
	// there is a problem and as far as the day's budget allows. 0: none.
	Closer  time.Duration
	Via     string // gateway name for a "via OpenRouter" row
	ViaSlug string

	Status       status.Status
	NotMonitored bool
	Sample       bool
	Window       Window

	Trend

	HasDrift bool
	Drift    DriftScore
}

// DriftScore is a model's latest quality score and how it moved.
type DriftScore struct {
	Score float64   // 0..100
	Avg14 float64   // 14-day average
	Delta float64   // Score - Avg14
	Trend []float64 // daily scores, oldest first
	At    time.Time
	First time.Time // the first run we hold
}

// Drift is one row of the drift leaderboard.
type Drift struct {
	Service *catalog.Service
	Model   *Model
	DriftScore
}

// Fast is one row of "Fastest right now".
type Fast struct {
	Service *catalog.Service
	Model   string
	P95     time.Duration
}

// Service returns a service by slug or alias, or nil.
func (s *Snapshot) Service(name string) *Service {
	if v := s.bySlug[name]; v != nil {
		return v
	}

	if s.catalog != nil {
		if def := s.catalog.Resolve(name); def != nil {
			return s.bySlug[def.Slug]
		}
	}

	return nil
}

// Incident returns an incident by ID, or nil.
func (s *Snapshot) Incident(id uint64) *incident.Incident { return s.byIncident[id] }

// ModelByMonitor returns the model view of a monitor, or nil.
func (s *Snapshot) ModelByMonitor(id uint32) *Model { return s.byMonitor[id] }

// Catalog returns the catalog the snapshot was built from.
func (s *Snapshot) Catalog() *catalog.Catalog { return s.catalog }

// Model finds a model of this service by URL segment.
func (v *Service) Model(slug string) *Model {
	for _, m := range v.Models {
		if m.Slug == slug {
			return m
		}
	}

	return nil
}

// ModelSlug turns a model ID into a URL segment: "anthropic/claude-x:beta"
// becomes "anthropic-claude-x-beta".
func ModelSlug(id string) string {
	var b strings.Builder

	dash := true

	for _, r := range strings.ToLower(id) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' {
			b.WriteRune(r)

			dash = false

			continue
		}

		if !dash {
			b.WriteByte('-')

			dash = true
		}
	}

	return strings.Trim(b.String(), "-.")
}

// Sourceless reports whether nothing gives the service a status: we read no
// status page of its own, and our calls have never given it one. That is a
// service we do not call at all, and also one we are set up to call whose
// calls have produced nothing: a key that the provider or the gateway
// refuses is the usual reason. Such a service is in the catalog on purpose
// and is shown as "coming soon".
//
// It does not flicker. A website check plays no part, and a service that we
// have measured keeps its history, so one missing result does not make it
// sourceless.
func (v *Service) Sourceless() bool {
	if v == nil || v.HasO {
		return false
	}

	return !v.HasM || (v.Measured == status.NoData && !v.Called24h() && !v.Has90d && !v.FewLong)
}

// Present reports whether the service has anything to show: a current status
// from any signal, history, a recent incident, or the note of a website
// check. A service that waits for its first result (a status page not read
// yet, a key with no answer yet) is not present. One whose page was read and
// monitors nothing is: its page says so. One that has no source at
// all is: it is shown as coming soon, whether or not a website check of it
// has a fresh result. Present is not "has a status".
func (v *Service) Present() bool {
	return v != nil && (v.Status != status.NoData || v.Called24h() || len(v.Recent) > 0 || v.WebsiteCheck != status.NoData || v.Unmonitored || v.Sourceless())
}

// Present reports whether the model has a current result or history.
func (m *Model) Present() bool {
	return m != nil && (m.Status != status.NoData || m.Called24h())
}

// Public returns the snapshot as pages show it: without the services and
// models that have no data. They appear by themselves in the first snapshot
// built after their first result. The receiver is not changed.
func (s *Snapshot) Public() *Snapshot {
	if s.public != nil {
		return s.public
	}

	c := *s
	c.Services = make([]*Service, 0, len(s.Services))
	c.bySlug = make(map[string]*Service, len(s.Services))
	c.Totals.NoData = 0
	c.Waiting = nil

	for _, v := range s.Services {
		if !v.Present() {
			if v.HasO {
				c.Waiting = append(c.Waiting, v)
			}

			continue
		}

		shown := *v
		shown.Models = make([]*Model, 0, len(v.Models))

		for _, m := range v.Models {
			if m.Present() {
				shown.Models = append(shown.Models, m)
			}
		}

		c.Services = append(c.Services, &shown)
		c.bySlug[v.Def.Slug] = &shown
	}

	c.public, c.full = &c, s

	return &c
}

// Full returns the snapshot a public one was made of, with the services and
// models that have no data; of any other it is the snapshot itself.
func (s *Snapshot) Full() *Snapshot {
	if s.full != nil {
		return s.full
	}

	return s
}

// WeCall ends "the only … model" of a OneModel service. Where a model of it is
// also called through a gateway, the one is the only one we call directly.
func (v *Service) WeCall() string {
	for _, m := range v.Models {
		if m.Via != "" && !m.NotMonitored && !m.Monitor.Off() {
			return "we call directly"
		}
	}

	return "we call"
}
