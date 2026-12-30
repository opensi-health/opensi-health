// Command opensi is OpenSI Health: one binary that serves the pages, the API
// and the webhooks, and runs the scheduler, the probers, the engine, the
// batch writer and the alerts.
//
//	opensi            run the server (ROLE=all, the default, or ROLE=probe)
//	opensi migrate    apply the database migrations and exit
//	opensi seed       apply migrations, then generate sample history
package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no zone files, and people read times in their own zone

	"gofr.dev/pkg/gofr"
	gofrHTTP "gofr.dev/pkg/gofr/http"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/analytics"
	"github.com/opensi-health/opensi-health/internal/api"
	"github.com/opensi-health/opensi-health/internal/ask"
	"github.com/opensi-health/opensi-health/internal/busy"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/human"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/indexnow"
	"github.com/opensi-health/opensi-health/internal/mcp"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/probe"
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/all" // registers every prober kind
	"github.com/opensi-health/opensi-health/internal/probe/kinds/official"
	"github.com/opensi-health/opensi-health/internal/probe/sim"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/seed"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/usage"
	"github.com/opensi-health/opensi-health/internal/vendor"
	"github.com/opensi-health/opensi-health/internal/vitals"
	"github.com/opensi-health/opensi-health/internal/web"
	"github.com/opensi-health/opensi-health/migrations"
)

// version is the release this binary was built from ("v0.1.0"), set at build
// time with -ldflags "-X main.version=...". A build from a plain checkout is
// "dev".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)

		return
	}

	defaultCharset()

	if len(os.Args) > 1 && (os.Args[1] == "seed" || os.Args[1] == "migrate") {
		command()

		return
	}

	serve()
}

// defaultCharset makes the MySQL connection utf8mb4, as every table is.
// GoFr opens it with charset=utf8 unless DB_CHARSET says otherwise, and that
// is three bytes per character: a name with an emoji (a suggested service, a
// team, a Google display name, a vendor's incident title) was refused by
// MySQL with "Incorrect string value" and the request failed. It has to be
// set before GoFr reads its config; a DB_CHARSET in the environment is kept.
func defaultCharset() {
	if os.Getenv("DB_CHARSET") == "" {
		_ = os.Setenv("DB_CHARSET", "utf8mb4")
	}
}

// settings are the values read once from configs/.env and the environment.
type settings struct {
	role, region, baseURL, configDir string
	intervals                        string // PROBE_INTERVALS
	workers, retention               int
	simulate                         bool
	simRegions                       []string
	simIncident, simCause            string
	ingestSecret, mainURL            string
	ipHeader                         string
	ipHops                           int      // CLIENT_IP_HOPS; 0 is unset
	forms                            []string // where the setup page's forms may lead: Slack, Discord
	portal                           []string // where the form of the Billing page may lead: Dodo's portal
	sitesPublic, sitesPrivate        bool     // SITES_PUBLIC, SITES_PRIVATE
	sitesMax                         int      // SITES_MAX: public pages kept; 0 is sites.MaxSites
	getenv                           func(string) string
}

// websiteClient builds the client that asks the websites people add. A test
// gives it an internet of its own.
var websiteClient = func(own ...string) *netguard.Client { return netguard.NewClient(netguard.Options{Own: own}) }

func read(app *gofr.App) settings {
	c := app.Config

	num := func(key string, def int) int {
		if v, err := strconv.Atoi(c.Get(key)); err == nil && v > 0 {
			return v
		}

		return def
	}

	s := settings{
		forms: account.ApprovalHosts(c), portal: account.PortalHosts(c),
		role: c.GetOrDefault("ROLE", "all"), region: c.GetOrDefault("REGION", "bom"),
		baseURL:   strings.TrimRight(c.GetOrDefault("BASE_URL", "http://localhost:"+c.GetOrDefault("HTTP_PORT", "8000")), "/"),
		intervals: c.Get("PROBE_INTERVALS"),
		configDir: c.Get("CONFIG_DIR"), workers: num("PROBE_WORKERS", 32), retention: num("RETENTION_DAYS", 14),
		simulate: c.Get("SIMULATE") == "true" || c.Get("MODE") == "dev", simIncident: c.Get("SIMULATE_INCIDENT"), simCause: c.Get("SIMULATE_CAUSE"),
		ingestSecret: c.Get("INGEST_SECRET"), mainURL: strings.TrimRight(c.Get("MAIN_URL"), "/"),
		ipHeader: c.Get("CLIENT_IP_HEADER"), ipHops: num("CLIENT_IP_HOPS", 0), getenv: c.Get,
		sitesPublic: c.Get(envSitesPublic) == "on", sitesPrivate: c.Get(envSitesPrivate) == "on", sitesMax: num("SITES_MAX", 0),
	}

	if v := c.Get("CLIENT_IP_HOPS"); v != "" && s.ipHops == 0 {
		app.Logger().Errorf("CLIENT_IP_HOPS is not a whole number from 1 up: it is read as 1")
	}

	for _, r := range strings.Split(c.Get("SIMULATE_REGIONS"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			s.simRegions = append(s.simRegions, r)
		}
	}

	return s
}

func loadConfig(s settings) (*config.Holder, error) {
	return config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Dir: s.configDir, Kinds: probe.Kinds(), Intervals: s.intervals})
}

func registerMetrics(app *gofr.App) {
	m := app.Metrics()
	m.NewCounter(sched.MetricProbes, "Probes run, by kind.")
	m.NewCounter(sched.MetricProbeErrors, "Probes that did not return OK, by kind and class.")
	m.NewHistogram(sched.MetricDispatchLag, "Seconds into the minute at which the dispatch cron fired.", 0.1, 0.5, 1, 2, 5, 10, 30)
	m.NewGauge(sched.MetricSpend, "Estimated provider spend today, in USD.")
	m.NewGauge(sched.MetricSnapshotAge, "Age of the published snapshot, in seconds.")
}

