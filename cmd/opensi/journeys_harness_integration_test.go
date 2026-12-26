//go:build integration

package main

// The harness of the journeys: the real app in this process, on a free local
// port, against a throwaway MySQL database with the real migrations, and
// every server outside this machine replaced by a fake that keeps what it was
// sent. A journey walks the site as a person does, with the browser in
// journeys_browser_integration_test.go.
//
//	j := startJourney(t)                  // the app, its clock, the outside
//	b := j.signUp("ada@acme.example")     // a browser, signed in by email link
//	j.addAlert(b, "openai")               // through the Add alert panel
//	j.outage("openai", "API errors")      // the engine reads it on the page
//	j.outside.host("hooks.slack.com")     // what Slack was sent
//
// To add a journey: a file cmd/opensi/journeys_<name>_integration_test.go with
// the build tag above, one test per walk, named TestJourney<What>. Run it with
// `bash scripts/itest.sh -run TestJourney<What>`; OPENSI_IT_LOG=INFO shows the
// app's own log. Tests share the process environment, so none is parallel.
//
// Isolation: databases are named opensi_it_<pid>_<n> under the run's prefix,
// and no other is created or dropped; every setting that could name another
// service is blanked; the transport refuses a host no fake was made for, and
// the test then fails.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/testutil"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/api"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/web"
	"github.com/opensi-health/opensi-health/migrations"
)

// journeyStart is the time on the app's clock when a journey begins.
var journeyStart = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// The settings of the services the journeys use. None is real.
const (
	dodoSecret  = "whsec_b3BlbnNpLWpvdXJuZXktc2VjcmV0" // base64 of "opensi-journey-secret"
	dodoMonthly = "pdt_journey_monthly"
	dodoYearly  = "pdt_journey_yearly"
	resendKey   = "re_journey"
)

type journey struct {
	t       *testing.T
	base    string
	app     *gofr.App
	acct    *accounts
	eng     *engine.Engine
	cat     *catalog.Catalog
	db      *sql.DB
	outside *outside
	boot    *gofr.Context // the start hook's, for the jobs

	mu  sync.Mutex
	now time.Time
}

func (j *journey) clock() time.Time {
	j.mu.Lock()
	defer j.mu.Unlock()

	return j.now
}

// wait moves the app's clock on.
func (j *journey) wait(d time.Duration) {
	j.mu.Lock()
	defer j.mu.Unlock()

	j.now = j.now.Add(d)
}

// ---- the database ----

var (
	journeySeq atomic.Int64
	journeyDB  = regexp.MustCompile(`^opensi_it_[0-9]+_[0-9]+$`)
)

// database creates an empty database of this run, dropped when the test ends,
// and returns the login and the name.
func database(t *testing.T) (*mysql.Config, string) {
	t.Helper()

	dsn := os.Getenv("OPENSI_IT_DSN")
	if dsn == "" {
		t.Fatal("OPENSI_IT_DSN is not set: run `bash scripts/itest.sh` (or `make itest`)")
	}

	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal("OPENSI_IT_DSN does not parse") // the error could carry the DSN
	}

	prefix := os.Getenv("OPENSI_IT_PREFIX")
	if prefix == "" {
		prefix = "opensi_it_" + strconv.Itoa(os.Getpid())
	}

	name := fmt.Sprintf("%s_%d%03d", prefix, os.Getpid(), journeySeq.Add(1))
	if !journeyDB.MatchString(name) {
		t.Fatalf("refusing to use database name %q", name)
	}

	admin := openDB(t, cfg, "")
	if _, err := admin.Exec("CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4"); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}

	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})

	return cfg, name
}

func openDB(t *testing.T, cfg *mysql.Config, name string) *sql.DB {
	t.Helper()

	c := cfg.Clone()
	c.DBName, c.ParseTime = name, true

	conn, err := mysql.NewConnector(c)
	if err != nil {
		t.Fatal(err)
	}

	db := sql.OpenDB(conn)
	t.Cleanup(func() { db.Close() })

	if err := db.Ping(); err != nil {
		t.Fatalf("cannot reach MySQL at %s: %v", c.Addr, err)
	}

	return db
}

