package api

import (
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// SiteJSON is a submitted website. It has no "status" and no "uptime": our
// check of a website says that it responds, not that the product works.
type SiteJSON struct {
	Host string `json:"host"`
	// Source is "website" for our own check, or "official" when the state is
	// what the website's status page says.
	Source      string    `json:"source"`
	State       string    `json:"state"`
	Since       time.Time `json:"since"`
	Checks24h   *int      `json:"checks_24h,omitempty"`
	Answered24h *int      `json:"answered_24h,omitempty"`
}

func (a *API) site(ctx *gofr.Context) (any, error) {
	if !a.PublicLimit.Allow(httpx.From(ctx).IP) {
		return nil, httpx.TooMany("rate limit exceeded; wait a minute")
	}

	s, ok := a.Site(ctx.PathParam("host"))
	if !ok {
		return nil, httpx.NotFound("we do not track that website")
	}

	return s, nil
}