// securityHeaders sets the headers every response carries. The embed widget
// is the one thing other sites may frame; policy gives the
// Content-Security-Policy for it and for everything else. HSTS is sent only
// when BASE_URL is https: on a plain-http instance (local work, a private
// network) there is no https to pin a browser to.
func securityHeaders(baseURL string, policy func(embed bool) string) func(http.Handler) http.Handler {
	hsts := strings.HasPrefix(strings.ToLower(baseURL), "https://")

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			embed := strings.HasPrefix(r.URL.Path, "/embed/")

			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			h.Set("Content-Security-Policy", policy(embed))

			// GoFr's CORS middleware has already answered "*" for every
			// response. A page or a keyed endpoint is not for a script on
			// another site; the one public endpoint sets the header itself.
			h.Del("Access-Control-Allow-Origin")

			if !embed {
				h.Set("X-Frame-Options", "DENY")
			}

			if hsts {
				h.Set("Strict-Transport-Security", "max-age=31536000")
			}

			next.ServeHTTP(w, r)
		})
	}
}

// canonicalHost sends a request for "www." and the site's own host to the
// same address on the site's own host (I35): one site has one address, so a
// search engine counts one page and a visitor's link keeps its path. A GET or
// HEAD gets 301; any other method gets 308, which keeps the method and body.
// Every other host, the platform's own health checks included, goes through
// unchanged, and a base address with no host turns the redirect off.
func canonicalHost(baseURL string) func(http.Handler) http.Handler {
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" || strings.HasPrefix(strings.ToLower(u.Hostname()), "www.") {
		return func(next http.Handler) http.Handler { return next }
	}

	www := "www." + strings.ToLower(u.Hostname())
	origin := u.Scheme + "://" + u.Host

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := strings.ToLower(r.Host)
			if h, _, splitErr := net.SplitHostPort(host); splitErr == nil {
				host = h
			}

			if host != www {
				next.ServeHTTP(w, r)
				return
			}

			code := http.StatusMovedPermanently
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				code = http.StatusPermanentRedirect
			}

			http.Redirect(w, r, origin+r.URL.RequestURI(), code)
		})
	}
}

// analyticsPath is where this site serves PostHog itself, so that a browser
// that blocks PostHog's hosts still loads the library and sends its events.
// PostHog's proxy reference warns against names a blocker knows (/analytics,
// /posthog, /ph); this one is ours.
const analyticsPath = "/pulse"

// harden installs the middleware every request goes through.
func harden(app *gofr.App, s settings, site *web.Web, proxied *analytics.Tracker, uploads func() bool) {
	var ingest, assets string

	if proxied.Enabled() {
		ingest, assets = proxied.Host, proxied.AssetHost()
	}

	app.UseMiddleware(chain(s, site.CSP, app.Config.GetOrDefault("HTTP_PORT", "8000"), ingest, assets, uploads, app.Logger().Errorf)...)
}

// formsLeadTo lets the forms of the pages at and under paths, and of no other
// page, lead to hosts: a browser refuses to follow a form's redirect to a site
// that form-action does not name. With none it changes nothing.
func formsLeadTo(hosts []string, paths ...string) func(http.Handler) http.Handler {
	const self, header = "form-action 'self'", "Content-Security-Policy"

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			under := func(path string) bool { return r.URL.Path == path || strings.HasPrefix(r.URL.Path, path+"/") }
			if len(hosts) > 0 && slices.ContainsFunc(paths, under) {
				h := w.Header()
				h.Set(header, strings.Replace(h.Get(header), self, self+" "+strings.Join(hosts, " "), 1))
			}

			next.ServeHTTP(w, r)
		})
	}
}

// chain is that middleware, outermost first.
func chain(s settings, policy func(embed bool) string, port string, ingest, assets string, uploads func() bool, errorf func(string, ...any)) []gofrHTTP.Middleware {
	// httpx.ForLog is outermost: the request log is written from what it
	// leaves, whichever middleware answers. The www redirect comes next, so
	// its answer carries nothing else.
	// Compression comes next: everything below it writes plain bytes. The
	// HEAD middleware answers from a loopback GET, so it sits inside the
	// headers it must not duplicate. The analytics proxy sits before the
	// middleware that reads a request body: an event post is forwarded as it
	// arrived.
	return []gofrHTTP.Middleware{httpx.ForLog(), canonicalHost(s.baseURL), httpx.Compress(), securityHeaders(s.baseURL, policy),
		formsLeadTo(s.forms, account.SetupPath, "/connect"), formsLeadTo(s.portal, account.BillingPath), headAsGet(port),
		analytics.Proxy(analyticsPath, ingest, assets), httpx.Middleware(httpx.Options{
			IPHeader: s.ipHeader, IPHops: s.ipHops, Errorf: errorf, RawBody: []string{"/webhooks/", "/internal/ingest", mcp.Path, account.ReportPath, account.RegisterPath},
			SmallForms: []string{account.SetupPath + "/", ask.SendPath}, Uploads: []string{account.SponsorOrderPath}, UploadsOpen: uploads,
			Unread: []string{account.SponsorPath},
		})}
}

// fresh reports whether a stored result is recent, and goes back into the
// ring buffers. Recent is the last engine.RingSpan, and for a check that runs
// rarely on purpose it is the check's own interval: a call made five hours
// ago is still the answer of a check set to once a day. Without that, a
// restart would find the check "never run", make one more paid call, and show
// no data until it did.
func fresh(r probe.Result, b *config.Bundle, now time.Time) bool {
	span := engine.RingSpan
	if m := b.Catalog.Monitor(r.MonitorID); m != nil && b.Sparse(m) {
		span = b.Interval(m)
	}

	return !r.At.Before(now.Add(-span))
}

// keysSet names the provider keys this instance has, by the name of their
// setting and never by their value. With the line that names a refused key
// it tells a key that is missing from one that the provider does not accept.
func keysSet(cat *catalog.Catalog, getenv func(string) string) string {
	seen := map[string]bool{}

	var names []string

	for _, m := range cat.Monitors {
		if m.KeyEnv != "" && !seen[m.KeyEnv] && getenv(m.KeyEnv) != "" {
			seen[m.KeyEnv] = true

			names = append(names, m.KeyEnv)
		}
	}

	if len(names) == 0 {
		return "none"
	}

	sort.Strings(names)

	return strings.Join(names, ", ")
}