// count runs a COUNT query.
func (j *journey) count(q string, args ...any) int {
	j.t.Helper()

	var n int
	if err := j.db.QueryRow(q, args...).Scan(&n); err != nil {
		j.t.Fatalf("%s: %v", q, err)
	}

	return n
}

func (j *journey) exec(q string, args ...any) {
	j.t.Helper()

	if _, err := j.db.Exec(q, args...); err != nil {
		j.t.Fatalf("%s: %v", q, err)
	}
}

// ---- the app ----

// journeyBlank is every setting that could make the app talk to someone, or
// change what it is, that a developer's shell may have set.
var journeyBlank = strings.Fields(`
	APP_ENV ROLE REGION BASE_URL MODE SIMULATE SIMULATE_INCIDENT SIMULATE_CAUSE CONFIG_DIR PROBE_INTERVALS CLIENT_IP_HEADER
	ADMIN_EMAILS AUDIT_RETENTION_DAYS WEEKLY_EMAIL_AT REDIS_HOST REDIS_PORT PUBSUB_BACKEND TRACE_EXPORTER TRACER_URL TRACER_HOST
	POSTHOG_KEY POSTHOG_HOST GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET INGEST_SECRET MAIN_URL SELLER MAKER_NAME CONTACT_EMAIL
	STRIPE_SECRET_KEY STRIPE_WEBHOOK_SECRET STRIPE_PRICE_PRO STRIPE_PRICE_TEAM
	RAZORPAY_KEY_ID RAZORPAY_KEY_SECRET RAZORPAY_WEBHOOK_SECRET RAZORPAY_PLAN_PRO RAZORPAY_PLAN_TEAM
	BLUESKY_HANDLE BLUESKY_APP_PASSWORD X_API_TOKEN ADS_PROVIDER ADS_ID INDEXNOW_KEY AHREFS_KEY GOOGLE_TAG_ID`)

