package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/api"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/drift"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/web"
)

// accounts is the glue between main and the account, notify and drift
// packages: it adapts their types to what the site, the API and the crons
// need, so that none of those import each other.
type accounts struct {
	// keep stores an incident whose alerts are claimed (notify.Options.Keep).
	keep    func(context.Context, uint64) error
	h       *account.Handlers
	disp    *notify.Dispatcher
	drift   *drift.Runner
	st      *store.Store
	eng     *engine.Engine
	holder  *config.Holder
	log     account.Logger
	track   func(distinctID, event string, props map[string]any)
	visitor func(cookie func(string) string) string
	// endTold is My services' note that an end has gone by email; nil while
	// there are none.
	endTold func(ctx context.Context, serviceID uint64, since time.Time)
	watched func(teamID, serviceID uint64) bool
	// owners is "Is this your service?".
	owners *account.Owners
	// sponsors is the sponsor's sign.
	sponsors *account.Sponsors
	// letters mails what visitors wrote to us.
	letters *account.Letters
	// sitesMail tells the operators what waits on the list of added apps.
	sitesMail *account.SitesMail
	// audit is the audit log; nil when it is switched off.
	audit *account.Audit
	// checking is held while the customers' own checks run.
	checking sync.Mutex
	expiring sync.Mutex // one run of expireAgents at a time
}

// plans turns the entitlement catalogue into pricing cards. Plan names and
// prices are defined in account/entitlements and nowhere else. A plan whose
// button cannot work on this instance (nobody can sign in, or no provider
// sells it) gets the "coming soon" button, which leads to its waitlist, and
// a paid plan in that state shows no price.
func (a *accounts) plans(caps account.Capabilities) []web.Plan {
	var out []web.Plan

	for i, c := range account.Catalogue() {
		if !account.Offered(c.Plan) {
			continue
		}

		p := web.Plan{Name: c.Name, Price: c.PriceUSD, Features: caps.FeaturesOf(c), Featured: i == 1, Quota: account.QuotaLine(c.Plan)}

		switch {
		case c.Contact:
			p.Price, p.CTA, p.Href, p.Contact = "Contact", "Talk to us", "/contact?about=custom", true
		case i == 0:
			p.CTA, p.Href = "Start free", "/signup"
		default:
			// The dollar price is the one shown: checkout states the total
			// in rupees, with GST, to a buyer in India.
			p.Suffix = " /mo"

			p.CTA, p.Href = "Choose "+c.Name, "/app/billing/checkout?plan="+string(c.Plan)
			p.Trial = account.Trial()

			if c.PerYear != "" {
				p.YearPrice, p.YearSuffix, p.YearHref, p.Save = c.PerYear, " /yr", p.Href+"&period=year", c.Save()
			}
		}

		if key := account.PlanFeature(c.Plan); key != "" && !caps.Live(key) {
			p.CTA, p.Href = account.ComingSoon, "/waitlist?feature="+key

			// A paid plan that cannot be bought shows no price until its
			// features exist.
			if c.Plan != account.Free {
				p.Price, p.Suffix, p.Trial = "", "", ""
			}

			// A waitlist button is one button: no yearly price to switch to.
			p.YearPrice, p.YearSuffix, p.YearHref, p.Save = "", "", "", ""
		}

		out = append(out, p)
	}

	return out
}

func (a *accounts) viewer(ctx *gofr.Context) web.Viewer {
	if a.h == nil {
		return web.Viewer{}
	}

	s, err := a.h.Session(ctx)
	if err != nil || s == nil {
		return web.Viewer{}
	}

	admin := a.h.IsAdmin(s)

	// A plan with one seat has no team to speak of: the sidebar names the
	// account by its email address, unless the visitor shares a team (is in
	// more than one, or kept members after a downgrade) and the name says
	// which one they act in.
	team := s.TeamName
	if account.LimitsFor(s.Plan).Seats == 1 && a.solo(ctx, s) {
		team = s.Email
	}

	return web.Viewer{
		SignedIn: true, ID: account.DistinctID(s), Email: s.Email, Admin: admin, NoAds: !account.ShowAds(s.Plan), CSRF: s.CSRF,
		Team: team, Plan: account.Name(s.Plan), Pro: s.Plan != account.Free, Services: a.h.ServicesOn(),
		TestMode: admin && a.h.Billing != nil && a.h.Billing.DodoTesting(), Times: s,
	}
}

// solo reports whether the visitor is alone: in one team, its only member.
// When either cannot be read, the team keeps its name.
func (a *accounts) solo(ctx *gofr.Context, s *account.Session) bool {
	teams, err := a.h.Auth.Teams(ctx, s)
	if err != nil || len(teams) > 1 || a.st == nil || a.st.DB == nil {
		return false
	}

	n, err := a.st.CountMembers(ctx, s.TeamID)

	return err == nil && n <= 1
}

// upgradeLine is the line a free team's email alerts carry about Pro, or ""
// where Pro cannot be bought: an email does not offer a plan whose checkout
// is not open.
func upgradeLine(offered bool, baseURL string, quote func(ctx context.Context, code string) account.Quote) func() string {
	return func() string {
		if !offered {
			return ""
		}

		// During an offer the email names no price: it is read later, maybe
		// after the offer's last day.
		q, price := quote(context.Background(), ""), ""
		if q.Month.Offer == nil {
			price = q.Put(account.Card{Plan: account.Pro}).PriceUSD
		}

		return notify.UpgradeLine(baseURL, price)
	}
}

