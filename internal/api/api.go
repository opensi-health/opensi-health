// Package api is the JSON data API under /api/v1. Like the pages, the status
// endpoints read the engine's snapshot; only history (metrics, older
// incidents) reads MySQL.
package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Access is what an API key is allowed to do. It is produced by the account
// package from the team's plan; this package never looks at plan names.
type Access struct {
	TeamID uint64
	Plan   string
	// History is how far back the key may read; zero means unlimited.
	History time.Duration
}

// Deps wire the API.
type Deps struct {
	Engine *engine.Engine
	Store  *store.Store
	Now    func() time.Time
	// Authorize checks the X-API-Key header and counts the call against the
	// team's monthly quota. It returns an httpx.Error (401 or 429) on refusal.
	Authorize func(ctx *gofr.Context, key string) (Access, error)
	// Report counts a problem report (shared with the page form).
	Report func(ctx *gofr.Context, slug string) error
	// PublicLimit is the per-IP limiter for the endpoints that need no key.
	PublicLimit *httpx.Limiter
	BaseURL     string
	// Mine lists the services a team added for itself. Nil: there are none
	// on this instance.
	Mine func(ctx context.Context, acc Access) (any, error)
	// Site finds a submitted website. Nil: there is no such endpoint.
	Site func(host string) (SiteJSON, bool)
}

// API holds the handlers.
type API struct{ Deps }

// New builds the API.
func New(d Deps) *API {
	if d.Now == nil {
		d.Now = time.Now
	}

	if d.PublicLimit == nil {
		d.PublicLimit = httpx.NewLimiter(60, time.Minute)
	}

	return &API{d}
}

// Register adds the routes.
func (a *API) Register(app *gofr.App) {
	app.GET("/api/v1/status", a.status)
	app.GET("/api/v1/impact", a.impactAll)
	app.GET("/api/v1/impact/{slug}", a.impactOne)
	app.GET("/api/v1/services/{slug}", a.service)
	app.GET("/api/v1/monitors/{id}/metrics", a.metrics)
	app.GET("/api/v1/incidents", a.incidents)
	app.GET("/api/v1/drift/{monitor_id}", a.drift)
	app.POST("/api/v1/report/{slug}", a.report)

	if a.Site != nil {
		app.GET("/api/v1/sites/{host}", a.site)
	}

	app.GET("/api/v1/openapi.json", a.openapi)
	a.RegisterMine(app)
}

func (a *API) auth(ctx *gofr.Context) (Access, error) {
	key := httpx.From(ctx).Header.Get("X-API-Key")
	if key == "" {
		return Access{}, httpx.Unauthorized("send your API key in the X-API-Key header")
	}

	if a.Authorize == nil {
		return Access{}, httpx.Unauthorized("the data API is not enabled on this instance")
	}

	return a.Authorize(ctx, key)
}

// Signal is one of the three signals of a service.
type Signal struct {
	Status string     `json:"status"`
	Detail string     `json:"detail,omitempty"`
	At     *time.Time `json:"checked_at,omitempty"`
}

