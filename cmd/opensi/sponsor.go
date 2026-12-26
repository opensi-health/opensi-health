package main

import (
	"context"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/web"
)

// takesLogos reports whether the form for a sponsor's sign is open to somebody.
func (a *accounts) takesLogos() bool { return a.sponsors != nil && a.sponsors.Sells(true) }

// wireSponsors sets up the sponsor's sign. It knows the catalog only to keep
// out a company whose status we show, and nothing of the engine: what is paid
// for a sign has no way to reach a status.
func (a *accounts) wireSponsors(app *gofr.App, holder *config.Holder, site *web.Web) {
	a.sponsors = account.NewSponsors(a.h, account.SponsorsDeps{
		Repo: a.st, Contact: app.Config.Get("CONTACT_EMAIL"),
		Listed: func(_ context.Context, host string) (string, bool) { return listedAt(holder, host) },
	})
	a.sponsors.Register(app)

	site.Sponsors = func(admin bool) web.SponsorSpot {
		spot := web.SponsorSpot{Open: a.sponsors.Sells(admin)}

		if o, ok := a.sponsors.Sign(admin); ok {
			spot.Sign = web.NewSponsorSign(o.Name, o.URL, account.SponsorLogoURL(o.LogoID), o.End())
		}

		return spot
	}
}

// listedAt names the service in the catalog that a host belongs to: by the
// websites the catalog knows, or by the domain its status page is on.
func listedAt(holder *config.Holder, host string) (string, bool) {
	cat := holder.Get().Catalog

	if def := cat.ServiceAt(host); def != nil {
		return def.Name, true
	}

	for _, def := range cat.Services {
		if d := def.OwnerDomain(); d != "" && (host == d || strings.HasSuffix(host, "."+d)) {
			return def.Name, true
		}
	}

	return "", false
}

// loadSponsors reads the settings and the signs into memory: at start, and
// every minute, so that a change made on another instance shows here too.
func (a *accounts) loadSponsors(ctx *gofr.Context) {
	if a.sponsors == nil {
		return
	}

	if err := a.sponsors.Load(ctx); err != nil {
		ctx.Logger.Errorf("load the sponsors: %v", err)
	}
}

// mailSponsors is the sponsors' part of the minute job that sends on its own.
func (a *accounts) mailSponsors(ctx *gofr.Context, stop <-chan struct{}) {
	if a.sponsors == nil {
		return
	}

	if n, err := a.sponsors.Send(ctx, stop); err != nil {
		a.log.Errorf("emails about sponsors: %v", err)
	} else if n > 0 {
		a.log.Infof("sponsors: %d emails sent", n)
	}
}

// pruneSponsors deletes the asks that nobody paid for, once a day.
func (a *accounts) pruneSponsors(ctx *gofr.Context) {
	if a.sponsors == nil {
		return
	}

	if n, err := a.sponsors.Prune(ctx); err != nil {
		ctx.Logger.Errorf("delete old asks for the sponsor's sign: %v", err)
	} else if n > 0 {
		ctx.Logger.Infof("sponsors: %d old asks deleted", n)
	}
}