// admin returns the account numbers for /admin. MRR is what each subscription
// was sold for, and the full price where that is not known and the full price
// was never raised; it is an indication, not accounting.
func (a *accounts) admin(st *store.Store) func(ctx *gofr.Context) (int, float64, map[string]int, error) {
	return func(ctx *gofr.Context) (int, float64, map[string]int, error) {
		users, byPlan, err := st.AdminCounts(ctx)
		if err != nil {
			return 0, 0, nil, err
		}

		a.h.Billing.ReadUnpriced(ctx)

		mrr, unpriced, err := a.revenue(ctx, byPlan)
		if err != nil {
			return 0, 0, nil, err
		}

		yearly, err := a.h.Offers.YearlyUnpriced(ctx)
		if err != nil {
			return 0, 0, nil, err
		}

		mrr, _ = counted(mrr, unpriced, yearly, account.FullPrice(), account.Raised())

		return users, mrr, byPlan, nil
	}
}

// counted puts the teams whose price is not known into the month's revenue at
// the price Pro started with, as long as that is the only price there ever
// was; once it was raised they are left out, and counted as that. yearly of
// them are known to pay by the year: a twelfth of its price a month.
func counted(mrr float64, unpriced, yearly int, price account.Price, raised bool) (float64, int) {
	if raised {
		return mrr, unpriced
	}

	yearly = min(yearly, unpriced)

	return mrr + float64(price.Month*(unpriced-yearly)) + float64(price.Year*yearly)/12, 0
}

// revenue is the month's revenue of the prices that are known, and how many
// teams on Pro have none. The Team plan has one price.
func (a *accounts) revenue(ctx context.Context, byPlan map[string]int) (mrr float64, unpriced int, err error) {
	// Pro that was given for free earns nothing.
	unpaid, err := a.h.FreePros.Unpaid(ctx)
	if err != nil {
		return 0, 0, err
	}

	mrr, known, err := a.h.Offers.SoldPerMonth(ctx)
	if err != nil {
		return 0, 0, err
	}

	for _, c := range account.Catalogue() {
		if price, perr := strconv.ParseFloat(strings.TrimPrefix(c.PriceUSD, "$"), 64); perr == nil && c.Plan != account.Pro {
			mrr += price * float64(byPlan[string(c.Plan)])
		}
	}

	return mrr, max(0, byPlan[string(account.Pro)]-unpaid-known), nil
}

// leftOut is how many teams on Pro the revenue of /admin does not count,
// since what they pay is not known.
func (a *accounts) leftOut(st *store.Store) func(ctx *gofr.Context) int {
	return func(ctx *gofr.Context) int {
		_, byPlan, err := st.AdminCounts(ctx)
		if err != nil {
			return 0
		}

		mrr, unpriced, err := a.revenue(ctx, byPlan)
		if err != nil {
			return 0
		}

		_, left := counted(mrr, unpriced, 0, account.FullPrice(), account.Raised())

		return left
	}
}