// dispatch is the scheduler's cron job. GoFr starts the cron ticker when the
// first job is added, which is before the OnStart hook has read history from
// MySQL. A dispatch in that gap finds no monitor marked as run, so it would
// probe every keyed model at once, and the MarkRun that follows boot could no
// longer prevent it. Until ready is set the job does nothing.
func dispatch(ready *atomic.Bool, sc *sched.Scheduler, root context.Context) gofr.CronFunc {
	return func(*gofr.Context) {
		if !ready.Load() {
			return
		}

		sc.Dispatch(root)
	}
}

// lastFlush is the cron job that writes what is still buffered when the
// process is told to stop. GoFr has no shutdown hook, but its Shutdown joins
// the cron jobs already running before it closes the database, so a job that
// waits for the stop signal runs its flush while MySQL is still open. The
// first run waits; the ones the cron starts every minute after it return at
// once.
func lastFlush(parked *atomic.Bool, stopping <-chan os.Signal, flush func(*gofr.Context)) gofr.CronFunc {
	return func(ctx *gofr.Context) {
		if !parked.CompareAndSwap(false, true) {
			return
		}

		<-stopping

		flush(ctx)
	}
}

func serve() {
	app := gofr.New()
	s := read(app)
	log := app.Logger()

	holder, err := loadConfig(s)
	if err != nil {
		// Boot is the one time an invalid config is fatal: there is no
		// running config to fall back to.
		log.Fatalf("config: %v", err)
	}

	registerMetrics(app)

	now := func() time.Time { return time.Now().UTC() }
	probers := probe.Build(probe.Deps{Client: probe.NewClient(nil), Getenv: s.getenv, Now: now})

	var simulator sched.Simulator

	gen := &sim.Sim{
		Catalog: func() *catalog.Catalog { return holder.Get().Catalog }, Getenv: s.getenv,
		RegionList: s.simRegions, Force: s.simIncident, ForceFrom: now().Add(2 * time.Minute), Cause: s.simCause,
	}

	if app.Config.Get("MODE") == "dev" {
		log.Warnf("MODE=dev: sign-in links are written to this log, accounts are forced on and probes are simulated. Never run a public instance in this mode")
	}

	if s.simulate {
		simulator = gen

		log.Warnf("SIMULATE=true: monitors without a key are generated, not measured, and labelled \"Sample data\"")
	}

	root := context.Background()

	if s.role == "probe" {
		serveProbe(app, s, holder, probers, simulator, root)

		return
	}

	st := &store.Store{}
	guard := sched.NewGuard()
	adaptive := sched.NewAdaptive()
	history := engine.NewHistory()
	crowd := engine.NewCrowd()
	// Page opens and searches, counted in memory beside the snapshot and
	// written by the writer: no request waits for MySQL.
	interest := engine.NewInterest()
	used := usage.New(s.baseURL, now)
	writer := &store.Writer{
		Store: st, History: history, Crowd: crowd, Guard: guard, Interest: interest,
		Catalog: func() *catalog.Catalog { return holder.Get().Catalog },
	}

	var (
		scheduler *sched.Scheduler
		// booted is set once the OnStart hook has finished.
		booted atomic.Bool
		// mine is My services, once built below; nil while it is off.
		mine *private
	)

	acct := &accounts{keep: writer.SaveIncidentNow}
	// Whether a failed check of somebody's website can be our own fault.
	uplink := &uplink{}
	tracked := newSites(s, st, holder, uplink, now, app.Logger())
	book := &vendor.Book{}

	eng := engine.New(engine.Options{
		Config: holder, History: history, Crowd: crowd, Region: s.region, Getenv: s.getenv,
		Simulated: func(m *catalog.Monitor) bool { return simulator != nil && simulator.Covers(m) },
		Heartbeat: func() time.Time { return scheduler.Heartbeat() },
		// A result is kept for the interval the scheduler is really using.
		Every: func(m *catalog.Monitor) time.Duration {
			if scheduler == nil {
				return 0
			}

			every, _ := scheduler.Effective(m, now())

			return every
		},
		OnTrigger: func(svc uint32, name string, at time.Time) {
			adaptive.Trigger(svc, name, at, holder.Get().Cost.Adaptive)
		},
		OnIncident: func(ev incident.Event) {
			writer.AddIncident(ev)

			// Something noted on an incident is saved and alerts nobody.
			if !ev.Silent() {
				acct.onIncident(root, ev)
			}
		},
	})

	writer.Skip = eng.Excused

	scheduler = sched.New(sched.Options{
		Config: holder, Probers: probers, Sim: simulator, Guard: guard, Adaptive: adaptive,
		Workers: s.workers, Region: s.region, Getenv: s.getenv, Now: now, Metrics: app.Metrics(),
		Logf: app.Logger().Errorf, Infof: app.Logger().Infof,
		Sink: func(r probe.Result) {
			eng.Ingest(r)
			writer.Add(r)
			mine.observe(holder.Get(), r)
			uplink.watch(holder.Get().Catalog, r)
		},
	})

	writer.Unread = eng

	// A snapshot exists from the first request on, even before the database
	// has been read.
	eng.Build(now())

	app.Migrate(migrations.All())

	// Product analytics is off unless POSTHOG_KEY is set.
	tracker, err := analytics.New(app.Config.Get("POSTHOG_KEY"), app.Config.Get("POSTHOG_HOST"))
	if err != nil {
		log.Errorf("analytics disabled: %v", err)
	}

	defer tracker.Close()

	// Server events name the site, as browser events do.
	if u, perr := url.Parse(s.baseURL); perr == nil {
		tracker.Site = u.Host
	}

	// Pages load PostHog only from addresses the Content-Security-Policy can
	// name: web.New switches the browser side off for anything else, and
	// web.CSP lists what to re-check when PostHog's browser library changes.
	if _, origin := analytics.Endpoint(tracker.Host); tracker.Enabled() && origin == "" {
		log.Errorf("POSTHOG_HOST %q is not a plain http(s) address: pages will not load analytics", tracker.Host)
	}

	acct.track = tracker.Capture
	acct.visitor = func(cookie func(string) string) string { return analytics.BrowserID(tracker.Key, cookie) }

	reports := web.NewReports()

	// What this instance can do is derived once, from the configuration the
	// account services are built from, and stated once in the log.
	acctDeps := account.ConfigFrom(app.Config, app.Logger())
	mine = newPrivate(app, s, &acctDeps, st, acct, now)
	ours := oursIn(&acctDeps, s.baseURL)
	acctDeps.Here, acctDeps.Did = whoIsHere(used, ours), used.Did
	caps := acctDeps.Capabilities()

	log.Infof("%s", capabilityLine(caps))

	// Who sells the paid plans, if anyone. A value that is not a name sells
	// nothing, and says why.
	seller, sellerProblem := web.ParseSeller(app.Config.Get(web.EnvSeller))
	if sellerProblem != "" {
		log.Errorf("%s", sellerProblem)
	}

	visitor := visitorFacts(s.retention, caps.Google, caps.GitHub, len(s.forms) > 0)
	visitor.LogDays = account.AuditRetention(app.Config.Get("AUDIT_RETENTION_DAYS"), app.Logger())

	// The visitor chat: nil unless AI_CHAT is on.
	talk := newChat(app.Config.Get, holder.Get().Cost, caps.Live(account.FeatureSignin), st, app.Config.Get("SESSION_SECRET"), now, app.Logger().Infof)

	health := vitals.New(now())
	watch := &busy.Watch{Logf: app.Logger().Warnf}

	site, err := web.New(web.Deps{
		Engine: eng, Config: holder, Sched: scheduler, Store: st, Writer: writer, Vendor: book, Files: opensi.WebFS,
		BaseURL: s.baseURL, Region: s.region, Now: now, Plans: acct.plans(caps),
		Viewer: acct.viewer, Admin: acct.admin(st), LeftOut: acct.leftOut(st), Vitals: health.View, Work: st.OperatorWork, CauseHidden: acct.causeHidden, Owned: acct.owned, Issues: st, IssuesChanged: acct.issuesChanged, SitesChanged: acct.sitesChanged, IssueMailbox: account.LettersTo(caps, app.Config.Get("CONTACT_EMAIL")), SessionCookie: account.SessionCookie,
		AdsProvider: app.Config.Get("ADS_PROVIDER"), AdsID: app.Config.Get("ADS_ID"), Sponsor: app.Config.Get("NEWSLETTER_SPONSOR"), LaunchURL: app.Config.Get("LAUNCH_URL"), AhrefsKey: app.Config.Get("AHREFS_KEY"), IndexNowKey: app.Config.Get("INDEXNOW_KEY"), DirectoryProof: app.Config.Get("OPENAI_APPS_CHALLENGE"), RegistryProof: app.Config.Get("MCP_REGISTRY_AUTH"), GoogleTagID: app.Config.Get("GOOGLE_TAG_ID"),
		MakerName: app.Config.Get("MAKER_NAME"), ContactEmail: app.Config.Get("CONTACT_EMAIL"), Seller: seller,
		HostedBy: app.Config.Get("HOSTED_BY"), MailVia: mailVia(caps),
		Busy:         watch.Last,
		IngestSecret: s.ingestSecret, Simulated: s.simulate, Reports: reports, Interest: interest, Visitor: visitor,
		Usage: usedBy(st, ours, now), Did: used.Did, Storage: storageOf(app.Config.Get),
		Caps: caps, PrivateChecks: mine.load(), Launch: acct.launch, CompareMinDays: web.RankMinDays,
		Sites: tracked, SitesPublic: s.sitesPublic, SitesPrivate: s.sitesPrivate, Root: root,
		PostHogKey: tracker.Key, PostHogHost: tracker.Host, PostHogAssets: tracker.AssetHost(), PostHogProxy: analyticsPath, Track: tracker.Capture,
		LogosOff: app.Config.Get(web.EnvLogosOff), Logf: log.Errorf,
	})
	if err != nil {
		log.Fatalf("templates: %v", err)
	}

	if seller != "" && !site.Selling() {
		log.Errorf("%s is set but MAKER_NAME and CONTACT_EMAIL are not both set to a name and an address: nothing is sold", web.EnvSeller)
	}

	app.UseMiddleware(health.Middleware(now))
	harden(app, s, site, tracker, acct.takesLogos)
	// Inside httpx.Middleware, which reads the request it counts.
	app.UseMiddleware(used.Middleware)
	acct.wire(app, s, acctDeps, st, holder, guard, site, eng, now, uplink)
	// Known only once there is a dispatcher to prove a place with.
	site.AgentSignup = acct.agentSignup()
	// A simulated run asks nobody outside, so there the page needs a made-up provider.
	standIn := ""
	if s.simulate {
		standIn = human.StandIn(app.Config.Get("HUMAN_STAND_IN"))
	}
	if audience := app.Config.Get("HUMAN_APPOINTMENTS"); (audience == "on" || audience == "admins") && (!s.simulate || standIn != "") {
		appointments := human.Register(app, acct.h, st, acct.disp, site, s.baseURL, standIn, audience == "admins")
		app.AddCronJob("* * * * *", "human-appointments", whenBooted(&booted, appointments.Tick))
	}
	if talk != nil {
		site.ChatView = talk.view
	}
	site.Register(app)

	api.New(api.Deps{
		Engine: eng, Store: st, Now: now, BaseURL: s.baseURL, Authorize: acct.authorize,
		// One limiter for GET /api/v1/status: the one /docs/api states.
		PublicLimit: site.PublicLimit(),
		Site:        siteAPI(s, tracked),
		Report: func(ctx *gofr.Context, slug string) error {
			_, err := site.Report(ctx, slug)

			return err
		},
		Mine: acct.mine(),
	}).Register(app)

	// The MCP server for coding agents reads the same snapshot as the pages.
	tools := mcp.New(mcp.Deps{Engine: eng, Now: now, BaseURL: s.baseURL, Version: version, Account: acct.h, Errorf: log.Errorf})
	tools.Register(app)

	if talk.on() {
		site.Chat = talk.Open
		site.ChatRules = &web.ChatRules{Cookie: ask.Cookie, CookieDays: ask.CookieDays, Hours: int(ask.KeptFor.Hours()), Free: talk.PerDay(ask.Free), Pro: talk.PerDay(ask.Pro), Offered: talk.Offered}

		pro := ""
		if caps.Live(account.FeaturePlanPro) {
			pro = "/pricing"
		}

		talk.register(app, &ask.Handler{Sessions: acct.h, BaseURL: s.baseURL, Watch: site.PrivateChecks != nil, ProPage: pro}, chatFacts(tools, site, s.baseURL, now),
			func(f gofr.CronFunc) gofr.CronFunc { return whenBooted(&booted, f) })
	}

	site.RegisterNotFound(app)

	app.OnStart(func(ctx *gofr.Context) error {
		if ctx.SQL == nil {
			return fmt.Errorf("ROLE=all needs MySQL: set DB_DIALECT=mysql and DB_HOST, DB_USER, DB_PASSWORD, DB_NAME in configs/.env")
		}

		st.DB = ctx.SQL

		// Before the incidents, whose stored windows are read against them.
		// Where they cannot be read, nothing stored is taken away: the pages
		// are as before, and the reader fills the book.
		if err := loadVendor(ctx, st, book, now()); err != nil {
			log.Errorf("%v", err)
		} else {
			eng.KeepRecords(book)
		}

		if err := boot(ctx, s, st, holder, eng, guard, writer, reports, acct, now()); err != nil {
			return err
		}

		// The lowest price and the offers, before the first page is asked for;
		// the job reads them again every minute.
		if acct.h != nil {
			if err := acct.h.Offers.Load(ctx); err != nil {
				log.Errorf("offers: %v", err)
			}
		}

		// The monitors with a result in the last half hour are not new.
		if scheduler != nil {
			scheduler.MarkRun(eng.Seen(), now())
		}

		booted.Store(true)

		startSites(ctx, s, tracked, root, app.Logger())

		return nil
	})

	holder.OnChange(func(b *config.Bundle) {
		// The scheduler reads the holder on every dispatch, so the new
		// intervals apply at the next minute. The tables follow.
		eng.Invalidate()

		if st.DB != nil {
			if err := st.SyncCatalog(root, b); err != nil {
				log.Errorf("sync catalog after reload: %v", err)
			}

			if err := reloadSites(root, s, tracked); err != nil {
				log.Errorf("sites after reload: %v", err)
			}
		}
	})

	reloadOnSIGHUP(holder, log.Infof, log.Errorf)

	go tick(root, eng, scheduler, holder, app, now)
	go health.Run(root, now)
	go watch.Run(root)

	// KEEP_WARM: off unless set. See keepwarm.go.
	switch every, ok := keepWarmEvery(app.Config.Get("KEEP_WARM")); {
	case !ok:
		log.Errorf("KEEP_WARM %q is not a duration of at least %s: keep-warm is off", app.Config.Get("KEEP_WARM"), keepWarmMin)
	case every > 0:
		log.Infof("keep-warm: asking %s every %s", s.baseURL+keepWarmPath, every)

		go keepWarm(root, &http.Client{Timeout: 30 * time.Second}, s.baseURL, every, log.Errorf)
	}

	// IndexNow: every address of the sitemap, once after a start (a deploy
	// changes pages) and then once a day. Off unless INDEXNOW_KEY is set.
	if inow := (&indexnow.Client{Key: app.Config.Get("INDEXNOW_KEY"), BaseURL: s.baseURL}); inow.On() {
		var last time.Time

		app.AddCronJob("*/10 * * * *", "indexnow", func(ctx *gofr.Context) {
			if time.Since(last) < 24*time.Hour {
				return
			}

			n, err := inow.Submit(ctx, site.SitemapPaths(eng.Snapshot().Public()))
			if err != nil {
				ctx.Logger.Errorf("indexnow: %v", err)

				return
			}

			last = time.Now()

			ctx.Logger.Infof("indexnow: submitted %d addresses", n)
		})
	}

	// The scheduler: one GoFr cron job, every minute.
	app.AddCronJob("* * * * *", "dispatch", dispatch(&booted, scheduler, root))

	// The vendors' own incident lists, read apart from the probes. A list
	// that cannot be read changes no status. Sample incidents have none.
	if !s.simulate {
		reader := vendorReader(st, book, eng, writer, holder, now, log.Infof)

		app.AddCronJob("* * * * *", "vendor-incidents", func(*gofr.Context) {
			if booted.Load() {
				reader.Run(root)
			}
		})
	}

	app.AddCronJob("* * * * *", "flush", func(ctx *gofr.Context) {
		if st.DB == nil {
			return
		}

		if err := writer.Flush(ctx, now()); err != nil {
			ctx.Logger.Errorf("minute flush: %v", err)
		}

		acct.everyMinute(ctx)

		// Last: what is only counted waits for what is sent.
		if err := used.Flush(ctx, st); err != nil {
			ctx.Logger.Errorf("flush the count of what is used: %v", err)
		}
	})

	// The checks of customers' own calls have a job of their own: one that
	// waits for a slow provider holds up no flush.
	app.AddCronJob("* * * * *", "own-calls", func(ctx *gofr.Context) {
		if st.DB != nil {
			acct.ownCalls(ctx, now())
		}
	})

	if mine != nil {
		app.AddCronJob("* * * * *", "my-services", mine.job(&booted))
	}

	// Alerts an earlier run claimed and did not send go out from here.
	app.AddCronJob("* * * * *", "resume-alerts", whenBooted(&booted, func(ctx *gofr.Context) { acct.resumeAlerts(ctx) }))

	// Without this the minute in progress and the one before it are lost on
	// every restart.
	var parked atomic.Bool

	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, os.Interrupt, syscall.SIGTERM)

	app.AddCronJob("* * * * *", "last-flush", lastFlush(&parked, stopping, func(job *gofr.Context) {
		// The alerts under way are waited for, beside the flush. Neither is on
		// the job's context, which GoFr has canceled by now.
		alerts := make(chan struct{})

		go func() {
			defer close(alerts)

			acct.stopAlerts()
		}()

		defer func() { <-alerts }()

		if st.DB == nil {
			return
		}

		// GoFr cancels cron jobs on shutdown, then waits for them before
		// closing MySQL. Give the final writes their own deadline inside
		// the default 30-second grace period, keeping the job's trace.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(job), 20*time.Second)
		defer cancel()

		if s.sitesPublic {
			tracked.Flush(ctx)
		}

		// The count of what is used goes after the monitoring data, however
		// that went: it never takes their time.
		defer func() {
			if err := lastCount(job, used, st); err != nil {
				job.Logger.Errorf("last flush of the count of what is used: %v", err)
			}
		}()

		// The minute in progress goes too: nothing more will arrive for it.
		// A flush that finds the minute's own flush still running does
		// nothing, so it is tried again until the buffer is empty.
		end := now().Add(time.Minute)

		for range 20 {
			if err := writer.Flush(ctx, end); err != nil {
				job.Logger.Errorf("last flush: %v", err)

				return
			}

			// The page counts go with the same flush.
			if _, pending, _, _ := writer.Status(); pending == 0 && interest.Pending() == 0 {
				return
			}

			time.Sleep(250 * time.Millisecond)
		}
	}))

	// Mail this program sends on its own: the waitlist's go-live notice and
	// the weekly email. Told to stop, the job finishes the mail in flight and
	// returns; what is left is taken up after the next start.
	mailStop, _ := signal.NotifyContext(root, os.Interrupt, syscall.SIGTERM)

	app.AddCronJob("* * * * *", "mail", whenBooted(&booted, func(ctx *gofr.Context) { acct.mail(ctx, mailStop.Done()) }))

	// Pro that was given for free starts at a sign-in and ends on its last
	// day. The minute's run ends it, and starts what a sign-in left behind.
	app.AddCronJob("* * * * *", "free-pro", func(ctx *gofr.Context) { acct.freePro(ctx) })

	// A free team's email alerts go out once a day, in one email per
	// address, at 07:31 UTC.
	app.AddCronJob("31 7 * * *", "alert-digest", func(ctx *gofr.Context) { acct.digests(ctx) })

	if s.simulate {
		app.AddCronJob("*/5 * * * *", "sim-reports", func(*gofr.Context) {
			t := now()
			for _, svc := range holder.Get().Catalog.Services {
				if n := gen.Reports(svc, t); n > 0 {
					crowd.Add(svc.ID, n, t)
				}
			}
		})
	}

	app.AddCronJob("2 * * * *", "rollups", func(ctx *gofr.Context) {
		if st.DB == nil {
			return
		}

		t := now()

		// Hourly and daily rows are written from the in-memory history, where
		// the percentiles are computed in Go, so MySQL holds exactly what the
		// pages show. The last few buckets are rewritten on every run.
		var rows []store.Rollup

		eng.History().Since(engine.Grain1h, t.Add(-3*time.Hour).Truncate(time.Hour), func(id uint32, b engine.Bucket) {
			rows = append(rows, store.Rollup{Monitor: id, Grain: engine.Grain1h, Bucket: b})
		})
		eng.History().Since(engine.Grain1d, t.Add(-48*time.Hour).Truncate(24*time.Hour), func(id uint32, b engine.Bucket) {
			rows = append(rows, store.Rollup{Monitor: id, Grain: engine.Grain1d, Bucket: b})
		})

		if err := st.UpsertRollups(ctx, rows); err != nil {
			ctx.Logger.Errorf("hourly and daily rollups: %v", err)
		}

		eng.SetBaselines(eng.History().Baselines(t))
		acct.hourly(ctx, eng, t)
	})

	app.AddCronJob("10 0 * * *", "retention", func(ctx *gofr.Context) {
		if st.DB == nil {
			return
		}

		t := now()

		if _, err := st.EnsurePartitions(ctx, t, t.Add(3*24*time.Hour)); err != nil {
			ctx.Logger.Errorf("create partitions: %v", err)
		}

		if n, err := st.DropPartitions(ctx, t, s.retention); err != nil {
			ctx.Logger.Errorf("drop partitions: %v", err)
		} else if n > 0 {
			ctx.Logger.Infof("dropped %d probe partitions older than %d days", n, s.retention)
		}

		if err := st.PruneRollups(ctx, t); err != nil {
			ctx.Logger.Errorf("prune rollups: %v", err)
		}

		if err := st.PruneUnread(ctx, t); err != nil {
			ctx.Logger.Errorf("prune the record of gaps: %v", err)
		}

		// Page counts are kept as long as single check results are.
		if err := st.PruneInterest(ctx, t, s.retention); err != nil {
			ctx.Logger.Errorf("prune page counts: %v", err)
		}

		if err := st.PruneUsage(ctx, t); err != nil {
			ctx.Logger.Errorf("prune the counts of what is used: %v", err)
		}

		if err := st.PruneChat(ctx, t); err != nil {
			ctx.Logger.Errorf("prune the counts of the chat: %v", err)
		}

		// Alerts without an account that stopped long ago.
		if err := st.PruneGuests(ctx, t); err != nil {
			ctx.Logger.Errorf("prune stopped alerts: %v", err)
		}

		if err := st.PruneDeliveries(ctx); err != nil {
			ctx.Logger.Errorf("prune deliveries: %v", err)
		}

		// Days and times of trouble no page of a submitted website shows.
		if err := pruneSites(ctx, s, st, t); err != nil {
			ctx.Logger.Errorf("prune sites: %v", err)
		}

		// Audit rows older than AUDIT_RETENTION_DAYS, in bounded batches.
		acct.pruneAudit(ctx)

		if err := reports.Archive(ctx, st.DB, eng.Snapshot(), t); err != nil {
			ctx.Logger.Errorf("archive report: %v", err)
		}
	})

	app.Run()
}

