package main

import (
	"context"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/api"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sites"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The websites visitors add: built from the settings, started after the
// database has been read, and joined to the data API.

// uplink judges our own connection by the catalog's official pages.
type uplink struct{ netguard.Uplink }

// watch takes in one result of the scheduler; only reads of official pages
// count. An answer of any kind means that we reached the page.
func (u *uplink) watch(c *catalog.Catalog, r probe.Result) {
	if m := c.Monitor(r.MonitorID); m != nil && m.Mode == catalog.ModeOfficial {
		u.Observe(r.At, r.Class != probe.Timeout && r.Class != probe.Network)
	}
}

// ownHosts are the names of this site, which cannot be submitted.
func ownHosts(baseURL string) []string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" {
		return nil
	}

	return []string{strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")}
}

func newSites(s settings, st *store.Store, holder *config.Holder, up *uplink, now func() time.Time,
	log account.Logger) *sites.Service {
	own := ownHosts(s.baseURL)

	return sites.New(sites.Options{
		Repo: st, Catalog: func() *catalog.Catalog { return holder.Get().Catalog }, Asker: websiteClient(own...),
		TXT: net.DefaultResolver.LookupTXT, Own: own, Secret: s.getenv("SESSION_SECRET"), Trusted: up.Trusted,
		Now: now, Max: s.sitesMax, Errorf: log.Errorf,
	})
}

// startSites reads the submitted websites and begins to check them. A read
// that fails leaves submissions closed and the rest of the site as it is, and
// is tried again each minute.
// While submissions are off none of their tables is read or written.
func startSites(ctx context.Context, s settings, v *sites.Service, root context.Context, log account.Logger) {
	if !s.sitesPublic {
		return
	}

	err := v.Load(ctx)
	if err == nil {
		go v.Run(root)

		return
	}

	log.Errorf("sites: they could not be read, which is tried again in a minute: %v", err)

	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()

		for {
			select {
			case <-root.Done():
				return
			case <-t.C:
			}

			if err := v.Load(root); err != nil {
				log.Errorf("sites: they could still not be read: %v", err)

				continue
			}

			v.Run(root)

			return
		}
	}()
}

// reloadSites takes in a changed catalog, while submissions are on.
func reloadSites(ctx context.Context, s settings, v *sites.Service) error {
	if !s.sitesPublic {
		return nil
	}

	return v.Reload(ctx)
}

// pruneSites removes the days and times of trouble no page shows any more,
// while submissions are on.
func pruneSites(ctx context.Context, s settings, st *store.Store, now time.Time) error {
	if !s.sitesPublic {
		return nil
	}

	return st.PruneSites(ctx, now, sites.KeepDays)
}

// siteAPI is GET /api/v1/sites/{host}, while visitors can submit websites.
func siteAPI(s settings, v *sites.Service) func(host string) (api.SiteJSON, bool) {
	if !s.sitesPublic {
		return nil
	}

	return func(host string) (api.SiteJSON, bool) {
		r, ok := v.API(host)
		if !ok {
			return api.SiteJSON{}, false
		}

		out := api.SiteJSON{Host: r.Host, Source: r.Source, State: r.State, Since: r.Since.UTC()}

		// Of a site read from its status page there is no check of ours to count.
		if r.Source == store.SiteOwn {
			out.Checks24h, out.Answered24h = &r.Checks, &r.Answered
		}

		return out, true
	}
}