func (a *accounts) wire(app *gofr.App, s settings, d account.Deps, st *store.Store, holder *config.Holder, guard *sched.Guard, site *web.Web,
	eng *engine.Engine, now func() time.Time, up *uplink) {
	a.st, a.eng, a.holder, a.log = st, eng, holder, app.Logger()

	d.BaseURL = s.baseURL
	d.Store, d.Renderer, d.Now = st, site, now
	d.Track = a.track
	d.Visitor = a.visitor

	rules := notify.NewManager(st, d.Cipher, now)
	rules.Resolver = d.Resolver
	d.Alerts = rules

	// The audit log hangs on this one line. Without it nothing is recorded,
	// the dashboard has no Activity section and /admin/audit answers 404; the
	// table can stay.
	d.Audit = account.NewAudit(st, account.AuditRetention(app.Config.Get("AUDIT_RETENTION_DAYS"), app.Logger()), now, app.Logger())
	a.audit = d.Audit

	holder.OnChange(a.configReloaded)

	d.Services = func(slug string) (uint32, string, bool) {
		if def := holder.Get().Catalog.Resolve(slug); def != nil {
			return def.ID, def.Name, true
		}

		return 0, "", false
	}

	d.Unwatched = func(slug string) bool { return web.ComingSoon(eng.Snapshot().Service(slug)) }
	d.ServiceList = func() []account.ServiceRef {
		b := holder.Get()

		// A drift alert can be set for a service drift checks run on, or
		// one that has drift scores already.
		checked := drift.Services(b, s.getenv)

		// Our own calls and endpoint checks can show a major outage that a
		// status page can't.
		ours := map[uint32]bool{}

		for _, v := range eng.Snapshot().Services {
			ours[v.Def.ID] = v.HasM

			for _, m := range v.Models {
				if m.HasDrift {
					checked[v.Def.ID] = true
				}
			}
		}

		var out []account.ServiceRef
		for _, def := range b.Catalog.Services {
			ref := callable(def)
			ref.Drift = checked[def.ID]
			ref.NoMajor = noMajor(def, ours[def.ID])
			ref.AllOut = majorOnlyAllOut(def, ours[def.ID])
			out = append(out, ref)
		}

		return out
	}

	d.Official = func(id uint32) (status.Status, bool) {
		for _, v := range eng.Snapshot().Services {
			if v.Def.ID == id {
				return v.Official, v.HasO
			}
		}

		return status.NoData, false
	}

	d.Shown = func(id uint32) (status.Status, bool) { return shownStatus(eng.Snapshot(), id) }
	d.ShownFrom = func(id uint32) string {
		for _, v := range eng.Snapshot().Services {
			if v.Def.ID == id {
				return web.ShortSource(v)
			}
		}

		return ""
	}
	d.LastProblem = func(id uint32) (*account.Problem, time.Time) {
		return web.LastProblem(eng.Snapshot().Public(), id, now())
	}
	d.HistorySince = func() time.Time { return web.FirstRead(eng.Snapshot().Public()) }
	d.DriftScored = func() bool { return len(eng.Snapshot().Public().Drift) > 0 }
	d.SLA = func(context.Context, *account.Session) []account.SLARow { return slaRows(eng.Snapshot(), s.baseURL) }

	// What the weekly email says comes from the snapshot in memory. Generated
	// data is let in only for an operator's preview of a simulated instance.
	d.Digest = func(from, to time.Time, preview bool) account.DigestFacts {
		return digestFacts(eng.Snapshot().Public(), from, to, preview && s.simulate)
	}

	a.h = account.NewHandlers(d)
	a.h.Register(app)
	a.wireOwners(app, holder)
	a.wireSponsors(app, s, holder, site, up)

	opts := notify.Options{
		BaseURL: s.baseURL, Logger: app.Logger(), Now: now,
		IncidentURL: func(inc *incident.Incident) string { return fmt.Sprintf("%s/incidents/%d", s.baseURL, inc.ID) },
		ServiceURL:  func(slug string) string { return s.baseURL + "/status/" + slug },
	}

	// Nil, as in production, leaves the dispatcher its guarded client.
	if d.Transport != nil {
		opts.HTTP = account.GuardedClient(notify.SendTimeout)
		opts.HTTP.Transport = d.Transport
	}

	opts.Social = notify.NewSocial(st, func() bool { return holder.Get().Cost.Flags.SocialPosting }, notify.SocialConfigFrom(app.Config), opts)
	opts.Silence = st.SilenceGuest
	opts.Keep = a.keep
	opts.Upgrade = upgradeLine(a.h.Capabilities().Live(account.FeaturePlanPro), s.baseURL, a.h.Offers.Quote)
	site.Quote, site.Provider = a.h.Offers.Quote, a.h.Billing.PricingProvider

	if app.Config.Get(envSitesPrivate) == "on" {
		opts.Uses, opts.Told, opts.Watched = a.uses, a.endTold, a.watched
	}

	a.disp = notify.NewDispatcher(st, d.Cipher, a.h.AlertMailer(), opts)
	a.h.Digest.Budget = a.disp.TakeWeekly

	if a.owners != nil {
		a.owners.Budget = a.disp.TakeWeekly
	}

	if a.sponsors != nil {
		a.sponsors.Budget, a.sponsors.CodeBudget = a.disp.TakeLetter, a.disp.TakeCode
	}

	a.letters = account.NewLetters(a.h, st, app.Config.Get("CONTACT_EMAIL"), web.IssueKind)
	a.letters.Budget = a.disp.TakeLetter

	if site.SitesOn() {
		a.sitesMail = account.NewSitesMail(a.h, st, func() account.SitesWaiting {
			n := site.Sites.Needs()

			return account.SitesWaiting{Harmful: n.Harmful, Other: n.Other, Names: n.Names, Unsure: n.Unsure, Newest: n.Newest}
		})
		a.sitesMail.Budget = a.disp.TakeLetter
	}

	a.h.SetChannelTest(a.disp.SendTest)
	a.h.SetAlertRetry(a.disp.Retry)
	a.h.SetOwnMail(a.disp.OwnMail)

	// Mail that is only written to the log uses up none of the day's.
	if _, logs := a.h.Mailer.(account.LogMailer); !logs {
		a.h.Auth.SetTakeMail(a.disp.TakeSignInMail)
		a.h.Profiles.SetTakeMail(a.disp.TakeSignInMail)
		a.h.Profiles.SetTakeNotice(a.disp.TakeNotice)
		a.h.SetTakeInviteMail(a.disp.TakeSignInMail)
		a.h.Auth.SetTakeNotice(a.disp.TakeNotice)
		a.h.Newsletter.Budget = a.disp.TakeWeekly
		a.h.Outbox.ToList, a.h.Outbox.Answer = a.disp.TakeWritten, a.disp.TakeLetter
		a.h.Outbox.Left, a.h.Outbox.ADay = a.disp.EmailsLeft, a.disp.WrittenDay
	}

	a.h.SetStatusAlertAdded(a.alertAdded)
	a.h.SetGuests(notify.NewGuests(st, a.disp))
	a.h.SetPlaceNote(a.disp.Note)

	// A customer's own check that fails three times in a row, or passes
	// again, is told to the team. Sending talks to mail servers and
	// webhooks, so it never holds up the probe cron.
	a.h.Probes.SetAlert(func(ctx context.Context, ev account.PrivateAlert) {
		go a.disp.HandlePrivate(context.WithoutCancel(ctx), ev)
	})

	a.drift = drift.NewRunner(drift.Options{
		Store: st, Config: holder, Getenv: s.getenv, Now: now, Logf: app.Logger().Infof, Guard: guard,
		OnDrift: func(ctx context.Context, f drift.Finding) {
			a.disp.HandleDrift(ctx, notify.DriftEvent{
				ID: f.RunID, ServiceID: f.ServiceID, Service: f.Service, ServiceName: f.ServiceName, Model: f.Model,
				At: f.At, Score: f.Score, Baseline: f.Baseline, Summary: f.Summary,
			})
		},
	})
}

// noMajor reports whether nothing we read of a service can show a major
// outage: its status page can't, and we make no check of our own.
func noMajor(def *catalog.Service, ownChecks bool) bool { return def.PageNeverMajor() && !ownChecks }

// majorOnlyAllOut reports whether a major outage of a service is read only
// when every part its status page lists is out.
func majorOnlyAllOut(def *catalog.Service, ownChecks bool) bool {
	return def.Official != nil && def.Official.MajorIfAllOut && !ownChecks
}