// boot reads what the engine needs from MySQL. This is the only time the
// live path's state comes from the database.
func boot(ctx *gofr.Context, s settings, st *store.Store, holder *config.Holder, eng *engine.Engine,
	guard *sched.Guard, writer *store.Writer, reports *web.Reports, acct *accounts, now time.Time) error {
	b := holder.Get()

	if err := st.SyncCatalog(ctx, b); err != nil {
		return fmt.Errorf("sync catalog: %w", err)
	}

	if _, err := st.EnsurePartitions(ctx, now, now.Add(3*24*time.Hour)); err != nil {
		return fmt.Errorf("partitions: %w", err)
	}

	n, err := st.LoadHistory(ctx, eng.History(), now)
	if err != nil {
		return fmt.Errorf("load history: %w", err)
	}

	eng.History().Reconcile(now)

	eng.SetBaselines(eng.History().Baselines(now))

	incs, err := st.Incidents(ctx, b.Catalog, 0, now.Add(-90*24*time.Hour), now.Add(time.Hour), 2000)
	if err != nil {
		return fmt.Errorf("load incidents: %w", err)
	}

	// Incidents put right on loading are saved with the next flush. They are
	// not events: no alert is sent for them.
	for _, inc := range eng.LoadIncidents(incs) {
		if writer != nil {
			writer.AddIncident(incident.Event{Kind: incident.Updated, At: now, Incident: inc})
		}
	}

	if err := st.LoadCrowd(ctx, eng.Crowd(), now); err != nil {
		return fmt.Errorf("load crowd: %w", err)
	}

	// The week of page counts, so that a restart does not reset the order of
	// the home board.
	if writer != nil && writer.Interest != nil {
		if err := st.LoadInterest(ctx, writer.Interest, now); err != nil {
			return fmt.Errorf("load page counts: %w", err)
		}
	}

	spend, err := st.Spend(ctx, now)
	if err != nil {
		return fmt.Errorf("load spend: %w", err)
	}

	guard.Load(spend, now)

	if d, err := st.DriftScores(ctx, now); err == nil {
		eng.SetDrift(d)
	} else {
		ctx.Logger.Errorf("load drift: %v", err)
	}

	// Warm the ring buffers so that a restart does not blank the site for
	// the first minute.
	//
	// What is recent goes through the ring buffers below; what is older only
	// feeds the list of failed checks.
	var recent []probe.Result

	day := eng.StartDay()

	err = st.EachProbe(ctx, now.Add(-engine.FailureSpan), func(r probe.Result) {
		if fresh(r, b, now) {
			recent = append(recent, r)
		} else {
			day.Add(r)
		}
	})
	if err != nil {
		return fmt.Errorf("load recent probes: %w", err)
	}

	day.Done()

	// A stored probe row of a status page says the page was read, not what it
	// said. Put the state back: the open vendor incident if there is one,
	// otherwise operational.
	open, err := st.OpenOfficialEvents(ctx)
	if err != nil {
		return fmt.Errorf("load official events: %w", err)
	}

	for i := range recent {
		r := &recent[i]

		if m := b.Catalog.Monitor(r.MonitorID); m != nil && m.Mode == catalog.ModeOfficial && r.Class == probe.OK {
			state := restoredState(open, b.Catalog.Service(m.Service), m, now)
			r.Official = &state
		}

		eng.Ingest(*r)
	}

	// The writer of the last run counted these. A result for one of their
	// minutes that arrives now (a probe instance kept its batch while this
	// instance was down) is added to them, not rolled up alone.
	if writer != nil {
		writer.Prime(recent, now)
	}

	if err := reports.Load(ctx, st.DB); err != nil {
		ctx.Logger.Errorf("load reports: %v", err)
	}

	// After the history and the ring buffers: without them all would look
	// like a gap.
	if err := loadUnread(ctx, st, eng, now); err != nil {
		return fmt.Errorf("load the record of gaps: %w", err)
	}

	acct.boot(ctx, now)

	// After the record of gaps, which now holds the stop that just ended.
	for _, inc := range eng.MarkStop(now) {
		if writer != nil {
			writer.AddIncident(incident.Event{Kind: incident.Updated, At: now, Incident: inc})
		}
	}

	eng.Build(now)

	ctx.Logger.Infof("opensi ready: %d services, %d monitors, profile %s, region %s, %d rollups, %d incidents, %d recent probes",
		len(b.Catalog.Services), len(b.Catalog.Monitors), b.Cost.Cost.Profile, s.region, n, len(incs), len(recent))
	ctx.Logger.Infof("provider keys set: %s", keysSet(b.Catalog, s.getenv))

	return nil
}

