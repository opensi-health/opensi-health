package main

import (
	"context"
	"io/fs"
	"net"
	"strings"
	"sync"

	"gofr.dev/pkg/gofr"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/sites"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/web"
)

// takesLogos reports whether the form for a sponsor's sign is open to somebody.
func (a *accounts) takesLogos() bool { return a.sponsors != nil && a.sponsors.Sells(true) }

// wireSponsors sets up the sponsor's sign. It knows the catalog only to keep
// out a company whose status we show, and nothing of the engine: what is paid
// for a sign has no way to reach a status.
func (a *accounts) wireSponsors(app *gofr.App, s settings, holder *config.Holder, site *web.Web, up *uplink) {
	own := ownHosts(s.baseURL)
	asker := websiteClient(own...)
	owner := sites.NewProof(asker, net.DefaultResolver.LookupTXT)

	a.sponsors = account.NewSponsors(a.h, account.SponsorsDeps{
		Repo: a.st, Contact: app.Config.Get("CONTACT_EMAIL"), Trusted: up.Trusted,
		Check: sponsor.NewChecker(sponsor.Checker{
			Ask: asker,
			Tracked: func(host string) (name string, own, ok bool) {
				if name, ok := listedAt(holder, host); ok {
					return name, true, true
				}

				name, ok = sites.HostLikeKnown(holder.Get().Catalog, host)

				return name, false, ok
			},
			Named: func(name, host string) (string, bool) { return sites.NameLikeKnown(holder.Get().Catalog, name, host) },
			Logos: sync.OnceValue(func() map[string][]sponsor.Mark { return logoMarks(holder.Get().Catalog) }),
		}),
		Proof: func(ctx context.Context, host, key string) bool {
			r, err := owner.Look(ctx, host, key)

			return err == nil && r.Found != proof.None
		},
	})
	a.sponsors.Register(app)

	site.Sponsors = func(admin bool) web.SponsorSpot {
		spot := web.SponsorSpot{Open: a.sponsors.Sells(admin)}

		for _, o := range a.sponsors.Signs(admin) {
			spot.Signs = append(spot.Signs, web.NewSponsorSign(o.Name, o.URL, account.SponsorLogoURL(o.LogoID), o.End(), o.Seat))
		}

		return spot
	}
}

// logoMarks reads the shapes of the logos in web/static/logos, once, when the
// first sponsor sends one. LOGOS_OFF takes a logo off the pages, and nobody may
// send that one either.
func logoMarks(c *catalog.Catalog) map[string][]sponsor.Mark {
	const dir = "web/static/logos/"

	files, _ := fs.Glob(opensi.WebFS, dir+"*.webp")
	out := make(map[string][]sponsor.Mark, len(files))

	for _, f := range files {
		b, err := fs.ReadFile(opensi.WebFS, f)
		if err != nil {
			continue
		}

		name := strings.TrimSuffix(strings.TrimPrefix(f, dir), ".webp")
		if def := c.Service(name); def != nil {
			name = def.Name
		}

		out[name] = sponsor.LogoMarks(b)
	}

	return out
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

// mailSponsors is the sponsors' part of the minute job that sends on its own:
// money that is owed back, a look at their websites, then the emails.
func (a *accounts) mailSponsors(ctx context.Context, stop <-chan struct{}) {
	if a.sponsors == nil {
		return
	}

	if err := a.sponsors.Work(ctx, stop); err != nil {
		a.log.Errorf("sponsors: %v", err)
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