// callable is a service as the dashboard offers it for a check of the
// customer's own calls: how its API is called, where, and a model to start
// from, taken from its first model monitor, the cheapest one when it has
// one. A service with no such monitor, or one whose address comes only from
// our own environment, gets no kind and is not offered.
func callable(def *catalog.Service) account.ServiceRef {
	ref := account.ServiceRef{ID: def.ID, Slug: def.Slug, Name: def.Name, Label: def.FullName(), Category: def.Category, Mark: def.Mark, Aliases: otherNames(def)}

	var pick *catalog.Monitor

	for _, m := range def.Monitors {
		switch {
		case m.Mode != catalog.ModeInference:
			continue
		case m.Kind != "llm.openai" && m.Kind != "llm.anthropic" && m.Kind != "llm.gemini":
			continue
		case m.Kind == "llm.openai" && m.BaseURL == "":
			continue
		}

		if pick == nil || (m.Tier == catalog.TierCheap && pick.Tier != catalog.TierCheap) {
			pick = m
		}
	}

	if pick != nil {
		ref.Kind, ref.BaseURL, ref.Model = pick.Kind, pick.BaseURL, pick.Target
	}

	return ref
}

// otherNames are the names beside its own that a service is searched by: its
// products ("ChatGPT"), as on the home page, and the spellings that resolve
// to it.
func otherNames(def *catalog.Service) []string {
	out := []string{def.ShortName(), def.Slug}
	for _, n := range def.Also {
		out = append(out, n.Name, n.Slug)
	}

	return append(out, def.Aliases...)
}

// slaRows is the SLA section of the dashboard: the last 30 days of each API
// and gateway we measure.
func slaRows(s *engine.Snapshot, base string) []account.SLARow {
	var out []account.SLARow

	for _, v := range s.Services {
		// A figure of checks that the API server answers is not uptime (I28).
		if !v.HasM || v.Reach || len(v.Days) == 0 {
			continue
		}

		var (
			sum      float64
			n        int
			measured []engine.Day
		)

		days := v.Days
		if len(days) > 30 {
			days = days[len(days)-30:]
		}

		for _, d := range days {
			if d.Measured && d.Status != status.NoData {
				sum += d.Uptime
				n++
				measured = append(measured, d)
			}
		}

		// Too few calls in the window for a figure (MinFigureCalls).
		if n == 0 || engine.TooFewCalls(measured) {
			continue
		}

		out = append(out, account.SLARow{
			Service: v.Def.Name, Window: "Last " + web.DaySpan(n), Uptime: engine.Pct(sum / float64(n)),
			URL: base + "/status/" + v.Def.Slug,
		})
	}

	return out
}

// authorize checks an API key and counts the call against the monthly quota.
func (a *accounts) authorize(ctx *gofr.Context, key string) (api.Access, error) {
	if a.h == nil {
		return api.Access{}, httpx.Unauthorized("the data API is not enabled on this instance")
	}

	team, plan, err := a.h.Keys.Authenticate(ctx, key)
	if err != nil {
		var he httpx.Error
		if errors.As(err, &he) {
			return api.Access{}, he
		}

		return api.Access{}, httpx.Unauthorized("invalid API key")
	}

	// A plan with no API at all: a month's wait would not help, so it is not
	// called a used-up quota.
	if err := account.CanCreateAPIKey(plan); err != nil {
		return api.Access{}, httpx.Forbidden(err.Error())
	}

	if !a.h.Keys.Allow(team, plan) {
		return api.Access{}, httpx.TooMany("monthly API quota used up for this plan")
	}

	acc := api.Access{TeamID: team, Plan: string(plan)}
	if w, bounded := account.HistoryWindow(plan); bounded {
		acc.History = w
	}

	return acc, nil
}

// onIncident sends alerts. Delivery talks to mail servers and webhooks, so
// it never runs on the engine's goroutine.
func (a *accounts) onIncident(ctx context.Context, ev incident.Event) {
	if a.disp == nil || a.st == nil || a.st.DB == nil {
		return
	}

	// Sample incidents are generated; nobody should be paged for them.
	if ev.Incident.Detail.Sample {
		return
	}

	// Another product on the provider's page is not the service people
	// subscribed to, and a long-running regional event sends no alert.
	if ev.Incident.Detail.Other != "" || ev.Incident.Detail.LongRunning {
		return
	}

	// The place in line is taken here, so that events keep their order.
	send := a.disp.QueueIncident(ev)
	go send(ctx)
}

// alertAdded sends one alert about an incident that was already open on
// the service when the team added an alert for it. Without it the team
// would hear nothing until the incident changed.
func (a *accounts) alertAdded(ctx context.Context, teamID uint64, serviceID uint32) {
	if a.disp == nil || a.eng == nil {
		return
	}

	inc, ok := openIncident(a.eng.Snapshot(), serviceID)
	if !ok {
		return
	}

	send := a.disp.QueueOngoing(teamID, inc)
	go send(context.WithoutCancel(ctx))
}

// stopWait is how long a process told to stop waits for the alerts under
// way. GoFr gives its shutdown 30 seconds.
const stopWait = 20 * time.Second

// stopAlerts returns when the alerts under way are sent, or after stopWait.
func (a *accounts) stopAlerts() {
	if a.disp == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), stopWait)
	defer cancel()

	a.disp.Stop(ctx)
}

// resumeAlerts sends what an earlier run claimed and did not send.
func (a *accounts) resumeAlerts(ctx context.Context) {
	if a.disp == nil || a.eng == nil || a.st == nil || a.st.DB == nil {
		return
	}

	// GoFr cancels a job's context as soon as it is told to stop, and waits for
	// the job: a send it has begun is to be finished and marked, not cut off.
	// stopAlerts is what keeps more from starting.
	incidentOf := func(id uint64) (incident.Incident, bool) {
		// Asked for each: the sends of one can take minutes.
		if snap := a.eng.Snapshot(); snap != nil {
			if inc := snap.Incident(id); inc != nil {
				return *inc, true
			}
		}

		return incident.Incident{}, false
	}

	err := a.disp.Resume(context.WithoutCancel(ctx), incidentOf)
	if err != nil {
		a.log.Errorf("alerts left unsent: %v", err)
	}

	snap := a.eng.Snapshot()
	if snap == nil {
		return
	}

	all := make([]incident.Incident, 0, len(snap.Incidents))
	for _, inc := range snap.Incidents {
		all = append(all, *inc)
	}

	a.disp.Missed(context.WithoutCancel(ctx), all, incidentOf)
}