// loadUnread reads the record of the time without a reading. The history in
// memory reaches a day back, so minute rollups are read for what is older:
// once, when the record starts, the few days they are kept, and after a stop
// of more than a day.
func loadUnread(ctx context.Context, st *store.Store, eng *engine.Engine, now time.Time) error {
	record, err := st.LoadUnread(ctx, now.Add(-engine.UnreadKept))
	if err != nil {
		return err
	}

	var from time.Time

	if record.Since.IsZero() {
		from = now.Add(-3 * 24 * time.Hour)
	} else {
		last, err := st.LastMinute(ctx)
		if err != nil {
			return err
		}

		if !last.IsZero() && now.Sub(last) > engine.GapSpan-time.Hour {
			from = last
		}
	}

	var minutes []engine.Reading

	if !from.IsZero() {
		if minutes, err = st.Minutes(ctx, from); err != nil {
			return err
		}
	}

	eng.LoadUnread(record, minutes, from, now)

	return nil
}

// restoredState is what a status page's stored result is taken to have said:
// the open vendor incident if there is one, otherwise no problem. An event old
// enough to be a long-running regional one is not taken for the service's
// status: until the page is read again, the state is unknown.
func restoredState(open map[string]probe.OfficialState, s *catalog.Service, m *catalog.Monitor, now time.Time) probe.OfficialState {
	state := probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}

	if o, ok := open[m.Service]; ok {
		state = o

		// The page named no incident: nothing is stored for a title, or one
		// of our words is, from before. An rhealth page never names one, and
		// what was stored for it cannot be told from a title by its words.
		if probe.OwnWords(state.IncidentTitle) || s != nil && s.Official != nil && s.Official.Format == "rhealth" {
			state.IncidentTitle = ""
		}

		// With no title, the stored start is the time of our own reading: it
		// does not come back as one the provider gave.
		if state.IncidentTitle == "" {
			state.IncidentStarted = time.Time{}
		}

		// The pages say what we take the state to be until the next reading.
		if state.Description == "" {
			state.Description = map[string]string{
				probe.OfficialDegraded: probe.OwnDegraded, probe.OfficialPartial: probe.OwnPartial, probe.OfficialMajor: probe.OwnMajor,
			}[state.State]
		}

		if s != nil && s.Official != nil && official.MayBeLongRunning(s.Official.Format, o.IncidentStarted, now) {
			state = probe.OfficialState{State: probe.OfficialUnknown}
		}
	}

	if s != nil && s.Official != nil && s.Official.NoEnds {
		state = probe.OfficialState{State: probe.OfficialUnknown}
	}

	state.Restored = true

	return state
}