// ServiceJSON is a service as the API returns it.
type ServiceJSON struct {
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Status   string `json:"status"`
	Source   string `json:"source"`
	// Covers says which part of the service its official status page reports,
	// when that is not all of it.
	Covers   string  `json:"covers,omitempty"`
	Measured *Signal `json:"measured,omitempty"`
	Official *Signal `json:"official,omitempty"`
	Reports  struct {
		LastHour int  `json:"last_hour"`
		Spike    bool `json:"spike"`
	} `json:"user_reports"`
	// Uptime24h and Uptime90d are the share of our checks that succeeded.
	// UptimeBasis says what those checks were: "model_calls", or
	// "endpoint_answered" for a service whose only checks test that its API
	// server answers. Such a figure is not uptime: it is also given as
	// EndpointAnswered24h and EndpointAnswered90d, and the uptime fields
	// also carry it for clients that read them; they will stop doing so
	// in a later release.
	Uptime24h *float64 `json:"uptime_24h,omitempty"`
	Uptime90d *float64 `json:"uptime_90d,omitempty"`
	// Uptime90dDays is the number of days Uptime90d covers: from the first
	// day with a check of ours to today, up to 90. A figure is left out
	// when its window holds fewer checks than one needs.
	Uptime90dDays       int            `json:"uptime_90d_days,omitempty"`
	UptimeBasis         string         `json:"uptime_basis,omitempty"`
	EndpointAnswered24h *float64       `json:"endpoint_answered_24h,omitempty"`
	EndpointAnswered90d *float64       `json:"endpoint_answered_90d,omitempty"`
	P95TTFTms           *int64         `json:"p95_ttft_ms,omitempty"`
	OpenInc             *uint64        `json:"open_incident_id,omitempty"`
	Sample              bool           `json:"sample_data,omitempty"`
	URL                 string         `json:"url"`
	Models              []ModelJSON    `json:"models,omitempty"`
	Incidents           []IncidentJSON `json:"recent_incidents,omitempty"`
	// LongRunning is the open long-running regional event. It sets no status
	// and no figure of the service's, and is not among the recent incidents.
	LongRunning *IncidentJSON `json:"long_running_event,omitempty"`
	// LongRunningAll is the open ones we follow, each with its own title and
	// start, when there is more than one; long_running_event is then the one
	// that began first. At most 20 are followed at once.
	LongRunningAll []IncidentJSON `json:"long_running_events,omitempty"`
	// Uses and UsedBy are the links of the service, on its own endpoint.
	Uses   []UseJSON `json:"uses,omitempty"`
	UsedBy []UseJSON `json:"used_by,omitempty"`
}

// ModelJSON is one probed model.
type ModelJSON struct {
	MonitorID  uint32   `json:"monitor_id"`
	Name       string   `json:"name"`
	Model      string   `json:"model"`
	Tier       string   `json:"tier"`
	Via        string   `json:"via,omitempty"`
	Status     string   `json:"status"`
	EveryS     int      `json:"every_seconds"`
	Uptime24h  *float64 `json:"uptime_24h,omitempty"`
	P95TTFTms  *int64   `json:"p95_ttft_ms,omitempty"`
	DriftScore *float64 `json:"drift_score,omitempty"`
}

// IncidentJSON is an incident as the API returns it.
type IncidentJSON struct {
	ID      uint64 `json:"id"`
	Service string `json:"service"`
	// Severity is the worst level. SeverityNow is the level now of an open
	// incident, left out while it is not known.
	Severity    string `json:"severity"`
	SeverityNow string `json:"severity_now,omitempty"`
	// StartedAt is the provider's start of an incident that was already open
	// when we started watching (or of a long-running event), when it gives
	// one. FirstSeenAt is always our own first reading of it.
	StartedAt          time.Time  `json:"started_at"`
	FirstSeenAt        time.Time  `json:"first_seen_at"`
	AlreadyOpen        bool       `json:"already_open"`
	LongRunning        bool       `json:"long_running,omitempty"`
	LongRegions        string     `json:"long_regions,omitempty"`
	ResolvedAt         *time.Time `json:"resolved_at,omitempty"`
	OfficialStartedAt  *time.Time `json:"official_started_at,omitempty"`
	LeadSeconds        *int64     `json:"lead_seconds,omitempty"`
	Summary            string     `json:"summary"`
	MinSuccess         float64    `json:"min_success"`
	PeakReportsPerHour int        `json:"peak_reports_per_hour"`
	Sample             bool       `json:"sample_data,omitempty"`
	// OtherProduct marks an incident of another product on the provider's
	// status page: listed, never counted against the service.
	OtherProduct bool `json:"other_product,omitempty"`
	// VendorMinor marks an incident the provider itself marks minor.
	VendorMinor bool   `json:"vendor_minor,omitempty"`
	URL         string `json:"url"`
}

// What a service's uptime figures were measured with (I28).
const (
	basisCalls    = "model_calls"
	basisEndpoint = "endpoint_answered"
)

func ptr[T any](v T) *T { return &v }

// failed logs a database error and returns what the client is told instead.
// GoFr copies an error's text into the response, and a driver message names
// tables and hosts.
func (a *API) failed(ctx *gofr.Context, what string, err error) error {
	ctx.Logger.Errorf("api: %s: %v", what, err)

	return httpx.Error{Code: http.StatusInternalServerError, Message: "Something went wrong on our side."}
}