// openIncident is the open incident of a service on its own status, not a
// sample and not another product's.
func openIncident(s *engine.Snapshot, serviceID uint32) (incident.Incident, bool) {
	if s == nil {
		return incident.Incident{}, false
	}

	for _, inc := range s.Incidents {
		if inc.ServiceID == serviceID && inc.Open() && !inc.Detail.Sample && inc.Detail.Other == "" && !inc.Detail.LongRunning {
			return *inc, true
		}
	}

	return incident.Incident{}, false
}

func (a *accounts) everyMinute(ctx *gofr.Context) {
	a.loadSponsors(ctx)

	if err := a.h.Keys.Flush(ctx); err != nil {
		ctx.Logger.Errorf("flush API usage: %v", err)
	}

	if a.disp != nil {
		if err := a.disp.Sweep(ctx); err != nil {
			ctx.Logger.Errorf("sweep removed and failed alerts: %v", err)
		}
	}
}

// expireAgents ends the accounts that agents opened and nobody took over or
// used. It writes to places on the way, so it does not hold up the hour's
// other work, and a run that is still under way is not started again.
func (a *accounts) expireAgents(ctx context.Context) {
	if !a.expiring.TryLock() {
		return
	}

	go func() {
		defer a.expiring.Unlock()

		n, err := a.h.ExpireAgents(context.WithoutCancel(ctx))
		if err != nil {
			a.log.Errorf("end agents' accounts nobody took over: %v", err)
		}

		if n > 0 {
			a.log.Infof("ended %d agents' accounts that nobody took over or used", n)
		}
	}()
}

// agentSignup reports whether agents can open accounts by themselves here.
func (a *accounts) agentSignup() bool { return a.h != nil && a.h.AgentSignupOn() }

// ownCalls runs the checks of customers' own calls that are due. A run can take
// longer than the minute between two of them: the next one is then left out,
// since it would find the same checks due and make their calls a second time.
// What it leaves is due a minute later.
func (a *accounts) ownCalls(ctx *gofr.Context, now time.Time) {
	if !a.checking.TryLock() {
		return
	}
	defer a.checking.Unlock()

	if _, err := a.h.Probes.RunDue(ctx, now); err != nil {
		ctx.Logger.Errorf("private probes: %v", err)
	}
}

// hourly runs the drift evaluation when it is due and refreshes the scores.
func (a *accounts) hourly(ctx *gofr.Context, eng *engine.Engine, now time.Time) {
	if a.holder.Get().Cost.Flags.Drift {
		// Evaluations make dozens of calls per model; keep them off the cron
		// goroutine so the next tick is not delayed.
		go func() {
			bg := context.WithoutCancel(ctx)

			if n, err := a.drift.RunDue(bg, now); err != nil {
				a.log.Errorf("drift: %v", err)
			} else if n > 0 {
				a.log.Infof("drift: evaluated %d models", n)
			}

			if d, err := a.st.DriftScores(bg, time.Now().UTC()); err == nil {
				eng.SetDrift(d)
				eng.Invalidate()
			}
		}()
	}

	a.loadOwners(ctx)

	a.expireAgents(ctx)

	if now.Hour() == 3 {
		if err := a.h.Auth.Sweep(ctx); err != nil {
			ctx.Logger.Errorf("sweep sessions: %v", err)
		}

		if err := a.h.SweepApps(ctx); err != nil {
			ctx.Logger.Errorf("sweep connected apps: %v", err)
		}
	}
}

// configReloaded puts a config reload that succeeded in the audit log. The
// holder calls it for the admin button and for SIGHUP alike and does not say
// who asked, so the row has no actor.
func (a *accounts) configReloaded(*config.Bundle) {
	if a.st == nil || a.st.DB == nil {
		return
	}

	a.audit.Record(context.Background(), account.Entry{Action: account.ActConfigReload, TargetType: "config"})
}

// causeHidden puts an operator's Hide of a named cause in the audit log.
func (a *accounts) causeHidden(ctx *gofr.Context, incident uint64) {
	if a.audit == nil {
		return
	}

	e := account.Entry{Action: account.ActCauseHidden, TargetType: "incident", TargetID: strconv.FormatUint(incident, 10)}

	if a.h != nil {
		if s, err := a.h.Session(ctx); err == nil && s != nil {
			e.Actor, e.TeamID = s.UserID, s.TeamID
		}
	}

	a.audit.Record(ctx, e)
}

// issuesChanged puts what an operator did to n reports in the audit log: how
// many, never which.
func (a *accounts) issuesChanged(ctx *gofr.Context, n int, what string) {
	if a.audit == nil {
		return
	}

	a.operatorDid(ctx, issuesEntry(n, what))
}

// sitesChanged does the same for submitted websites.
func (a *accounts) sitesChanged(ctx *gofr.Context, n int, what string) {
	if a.audit == nil {
		return
	}

	a.operatorDid(ctx, sitesEntry(n, what))
}

// sitesEntry is the audit row of n websites "kept" or "removed".
func sitesEntry(n int, what string) account.Entry {
	action := map[string]string{"kept": account.ActSitesKept, "removed": account.ActSitesRemoved}[what]

	return account.Entry{Action: action, TargetType: "sites", Detail: account.Detail{Name: web.Count(n, "website", "websites")}}
}