// tick runs the engine: a snapshot every 10 seconds, and the minute logic
// (failure streaks, incidents) whenever the minute changes.
func tick(ctx context.Context, eng *engine.Engine, sc *sched.Scheduler, holder *config.Holder, app *gofr.App, now func() time.Time) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()

	var last time.Time

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		n := now()
		if m := n.Truncate(time.Minute); !m.Equal(last) {
			eng.Step(n)

			last = m
		}

		snap := eng.Build(n)

		total, _ := sc.Guard().Today(n)
		app.Metrics().SetGauge(sched.MetricSpend, total)
		app.Metrics().SetGauge(sched.MetricSnapshotAge, time.Since(snap.At).Seconds())
	}
}

// reloadOnSIGHUP re-reads the config on SIGHUP, like the admin button. A
// config that fails validation is refused and the running one is kept.
func reloadOnSIGHUP(holder *config.Holder, infof, errorf func(string, ...any)) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP)

	go func() {
		for range ch {
			if err := holder.Reload(); err != nil {
				errorf("SIGHUP: config reload refused, keeping the running config: %v", err)

				continue
			}

			infof("SIGHUP: config reloaded, profile %s", holder.Get().Cost.Cost.Profile)
		}
	}()
}

// lastPost is what a probe instance does when it is told to stop: it posts
// the results it still holds.
func lastPost(ctx context.Context, remote *sched.Remote, errorf func(string, ...any)) func(*gofr.Context) {
	return func(*gofr.Context) {
		if err := remote.Flush(ctx); err != nil {
			errorf("last ingest: %v", err)
		}
	}
}