// startJourney starts the app the way serve does: the same middleware, pages,
// account services, API and boot, with a clock the test holds. What serve runs
// on a timer (the cron jobs) runs when the journey asks for it; no provider is
// called and none has a key.
func startJourney(t *testing.T) *journey {
	t.Helper()

	cfg, name := database(t)

	host, port, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		t.Fatal(err)
	}

	ports := testutil.NewServerConfigs(t)
	base := fmt.Sprintf("http://localhost:%d", ports.HTTPPort)

	level := os.Getenv("OPENSI_IT_LOG")
	if level == "" {
		level = "FATAL"
	}

	for _, k := range journeyBlank {
		t.Setenv(k, "")
	}

	for k, v := range map[string]string{
		"GOFR_TELEMETRY": "false", "LOG_LEVEL": level, "BASE_URL": base,
		"DB_DIALECT": "mysql", "DB_HOST": host, "DB_PORT": port, "DB_USER": cfg.User, "DB_PASSWORD": cfg.Passwd, "DB_NAME": name, "DB_CHARSET": "utf8mb4",
		"SESSION_SECRET": strings.Repeat("s", 32), "ENCRYPTION_KEY": strings.Repeat("0123456789abcdef", 4),
		"RESEND_API_KEY": resendKey, "EMAIL_FROM": "OpenSI Health <alerts@opensi.health>",
		"DODO_API_KEY": "dodo_journey", "DODO_WEBHOOK_SECRET": dodoSecret, "DODO_MODE": "live",
		"DODO_PRODUCT_PRO_MONTHLY": dodoMonthly, "DODO_PRODUCT_PRO_YEARLY": dodoYearly,
	} {
		t.Setenv(k, v)
	}

	j := &journey{t: t, base: base, now: journeyStart, db: openDB(t, cfg, name), acct: &accounts{}, outside: newOutside(t)}
	now := j.clock

	app := gofr.New()
	j.app = app
	s := read(app)

	// No provider key reaches the app, whatever the shell has set.
	noKey := func(string) string { return "" }
	s.getenv = noKey

	holder, err := loadConfig(s)
	if err != nil {
		t.Fatal(err)
	}

	j.cat = holder.Get().Catalog

	st := &store.Store{}
	guard, history, crowd := sched.NewGuard(), engine.NewHistory(), engine.NewCrowd()
	interest := engine.NewInterest()
	writer := &store.Writer{
		Store: st, History: history, Crowd: crowd, Guard: guard, Interest: interest,
		Catalog: func() *catalog.Catalog { return holder.Get().Catalog },
	}

	j.eng = engine.New(engine.Options{
		Config: holder, History: history, Crowd: crowd, Region: s.region, Getenv: noKey,
		Simulated: func(*catalog.Monitor) bool { return false }, Heartbeat: now,
		OnIncident: func(ev incident.Event) {
			writer.AddIncident(ev)

			if ev.Kind != incident.Noted {
				j.acct.onIncident(context.Background(), ev)
			}
		},
	})
	writer.Skip = j.eng.Excused

	scheduler := sched.New(sched.Options{Config: holder, Probers: map[string]probe.Prober{}, Guard: guard, Region: s.region, Getenv: noKey, Now: now, Sink: func(probe.Result) {}})

	j.eng.Build(now())
	app.Migrate(migrations.All())

	d := account.ConfigFrom(app.Config, app.Logger())
	d.Resolver, d.Transport = j.outside, j.outside
	caps := d.Capabilities()
	reports := web.NewReports()

	site, err := web.New(web.Deps{
		Engine: j.eng, Config: holder, Sched: scheduler, Store: st, Writer: writer, Files: opensi.WebFS,
		BaseURL: s.baseURL, Region: s.region, Now: now, Plans: j.acct.plans(caps),
		Viewer: j.acct.viewer, Admin: j.acct.admin(st), CauseHidden: j.acct.causeHidden, SessionCookie: account.SessionCookie,
		MailVia: mailVia(caps), Reports: reports, Interest: interest, Visitor: visitorFacts(s.retention, caps.Google, caps.GitHub, false),
		Caps: caps, Launch: j.acct.launch, CompareMinDays: web.RankMinDays,
	})
	if err != nil {
		t.Fatal(err)
	}

	harden(app, s, site, nil, nil)
	j.acct.wire(app, s, d, st, holder, guard, site, j.eng, now, &uplink{})
	site.Register(app)

	api.New(api.Deps{
		Engine: j.eng, Store: st, Now: now, BaseURL: s.baseURL, Authorize: j.acct.authorize, PublicLimit: site.PublicLimit(),
		Report: func(ctx *gofr.Context, slug string) error {
			_, err := site.Report(ctx, slug)

			return err
		},
	}).Register(app)

	site.RegisterNotFound(app)

	booted := make(chan error, 1)

	app.OnStart(func(ctx *gofr.Context) error {
		if ctx.SQL == nil {
			booted <- fmt.Errorf("the app has no database")

			return nil
		}

		st.DB, j.boot = ctx.SQL, ctx
		booted <- boot(ctx, s, st, holder, j.eng, guard, writer, reports, j.acct, now())

		return nil
	})

	done := make(chan struct{})

	go func() {
		defer close(done)

		app.Run()
	}()

	t.Cleanup(func() {
		j.settle()

		// The server waits five seconds for a connection nothing was asked on.
		http.DefaultClient.CloseIdleConnections()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		_ = app.Shutdown(ctx)

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the server did not stop")
		}
	})

	select {
	case err := <-booted:
		if err != nil {
			t.Fatalf("boot: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the app did not start")
	}

	j.eventually("the server to answer", func() bool {
		resp, err := http.Get(base + "/.well-known/alive")
		if err != nil {
			return false
		}

		resp.Body.Close()

		return resp.StatusCode == http.StatusOK
	})

	return j
}

func (j *journey) eventually(what string, ok func() bool) {
	j.t.Helper()

	for end := time.Now().Add(15 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			j.t.Fatalf("waited 15 s for %s", what)
		}
	}
}

// background is a goroutine the account glue or the dispatcher started: an
// alert on its way.
var background = regexp.MustCompile(`created by \S*(\(\*accounts\)|internal/notify)\.`)

// settle waits until every alert the app has started to send was sent or
// failed, retries included. After it, what no fake received was not sent.
func (j *journey) settle() {
	j.t.Helper()

	buf := make([]byte, 4<<20)

	j.eventually("the alerts in flight", func() bool {
		return !background.Match(buf[:runtime.Stack(buf, true)])
	})
}