// operatorDid records a row with the operator who did it.
func (a *accounts) operatorDid(ctx *gofr.Context, e account.Entry) {
	if a.h != nil {
		if s, err := a.h.Session(ctx); err == nil && s != nil {
			e.Actor, e.TeamID = s.UserID, s.TeamID
		}
	}

	a.audit.Record(ctx, e)
}

// issuesEntry is the audit row of n reports "closed", "opened", "answered" or
// "removed".
func issuesEntry(n int, what string) account.Entry {
	action := map[string]string{"closed": account.ActIssuesClosed, "opened": account.ActIssuesOpened, "removed": account.ActIssuesRemoved, "answered": account.ActIssuesAnswer}[what]

	return account.Entry{Action: action, TargetType: "issues", Detail: account.Detail{Name: web.Count(n, "report", "reports")}}
}

// freePro is the minute's work on Pro given for free, and on the offers.
func (a *accounts) freePro(ctx *gofr.Context) {
	if a.h == nil || a.st == nil || a.st.DB == nil {
		return
	}

	if err := a.h.Offers.Load(ctx); err != nil {
		ctx.Logger.Errorf("offers: %v", err)
	}

	if err := a.h.FreePros.Run(ctx); err != nil {
		a.log.Errorf("free pro: %v", err)
	}
}

// pruneAudit is the part of the daily retention job for the audit log, for Pro
// given for free, for what operators wrote and for old asks of the sponsor's
// sign.
func (a *accounts) pruneAudit(ctx *gofr.Context) {
	if a.st == nil || a.st.DB == nil {
		return
	}

	if a.h != nil {
		if n, err := a.h.FreePros.Prune(ctx); err != nil {
			a.log.Errorf("prune free pro: %v", err)
		} else if n > 0 {
			a.log.Infof("removed %d free Pros that were over a year ago", n)
		}

		if n, err := a.h.Outbox.Prune(ctx); err != nil {
			a.log.Errorf("prune written emails: %v", err)
		} else if n > 0 {
			a.log.Infof("removed %d written emails that were over a year old", n)
		}
	}

	a.pruneSponsors(ctx)

	n, err := a.audit.Prune(ctx)

	switch {
	case err != nil:
		a.log.Errorf("prune audit log: %v (%d rows removed before it failed)", err, n)
	case n > 0:
		a.log.Infof("removed %d audit rows older than %d days", n, a.audit.RetentionDays())
	}
}

func (a *accounts) boot(ctx *gofr.Context, _ time.Time) {
	if err := a.h.Keys.Load(ctx); err != nil {
		ctx.Logger.Errorf("load API usage: %v", err)
	}

	a.loadOwners(ctx)
	a.loadSponsors(ctx)
}

// visitorFacts is what the privacy page states about cookies, limits and
// retention, taken from the constants and the setting that enforce them.
// The cookie of Google sign-in is given only where Google sign-in is
// configured: the page names Google while a visitor can use it. So is the
// one that waits for Slack's or Discord's answer.
func visitorFacts(retentionDays int, google, github, approvals bool) web.VisitorFacts {
	k := account.Kept()

	f := web.VisitorFacts{
		SessionCookie: k.SessionCookie, SessionDays: int(k.SessionTTL / (24 * time.Hour)),
		LinkMinutes: int(k.LinkTTL / time.Minute), LongestLimit: k.LongestLimit, RawDays: retentionDays,
		HalfCookie: k.HalfCookie, WatchCookie: k.WatchCookie, WatchMinutes: int(k.WatchTTL / time.Minute), AppDays: int(k.AppTTL / (24 * time.Hour)),
		KnownCookie: k.KnownCookie, KnownDays: int(k.KnownTTL / (24 * time.Hour)), ProvedCookie: k.ProvedCookie, ProvedMinutes: int(k.ProvedTTL / time.Minute),
		GuideCookie: k.GuideCookie, GuideDays: int(k.GuideTTL / (24 * time.Hour)),
	}

	if google {
		f.OAuthCookie, f.OAuthMinutes = k.OAuthCookie, int(k.OAuthTTL/time.Minute)
	}

	if github {
		f.GitHubCookie, f.OAuthMinutes = k.GitHubCookie, int(k.OAuthTTL/time.Minute)
		f.GitHubLinkCookie, f.GitHubWaitCookie = k.GitHubLinkCookie, k.GitHubWaitCookie
	}

	if approvals {
		f.ConnectCookie, f.ConnectMinutes = k.ConnectCookie, int(k.ConnectTTL/time.Minute)
	}

	return f
}

// launch is what /admin shows about the capability set and the waitlist.
func (a *accounts) launch(ctx *gofr.Context) ([]web.Switch, []web.WaitCount, error) {
	if a.h == nil {
		return nil, nil, nil
	}

	var switches []web.Switch
	for _, s := range a.h.Capabilities().States() {
		switches = append(switches, web.Switch{Name: s.Name, On: s.On})
	}

	if a.st == nil || a.st.DB == nil {
		return switches, nil, nil
	}

	lines, err := a.h.WaitlistCounts(ctx)
	if err != nil {
		return switches, nil, err
	}

	counts := make([]web.WaitCount, 0, len(lines))
	for _, l := range lines {
		counts = append(counts, web.WaitCount{Key: l.Key, Name: l.Name, Live: l.Live, Open: l.Open, Total: l.Total, Waiting: l.Waiting, Stuck: l.Stuck})
	}

	return switches, counts, nil
}

// capabilityLine is the capability set as the log states it once at start:
// names and on/off, never the value of a setting.
func capabilityLine(c account.Capabilities) string {
	parts := make([]string, 0, 9)

	for _, s := range c.States() {
		state := "off"
		if s.On {
			state = "on"
		}

		parts = append(parts, s.Name+" "+state)
	}

	return "capabilities: " + strings.Join(parts, ", ")
}