func (a *API) serviceJSON(v *engine.Service, full bool) ServiceJSON {
	out := ServiceJSON{
		Slug: v.Def.Slug, Name: v.Def.Name, Category: string(v.Def.Category), Status: v.Status.Slug(),
		Source: v.Source, Sample: v.Sample, URL: a.BaseURL + "/status/" + v.Def.Slug,
	}
	if o := v.Def.Official; o != nil {
		out.Covers = o.Covers
	}

	out.Reports.LastHour, out.Reports.Spike = v.Crowd.LastHour, v.Crowd.Spike

	if v.HasM || v.Measured.Slug() != "no-data" {
		out.Measured = &Signal{Status: v.Measured.Slug()}

		if v.MeasuredVia != "" {
			out.Measured.Detail = "via " + v.MeasuredVia
		}

		// Only a result of our own has a time here: LastCheck may be the
		// time the official page was read.
		if !v.MeasuredAt.IsZero() {
			out.Measured.At = ptr(v.MeasuredAt)
		}
	}

	if v.HasO {
		out.Official = &Signal{Status: v.Official.Slug(), Detail: v.OfficialDetail()}

		if !v.OfficialAt.IsZero() {
			out.Official.At = ptr(v.OfficialAt)
		}
	}

	if v.HasUptime {
		out.Uptime24h = ptr(v.Uptime24h)
	}

	if v.Has90d {
		out.Uptime90d = ptr(v.Uptime90d)
		out.Uptime90dDays = engine.FigureDays(v.Days)
	}

	switch {
	case (v.HasUptime || v.Has90d) && v.Reach:
		out.UptimeBasis = basisEndpoint
		out.EndpointAnswered24h, out.EndpointAnswered90d = out.Uptime24h, out.Uptime90d
	case v.HasUptime || v.Has90d:
		out.UptimeBasis = basisCalls
	}

	if v.P95Hour > 0 {
		out.P95TTFTms = ptr(v.P95Hour.Milliseconds())
	}

	if v.Open != nil {
		out.OpenInc = ptr(v.Open.ID)
	}

	if v.LongRunning != nil {
		out.LongRunning = ptr(a.incidentJSON(v.LongRunning))
	}

	if len(v.LongEvents) > 1 {
		for _, inc := range v.LongEvents {
			out.LongRunningAll = append(out.LongRunningAll, a.incidentJSON(inc))
		}
	}

	if !full {
		return out
	}

	for _, m := range v.Models {
		mj := ModelJSON{
			MonitorID: m.Monitor.ID, Name: m.Name, Model: m.Monitor.Target, Tier: m.Tier, Via: m.ViaSlug,
			Status: m.Status.Slug(), EveryS: int(m.Every / time.Second),
		}

		if m.NotMonitored {
			mj.Status = "not-monitored"
		}

		if m.HasUptime {
			mj.Uptime24h = ptr(m.Uptime24h)
		}

		if m.P95Hour > 0 {
			mj.P95TTFTms = ptr(m.P95Hour.Milliseconds())
		}

		if m.HasDrift {
			mj.DriftScore = ptr(m.Drift.Score)
		}

		out.Models = append(out.Models, mj)
	}

	for _, inc := range v.Recent {
		out.Incidents = append(out.Incidents, a.incidentJSON(inc))
	}

	return out
}

func (a *API) incidentJSON(inc *incident.Incident) IncidentJSON {
	started, known := inc.Began()
	if !known {
		started = inc.StartedAt
	}

	out := IncidentJSON{
		ID: inc.ID, Service: inc.Service, Severity: inc.Severity.Slug(), StartedAt: started, Summary: a.summary(inc),
		FirstSeenAt: inc.StartedAt, AlreadyOpen: inc.Detail.AlreadyOpen,
		LongRunning: inc.Detail.LongRunning, LongRegions: inc.Detail.LongRegions,
		MinSuccess: inc.Detail.MinSuccess, PeakReportsPerHour: inc.Detail.PeakReports, Sample: inc.Detail.Sample,
		OtherProduct: inc.Detail.Other != "", VendorMinor: inc.Minor(), URL: fmt.Sprintf("%s/incidents/%d", a.BaseURL, inc.ID),
	}

	if level, ok := inc.LevelNow(); ok {
		out.SeverityNow = level.Slug()
	}

	if !inc.Open() {
		out.ResolvedAt = ptr(inc.Ended())
	}

	if !inc.OfficialStartedAt.IsZero() {
		out.OfficialStartedAt = ptr(inc.OfficialStartedAt)
	}

	if d, ok := inc.Lead(); ok {
		out.LeadSeconds = ptr(int64(d / time.Second))
	}

	return out
}