// cron is the context a cron job gets.
func (j *journey) cron() *gofr.Context {
	ctx := *j.boot
	ctx.Context = context.Background()

	return &ctx
}

// minute runs what the app runs every minute: the checks we run for
// customers, and the count of API calls.
func (j *journey) minute() {
	j.wait(time.Minute)
	j.acct.everyMinute(j.cron())
	j.acct.ownCalls(j.cron(), j.clock())
	j.settle()
}

// dailyEmail runs the job that sends the day's digests, a minute from now: a
// digest holds what came before it.
func (j *journey) dailyEmail() {
	j.wait(time.Minute)
	j.acct.digests(j.cron())
	j.settle()
}

// ---- incidents, as the engine learns of them ----

// reads has the engine read a service's status page once a minute, times
// times, with one state on it.
func (j *journey) reads(slug, state, title string, times int) {
	j.t.Helper()

	svc := j.cat.Service(slug)
	if svc == nil {
		j.t.Fatalf("no service %q", slug)
	}

	i := slices.IndexFunc(svc.Monitors, func(m *catalog.Monitor) bool { return m.Mode == catalog.ModeOfficial })
	if i < 0 {
		j.t.Fatalf("%s has no status page we read", slug)
	}

	for range times {
		at := j.clock()

		page := &probe.OfficialState{State: state, IncidentTitle: title}
		if title != "" {
			page.IncidentStarted = at
		}

		j.eng.Ingest(probe.Result{MonitorID: svc.Monitors[i].ID, At: at, Class: probe.OK, Official: page})
		j.wait(time.Minute)
		j.eng.Step(j.clock())
		j.eng.Build(j.clock())
	}

	j.settle()
}

// outage puts a major outage on a service's status page, read twice.
func (j *journey) outage(slug, title string) {
	j.t.Helper()

	// The page was fine when it was read first: the incident is new, not one
	// that was open before we watched.
	j.reads(slug, probe.OfficialOperational, "", 1)
	j.reads(slug, probe.OfficialMajor, title, 2)

	if _, ok := openIncident(j.eng.Snapshot(), j.cat.Service(slug).ID); !ok {
		j.t.Fatalf("no incident opened on %s", slug)
	}
}

// recover puts the page back to normal for as long as an incident needs to
// close.
func (j *journey) recover(slug string) {
	j.t.Helper()

	j.reads(slug, probe.OfficialOperational, "", int(incident.ResolveAfter/time.Minute)+2)

	if _, ok := openIncident(j.eng.Snapshot(), j.cat.Service(slug).ID); ok {
		j.t.Fatalf("the incident on %s did not close", slug)
	}
}

// ---- steps every journey shares ----

var linkInMail = regexp.MustCompile(`https?://[^\s"<>]+/auth/magic\?[^\s"<>]+`)

// signInLink asks for a sign-in link on the page the browser is on and reads
// it from the mail.
func (j *journey) signInLink(b *browser, email string) string {
	j.t.Helper()

	before := len(j.outside.mail(email))

	b.form("/signin").fill("email", email).press("").answered(http.StatusOK).sees("Check your inbox")

	got := j.outside.mail(email)
	if len(got) != before+1 {
		j.t.Fatalf("%d sign-in mails to %s, want one more than %d", len(got), email, before)
	}

	link := linkInMail.FindString(got[len(got)-1].Text)
	if link == "" {
		j.t.Fatalf("no sign-in link in %q", got[len(got)-1].Text)
	}

	return link
}

// signUp signs an address in by email link, in a browser of its own.
func (j *journey) signUp(email string) *browser {
	j.t.Helper()

	b := j.browser().open("/signin/link")
	b.open(j.signInLink(b, email)).at("/auth/magic/confirm")

	return b.form("/auth/magic/confirm").press("Sign in").at("/app").answered(http.StatusOK)
}

// addAlert picks services in the Add alert panel.
func (j *journey) addAlert(b *browser, slugs ...string) *browser {
	j.t.Helper()

	b.open("/app/alerts").form("/app/alerts", "Cancel").fill("service", slugs...).press("Add alert")
	j.settle()

	return b
}