// serveProbe is ROLE=probe: only the scheduler and the probers, posting
// results to the main instance. It needs no database.
func serveProbe(app *gofr.App, s settings, holder *config.Holder, probers map[string]probe.Prober, simulator sched.Simulator, root context.Context) {
	log := app.Logger()

	if s.mainURL == "" || s.ingestSecret == "" {
		log.Fatalf("ROLE=probe needs MAIN_URL and INGEST_SECRET")
	}

	remote := &sched.Remote{URL: s.mainURL, Secret: s.ingestSecret}

	sc := sched.New(sched.Options{
		Config: holder, Probers: probers, Sim: simulator, Workers: s.workers, Region: s.region,
		Getenv: s.getenv, Metrics: app.Metrics(), Sink: remote.Add,
	})

	reloadOnSIGHUP(holder, log.Infof, log.Errorf)

	app.AddCronJob("* * * * *", "dispatch", func(*gofr.Context) { sc.Dispatch(root) })

	// Results are posted every ten seconds, so a stop loses up to ten seconds
	// of them unless what is still buffered is posted first. As on the main
	// instance, a cron job waits for the signal: GoFr joins it before it
	// finishes shutting down.
	var parked atomic.Bool

	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, os.Interrupt, syscall.SIGTERM)

	app.AddCronJob("* * * * *", "last-flush", lastFlush(&parked, stopping, lastPost(root, remote, log.Errorf)))

	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()

		for range t.C {
			if err := remote.Flush(root); err != nil {
				log.Errorf("ingest: %v", err)
			}
		}
	}()

	log.Infof("opensi probe ready: region %s, posting to %s", s.region, s.mainURL)
	app.Run()
}