// summary is an incident's summary as of this request. The stored one is
// written when the incident changes, so the "ongoing for" of an open
// incident would be as old as that write; it is worked out again here, as
// the pages do. So is that of one read from the official page, whose stored
// words may be older than the ones the pages say.
func (a *API) summary(inc *incident.Incident) string {
	if inc.Open() || inc.FromOfficial() {
		return incident.Summarise(inc, a.Now().UTC())
	}

	return inc.StoredSummary()
}

// tooMany refuses a caller over the public limit and says what the limit is.
func (a *API) tooMany() error {
	per := strconv.Itoa(int(a.PublicLimit.Window()/time.Second)) + " seconds"
	if a.PublicLimit.Window() == time.Minute {
		per = "minute"
	}

	return httpx.TooMany(fmt.Sprintf("too many requests: the limit is %d per %s for each IP address", a.PublicLimit.Max(), per))
}

// status is public: every service, headline and signals.
func (a *API) status(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	if !a.PublicLimit.Allow(ex.IP) {
		return nil, a.tooMany()
	}

	s := a.Engine.Snapshot()
	out := make([]ServiceJSON, 0, len(s.Services))

	for _, v := range s.Services {
		out = append(out, a.serviceJSON(v, false))
	}

	ex.SetHeader("Cache-Control", "public, max-age=15")
	ex.SetHeader("Access-Control-Allow-Origin", "*")

	return response.Response{Data: map[string]any{
		"generated_at": s.At, "monitoring_degraded": s.MonitoringDegraded, "sample_data": s.Sample, "services": out,
	}}, nil
}

func (a *API) service(ctx *gofr.Context) (any, error) {
	if _, err := a.auth(ctx); err != nil {
		return nil, err
	}

	s := a.Engine.Snapshot()

	v := s.Service(ctx.PathParam("slug"))
	if v == nil {
		return nil, httpx.NotFound("unknown service")
	}

	out := a.serviceJSON(v, true)
	a.links(&out, s)

	return out, nil
}

// window parses from/to and clamps them to the plan's history window.
func (a *API) window(ctx *gofr.Context, acc Access, def time.Duration) (from, to time.Time, err error) {
	now := a.Now().UTC()
	from, to = now.Add(-def), now

	parse := func(name string, into *time.Time) error {
		raw := ctx.Param(name)
		if raw == "" {
			return nil
		}

		for _, layout := range []string{time.RFC3339, "2006-01-02"} {
			if t, perr := time.Parse(layout, raw); perr == nil {
				*into = t.UTC()
				return nil
			}
		}

		return httpx.BadRequest(name + " must be RFC 3339 or YYYY-MM-DD")
	}

	if err = parse("from", &from); err != nil {
		return from, to, err
	}

	if err = parse("to", &to); err != nil {
		return from, to, err
	}

	if !from.Before(to) {
		return from, to, httpx.BadRequest("from must be before to")
	}

	if acc.History > 0 {
		if oldest := now.Add(-acc.History); from.Before(oldest) {
			from = oldest

			if !from.Before(to) {
				return from, to, httpx.Forbidden("that range is older than your plan's history window")
			}
		}
	}

	return from, to, nil
}