// addChannel adds a channel of a kind; target is its URL, "" for email.
func (j *journey) addChannel(b *browser, kind, target string) *browser {
	j.t.Helper()

	f := b.open("/app/channels").form("/app/channels").fill("kind", kind)
	if target != "" {
		f.fill("url", target)
	}

	return f.press("Add channel").answered(http.StatusOK).sees("Channel added.")
}

// setPlan puts the team an address owns on a plan, in the database: only a
// payment changes it on the site.
func (j *journey) setPlan(email string, plan account.Plan) {
	j.t.Helper()

	j.exec(`UPDATE teams SET plan = ? WHERE id = ?`, string(plan), j.teamOf(email))
}

// teamOf is the team an address owns.
func (j *journey) teamOf(email string) uint64 {
	j.t.Helper()

	return uint64(j.count(`SELECT m.team_id FROM team_members m JOIN users u ON u.id = m.user_id WHERE u.email = ? AND m.role = 'owner'`, email))
}

// userID is an account's ID as a form carries it.
func (j *journey) userID(email string) string {
	j.t.Helper()

	return strconv.Itoa(j.count(`SELECT id FROM users WHERE email = ?`, email))
}

// ---- the outside ----

// outside stands in for every server the app calls: it resolves the hosts a
// fake was made for to a public address, and carries a call to one of them to
// a server on this machine. The app's own guard still decides about the
// address a customer typed: a host marked private resolves to one.
type outside struct {
	t     *testing.T
	srv   *httptest.Server
	local *http.Transport // to srv, through no proxy

	mu    sync.Mutex
	hosts map[string]*fake
}

// got is one request a fake received.
type got struct {
	Method, Path string
	Header       http.Header
	Body         string
}

// JSON reads the body as an object.
func (g got) JSON(t *testing.T) map[string]any {
	t.Helper()

	out := map[string]any{}
	if err := json.Unmarshal([]byte(g.Body), &out); err != nil {
		t.Fatalf("not JSON: %v: %s", err, g.Body)
	}

	return out
}

// fake is one host of the outside.
type fake struct {
	mu     sync.Mutex
	got    []got
	answer func(g got) (code int, body string)
	down   bool
	ip     string
}

// all is every request so far, oldest first.
func (f *fake) all() []got {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.got)
}

// forget empties what was received.
func (f *fake) forget() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.got = nil
}

// answers changes what the host answers; nil is a plain 200.
func (f *fake) answers(fn func(got) (int, string)) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.answer = fn
}

// refuse makes the host refuse connections, or take them again.
func (f *fake) refuse(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.down = down
}

// always answers every request alike.
func always(code int, body string) func(got) (int, string) {
	return func(got) (int, string) { return code, body }
}

// publicIP is what every fake host resolves to. It is a public address, and
// nothing connects to it.
const publicIP = "8.8.8.8"

func newOutside(t *testing.T) *outside {
	o := &outside{t: t, hosts: map[string]*fake{}, local: &http.Transport{}}
	o.srv = httptest.NewServer(http.HandlerFunc(o.serve))
	t.Cleanup(func() {
		o.local.CloseIdleConnections()
		o.srv.Close()
	})

	// Resend, Slack, Discord, Google Chat and Dodo answer as their documents
	// and the messages we have sent them say.
	o.host("api.resend.com").answers(func(g got) (int, string) {
		if g.Header.Get("Authorization") != "Bearer "+resendKey {
			return http.StatusUnauthorized, `{"statusCode":401,"name":"validation_error","message":"API key is invalid"}`
		}

		return http.StatusOK, `{"id":"49a3999c-0ce1-4ea6-ab68-afcd6dc2e794"}`
	})
	o.host("hooks.slack.com").answers(always(http.StatusOK, "ok"))
	o.host("discord.com").answers(always(http.StatusNoContent, ""))
	o.host("chat.googleapis.com").answers(func(g got) (int, string) {
		m := map[string]any{}
		if json.Unmarshal([]byte(g.Body), &m) != nil || m["text"] == nil || len(m) != 1 {
			return http.StatusBadRequest, `{"error":{"code":400,"message":"Invalid JSON payload received. Unknown name \"event\": Cannot find field.","status":"INVALID_ARGUMENT"}}`
		}

		return http.StatusOK, `{"name":"spaces/AAAA/messages/BBBB"}`
	})
	o.host("live.dodopayments.com").answers(func(g got) (int, string) {
		if strings.HasSuffix(g.Path, "/customer-portal/session") {
			return http.StatusOK, `{"link":"https://customer.dodopayments.com/session/journey"}`
		}

		if g.Path == "/checkouts/preview" {
			return http.StatusOK, `{"currency":"USD","recurring_breakup":{"subtotal":900,"discount":0}}`
		}

		return http.StatusOK, `{"session_id":"cks_journey","checkout_url":"https://checkout.dodopayments.com/session/cks_journey"}`
	})

	return o
}