// whenBooted is a cron job that does nothing until ready is set (see
// dispatch): before boot has read history the snapshot is empty, and a mail
// built from it would report a week with nothing in it.
func whenBooted(ready *atomic.Bool, run func(*gofr.Context)) gofr.CronFunc {
	return func(ctx *gofr.Context) {
		if ready.Load() {
			run(ctx)
		}
	}
}

// mail is the minute job that sends on its own: copies of what
// visitors wrote to us, what operators wrote, the go-live notice of the
// waitlist and the weekly email. They do nothing unless a mail really leaves
// (account.Capabilities.Delivers), are bounded per run, resume at the next
// minute, and stop when stop is closed.
func (a *accounts) mail(job context.Context, stop <-chan struct{}) {
	if a.h == nil || a.st == nil || a.st.DB == nil {
		return
	}

	// GoFr cancels a job's context as soon as it is told to stop: the email in
	// flight is not to be cut off with it. stop is what ends the run.
	ctx := context.WithoutCancel(job)

	if n, err := a.letters.Send(ctx, stop); err != nil {
		a.log.Errorf("copies of messages to us: %v", err)
	} else if n > 0 {
		a.log.Infof("messages to us: %d emails sent", n)
	}

	if n, err := a.h.Outbox.Send(ctx, stop, 0); err != nil {
		a.log.Errorf("written emails: %v", err)
	} else if n > 0 {
		a.log.Infof("written emails: %d sent", n)
	}

	if n, err := a.h.Waitlist.Notify(ctx, stop); err != nil {
		a.log.Errorf("waitlist notices: %v", err)
	} else if n > 0 {
		a.log.Infof("waitlist: %d go-live notices sent", n)
	}

	a.mailOwners(ctx, stop)
	a.mailSponsors(ctx, stop)

	if a.sitesMail != nil {
		if n, err := a.sitesMail.Send(ctx); err != nil {
			a.log.Errorf("apps that wait for a person: %v", err)
		} else if n > 0 {
			a.log.Infof("apps that wait for a person: %d emails sent", n)
		}
	}

	if n, err := a.h.Digest.Run(ctx, stop); err != nil {
		a.log.Errorf("weekly email: %v", err)
	} else if n > 0 {
		a.log.Infof("weekly email: sent to %d subscribers", n)
	}
}

// digests sends the day's alert digests to free teams' email channels.
func (a *accounts) digests(ctx *gofr.Context) {
	if a.disp == nil || a.st == nil || a.st.DB == nil {
		return
	}

	if n, err := a.disp.SendDigests(ctx); err != nil {
		a.log.Errorf("alert digest: %v", err)
	} else if n > 0 {
		a.log.Infof("alert digest: %d emails sent", n)
	}
}

// digestTop is how many lines of the speed ranking the weekly email carries,
// digestDrift how many drift findings.
const (
	digestTop   = 3
	digestDrift = 5
)