// command runs `opensi migrate` and `opensi seed`.
func command() {
	app := gofr.NewCMD()
	s := read(app)

	app.Migrate(migrations.All())

	app.SubCommand("migrate", func(*gofr.Context) (any, error) {
		return "migrations applied", nil
	})

	app.SubCommand("seed", func(ctx *gofr.Context) (any, error) {
		if ctx.SQL == nil {
			return nil, fmt.Errorf("seed needs MySQL: set DB_DIALECT=mysql and DB_HOST, DB_USER, DB_PASSWORD, DB_NAME in configs/.env")
		}

		holder, err := loadConfig(s)
		if err != nil {
			return nil, err
		}

		st := store.New(ctx.SQL)

		if ctx.Param("force") == "" {
			if done, err := st.Seeded(ctx); err != nil {
				return nil, err
			} else if done {
				return "already seeded; run `opensi seed -force=true` to generate again", nil
			}
		}

		if ctx.Param("force") != "" {
			if err := st.ClearHistory(ctx); err != nil {
				return nil, err
			}
		}

		days, _ := strconv.Atoi(ctx.Param("days"))
		if days <= 0 {
			days = 90
		}

		res, err := seed.Run(ctx, seed.Options{
			Store: st, Bundle: holder.Get(), Region: s.region, Now: time.Now().UTC(), Days: days,
			Logf: ctx.Logger.Infof,
		})
		if err != nil {
			return nil, err
		}

		return fmt.Sprintf("seeded %d days in %s: %d probes, %d rollups, %d incidents, %d crowd buckets, %d drift runs",
			days, res.Took.Round(time.Millisecond), res.Probes, res.Rollups, res.Incidents, res.CrowdRows, res.EvalRuns), nil
	})

	app.Run()
}