func (a *API) metrics(ctx *gofr.Context) (any, error) {
	acc, err := a.auth(ctx)
	if err != nil {
		return nil, err
	}

	id, perr := strconv.ParseUint(ctx.PathParam("id"), 10, 32)
	if perr != nil {
		return nil, httpx.BadRequest("monitor id must be a number")
	}

	m := a.Engine.Snapshot().Catalog().Monitor(uint32(id))
	if m == nil {
		return nil, httpx.NotFound("unknown monitor")
	}

	grain := ctx.Param("grain")
	if grain == "" {
		grain = engine.Grain1h
	}

	def := map[string]time.Duration{engine.Grain1m: 6 * time.Hour, engine.Grain1h: 7 * 24 * time.Hour, engine.Grain1d: 90 * 24 * time.Hour}[grain]
	if def == 0 {
		return nil, httpx.BadRequest("grain must be 1m, 1h or 1d")
	}

	from, to, err := a.window(ctx, acc, def)
	if err != nil {
		return nil, err
	}

	rows, err := a.Store.Metrics(ctx, m.ID, grain, from, to, 5000)
	if err != nil {
		return nil, a.failed(ctx, "metrics", err)
	}

	type point struct {
		Bucket   time.Time `json:"bucket"`
		N        uint32    `json:"n"`
		OK       uint32    `json:"ok"`
		TTFTp50  *uint32   `json:"ttft_p50_ms,omitempty"`
		TTFTp95  *uint32   `json:"ttft_p95_ms,omitempty"`
		Totalp50 uint32    `json:"total_p50_ms"`
		Totalp95 uint32    `json:"total_p95_ms"`
		Totalp99 uint32    `json:"total_p99_ms"`
	}

	out := make([]point, 0, len(rows))

	for _, b := range rows {
		p := point{Bucket: b.At, N: b.N, OK: b.OK, Totalp50: b.T50, Totalp95: b.T95, Totalp99: b.T99}
		if b.P95 > 0 {
			p.TTFTp50, p.TTFTp95 = ptr(b.P50), ptr(b.P95)
		}

		out = append(out, p)
	}

	return map[string]any{
		"monitor_id": m.ID, "service": m.Service, "model": m.Target, "mode": m.Mode, "grain": grain,
		"from": from, "to": to, "points": out,
	}, nil
}

func (a *API) incidents(ctx *gofr.Context) (any, error) {
	acc, err := a.auth(ctx)
	if err != nil {
		return nil, err
	}

	from, to, err := a.window(ctx, acc, 30*24*time.Hour)
	if err != nil {
		return nil, err
	}

	c := a.Engine.Snapshot().Catalog()

	var service uint32

	if slug := ctx.Param("service"); slug != "" {
		def := c.Resolve(slug)
		if def == nil {
			return nil, httpx.NotFound("unknown service")
		}

		service = def.ID
	}

	rows, err := a.Store.IncidentsWithout(ctx, c, service, from, to, 500, a.Engine.Unreadable)
	if err != nil {
		return nil, a.failed(ctx, "incidents", err)
	}

	a.Engine.Rewindow(rows)

	out := make([]IncidentJSON, 0, len(rows))
	for i := range rows {
		out = append(out, a.incidentJSON(&rows[i]))
	}

	return map[string]any{"from": from, "to": to, "incidents": out}, nil
}

func (a *API) drift(ctx *gofr.Context) (any, error) {
	if _, err := a.auth(ctx); err != nil {
		return nil, err
	}

	id, perr := strconv.ParseUint(ctx.PathParam("monitor_id"), 10, 32)
	if perr != nil {
		return nil, httpx.BadRequest("monitor id must be a number")
	}

	m := a.Engine.Snapshot().ModelByMonitor(uint32(id))
	if m == nil {
		return nil, httpx.NotFound("unknown monitor")
	}

	if m.Monitor != nil {
		if def := a.Engine.Snapshot().Catalog().ServiceByID(m.Monitor.ServiceID); def != nil && def.HideComparisons {
			return nil, httpx.NotFound("drift scores are not published for this provider")
		}
	}

	if !m.HasDrift {
		return nil, httpx.NotFound("no drift runs for this monitor yet")
	}

	return map[string]any{
		"monitor_id": id, "model": m.Monitor.Target, "score": m.Drift.Score, "average_14d": m.Drift.Avg14,
		"delta": m.Drift.Delta, "trend": m.Drift.Trend, "last_run_at": m.Drift.At,
	}, nil
}

func (a *API) report(ctx *gofr.Context) (any, error) {
	if a.Report == nil {
		return nil, httpx.NotFound("problem reports are switched off")
	}

	if err := a.Report(ctx, ctx.PathParam("slug")); err != nil {
		return nil, err
	}

	// 200, as the OpenAPI document says; GoFr answers a POST with 201.
	httpx.From(ctx).SetStatus(http.StatusOK)

	return map[string]bool{"counted": true}, nil
}

// knownCategory keeps the OpenAPI enum in step with the catalog.
func categories() []string {
	out := make([]string, 0, len(catalog.Categories))
	for _, c := range catalog.Categories {
		out = append(out, string(c))
	}

	return out
}