// digestFacts is what the weekly email says about the seven days before to,
// read from the snapshot: nothing here touches the database. Only what we
// measured ourselves is in it, and generated data only when sample is set (an
// operator's preview); the facts then say so and are never mailed. It is about
// AI services: the big ones of other kinds stay out.
func digestFacts(s *engine.Snapshot, from, to time.Time, sample bool) account.DigestFacts {
	s = s.AI()

	f := account.DigestFacts{From: from, To: to, Unread: incident.Covered(s.Unread, from, to), UnreadSince: s.UnreadSince}

	defs := map[string]*catalog.Service{}
	for _, v := range s.Services {
		defs[v.Def.Slug] = v.Def
	}

	// told are the incidents behind f.Incidents, line by line.
	var told []*incident.Incident

	// The engine keeps incidents newest first; the email tells the week in
	// order.
	for i := len(s.Incidents) - 1; i >= 0; i-- {
		inc := s.Incidents[i]
		// An incident of another product on the provider's page never counts
		// against the service (I20); the email does not list it as one.
		if (inc.Detail.Sample && !sample) || inc.Detail.Other != "" || inc.Detail.LongRunning {
			continue
		}

		// Every one that was open in the week, by its true start where there
		// is one.
		start, known := inc.Began()
		if !known {
			start = inc.StartedAt
		}

		if !start.Before(to) || (!inc.Open() && !inc.Ended().After(from)) {
			continue
		}

		f.Sample = f.Sample || inc.Detail.Sample

		// The line gives how long it lasted beside how bad it was.
		severity := inc.SeverityWord()
		if !inc.Minor() && !inc.OneLevel() {
			severity += " at its worst"
		}

		line := account.DigestIncident{
			Service: inc.ServiceName, Severity: severity, Shown: inc.ShownLine(), Started: inc.CountStart(), Open: inc.Open(),
			Official: inc.FromOfficial(), Model: inc.Detail.Model, ByPage: inc.Detail.ByPage,
			Recovering: inc.Recovering(), Earlier: !known || start.Before(from),
			ID: inc.ID, Level: inc.Severity, Minor: inc.Minor(), InWeek: inWeek(inc, start, from, to),
		}

		// Already open when we started watching: the start is the provider's.
		if inc.Detail.AlreadyOpen {
			at, _ := inc.Began()
			line.Started, line.AlreadyOpen, line.FirstSeen = at, true, inc.StartedAt
		}

		if line.Official {
			line.Title = incident.OneLine(inc.Detail.OfficialTitle)
			line.StartRead = !line.AlreadyOpen && inc.StartRead()
		}

		line.EndRead = line.Official && inc.EndIsOurs()

		// The duration the pages show: the provider's stated window of
		// impact, or "(as posted)" when it runs from posted to resolved (I36).
		if !line.Open {
			line.Lasted = inc.DurationText(to)
		}

		if !line.Official {
			line.LeadMinutes = web.LeadMinutes(inc)
		}

		// One incident of a page that several services share is told once,
		// where its times are the same for both.
		at := 0
		for at < len(told) && !(oneIncident(defs, told[at], inc) && sameEnd(told[at], inc) && f.Incidents[at].SameFacts(line)) {
			at++
		}

		if at < len(told) {
			f.Incidents[at].Join(line)

			continue
		}

		told = append(told, inc)
		f.Incidents = append(f.Incidents, line)
	}

	// On an instance with generated data, finding no incident once that data
	// is left out is not a quiet week: it is marked, and never mailed.
	f.Sample = f.Sample || (s.Sample && !sample && len(f.Incidents) == 0)

	firstDay, endDay := from.UTC().Truncate(24*time.Hour), to.UTC().Truncate(24*time.Hour)
	f.Days = int(endDay.Sub(firstDay) / (24 * time.Hour))
	generated := map[string]bool{}

	var lowest, highest *account.DigestUptime

	for _, v := range s.Services {
		generated[v.Def.Slug] = v.Sample

		// A figure of checks that the API server answers is not uptime
		// (I28): it stays out of "Uptime over the week".
		if !v.HasM || v.Reach || (v.Sample && !sample) {
			continue
		}

		var (
			sum      float64
			n        int
			measured []engine.Day
		)

		for _, d := range v.Days {
			if d.Measured && d.Status != status.NoData && !d.Date.Before(firstDay) && d.Date.Before(endDay) {
				sum += d.Uptime
				n++
				measured = append(measured, d)
			}
		}

		if n == 0 || engine.TooFewCalls(measured) {
			continue
		}

		f.Services++
		f.Sample = f.Sample || v.Sample

		u := &account.DigestUptime{Service: v.Def.Name, Uptime: sum / float64(n), Text: engine.Pct(sum / float64(n)), Days: n}

		if lowest == nil || u.Uptime < lowest.Uptime {
			lowest = u
		}

		if highest == nil || u.Uptime > highest.Uptime {
			highest = u
		}
	}

	// "Lowest" and "highest" of one service would be the same line twice.
	if f.Services >= 2 {
		f.Lowest, f.Highest = lowest, highest
	} else {
		f.Only = lowest
	}

	for _, x := range s.Fastest[s.Region] {
		if len(f.Fastest) == digestTop {
			break
		}

		if x.Service == nil || (generated[x.Service.Slug] && !sample) {
			continue
		}

		f.Sample = f.Sample || generated[x.Service.Slug]
		f.Fastest = append(f.Fastest, account.DigestFast{Service: x.Service.Name, Model: x.Model, P95: x.P95, Text: web.MS(x.P95)})
	}

	// The site shows a ranking of fewer nowhere either.
	if len(f.Fastest) < web.FastestMin {
		f.Fastest = nil
	}

	// The snapshot lists every model with a score. A finding is a score that
	// moved by the threshold the drift runner itself uses; the email names the
	// few that moved most, which is the order the snapshot keeps.
	for _, d := range s.Drift {
		if len(f.Drift) == digestDrift {
			break
		}

		if d.Service == nil || d.Model == nil || !d.Model.HasDrift || (d.Model.Sample && !sample) ||
			math.Abs(d.Model.Drift.Delta) < drift.Threshold {
			continue
		}

		f.Sample = f.Sample || d.Model.Sample
		f.Drift = append(f.Drift, account.DigestDrift{
			Service: d.Service.Name, Model: d.Model.Name,
			Score: math.Round(d.Model.Drift.Score*10) / 10, Delta: math.Round(d.Model.Drift.Delta*10) / 10,
		})
	}

	return f
}

// inWeek is how long of a week an incident was open. start is when it began,
// or our first reading where nobody says.
func inWeek(inc *incident.Incident, start, from, to time.Time) time.Duration {
	end := to
	if !inc.Open() && inc.ResolvedAt.Before(to) {
		end = inc.ResolvedAt
	}

	if start.Before(from) {
		start = from
	}

	return max(end.Sub(start), 0)
}

// sameEnd reports whether two incidents ended in the same minute, or both are
// still open.
func sameEnd(x, y *incident.Incident) bool {
	return x.ResolvedAt.UTC().Truncate(time.Minute).Equal(y.ResolvedAt.UTC().Truncate(time.Minute))
}

// oneIncident reports whether incidents of two services are one of a status
// page they share. Without the page's own id, a title can come back in a week:
// they are one only when they also began together.
func oneIncident(defs map[string]*catalog.Service, x, y *incident.Incident) bool {
	a, b := defs[x.Service], defs[y.Service]
	if a == nil || b == nil || a == b || !x.FromOfficial() || !y.FromOfficial() || !engine.SameIncident(a, x, b, y) {
		return false
	}

	if x.Detail.VendorID != "" && probe.SameID(x.Detail.VendorID, y.Detail.VendorID) {
		return true
	}

	began, known := x.Began()
	other, too := y.Began()

	return known && too && began.Equal(other)
}

// mailVia names the service that delivers this instance's email, for the
// privacy page: Resend is the one transport (account.NewMailer), and dev
// mode only writes mail to the log.
func mailVia(caps account.Capabilities) string {
	if caps.Delivers() {
		return "Resend"
	}

	return ""
}

// shownStatus is the status the site shows for a service: its official page's
// or our own calls'. ok is false when there is neither.
func shownStatus(s *engine.Snapshot, id uint32) (st status.Status, ok bool) {
	for _, v := range s.Services {
		if v.Def.ID == id {
			return v.Status, v.HasO || v.Status != status.NoData
		}
	}

	return status.NoData, false
}