// host is the fake for a host, made on first use.
func (o *outside) host(name string) *fake {
	o.mu.Lock()
	defer o.mu.Unlock()

	f := o.hosts[name]
	if f == nil {
		f = &fake{ip: publicIP}
		o.hosts[name] = f
	}

	return f
}

// private makes a host that resolves to an address inside our network.
func (o *outside) private(name, ip string) { o.host(name).ip = ip }

func (o *outside) known(name string) *fake {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.hosts[name]
}

// LookupIPAddr implements account.Resolver.
func (o *outside) LookupIPAddr(_ context.Context, name string) ([]net.IPAddr, error) {
	f := o.known(name)
	if f == nil {
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}

	return []net.IPAddr{{IP: net.ParseIP(f.ip)}}, nil
}

// RoundTrip implements http.RoundTripper.
func (o *outside) RoundTrip(r *http.Request) (*http.Response, error) {
	name := r.URL.Hostname()

	f := o.known(name)
	if f == nil {
		o.t.Errorf("the app called %s, which has no fake", name)

		return nil, &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}}
	}

	if r.URL.Scheme != "https" {
		o.t.Errorf("the app called %s over %s", name, r.URL.Scheme)
	}

	f.mu.Lock()
	down := f.down
	f.mu.Unlock()

	if down {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}

	to, err := url.Parse(o.srv.URL)
	if err != nil {
		return nil, err
	}

	local := r.Clone(r.Context())
	local.URL.Scheme, local.URL.Host, local.Host = to.Scheme, to.Host, name

	return o.local.RoundTrip(local)
}

func (o *outside) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	g := got{Method: r.Method, Path: r.URL.RequestURI(), Header: r.Header.Clone(), Body: string(body)}
	g.Path, _, _ = strings.Cut(g.Path, "?")
	f := o.host(r.Host)

	f.mu.Lock()
	f.got = append(f.got, g)
	answer := f.answer
	f.mu.Unlock()

	if answer == nil {
		return
	}

	code, text := answer(g)
	if strings.HasPrefix(text, "data:") {
		w.Header().Set("Content-Type", "text/event-stream")
	}

	w.WriteHeader(code)
	_, _ = io.WriteString(w, text)
}

// letter is one email as Resend was asked to send it.
type letter struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	Text    string   `json:"text"`
	HTML    string   `json:"html"`
}

// String leaves the HTML part out of a failed test's message.
func (l letter) String() string { return fmt.Sprintf("%q: %q", l.Subject, l.Text) }

// mail is what was sent to an address, oldest first. An email has both a text
// and an HTML part, from our own sender, to one address.
func (o *outside) mail(to string) []letter {
	o.t.Helper()

	var out []letter

	for _, g := range o.host("api.resend.com").all() {
		var m letter
		if err := json.Unmarshal([]byte(g.Body), &m); err != nil {
			o.t.Fatalf("mail is not JSON: %v", err)
		}

		if g.Path != "/emails" || m.From != "OpenSI Health <alerts@opensi.health>" || len(m.To) != 1 || m.Text == "" || m.HTML == "" {
			o.t.Errorf("a mail the app sent is not whole: %s %+v", g.Path, m)
		}

		if len(m.To) == 1 && m.To[0] == to {
			out = append(out, m)
		}
	}

	return out
}
