package main

import (
	"context"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/api"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/web"
)

// The switches of the websites and endpoints people add: a team's own, and
// the public ones. Each is on only with the value "on".
const (
	envSitesPrivate = "SITES_PRIVATE"
	envSitesPublic  = "SITES_PUBLIC"
)

// private is My services on this instance; nil while it is off.
type private struct {
	runner  *myservices.Runner
	manager *myservices.Manager
	uplink  *netguard.Uplink
	started atomic.Bool
	acct    *accounts
}

// endsTimeout bounds the last emails of a process that was told to stop.
const endsTimeout = 8 * time.Second

// newPrivate builds My services where SITES_PRIVATE is on, and hangs it on
// the account pages. Its checks go through a client of their own that
// reaches public addresses only.
func newPrivate(app *gofr.App, s settings, d *account.Deps, st *store.Store, acct *accounts, now func() time.Time) *private {
	if app.Config.Get(envSitesPrivate) != "on" {
		return nil
	}

	own := ourNames(s.baseURL, s.mainURL)
	p := &private{uplink: &netguard.Uplink{}, acct: acct}

	p.runner = myservices.NewRunner(myservices.Options{
		Repo: st, Checker: netguard.NewClient(netguard.Options{Own: own}), Limits: account.ServiceLimits, Now: now, Log: app.Logger(),
		Trusted: p.uplink.Trusted, Own: own, Secret: d.SessionSecret,
		// Sending talks to mail servers and webhooks, so it never holds up
		// a check.
		Alert: func(ctx context.Context, a myservices.Alert) {
			if acct.disp != nil {
				go acct.disp.HandleService(context.WithoutCancel(ctx), a)
			}
		},
	})
	p.manager = myservices.NewManager(p.runner)
	d.My, d.Public = p.manager, app.Config.Get(envSitesPublic) == "on"

	return p
}

// ourNames are the hosts of this site itself, which nobody may add.
func ourNames(addresses ...string) []string {
	var out []string

	for _, a := range addresses {
		u, err := url.Parse(a)
		if err != nil || u.Hostname() == "" {
			continue
		}

		h := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		out = append(out, h, "www."+h)
	}

	return out
}

// observe feeds the judge of our own connection with a result of the
// catalog's official status pages. An answer of any kind means that we
// reached the page.
func (p *private) observe(b *config.Bundle, r probe.Result) {
	if p == nil {
		return
	}

	if m := b.Catalog.Monitor(r.MonitorID); m != nil && m.Mode == catalog.ModeOfficial {
		p.uplink.Observe(r.At, r.Class != probe.Timeout && r.Class != probe.Network)
	}
}

// load is the number of private checks a minute asked for; nil while off.
func (p *private) load() func() float64 {
	if p == nil {
		return nil
	}

	return p.manager.Load
}

// uses says what the services that a team's own service uses report now, a
// line each, for its alert.
func (a *accounts) uses(ctx context.Context, id uint64) []string {
	list, err := a.st.ServiceUses(ctx, id)
	if err != nil {
		a.log.Errorf("the services that service %d uses: %v", id, err)

		return nil
	}

	snap := a.eng.Snapshot().Public()

	var out []string

	for _, v := range snap.Services {
		if slices.Contains(list, v.Def.ID) {
			out = append(out, web.ReportsNow(v, time.Now().UTC(), snap.MonitoringDegraded))
		}
	}

	return out
}

// mine is the API's list of a team's own services; nil while there are none.
func (a *accounts) mine() func(ctx context.Context, acc api.Access) (any, error) {
	if a.h == nil || !a.h.ServicesOn() {
		return nil
	}

	return func(ctx context.Context, acc api.Access) (any, error) {
		list, _, err := a.h.ServicesJSON(ctx, acc.TeamID, account.ParsePlan(acc.Plan))
		if err != nil {
			return nil, err
		}

		return list, nil
	}
}

// job is the cron job that runs the checks. Its first run after the boot
// lasts until the process is told to stop, and then writes what is left.
// GoFr closes the database only after the jobs that run have ended (see
// lastFlush), so that write still lands.
func (p *private) job(booted *atomic.Bool) gofr.CronFunc {
	stop, _ := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	return func(*gofr.Context) {
		if !booted.Load() || stop.Err() != nil || !p.started.CompareAndSwap(false, true) {
			return
		}

		p.runner.Run(stop)

		// The emails that say a service is back wait a little (JoinWithin).
		// Nobody sends them after this.
		if p.acct.disp != nil {
			ctx, cancel := context.WithTimeout(context.Background(), endsTimeout)
			defer cancel()

			p.acct.disp.TellEnds(ctx)
		}
	}
}
