package api

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

// UseJSON is one end of a link, on a service.
type UseJSON struct {
	Slug  string       `json:"slug"`
	Claim engine.Claim `json:"claim"`
	// CanUse: the source shows only that the service can use it.
	CanUse bool `json:"can_use_only,omitempty"`
}

// links adds to a service what it uses and who uses it.
func (a *API) links(out *ServiceJSON, s *engine.Snapshot) {
	for _, u := range s.Impact() {
		for _, l := range u.Links {
			can := l.CanUse && l.Claim != engine.ClaimNamed

			if l.Service == out.Slug {
				out.Uses = append(out.Uses, UseJSON{u.Slug, l.Claim, can})
			}

			if u.Slug == out.Slug {
				out.UsedBy = append(out.UsedBy, UseJSON{l.Service, l.Claim, can})
			}
		}
	}
}

// open refuses a caller over the public limit and marks the answer as one any
// page may read, as /api/v1/status is.
func (a *API) open(ctx *gofr.Context) error {
	ex := httpx.From(ctx)
	if !a.PublicLimit.Allow(ex.IP) {
		return httpx.TooMany("rate limit exceeded; get an API key for higher limits")
	}

	ex.SetHeader("Cache-Control", "public, max-age=15")
	ex.SetHeader("Access-Control-Allow-Origin", "*")

	return nil
}

// impactAll is public: every provider that has a link.
func (a *API) impactAll(ctx *gofr.Context) (any, error) {
	if err := a.open(ctx); err != nil {
		return nil, err
	}

	s := a.Engine.Snapshot()
	out := []engine.ImpactJSON{}

	for _, u := range s.Impact() {
		out = append(out, u.JSON())
	}

	return response.Response{Data: map[string]any{
		"generated_at": s.At, "monitoring_degraded": s.MonitoringDegraded, "sample_data": s.Sample, "providers": out,
	}}, nil
}

// impactOne is public: one provider, by slug or alias.
func (a *API) impactOne(ctx *gofr.Context) (any, error) {
	if err := a.open(ctx); err != nil {
		return nil, err
	}

	u, ok := a.Engine.Snapshot().ImpactOf(ctx.PathParam("slug"))
	if !ok {
		return nil, httpx.NotFound("nothing is linked to this provider")
	}

	return response.Response{Data: u.JSON()}, nil
}
